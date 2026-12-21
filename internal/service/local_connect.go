package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
)

// 本機 PAT 直連（桌面單機模式的「對遠端 Git 平台認證」）。
//
// 與 OAuth 的差異：
//   - 不需要 WebNote 的 callback / client_secret，使用者直接貼上 Personal Access Token；
//   - provider 由「平台類型 + 使用者輸入的網址」即時建構，不進 OAuth registry（管理員設定不影響它）；
//   - 失敗一律回 ErrGitAuthFailed，訊息不得包含 token 內容。

var (
	// ErrLocalConnectUnsupported 表示平台類型不在支援清單內。
	ErrLocalConnectUnsupported = errors.New("不支援的 Git 平台類型")
	// ErrLocalConnectInvalidURL 表示使用者輸入的平台網址不合法。
	ErrLocalConnectInvalidURL = errors.New("Git 平台網址不合法（僅接受 http/https，且不可夾帶帳密或參數）")
	// ErrLocalConnectAuthFailed 表示平台拒絕了這組 Token（401/403），或是 Token 權限不足。
	ErrLocalConnectAuthFailed = errors.New("Token 無效或權限不足")
)

// LocalConnectRequest 為 POST /api/v1/local/connect 的輸入。
type LocalConnectRequest struct {
	ProviderType string // github | gitlab | gitea
	BaseURL      string // 例如 https://github.com 或 http://192.168.8.8:30009
	Token        string // Personal Access Token（僅在此函式內使用，不會落盤明文）
}

// LocalConnectResult 為連線成功後的結果（不含 Token）。
type LocalConnectResult struct {
	User       appdb.User
	Conn       appdb.Connection
	RemoteUser gitprovider.RemoteUser
	Provider   gitprovider.Provider
	// Repos 為連線時一併取得的可寫入儲存庫（同時作為權限驗證）。
	Repos []gitprovider.RemoteRepo
}

// ConnectLocalPAT 驗證使用者提供的 PAT，並以加密形式保存該連線。
// 成功後，後續所有 Git 操作（clone / pull / push）都會透過 AuthService.WithAccessToken 取得此 Token。
func (a *AuthService) ConnectLocalPAT(ctx context.Context, userID string, req LocalConnectRequest) (LocalConnectResult, error) {
	if a == nil || a.appDB == nil || a.cipher == nil {
		return LocalConnectResult{}, errors.New("local connect 未啟用（缺少資料庫或加密金鑰）")
	}
	if strings.TrimSpace(userID) == "" {
		return LocalConnectResult{}, errors.New("缺少使用者身分")
	}

	ptype := strings.ToLower(strings.TrimSpace(req.ProviderType))
	if _, ok := gitprovider.PATProviderTypes[ptype]; !ok {
		return LocalConnectResult{}, fmt.Errorf("%w: %s", ErrLocalConnectUnsupported, req.ProviderType)
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		return LocalConnectResult{}, ErrLocalConnectAuthFailed
	}
	baseURL, err := gitprovider.NormalizePATBaseURL(req.BaseURL)
	if err != nil {
		return LocalConnectResult{}, ErrLocalConnectInvalidURL
	}

	prov, err := gitprovider.NewPATProvider(ptype, baseURL)
	if err != nil {
		if errors.Is(err, gitprovider.ErrInvalidPATBaseURL) {
			return LocalConnectResult{}, ErrLocalConnectInvalidURL
		}
		if errors.Is(err, gitprovider.ErrUnsupportedPATProvider) {
			return LocalConnectResult{}, ErrLocalConnectUnsupported
		}
		return LocalConnectResult{}, err
	}

	remoteUser, err := prov.GetUser(ctx, token)
	if err != nil {
		if isProviderAuthError(err) {
			return LocalConnectResult{}, ErrLocalConnectAuthFailed
		}
		return LocalConnectResult{}, err
	}

	// 連線前先確認 Token 能讀取儲存庫清單，避免「連線成功但無法選庫／建立筆記庫」。
	repos, err := prov.ListWritableRepos(ctx, token)
	if err != nil {
		if isProviderAuthError(err) {
			return LocalConnectResult{}, ErrLocalConnectAuthFailed
		}
		return LocalConnectResult{}, err
	}

	encToken, err := a.cipher.Encrypt(token)
	if err != nil {
		return LocalConnectResult{}, err
	}

	user, conn, err := a.appDB.UpsertLocalConnection(appdb.LocalConnectionParams{
		UserID:         userID,
		ProviderID:     prov.ID(),
		ProviderType:   prov.Type(),
		Host:           prov.Host(),
		BaseURL:        prov.BaseURL(),
		RemoteUserID:   remoteUser.RemoteID,
		Login:          remoteUser.Login,
		DisplayName:    remoteUser.DisplayName,
		Email:          remoteUser.Email,
		Avatar:         remoteUser.Avatar,
		EncAccessToken: encToken,
		TokenExpiresAt: 0, // PAT 可能永久有效或由平台決定，這裡不做主動刷新
	})
	if err != nil {
		return LocalConnectResult{}, err
	}

	return LocalConnectResult{User: user, Conn: conn, RemoteUser: *remoteUser, Provider: prov, Repos: repos}, nil
}

// LocalServiceTokenRequest 為「從 git-note service 配對取回的 Token」寫入本機連線的輸入。
//
// service 已在伺服器端完成 OAuth 並驗證過帳號，這裡不再打 Git API 驗證
// （裝置可能連得到 service 卻連不到 Git 平台，例如內網自架站）。
type LocalServiceTokenRequest struct {
	ProviderType string
	BaseURL      string
	Login        string
	DisplayName  string
	Email        string
	Avatar       string
	Token        string
	// ExpiresAt 為 Token 到期時間（Unix 秒；0＝未知，例如 GitHub/Gitea 不自動過期的 Token）。
	ExpiresAt int64
}

// ConnectLocalFromServiceToken 將經 service 配對取回的 Git Token 加密保存為本機連線。
//
// 連線以 PAT provider 的形式建構（只需平台類型與網址），本機不需要持有　OAuth App 的 client secret；
// 之後所有 Git 操作都走同一套 WithAccessToken（此 Token 由 service 端取得）。
func (a *AuthService) ConnectLocalFromServiceToken(ctx context.Context, userID string, req LocalServiceTokenRequest) (LocalConnectResult, error) {
	if a == nil || a.appDB == nil || a.cipher == nil {
		return LocalConnectResult{}, errors.New("local connect 未啟用（缺少資料庫或加密金鑰）")
	}
	if strings.TrimSpace(userID) == "" {
		return LocalConnectResult{}, errors.New("缺少使用者身分")
	}
	ptype := strings.ToLower(strings.TrimSpace(req.ProviderType))
	if _, ok := gitprovider.PATProviderTypes[ptype]; !ok {
		return LocalConnectResult{}, fmt.Errorf("%w: %s", ErrLocalConnectUnsupported, req.ProviderType)
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		return LocalConnectResult{}, ErrLocalConnectAuthFailed
	}
	rawBaseURL := strings.TrimSpace(req.BaseURL)
	// 官方平台（github／gitlab）可從類型補預設網址；自架 Gitea／GitLab 必須由 service 帶回實際網址。
	if rawBaseURL == "" {
		switch ptype {
		case "github":
			rawBaseURL = "https://github.com"
		case "gitlab":
			rawBaseURL = "https://gitlab.com"
		}
	}
	baseURL, err := gitprovider.NormalizePATBaseURL(rawBaseURL)
	if err != nil {
		return LocalConnectResult{}, ErrLocalConnectInvalidURL
	}
	prov, err := gitprovider.NewPATProvider(ptype, baseURL)
	if err != nil {
		if errors.Is(err, gitprovider.ErrInvalidPATBaseURL) {
			return LocalConnectResult{}, ErrLocalConnectInvalidURL
		}
		if errors.Is(err, gitprovider.ErrUnsupportedPATProvider) {
			return LocalConnectResult{}, ErrLocalConnectUnsupported
		}
		return LocalConnectResult{}, err
	}

	encToken, err := a.cipher.Encrypt(token)
	if err != nil {
		return LocalConnectResult{}, err
	}
	login := strings.TrimSpace(req.Login)
	displayName := strings.TrimSpace(req.DisplayName)
	email := strings.TrimSpace(req.Email)
	avatar := strings.TrimSpace(req.Avatar)
	user, conn, err := a.appDB.UpsertLocalConnection(appdb.LocalConnectionParams{
		UserID:         userID,
		ProviderID:     prov.ID(),
		ProviderType:   prov.Type(),
		Host:           prov.Host(),
		BaseURL:        prov.BaseURL(),
		RemoteUserID:   login,
		Login:          login,
		DisplayName:    displayName,
		Email:          email,
		Avatar:         avatar,
		EncAccessToken: encToken,
		TokenExpiresAt: req.ExpiresAt,
	})
	if err != nil {
		return LocalConnectResult{}, err
	}
	_ = ctx
	return LocalConnectResult{
		User: user,
		Conn: conn,
		RemoteUser: gitprovider.RemoteUser{
			RemoteID:    login,
			Login:       login,
			DisplayName: displayName,
			Email:       email,
			Avatar:      avatar,
		},
		Provider: prov,
	}, nil
}

// servicePairDevice 記錄一鍵 OAuth 配對時 service 簽發的持久裝置憑證。
// 憑證連同 service 網址、帳號識別一起加密存於系統設定；本機沒有 client secret，
// Token 到期或 401 時以此向 service 換取新的 Access Token。
//
// 多平台（GitHub／GitLab／Gitea）可各自配對成不同連線，因此以 ConnID 分開保存；
// ConnID 為空者為舊版單筆格式，仍依帳號欄位比對相容。
type servicePairDevice struct {
	ConnID       string `json:"connId,omitempty"`
	ServiceURL   string `json:"serviceUrl"`
	DeviceToken  string `json:"deviceToken"`
	Login        string `json:"login,omitempty"`
	ProviderType string `json:"providerType,omitempty"`
	BaseURL      string `json:"baseUrl,omitempty"`
}

type servicePairDeviceStore struct {
	Devices []servicePairDevice `json:"devices"`
}

func normalizeServicePairDevice(dev servicePairDevice) servicePairDevice {
	dev.ConnID = strings.TrimSpace(dev.ConnID)
	dev.ServiceURL = strings.TrimRight(strings.TrimSpace(dev.ServiceURL), "/")
	dev.DeviceToken = strings.TrimSpace(dev.DeviceToken)
	dev.Login = strings.TrimSpace(dev.Login)
	dev.ProviderType = strings.ToLower(strings.TrimSpace(dev.ProviderType))
	dev.BaseURL = strings.TrimRight(strings.TrimSpace(dev.BaseURL), "/")
	return dev
}

// SaveServicePairDevice 保存（或覆寫）指定連線的 service 配對裝置憑證（加密存放）。
func (a *AuthService) SaveServicePairDevice(connID, serviceURL, deviceToken, login, providerType, baseURL string) error {
	if a == nil || a.appDB == nil || a.cipher == nil {
		return errors.New("app database unavailable")
	}
	dev := normalizeServicePairDevice(servicePairDevice{
		ConnID:       connID,
		ServiceURL:   serviceURL,
		DeviceToken:  deviceToken,
		Login:        login,
		ProviderType: providerType,
		BaseURL:      baseURL,
	})
	if dev.ServiceURL == "" || dev.DeviceToken == "" {
		return errors.New("service pair device 資訊不完整")
	}
	devices := a.loadServicePairDevices()
	replaced := false
	for i := range devices {
		sameConn := dev.ConnID != "" && devices[i].ConnID == dev.ConnID
		sameAccount := dev.ConnID == "" && devices[i].ConnID == "" &&
			devices[i].ServiceURL == dev.ServiceURL && devices[i].Login == dev.Login &&
			devices[i].ProviderType == dev.ProviderType && devices[i].BaseURL == dev.BaseURL
		if sameConn || sameAccount {
			devices[i] = dev
			replaced = true
			break
		}
	}
	if !replaced {
		devices = append(devices, dev)
	}
	raw, err := json.Marshal(servicePairDeviceStore{Devices: devices})
	if err != nil {
		return err
	}
	enc, err := a.cipher.Encrypt(string(raw))
	if err != nil {
		return err
	}
	return a.appDB.SetSystemSetting(appdb.SettingServicePairDevice, enc)
}

// ClearServicePairDeviceByConnection 清除指定連線的 service 配對裝置憑證（撤銷該連線授權時用）。
func (a *AuthService) ClearServicePairDeviceByConnection(connID string) {
	connID = strings.TrimSpace(connID)
	if a == nil || a.appDB == nil || a.cipher == nil || connID == "" {
		return
	}
	devices := a.loadServicePairDevices()
	if len(devices) == 0 {
		return
	}
	kept := devices[:0]
	for _, dev := range devices {
		if dev.ConnID != connID {
			kept = append(kept, dev)
		}
	}
	if len(kept) == len(devices) {
		return
	}
	if len(kept) == 0 {
		_ = a.appDB.DeleteSystemSetting(appdb.SettingServicePairDevice)
		return
	}
	raw, err := json.Marshal(servicePairDeviceStore{Devices: kept})
	if err != nil {
		return
	}
	enc, err := a.cipher.Encrypt(string(raw))
	if err != nil {
		return
	}
	_ = a.appDB.SetSystemSetting(appdb.SettingServicePairDevice, enc)
}

// ClearServicePairDevice 清除本機保存的全部 service 配對裝置憑證。
func (a *AuthService) ClearServicePairDevice() {
	if a == nil || a.appDB == nil {
		return
	}
	_ = a.appDB.DeleteSystemSetting(appdb.SettingServicePairDevice)
}

func (a *AuthService) loadServicePairDevices() []servicePairDevice {
	if a == nil || a.appDB == nil || a.cipher == nil {
		return nil
	}
	enc, err := a.appDB.GetSystemSetting(appdb.SettingServicePairDevice)
	if err != nil || strings.TrimSpace(enc) == "" {
		return nil
	}
	raw, err := a.cipher.Decrypt(enc)
	if err != nil {
		return nil
	}
	var store servicePairDeviceStore
	if err := json.Unmarshal([]byte(raw), &store); err == nil && len(store.Devices) > 0 {
		out := make([]servicePairDevice, 0, len(store.Devices))
		for _, dev := range store.Devices {
			dev = normalizeServicePairDevice(dev)
			if dev.DeviceToken != "" && dev.ServiceURL != "" {
				out = append(out, dev)
			}
		}
		return out
	}
	// 相容舊版只存單一裝置物件的格式。
	var legacy servicePairDevice
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		return nil
	}
	legacy = normalizeServicePairDevice(legacy)
	if legacy.DeviceToken == "" || legacy.ServiceURL == "" {
		return nil
	}
	return []servicePairDevice{legacy}
}

// servicePairDeviceForConn 找出對應這條連線的裝置憑證：優先用 ConnID（不依賴目前
// 預設授權服務網址，自建服務配對的連線日後切回官方預設仍可續用）；
// 舊版資料沒有 ConnID，改以目前授權服務網址與帳號欄位比對。
func servicePairDeviceForConn(devices []servicePairDevice, currentServiceURL string, conn appdb.Connection) (servicePairDevice, bool) {
	for _, dev := range devices {
		if dev.ConnID != "" && dev.ConnID == conn.ID {
			return dev, true
		}
	}
	for _, dev := range devices {
		if dev.ConnID != "" || dev.ServiceURL != currentServiceURL {
			continue
		}
		// 只對這組配對對應的連線生效，避免影響本機其他 PAT／OAuth 連線。
		if dev.Login != "" && conn.Login != dev.Login {
			continue
		}
		if dev.ProviderType != "" && conn.ProviderType != dev.ProviderType {
			continue
		}
		if dev.BaseURL != "" && strings.TrimRight(conn.BaseURL, "/") != dev.BaseURL {
			continue
		}
		return dev, true
	}
	return servicePairDevice{}, false
}

// refreshViaServicePairLocked 以裝置憑證向 service 換取新的 Access Token 並更新本機連線。
// 呼叫端（refreshUserTokenLocked）已持有該使用者的刷新鎖。
func (a *AuthService) refreshViaServicePairLocked(ctx context.Context, userID string, conn appdb.Connection) (string, appdb.Connection, bool) {
	curService := strings.TrimRight(strings.TrimSpace(a.ServiceURL()), "/")
	if curService == "" {
		return "", appdb.Connection{}, false
	}
	dev, ok := servicePairDeviceForConn(a.loadServicePairDevices(), curService, conn)
	if !ok {
		return "", appdb.Connection{}, false
	}
	body, _ := json.Marshal(map[string]string{"deviceToken": dev.DeviceToken})
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, dev.ServiceURL+"/api/v1/desktop/pair/refresh", bytes.NewReader(body))
	if err != nil {
		return "", appdb.Connection{}, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+dev.DeviceToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", appdb.Connection{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", appdb.Connection{}, false
	}
	var payload struct {
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expiresAt"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", appdb.Connection{}, false
	}
	token := strings.TrimSpace(payload.Token)
	if token == "" {
		return "", appdb.Connection{}, false
	}
	encAccess, err := a.cipher.Encrypt(token)
	if err != nil {
		return "", appdb.Connection{}, false
	}
	if err := a.appDB.UpdateConnectionTokens(conn.ID, encAccess, conn.EncRefreshToken, payload.ExpiresAt); err != nil {
		return "", appdb.Connection{}, false
	}
	updated, err := a.appDB.GetConnectionByUserID(userID)
	if err != nil {
		return "", appdb.Connection{}, false
	}
	return token, updated, true
}

// LocalOAuthRedirectURI 為單機模式的固定回呼網址（與 web 版 /auth/oauth/... 路徑區隔，
// 由固定埠回呼服務負責處理）。Git 平台 OAuth App 需登記此網址。
func LocalOAuthRedirectURI(base, providerID string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	return fmt.Sprintf("%s/api/v1/local/oauth/%s/callback", base, url.PathEscape(providerID))
}

// BeginLocalOAuth 產生單機模式的授權網址：state 機制與 web 版相同，但 redirect_uri 指向
// 固定回呼服務（/api/v1/local/oauth/{provider}/callback）。
func (a *AuthService) BeginLocalOAuth(providerID, redirectBase string) (authURL, stateCookieVal string, err error) {
	prov, ok := a.GetProvider(providerID)
	if !ok {
		return "", "", ErrOAuthProviderNotFound
	}
	state, cookieVal, err := a.IssueOAuthState(providerID)
	if err != nil {
		return "", "", err
	}
	return prov.AuthorizeURL(state, LocalOAuthRedirectURI(redirectBase, providerID)), cookieVal, nil
}

// CompleteLocalOAuth 完成單機 OAuth 授權回呼：驗證 state、交換 code、以 userID（桌面固定為
// "local"）加密保存連線。與 web 版差別：不建立 WebNote 使用者、不簽發 session Cookie；
// 前端以輪詢 /local/connection 得知「已連線」後再進工作台。
// redirectBase 必須與 /login 起始授權時一致（桌面版為固定回呼埠）。
func (a *AuthService) CompleteLocalOAuth(ctx context.Context, userID, providerID, code, queryState, cookieVal, redirectBase string) (LocalConnectResult, error) {
	if err := a.VerifyOAuthState(providerID, queryState, cookieVal); err != nil {
		return LocalConnectResult{}, err
	}
	prov, ok := a.GetProvider(providerID)
	if !ok {
		return LocalConnectResult{}, ErrOAuthProviderNotFound
	}
	if a.appDB == nil || a.cipher == nil {
		return LocalConnectResult{}, errors.New("local oauth 未啟用（缺少資料庫或加密金鑰）")
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return LocalConnectResult{}, errors.New("缺少授權碼")
	}

	redirectURI := LocalOAuthRedirectURI(redirectBase, providerID)
	oauthTok, err := prov.ExchangeCode(ctx, code, redirectURI)
	if err != nil {
		return LocalConnectResult{}, fmt.Errorf("exchange code: %w", err)
	}
	remoteUser, err := prov.GetUser(ctx, oauthTok.AccessToken)
	if err != nil {
		return LocalConnectResult{}, fmt.Errorf("get remote user: %w", err)
	}

	encAccess, err := a.cipher.Encrypt(oauthTok.AccessToken)
	if err != nil {
		return LocalConnectResult{}, err
	}
	encRefresh := ""
	if oauthTok.RefreshToken != "" {
		encRefresh, err = a.cipher.Encrypt(oauthTok.RefreshToken)
		if err != nil {
			return LocalConnectResult{}, err
		}
	}

	user, conn, err := a.appDB.UpsertLocalConnection(appdb.LocalConnectionParams{
		UserID:          userID,
		ProviderID:      prov.ID(),
		ProviderType:    prov.Type(),
		Host:            prov.Host(),
		BaseURL:         prov.BaseURL(),
		RemoteUserID:    remoteUser.RemoteID,
		Login:           remoteUser.Login,
		DisplayName:     remoteUser.DisplayName,
		Email:           remoteUser.Email,
		Avatar:          remoteUser.Avatar,
		EncAccessToken:  encAccess,
		EncRefreshToken: encRefresh,
		TokenExpiresAt:  oauthTok.ExpiresAt,
	})
	if err != nil {
		return LocalConnectResult{}, err
	}

	return LocalConnectResult{User: user, Conn: conn, RemoteUser: *remoteUser, Provider: prov}, nil
}

// LocalConnectionStatus 回傳本機連線資訊（不含 Token）；未連線時回傳 (nil, false, nil)。
// 連線可能是 PAT 直連或單機 OAuth（provider 來自 registry），兩者都以加密 Token 存在與否判定。
func (a *AuthService) LocalConnectionStatus(userID string) (*appdb.Connection, *gitprovider.RemoteUser, bool) {
	if a == nil || a.appDB == nil {
		return nil, nil, false
	}
	conn, err := a.appDB.GetConnectionByUserID(userID)
	if err != nil {
		return nil, nil, false
	}
	// 已斷開（Token 被清除）時視為未連線：前端才會引導重新授權。
	if conn.EncAccessToken == "" {
		return nil, nil, false
	}
	ru := &gitprovider.RemoteUser{
		RemoteID:    conn.RemoteUserID,
		Login:       conn.Login,
		DisplayName: conn.DisplayName,
		Email:       conn.Email,
		Avatar:      conn.Avatar,
	}
	return &conn, ru, true
}

// DisconnectLocal 清除「目前選用」本機連線的加密 Token（保留本地工作區與工作副本）。
func (a *AuthService) DisconnectLocal(userID string) error {
	if a == nil || a.appDB == nil {
		return errors.New("local connect 未啟用（缺少資料庫）")
	}
	conn, err := a.appDB.GetConnectionByUserID(userID)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return nil
		}
		return err
	}
	return a.appDB.ClearConnectionTokensByID(userID, conn.ID)
}

// ListLocalConnectRepos 以已保存的本機連線 Token 列出可寫入的遠端儲存庫。
func (a *AuthService) ListLocalConnectRepos(ctx context.Context, userID string) ([]gitprovider.RemoteRepo, error) {
	var repos []gitprovider.RemoteRepo
	err := a.WithAccessToken(ctx, userID, func(accessToken string, _ appdb.Connection, prov gitprovider.Provider) error {
		list, listErr := prov.ListWritableRepos(ctx, accessToken)
		if listErr != nil {
			return listErr
		}
		repos = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	return repos, nil
}

// ListGitConnections 列出仍持有有效 Token 的遠端 Git 連線（桌面多帳號切換用，不含 Token）。
func (a *AuthService) ListGitConnections(userID string) ([]model.GitConnectionInfo, error) {
	if a == nil || a.appDB == nil {
		return nil, errors.New("local connect 未啟用（缺少資料庫）")
	}
	conns, err := a.appDB.ListConnectionsByUserID(userID)
	if err != nil {
		return nil, err
	}
	out := make([]model.GitConnectionInfo, 0, len(conns))
	for _, c := range conns {
		// 已撤銷授權（Token 被清除）的連線不再列出；其工作區仍保留並標示未連結。
		if strings.TrimSpace(c.EncAccessToken) == "" {
			continue
		}
		name := gitprovider.PATProviderTypes[c.ProviderType]
		if prov, ok := a.ProviderForConnection(c); ok {
			name = prov.Name()
		}
		if strings.TrimSpace(name) == "" {
			name = c.ProviderType
		}
		out = append(out, model.GitConnectionInfo{
			ID:           c.ID,
			ProviderID:   c.ProviderID,
			ProviderType: c.ProviderType,
			ProviderName: name,
			BaseURL:      c.BaseURL,
			Login:        c.Login,
			DisplayName:  c.DisplayName,
			Avatar:       c.Avatar,
			IsActive:     c.IsActive,
			UpdatedAt:    c.UpdatedAt,
		})
	}
	return out, nil
}

// ProviderForConnection 回傳連線對應的 provider。
// OAuth 連線走 registry；本機 PAT 直連則以連線记录的 provider_type + base_url 即時建構。
func (a *AuthService) ProviderForConnection(conn appdb.Connection) (gitprovider.Provider, bool) {
	if gitprovider.IsPATProviderID(conn.ProviderID) {
		prov, err := gitprovider.NewPATProvider(conn.ProviderType, conn.BaseURL)
		if err != nil {
			return nil, false
		}
		return prov, true
	}
	if a == nil || a.registry == nil {
		return nil, false
	}
	return a.registry.Get(conn.ProviderID)
}

// isProviderAuthError 判斷 provider 的錯誤是否屬於「憑證被拒」（而非網路等暫時性問題）。
func isProviderAuthError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, gitprovider.ErrUnauthorized) || errors.Is(err, gitprovider.ErrForbidden)
}
