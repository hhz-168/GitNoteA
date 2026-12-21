package service

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/pkg/mdnote"
)

var (
	ErrOfficeDisabled    = errors.New("此站台未啟用 Office 線上編輯；請下載檔案後用裝置上的程式開啟")
	ErrOfficeUnsupported = errors.New("此檔案格式不支援 ONLYOFFICE 開啟（支援 docx / xlsx / pptx / doc / xls / ppt）")
	ErrOfficeToken       = errors.New("ONLYOFFICE 授權憑證無效或已過期")
	ErrOfficeShareRO     = errors.New("分享文件為唯讀，拒絕寫入")
)

// ShareVaultResolver 依分享綁定的 owner + workspace 開啟 Vault（供分享 OnlyOffice 下載）。
type ShareVaultResolver func(ownerUserID, workspaceID string) (vault *VaultService, release func(), err error)

// ShareAliveChecker 確認分享仍有效且路徑在範圍內。
type ShareAliveChecker func(shareID, notePath, fileRel string) error

const (
	officeAudDownload = "onlyoffice-download"
	officeAudCallback = "onlyoffice-callback"
	// 下載 token：Document Server 會在開啟文件時抓取，給長一點的有效期
	officeDownloadTTL = 12 * time.Hour
	// callback 路由 token：編輯工作階段可能很久，給 7 天；實際安全性來自 Document Server 對 body 的 JWT 簽章
	officeCallbackTTL = 7 * 24 * time.Hour
	officeSessionTTL  = 7 * 24 * time.Hour
	officeMaxFileSize = 500 << 20
	officeLang        = "zh-TW"
)

// officeDocTypes 副檔名 → ONLYOFFICE documentType
var officeDocTypes = map[string]string{
	"docx": "word", "doc": "word",
	"xlsx": "cell", "xls": "cell",
	"pptx": "slide", "ppt": "slide",
}

// officeEditable 可編輯的格式；舊版 doc / xls / ppt 僅提供檢視
var officeEditable = map[string]bool{"docx": true, "xlsx": true, "pptx": true}

type officeSession struct {
	mod  time.Time
	size int64
	seen time.Time
}

// VaultResolver 依 userID 取得該用戶當前啟用的 VaultService 與 workspaceID（使用完呼叫 release）。
type VaultResolver func(userID string) (vault *VaultService, workspaceID string, release func(), err error)

// OfficeService 負責 ONLYOFFICE 的簽章設定、文件下載與編輯結果回存（支援多租戶隔離）。
type OfficeService struct {
	cfg             config.OnlyOfficeConfig
	resolver        VaultResolver
	shareResolver   ShareVaultResolver
	shareAliveCheck ShareAliveChecker
	client          *http.Client

	mu       sync.Mutex
	sessions map[string]officeSession
}

// NewOfficeService 供單機測試 / Local 模式相容建立。
func NewOfficeService(cfg config.OnlyOfficeConfig, vault *VaultService) *OfficeService {
	return NewMultiTenantOfficeService(cfg, func(userID string) (*VaultService, string, func(), error) {
		if userID != "" && userID != "local" {
			return nil, "", func() {}, ErrOfficeToken
		}
		if vault == nil {
			return nil, "", func() {}, ErrNoteNotFound
		}
		return vault, "local", func() {}, nil
	})
}

func NewMultiTenantOfficeService(cfg config.OnlyOfficeConfig, resolver VaultResolver) *OfficeService {
	if cfg.Enabled && strings.TrimSpace(cfg.JWTSecret) == "" {
		slog.Warn("onlyoffice 已啟用但未設定 jwt_secret，ONLYOFFICE 功能停用")
		cfg.Enabled = false
	}
	return &OfficeService{
		cfg:      cfg,
		resolver: resolver,
		client:   &http.Client{Timeout: 2 * time.Minute},
		sessions: make(map[string]officeSession),
	}
}

// SetShareHooks 注入分享讀取解析與存活檢查（可選；未設定則分享 OnlyOffice 不可用）。
func (s *OfficeService) SetShareHooks(resolver ShareVaultResolver, alive ShareAliveChecker) {
	s.shareResolver = resolver
	s.shareAliveCheck = alive
}

func (s *OfficeService) Enabled() bool { return s.cfg.Enabled }

func (s *OfficeService) EditorConfig(notePath, fileRel string, priv bool, mode, username string) (model.OfficeEditorResponse, error) {
	return s.EditorConfigForUser("local", notePath, fileRel, priv, mode, username)
}

// EditorConfigForUser 產生綁定特定用戶與工作區的開啟文件簽章設定。
func (s *OfficeService) EditorConfigForUser(userID, notePath, fileRel string, priv bool, mode, username string) (model.OfficeEditorResponse, error) {
	if !s.Enabled() {
		return model.OfficeEditorResponse{}, ErrOfficeDisabled
	}
	if userID == "" {
		userID = "local"
	}
	ext := officeExt(fileRel)
	if _, ok := officeDocTypes[ext]; !ok {
		return model.OfficeEditorResponse{}, ErrOfficeUnsupported
	}
	vault, wsID, release, err := s.resolver(userID)
	if err != nil {
		return model.OfficeEditorResponse{}, err
	}
	defer release()

	abs, err := vault.ResolveAssetAbsPath(notePath, fileRel, priv)
	if err != nil {
		return model.OfficeEditorResponse{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return model.OfficeEditorResponse{}, err
	}

	return s.buildEditorConfig(userID, wsID, notePath, fileRel, abs, info, mode, username, "", false)
}

// EditorConfigForShare 產生分享情境的 OnlyOffice 設定：強制 view，callback 標記唯讀。
func (s *OfficeService) EditorConfigForShare(ownerUserID, workspaceID, shareID, notePath, fileRel, username string) (model.OfficeEditorResponse, error) {
	if !s.Enabled() {
		return model.OfficeEditorResponse{}, ErrOfficeDisabled
	}
	if s.shareResolver == nil || s.shareAliveCheck == nil {
		return model.OfficeEditorResponse{}, ErrOfficeDisabled
	}
	if err := s.shareAliveCheck(shareID, notePath, fileRel); err != nil {
		return model.OfficeEditorResponse{}, err
	}
	ext := officeExt(fileRel)
	if _, ok := officeDocTypes[ext]; !ok {
		return model.OfficeEditorResponse{}, ErrOfficeUnsupported
	}
	vault, release, err := s.shareResolver(ownerUserID, workspaceID)
	if err != nil {
		return model.OfficeEditorResponse{}, err
	}
	defer release()

	abs, err := vault.ResolveAssetAbsPath(notePath, fileRel, true)
	if err != nil {
		return model.OfficeEditorResponse{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return model.OfficeEditorResponse{}, err
	}
	if username == "" {
		username = "guest"
	}
	return s.buildEditorConfig(ownerUserID, workspaceID, notePath, fileRel, abs, info, "view", username, shareID, true)
}

func (s *OfficeService) buildEditorConfig(userID, wsID, notePath, fileRel, abs string, info os.FileInfo, mode, username, shareID string, forceRO bool) (model.OfficeEditorResponse, error) {
	ext := officeExt(fileRel)
	docType := officeDocTypes[ext]
	canEdit := !forceRO && officeEditable[ext] && mode != "view"
	editMode := "view"
	if canEdit {
		editMode = "edit"
	}

	key := officeDocKey(userID, wsID, notePath, fileRel, info)
	if shareID != "" {
		key = officeDocKey(userID, wsID+"|share:"+shareID, notePath, fileRel, info)
	}
	s.remember(sessionMapKey(userID, wsID, key), info)

	dlToken, err := s.signRef(officeAudDownload, userID, wsID, notePath, fileRel, shareID, forceRO, officeDownloadTTL)
	if err != nil {
		return model.OfficeEditorResponse{}, err
	}
	cbToken, err := s.signRef(officeAudCallback, userID, wsID, notePath, fileRel, shareID, forceRO, officeCallbackTTL)
	if err != nil {
		return model.OfficeEditorResponse{}, err
	}

	backend := strings.TrimRight(s.cfg.BackendURL, "/")
	if username == "" {
		username = userID
	}
	cfg := map[string]any{
		"documentType": docType,
		"type":         "desktop",
		"width":        "100%",
		"height":       "100%",
		"document": map[string]any{
			"fileType": ext,
			"key":      key,
			"title":    path.Base(fileRel),
			"url":      fmt.Sprintf("%s/api/v1/office/download?ref=%s", backend, dlToken),
			"permissions": map[string]any{
				"edit":     canEdit,
				"download": true,
				"print":    true,
			},
		},
		"editorConfig": map[string]any{
			"mode":        editMode,
			"lang":        officeLang,
			"callbackUrl": fmt.Sprintf("%s/api/v1/office/callback?ref=%s", backend, cbToken),
			"user":        map[string]any{"id": userID, "name": username},
			"customization": map[string]any{
				"autosave":  canEdit,
				"forcesave": canEdit,
			},
		},
	}

	token, err := s.signClaims(jwt.MapClaims(cfg))
	if err != nil {
		return model.OfficeEditorResponse{}, err
	}
	cfg["token"] = token

	_ = abs
	return model.OfficeEditorResponse{
		DocumentServerURL: strings.TrimRight(s.cfg.PublicURL, "/"),
		Config:            cfg,
		CanEdit:           canEdit,
		FileType:          ext,
	}, nil
}

// DownloadPath 供 Document Server 下載文件：驗證 ref 簽章並限縮至對應 user/workspace 後回傳實體路徑。
func (s *OfficeService) DownloadPath(ref string) (string, error) {
	if !s.Enabled() {
		return "", ErrOfficeDisabled
	}
	refData, err := s.verifyRef(ref, officeAudDownload)
	if err != nil {
		return "", err
	}
	if refData.shareID != "" {
		if s.shareAliveCheck != nil {
			if err := s.shareAliveCheck(refData.shareID, refData.notePath, refData.fileRel); err != nil {
				return "", err
			}
		}
		if s.shareResolver == nil {
			return "", ErrOfficeToken
		}
		vault, release, err := s.shareResolver(refData.userID, refData.workspaceID)
		if err != nil {
			return "", err
		}
		defer release()
		return vault.ResolveAssetAbsPath(refData.notePath, refData.fileRel, true)
	}
	vault, curWSID, release, err := s.resolver(refData.userID)
	if err != nil {
		return "", err
	}
	defer release()
	if curWSID != refData.workspaceID {
		return "", ErrOfficeToken
	}
	return vault.ResolveAssetAbsPath(refData.notePath, refData.fileRel, true)
}

// HandleCallback 處理 Document Server 回呼。
func (s *OfficeService) HandleCallback(ref, bodyToken, authHeader string) error {
	refData, err := s.verifyRef(ref, officeAudCallback)
	if err != nil {
		return err
	}
	p, err := s.parseCallback(bodyToken, authHeader)
	if err != nil {
		return err
	}
	switch p.Status {
	case 2, 6:
		// 分享／唯讀 ref：後端強制拒絕寫回
		if refData.readOnly || refData.shareID != "" {
			slog.Warn("onlyoffice: 拒絕分享／唯讀 callback 寫入", "share", refData.shareID, "note", refData.notePath, "file", refData.fileRel)
			return ErrOfficeShareRO
		}
		return s.saveFromDocServer(p.Key, p.URL, refData)
	case 3, 7:
		slog.Warn("onlyoffice 回報儲存錯誤", "status", p.Status, "user", refData.userID, "note", refData.notePath, "file", refData.fileRel)
	}
	return nil
}

func (s *OfficeService) saveFromDocServer(key, rawURL string, refData officeRefClaims) error {
	if rawURL == "" {
		return errors.New("callback 缺少 url")
	}
	data, err := s.fetchDocument(rawURL)
	if err != nil {
		return err
	}

	vault, curWSID, release, err := s.resolver(refData.userID)
	if err != nil {
		return err
	}
	defer release()
	if curWSID != refData.workspaceID {
		return ErrOfficeToken
	}

	abs, err := vault.ResolveAssetAbsPath(refData.notePath, refData.fileRel, true)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			slog.Warn("onlyoffice: 檔案已不存在，略過儲存", "file", refData.fileRel)
			return nil
		}
		return err
	}
	cur, err := os.Stat(abs)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	sessKey := sessionMapKey(refData.userID, refData.workspaceID, key)
	if !s.unchangedSinceSession(sessKey, key, refData, cur) {
		copyPath := conflictPath(abs)
		if _, err := mdnote.WriteFileAtomic(copyPath, data); err != nil {
			return err
		}
		slog.Warn("onlyoffice: 編輯期間檔案已被外部修改，已另存為衝突副本", "copy", filepath.Base(copyPath))
		return nil
	}

	if _, err := mdnote.WriteFileAtomic(abs, data); err != nil {
		return err
	}
	if after, err := os.Stat(abs); err == nil {
		s.sessions[sessKey] = officeSession{mod: after.ModTime(), size: after.Size(), seen: time.Now()}
	}
	slog.Info("onlyoffice: 已儲存", "file", refData.fileRel)
	return nil
}

func (s *OfficeService) unchangedSinceSession(sessKey, docKey string, refData officeRefClaims, cur os.FileInfo) bool {
	if sess, ok := s.sessions[sessKey]; ok {
		return sess.mod.Equal(cur.ModTime()) && sess.size == cur.Size()
	}
	return officeDocKey(refData.userID, refData.workspaceID, refData.notePath, refData.fileRel, cur) == docKey
}

func (s *OfficeService) remember(sessKey string, info os.FileInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.sessions {
		if now.Sub(v.seen) > officeSessionTTL {
			delete(s.sessions, k)
		}
	}
	s.sessions[sessKey] = officeSession{mod: info.ModTime(), size: info.Size(), seen: now}
}

func (s *OfficeService) fetchDocument(rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(s.cfg.InternalURL)
	if err != nil {
		return nil, err
	}
	u.Scheme, u.Host = base.Scheme, base.Host

	resp, err := s.client.Get(u.String())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下載編輯結果失敗: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, officeMaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > officeMaxFileSize {
		return nil, errors.New("編輯結果檔案過大")
	}
	return data, nil
}

func (s *OfficeService) parseCallback(bodyToken, authHeader string) (officeCallbackPayload, error) {
	var data map[string]any
	switch {
	case bodyToken != "":
		claims, err := s.parseDSToken(bodyToken)
		if err != nil {
			return officeCallbackPayload{}, err
		}
		data = callbackClaimsData(claims)
	case strings.HasPrefix(authHeader, "Bearer "):
		claims, err := s.parseDSToken(strings.TrimPrefix(authHeader, "Bearer "))
		if err != nil {
			return officeCallbackPayload{}, err
		}
		data = callbackClaimsData(claims)
	default:
		return officeCallbackPayload{}, ErrOfficeToken
	}

	var p officeCallbackPayload
	if v, ok := data["status"].(float64); ok {
		p.Status = int(v)
	}
	p.Key, _ = data["key"].(string)
	p.URL, _ = data["url"].(string)
	return p, nil
}

// callbackClaimsData 取出回呼 JWT 的 payload：
// 官方 Document Server 會把欄位包在 `payload` 內；精簡版 onlyoffice-lite 則直接平鋪在最外層。
func callbackClaimsData(claims jwt.MapClaims) map[string]any {
	if p, ok := claims["payload"].(map[string]any); ok {
		return p
	}
	return claims
}

type officeCallbackPayload struct {
	Key    string
	Status int
	URL    string
}

type officeRefClaims struct {
	userID      string
	workspaceID string
	notePath    string
	fileRel     string
	shareID     string
	readOnly    bool
}

func (s *OfficeService) parseDSToken(tok string) (jwt.MapClaims, error) {
	claims := jwt.MapClaims{}
	_, err := jwt.NewParser(jwt.WithValidMethods([]string{"HS256"})).ParseWithClaims(tok, claims, s.keyFunc)
	if err != nil {
		return nil, ErrOfficeToken
	}
	return claims, nil
}

func (s *OfficeService) keyFunc(*jwt.Token) (any, error) {
	return []byte(s.cfg.JWTSecret), nil
}

func (s *OfficeService) signClaims(claims jwt.MapClaims) (string, error) {
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(s.cfg.JWTSecret))
}

// signRef 產生綁定「用戶 + 工作區 + 筆記 + 附件」的短期簽章，防止跨用戶與竄改路徑。
func (s *OfficeService) signRef(aud, userID, workspaceID, notePath, fileRel, shareID string, readOnly bool, ttl time.Duration) (string, error) {
	claims := jwt.MapClaims{
		"aud":  aud,
		"uid":  userID,
		"ws":   workspaceID,
		"note": notePath,
		"file": fileRel,
		"exp":  time.Now().Add(ttl).Unix(),
	}
	if shareID != "" {
		claims["shr"] = shareID
	}
	if readOnly {
		claims["ro"] = true
	}
	return s.signClaims(claims)
}

func (s *OfficeService) verifyRef(ref, aud string) (officeRefClaims, error) {
	claims := jwt.MapClaims{}
	_, err := jwt.NewParser(
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithAudience(aud),
		jwt.WithExpirationRequired(),
	).ParseWithClaims(ref, claims, s.keyFunc)
	if err != nil {
		return officeRefClaims{}, ErrOfficeToken
	}
	userID, _ := claims["uid"].(string)
	wsID, _ := claims["ws"].(string)
	notePath, _ := claims["note"].(string)
	fileRel, _ := claims["file"].(string)
	shareID, _ := claims["shr"].(string)
	readOnly, _ := claims["ro"].(bool)
	if userID == "" || wsID == "" || notePath == "" || fileRel == "" {
		return officeRefClaims{}, ErrOfficeToken
	}
	return officeRefClaims{
		userID:      userID,
		workspaceID: wsID,
		notePath:    notePath,
		fileRel:     fileRel,
		shareID:     shareID,
		readOnly:    readOnly,
	}, nil
}

func sessionMapKey(userID, wsID, docKey string) string {
	return userID + "|" + wsID + "|" + docKey
}

// officeDocKey 是文件服務用來辨識文件版本的 key，納入 userID 與 workspaceID 避免跨用戶快取碰撞。
// 共用 onlyoffice-lite 時 key（docid）需全域唯一，故加上 `gitnote-` 前綴與其他整合端區隔。
func officeDocKey(userID, workspaceID, notePath, fileRel string, info os.FileInfo) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("%s|%s|%s|%s|%d|%d", userID, workspaceID, notePath, fileRel, info.ModTime().UnixNano(), info.Size())))
	return "gitnote-" + hex.EncodeToString(sum[:])
}

func conflictPath(abs string) string {
	ext := filepath.Ext(abs)
	base := strings.TrimSuffix(abs, ext)
	return fmt.Sprintf("%s (衝突 %s)%s", base, time.Now().Format("20060102-150405"), ext)
}

func officeExt(name string) string {
	return strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
}
