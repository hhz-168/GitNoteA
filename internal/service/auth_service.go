package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
	"golang.org/x/crypto/bcrypt"
)

var (
	ErrInvalidCredentials          = errors.New("帳號或密碼錯誤")
	ErrPasswordLoginDisabled       = errors.New("帳密登入已停用，請使用 Git 平台 OAuth 登入")
	ErrAdminLoginOnly              = errors.New("本機帳密登入僅供管理員進入系統設置")
	ErrNotesServiceDisabled        = errors.New("此站僅提供授權服務，目前不開放筆記服務")
	ErrInvalidPrivatePIN           = errors.New("私密筆記區解鎖密碼錯誤")
	ErrPrivatePINNotSet            = errors.New("尚未設定私密筆記區 PIN，請先設定")
	ErrPrivatePINAlreadySet        = errors.New("已設定過私密筆記區 PIN，修改時需提供原 PIN")
	ErrWeakPrivatePIN              = errors.New("私密筆記區 PIN 至少需要 4 個字元")
	ErrWeakAdminPassword           = errors.New("管理員密碼至少需要 4 個字元")
	ErrDefaultAdminPassword        = errors.New("新密碼不可與預設密碼相同")
	ErrAdminPasswordChangeRequired = errors.New("仍在使用預設管理員帳密，請先設定新密碼")
	ErrAdminUsernameRequired       = errors.New("管理員帳號不可為空白")
	ErrInvalidServiceURL           = errors.New("git-note service 網址不合法（僅接受 http/https 主機網址，不可夾帶路徑、帳密或參數）")
	ErrTokenInvalid                = errors.New("授權憑證無效或已過期")
	ErrOAuthProviderNotFound       = errors.New("找不到指定的登入平台")
	ErrOAuthStateInvalid           = errors.New("OAuth 驗證狀態 (state) 無效或已過期，請重新登入")
	ErrOAuthUserNotAllowed         = errors.New("您的帳號未在系統授權名單內")
	ErrReauthRequired              = errors.New("Git 平台授權已失效或已斷開連接，請重新授權登入")
)

type Claims struct {
	Scope  string `json:"scope"`         // "session" | "private_zone"
	UserID string `json:"uid,omitempty"` // 內部 user id；local 模式為 "local"
	Mode   string `json:"mode,omitempty"`
	jwt.RegisteredClaims
}

type AuthService struct {
	cfg      config.Config
	appDB    *appdb.DB
	cipher   *crypto.TokenCipher
	registry *gitprovider.Registry

	refreshMu sync.Mutex
	userLocks map[string]*sync.Mutex

	// 執行期可熱更新的系統設定（優先於 yaml；存 DB）
	runtimeMu         sync.RWMutex
	adminUsername     string // 空＝使用 bootstrap admin
	adminPasswordHash string // 空＝使用 bootstrap 明文密碼
	publicBaseURL     string
	// serviceURL/serviceEnabled：桌面單機模式指定的 git-note service（web 版）。
	// 啟用後才提供 service OAuth 與分享入口；web 模式本身即 service，不使用這組設定。
	serviceURL string
	// baseServiceURL 是未自訂時使用的預設授權服務網址（官方預設或環境變數覆寫）。
	baseServiceURL string
	serviceEnabled bool
	// importMaxMB 是 web 部署匯入外部筆記的單檔上限（MB）。
	importMaxMB int
	// noteServiceEnabled 是 web 部署是否開啟筆記服務；關閉後僅提供授權服務。
	noteServiceEnabled bool
}

const (
	// DefaultImportMaxMB 是 web 部署匯入外部筆記的預設單檔上限。
	DefaultImportMaxMB = 300
	// MaxImportMaxMB 是管理員可設定的上限值（100 GB），避免誤填天文數字。
	MaxImportMaxMB = 102400
)

// ErrInvalidImportMaxMB 表示管理員填入的匯入上限不在允許範圍內。
var ErrInvalidImportMaxMB = errors.New("匯入檔案上限必須介於 1 MB 與 102400 MB 之間")

func NewAuthService(cfg config.Config) *AuthService {
	base := resolveDesktopServiceURL(cfg)
	return &AuthService{
		cfg:                cfg,
		userLocks:          make(map[string]*sync.Mutex),
		publicBaseURL:      strings.TrimRight(strings.TrimSpace(cfg.Auth.PublicBaseURL), "/"),
		serviceURL:         base,
		baseServiceURL:     base,
		serviceEnabled:     true,
		importMaxMB:        DefaultImportMaxMB,
		noteServiceEnabled: true,
	}
}

func NewMultiAuthService(cfg config.Config, db *appdb.DB, cipher *crypto.TokenCipher, registry *gitprovider.Registry) *AuthService {
	base := resolveDesktopServiceURL(cfg)
	return &AuthService{
		cfg:                cfg,
		appDB:              db,
		cipher:             cipher,
		registry:           registry,
		userLocks:          make(map[string]*sync.Mutex),
		publicBaseURL:      strings.TrimRight(strings.TrimSpace(cfg.Auth.PublicBaseURL), "/"),
		serviceURL:         base,
		baseServiceURL:     base,
		serviceEnabled:     true,
		importMaxMB:        DefaultImportMaxMB,
		noteServiceEnabled: true,
	}
}

// resolveDesktopServiceURL 決定桌面／行動端一鍵 OAuth 的服務網址：
// 環境變數／config 的 auth.service_url（WEBNOTE_SERVICE_URL）優先，否則使用內建預設。
func resolveDesktopServiceURL(cfg config.Config) string {
	raw := strings.TrimRight(strings.TrimSpace(cfg.Auth.ServiceURL), "/")
	if raw == "" {
		return config.DefaultServiceURL
	}
	normalized, err := NormalizeServiceURL(raw)
	if err != nil || normalized == "" {
		return config.DefaultServiceURL
	}
	return normalized
}

// LoadRuntimeSettingsFromDB 從 app.db 載入管理員帳密與 public_base_url 覆寫。
func (a *AuthService) LoadRuntimeSettingsFromDB() error {
	if a == nil || a.appDB == nil {
		return nil
	}
	username, uErr := a.appDB.GetSystemSetting(appdb.SettingAdminUsername)
	if uErr != nil && !errors.Is(uErr, appdb.ErrNotFound) {
		return uErr
	}
	passHash, pErr := a.appDB.GetSystemSetting(appdb.SettingAdminPasswordHash)
	if pErr != nil && !errors.Is(pErr, appdb.ErrNotFound) {
		return pErr
	}
	baseURL, bErr := a.appDB.GetSystemSetting(appdb.SettingPublicBaseURL)
	if bErr != nil && !errors.Is(bErr, appdb.ErrNotFound) {
		return bErr
	}
	importMax, iErr := a.appDB.GetSystemSetting(appdb.SettingImportMaxMB)
	if iErr != nil && !errors.Is(iErr, appdb.ErrNotFound) {
		return iErr
	}
	customService, sErr := a.appDB.GetSystemSetting(appdb.SettingDesktopServiceURL)
	if sErr != nil && !errors.Is(sErr, appdb.ErrNotFound) {
		return sErr
	}
	noteService, nErr := a.appDB.GetSystemSetting(appdb.SettingNoteServiceEnabled)
	if nErr != nil && !errors.Is(nErr, appdb.ErrNotFound) {
		return nErr
	}

	a.runtimeMu.Lock()
	defer a.runtimeMu.Unlock()
	if uErr == nil && pErr == nil && strings.TrimSpace(username) != "" && strings.TrimSpace(passHash) != "" {
		a.adminUsername = strings.TrimSpace(username)
		a.adminPasswordHash = strings.TrimSpace(passHash)
	}
	if bErr == nil {
		a.publicBaseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
	// 舊版 service_url / service_enabled 不再沿用；改由 SettingDesktopServiceURL 保存
	// 使用者明確選用的自建授權服務，未設定時一律回到預設（官方或 WEBNOTE_SERVICE_URL）。
	a.serviceURL = a.baseServiceURL
	a.serviceEnabled = true
	if sErr == nil {
		if normalized, err := NormalizeServiceURL(customService); err == nil && normalized != "" && normalized != a.baseServiceURL {
			a.serviceURL = normalized
		}
	}
	if iErr == nil {
		if mb, err := strconv.Atoi(strings.TrimSpace(importMax)); err == nil && mb >= 1 && mb <= MaxImportMaxMB {
			a.importMaxMB = mb
		}
	}
	a.noteServiceEnabled = true
	if nErr == nil {
		if v := strings.TrimSpace(strings.ToLower(noteService)); v == "0" || v == "false" {
			a.noteServiceEnabled = false
		}
	}
	return nil
}

// NoteServiceEnabled 回傳 web 部署是否開啟筆記服務（桌面單機模式固定為 true）。
func (a *AuthService) NoteServiceEnabled() bool {
	if a == nil {
		return true
	}
	a.runtimeMu.RLock()
	defer a.runtimeMu.RUnlock()
	return a.noteServiceEnabled
}

// UpdateNoteServiceEnabled 熱更新並持久化筆記服務開關；關閉後僅保留授權服務與管理後台。
func (a *AuthService) UpdateNoteServiceEnabled(enabled bool) (SystemAdminInfo, error) {
	if a == nil {
		return SystemAdminInfo{}, errors.New("auth service unavailable")
	}
	value := "0"
	if enabled {
		value = "1"
	}
	if a.appDB != nil {
		if err := a.appDB.SetSystemSetting(appdb.SettingNoteServiceEnabled, value); err != nil {
			return SystemAdminInfo{}, err
		}
	}
	a.runtimeMu.Lock()
	a.noteServiceEnabled = enabled
	a.runtimeMu.Unlock()
	return a.GetSystemSettings(), nil
}

// SystemAdminInfo 回傳目前系統管理員帳號資訊（不含密碼）。
type SystemAdminInfo struct {
	Username                string
	UsingDefaultCredentials bool
	PublicBaseURL           string
	// ServiceURL/ServiceEnabled 為桌面單機模式的 git-note service 設定（web 模式不使用）。
	ServiceURL         string
	DefaultServiceURL  string
	ServiceEnabled     bool
	ImportMaxMB        int
	NoteServiceEnabled bool
}

func (a *AuthService) GetSystemSettings() SystemAdminInfo {
	a.runtimeMu.RLock()
	defer a.runtimeMu.RUnlock()
	usingDefault := strings.TrimSpace(a.adminUsername) == "" || strings.TrimSpace(a.adminPasswordHash) == ""
	username := config.BootstrapAdminUsername
	if !usingDefault {
		username = a.adminUsername
	}
	return SystemAdminInfo{
		Username:                username,
		UsingDefaultCredentials: usingDefault,
		PublicBaseURL:           a.publicBaseURL,
		ServiceURL:              a.serviceURL,
		DefaultServiceURL:       a.baseServiceURL,
		ServiceEnabled:          a.serviceEnabled,
		ImportMaxMB:             a.importMaxMB,
		NoteServiceEnabled:      a.noteServiceEnabled,
	}
}

// ImportMaxBytes 回傳管理員設定的單檔匯入上限（位元組）。桌面 App 是否豁免由 handler 依請求來源判斷。
func (a *AuthService) ImportMaxBytes() int64 {
	if a == nil {
		return int64(DefaultImportMaxMB) << 20
	}
	a.runtimeMu.RLock()
	mb := a.importMaxMB
	a.runtimeMu.RUnlock()
	if mb <= 0 {
		mb = DefaultImportMaxMB
	}
	return int64(mb) << 20
}

// UpdateImportMaxMB 熱更新 web 部署匯入外部筆記的單檔上限（寫入 DB）。
func (a *AuthService) UpdateImportMaxMB(mb int) (SystemAdminInfo, error) {
	if a == nil {
		return SystemAdminInfo{}, errors.New("auth service unavailable")
	}
	if a.appDB == nil {
		return SystemAdminInfo{}, errors.New("app database unavailable")
	}
	if mb < 1 || mb > MaxImportMaxMB {
		return SystemAdminInfo{}, ErrInvalidImportMaxMB
	}
	if err := a.appDB.SetSystemSetting(appdb.SettingImportMaxMB, strconv.Itoa(mb)); err != nil {
		return SystemAdminInfo{}, err
	}
	a.runtimeMu.Lock()
	a.importMaxMB = mb
	a.runtimeMu.Unlock()
	return a.GetSystemSettings(), nil
}

// UpdateSystemAdminCredentials 自訂／更新系統管理員帳號與密碼（寫入 DB 並熱更新）。
// newPassword 空字串表示保留現有密碼；若仍使用預設帳密則必須提供新密碼。
func (a *AuthService) UpdateSystemAdminCredentials(username, newPassword string) (SystemAdminInfo, error) {
	if a == nil {
		return SystemAdminInfo{}, errors.New("auth service unavailable")
	}
	if a.appDB == nil {
		return SystemAdminInfo{}, errors.New("app database unavailable")
	}

	username = strings.TrimSpace(username)
	if username == "" {
		return SystemAdminInfo{}, ErrAdminUsernameRequired
	}

	a.runtimeMu.RLock()
	curUser := a.adminUsername
	curHash := a.adminPasswordHash
	a.runtimeMu.RUnlock()
	usingDefault := strings.TrimSpace(curUser) == "" || strings.TrimSpace(curHash) == ""

	nextHash := curHash
	pass := strings.TrimSpace(newPassword)
	if pass != "" {
		if len([]rune(pass)) < 4 {
			return SystemAdminInfo{}, ErrWeakAdminPassword
		}
		if pass == config.BootstrapAdminPassword {
			return SystemAdminInfo{}, ErrDefaultAdminPassword
		}
		hashed, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
		if err != nil {
			return SystemAdminInfo{}, err
		}
		nextHash = string(hashed)
	} else if usingDefault {
		return SystemAdminInfo{}, errors.New("首次自訂管理員帳密時必須設定新密碼")
	}
	if strings.TrimSpace(nextHash) == "" {
		return SystemAdminInfo{}, errors.New("管理員密碼尚未設定")
	}

	if err := a.appDB.SetSystemSetting(appdb.SettingAdminUsername, username); err != nil {
		return SystemAdminInfo{}, err
	}
	if err := a.appDB.SetSystemSetting(appdb.SettingAdminPasswordHash, nextHash); err != nil {
		return SystemAdminInfo{}, err
	}

	a.runtimeMu.Lock()
	a.adminUsername = username
	a.adminPasswordHash = nextHash
	a.runtimeMu.Unlock()
	return a.GetSystemSettings(), nil
}

// UpdatePublicBaseURL 熱更新對外 public base URL（寫入 DB）。
func (a *AuthService) UpdatePublicBaseURL(publicBaseURL string) (SystemAdminInfo, error) {
	if a == nil {
		return SystemAdminInfo{}, errors.New("auth service unavailable")
	}
	if a.appDB == nil {
		return SystemAdminInfo{}, errors.New("app database unavailable")
	}
	next := strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
	if err := a.appDB.SetSystemSetting(appdb.SettingPublicBaseURL, next); err != nil {
		return SystemAdminInfo{}, err
	}
	a.runtimeMu.Lock()
	a.publicBaseURL = next
	a.runtimeMu.Unlock()
	return a.GetSystemSettings(), nil
}

// UpdateServiceConfig 熱更新並持久化桌面／行動端的授權服務網址。
// 傳空字串或等同預設網址時清除自建設定，切回預設授權服務；自建網址僅接受
// http/https 且不可夾帶帳密／查詢／片段。
func (a *AuthService) UpdateServiceConfig(serviceURL string, enabled bool) (SystemAdminInfo, error) {
	if a == nil {
		return SystemAdminInfo{}, errors.New("auth service unavailable")
	}
	next, err := NormalizeServiceURL(serviceURL)
	if err != nil {
		return SystemAdminInfo{}, err
	}
	custom := ""
	if next != "" && next != a.baseServiceURL {
		custom = next
	}
	if a.appDB != nil {
		if custom == "" {
			if derr := a.appDB.DeleteSystemSetting(appdb.SettingDesktopServiceURL); derr != nil {
				return SystemAdminInfo{}, derr
			}
		} else if serr := a.appDB.SetSystemSetting(appdb.SettingDesktopServiceURL, custom); serr != nil {
			return SystemAdminInfo{}, serr
		}
	}
	a.runtimeMu.Lock()
	if custom == "" {
		a.serviceURL = a.baseServiceURL
		a.serviceEnabled = true
	} else {
		a.serviceURL = custom
		a.serviceEnabled = enabled
	}
	a.runtimeMu.Unlock()
	return a.GetSystemSettings(), nil
}

// NormalizeServiceURL 驗證並正規化 service 網址（去除尾端斜線）。
func NormalizeServiceURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", ErrInvalidServiceURL
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return "", ErrInvalidServiceURL
	}
	return s, nil
}

// ServiceURL 回傳桌面上設定的 git-note service 網址（空字串＝未設定）。
func (a *AuthService) ServiceURL() string {
	a.runtimeMu.RLock()
	defer a.runtimeMu.RUnlock()
	return a.serviceURL
}

// DefaultServiceURL 回傳未自訂時使用的預設授權服務網址（官方預設或環境變數覆寫）。
func (a *AuthService) DefaultServiceURL() string {
	if a == nil {
		return config.DefaultServiceURL
	}
	if strings.TrimSpace(a.baseServiceURL) == "" {
		return config.DefaultServiceURL
	}
	return a.baseServiceURL
}

// ServiceEnabled 回傳 git-note service 是否啟用（需同時具備網址）。
func (a *AuthService) ServiceEnabled() bool {
	a.runtimeMu.RLock()
	defer a.runtimeMu.RUnlock()
	return a.serviceEnabled && strings.TrimSpace(a.serviceURL) != ""
}

func (a *AuthService) effectiveBootstrapAdminUsername() string {
	a.runtimeMu.RLock()
	defer a.runtimeMu.RUnlock()
	if strings.TrimSpace(a.adminUsername) != "" && strings.TrimSpace(a.adminPasswordHash) != "" {
		return a.adminUsername
	}
	return config.BootstrapAdminUsername
}

func (a *AuthService) verifyBootstrapAdmin(username, password string) bool {
	user := strings.TrimSpace(username)
	a.runtimeMu.RLock()
	customUser := a.adminUsername
	customHash := a.adminPasswordHash
	a.runtimeMu.RUnlock()

	if strings.TrimSpace(customUser) != "" && strings.TrimSpace(customHash) != "" {
		if subtle.ConstantTimeCompare([]byte(user), []byte(customUser)) != 1 {
			return false
		}
		return bcrypt.CompareHashAndPassword([]byte(customHash), []byte(password)) == nil
	}
	return subtle.ConstantTimeCompare([]byte(user), []byte(config.BootstrapAdminUsername)) == 1 &&
		subtle.ConstantTimeCompare([]byte(password), []byte(config.BootstrapAdminPassword)) == 1
}

func (a *AuthService) isAdminIdentity(identities ...string) bool {
	bootstrap := a.effectiveBootstrapAdminUsername()
	for _, id := range identities {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(trimmed, bootstrap) {
			return true
		}
		for _, admin := range a.cfg.Auth.Admins {
			if strings.EqualFold(admin, trimmed) {
				return true
			}
		}
	}
	return false
}

func (a *AuthService) IsAuthEnabled() bool {
	return a.cfg.Auth.Enabled
}

func (a *AuthService) IsPasswordLoginEnabled() bool {
	return a.cfg.Auth.IsPasswordLoginEnabled()
}

func (a *AuthService) IsPrivateZoneEnabled() bool {
	return a.cfg.PrivateZone.Enabled && a.cfg.PrivateZone.FolderPrefix != ""
}

func (a *AuthService) HasOAuthProviders() bool {
	return a.registry != nil && len(a.registry.List()) > 0
}

func (a *AuthService) PublicBaseURL() string {
	a.runtimeMu.RLock()
	defer a.runtimeMu.RUnlock()
	// New* 時已從 cfg 初始化；Load／Update 會覆寫（含空字串）
	return a.publicBaseURL
}

func (a *AuthService) ProvidersInfo() []model.OAuthProviderInfo {
	if a.registry == nil {
		return []model.OAuthProviderInfo{}
	}
	list := a.registry.List()
	out := make([]model.OAuthProviderInfo, 0, len(list))
	for _, p := range list {
		out = append(out, model.OAuthProviderInfo{
			ID:   p.ID(),
			Type: p.Type(),
			Name: p.Name(),
		})
	}
	return out
}

func (a *AuthService) GetProvider(id string) (gitprovider.Provider, bool) {
	if a.registry == nil {
		return nil, false
	}
	return a.registry.Get(id)
}

func (a *AuthService) Login(username, password string) (string, time.Time, error) {
	if !a.cfg.Auth.Enabled {
		exp := time.Now().Add(24 * time.Hour)
		tok, err := a.signToken(username, "local", "local", "session", exp)
		return tok, exp, err
	}

	user := strings.TrimSpace(username)
	ok := false
	// 系統管理員帳密：尚未自訂時為 bootstrap admin/admin；自訂後以 DB 為準（不受 password_login_enabled 關閉影響）
	if a.verifyBootstrapAdmin(user, password) {
		ok = true
	}
	if !ok {
		if !a.IsPasswordLoginEnabled() {
			return "", time.Time{}, ErrPasswordLoginDisabled
		}
		// 設定檔本機帳密（可與系統管理員並存；僅當身分在 admins 時可登入）
		if subtle.ConstantTimeCompare([]byte(user), []byte(a.cfg.Auth.Username)) == 1 &&
			verifySecret(a.cfg.Auth.Password, password) {
			ok = true
		}
	}
	if !ok {
		return "", time.Time{}, ErrInvalidCredentials
	}
	// 本機帳密登入僅供管理員（系統管理員或 auth.admins）；不再作為一般本機筆記庫入口
	if !a.isAdminIdentity(user) {
		if !a.NoteServiceEnabled() {
			return "", time.Time{}, ErrNotesServiceDisabled
		}
		return "", time.Time{}, ErrAdminLoginOnly
	}

	ttl := time.Duration(a.cfg.Auth.TokenTTLHours) * time.Hour
	if ttl <= 0 {
		ttl = 168 * time.Hour
	}
	exp := time.Now().Add(ttl)
	tok, err := a.signToken(user, "local", "local", "session", exp)
	return tok, exp, err
}

// IsAdmin 依 JWT claims 與（OAuth 時）遠端 login／remote_user_id 判斷是否為管理員。
// 系統管理員帳號（預設 admin，或 DB 自訂）為管理員；另可透過 auth.admins 宣告額外身分。
func (a *AuthService) IsAdmin(claims *Claims, identities ...string) bool {
	if a == nil || claims == nil {
		return false
	}
	if !a.cfg.Auth.Enabled {
		return true
	}
	cands := make([]string, 0, 2+len(identities))
	cands = append(cands, claims.Subject)
	if claims.Mode == "local" {
		cands = append(cands, claims.Subject)
	}
	cands = append(cands, identities...)
	return a.isAdminIdentity(cands...)
}

// ResolveAdminIdentities 依目前 session 補充可用於 IsAdmin 的身分字串。
func (a *AuthService) ResolveAdminIdentities(claims *Claims) []string {
	if a == nil || claims == nil {
		return nil
	}
	out := []string{claims.Subject}
	if (claims.Mode == "oauth" || claims.Mode == "pat") && a.appDB != nil {
		if conn, err := a.appDB.GetConnectionByUserID(claims.UserID); err == nil {
			out = append(out, conn.Login, conn.RemoteUserID)
		}
	}
	return out
}

func (a *AuthService) VerifySessionToken(tokenStr string) (*Claims, error) {
	claims, err := a.verifyScopedToken(tokenStr, "session")
	if err != nil {
		return nil, err
	}
	if claims.UserID == "" {
		claims.UserID = "local"
	}
	if claims.Mode == "" {
		claims.Mode = "local"
	}
	return claims, nil
}

// VerifyActiveSession 驗證 session JWT，若為 OAuth 模式另確認用戶尚未斷開連接。
func (a *AuthService) VerifyActiveSession(tokenStr string) (*Claims, error) {
	claims, err := a.VerifySessionToken(tokenStr)
	if err != nil {
		return nil, err
	}
	if claims.Mode == "oauth" && a.appDB != nil {
		conn, err := a.appDB.GetConnectionByUserID(claims.UserID)
		if err != nil || conn.EncAccessToken == "" {
			return nil, ErrReauthRequired
		}
	}
	return claims, nil
}

func (a *AuthService) IsPrivatePINConfigured(userID, mode string) (bool, error) {
	if !a.IsPrivateZoneEnabled() {
		return true, nil
	}
	if mode != "oauth" || userID == "" || userID == "local" {
		return strings.TrimSpace(a.cfg.PrivateZone.PIN) != "", nil
	}
	if a.appDB == nil {
		return false, errors.New("app database unavailable")
	}
	u, err := a.appDB.GetUserByID(userID)
	if err != nil {
		return false, err
	}
	return u.PrivatePINHash != "", nil
}

func (a *AuthService) SetupPrivatePIN(userID, mode, newPIN, currentPIN string) (string, time.Time, int, error) {
	trimmed := strings.TrimSpace(newPIN)
	if len([]rune(trimmed)) < 4 {
		return "", time.Time{}, 0, ErrWeakPrivatePIN
	}
	if mode != "oauth" || userID == "" || userID == "local" || a.appDB == nil {
		return "", time.Time{}, 0, errors.New("local 模式請透過設定檔調整 private_zone.pin")
	}
	u, err := a.appDB.GetUserByID(userID)
	if err != nil {
		return "", time.Time{}, 0, err
	}
	if u.PrivatePINHash != "" {
		if strings.TrimSpace(currentPIN) == "" {
			return "", time.Time{}, 0, ErrPrivatePINAlreadySet
		}
		if bcrypt.CompareHashAndPassword([]byte(u.PrivatePINHash), []byte(strings.TrimSpace(currentPIN))) != nil {
			return "", time.Time{}, 0, ErrInvalidPrivatePIN
		}
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(trimmed), bcrypt.DefaultCost)
	if err != nil {
		return "", time.Time{}, 0, err
	}
	if err := a.appDB.SetUserPrivatePINHash(userID, string(hashed)); err != nil {
		return "", time.Time{}, 0, err
	}
	return a.issuePrivateToken(userID, mode)
}

func (a *AuthService) UnlockPrivateZone(pin string) (string, time.Time, int, error) {
	return a.UnlockPrivateZoneForUser("local", "local", pin)
}

func (a *AuthService) UnlockPrivateZoneForUser(userID, mode, pin string) (string, time.Time, int, error) {
	if mode == "oauth" && userID != "" && userID != "local" {
		if a.appDB == nil {
			return "", time.Time{}, 0, errors.New("app database unavailable")
		}
		u, err := a.appDB.GetUserByID(userID)
		if err != nil {
			return "", time.Time{}, 0, ErrTokenInvalid
		}
		if u.PrivatePINHash == "" {
			return "", time.Time{}, 0, ErrPrivatePINNotSet
		}
		if bcrypt.CompareHashAndPassword([]byte(u.PrivatePINHash), []byte(strings.TrimSpace(pin))) != nil {
			return "", time.Time{}, 0, ErrInvalidPrivatePIN
		}
		return a.issuePrivateToken(userID, mode)
	}

	if !verifySecret(a.cfg.PrivateZone.PIN, pin) {
		return "", time.Time{}, 0, ErrInvalidPrivatePIN
	}
	return a.issuePrivateToken("local", "local")
}

func (a *AuthService) issuePrivateToken(userID, mode string) (string, time.Time, int, error) {
	ttlMin := a.cfg.PrivateZone.TTLMinutes
	if ttlMin <= 0 {
		ttlMin = 15
	}
	exp := time.Now().Add(time.Duration(ttlMin) * time.Minute)
	sub := userID
	if mode == "local" && a.cfg.Auth.Username != "" {
		sub = a.cfg.Auth.Username
	}
	tok, err := a.signToken(sub, userID, mode, "private_zone", exp)
	return tok, exp, ttlMin, err
}

func (a *AuthService) VerifyPrivateToken(tokenStr string) bool {
	return a.VerifyPrivateTokenForUser(tokenStr, "")
}

func (a *AuthService) VerifyPrivateTokenForUser(tokenStr, expectedUserID string) bool {
	if !a.IsPrivateZoneEnabled() {
		return true
	}
	if tokenStr == "" {
		return false
	}
	claims, err := a.verifyScopedToken(tokenStr, "private_zone")
	if err != nil {
		return false
	}
	uid := claims.UserID
	if uid == "" {
		uid = "local"
	}
	if expectedUserID != "" && uid != expectedUserID {
		return false
	}
	return true
}

// --- OAuth Flow & Token Lifecycle ---

func (a *AuthService) BuildOAuthRedirectURI(requestBaseURL, providerID string) string {
	base := a.PublicBaseURL()
	if base == "" {
		base = strings.TrimRight(requestBaseURL, "/")
	}
	return fmt.Sprintf("%s/api/v1/auth/oauth/%s/callback", base, providerID)
}

func (a *AuthService) BeginOAuth(providerID, requestBaseURL string) (authURL, stateCookieVal string, err error) {
	prov, ok := a.GetProvider(providerID)
	if !ok {
		return "", "", ErrOAuthProviderNotFound
	}
	state, cookieVal, err := a.IssueOAuthState(providerID)
	if err != nil {
		return "", "", err
	}
	redirectURI := a.BuildOAuthRedirectURI(requestBaseURL, providerID)
	return prov.AuthorizeURL(state, redirectURI), cookieVal, nil
}

func (a *AuthService) IssueOAuthState(providerID string) (state string, cookieVal string, err error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", err
	}
	state = base64.RawURLEncoding.EncodeToString(raw[:])
	exp := time.Now().Add(10 * time.Minute).Unix()
	payload := fmt.Sprintf("%s|%s|%d", providerID, state, exp)
	sig := a.signHMAC(payload)
	cookieVal = base64.RawURLEncoding.EncodeToString([]byte(payload + "|" + sig))
	return state, cookieVal, nil
}

func (a *AuthService) VerifyOAuthState(providerID, queryState, cookieVal string) error {
	if strings.TrimSpace(queryState) == "" || strings.TrimSpace(cookieVal) == "" {
		return ErrOAuthStateInvalid
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cookieVal)
	if err != nil {
		return ErrOAuthStateInvalid
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) != 4 {
		return ErrOAuthStateInvalid
	}
	cProv, cState, cExpStr, cSig := parts[0], parts[1], parts[2], parts[3]
	payload := fmt.Sprintf("%s|%s|%s", cProv, cState, cExpStr)
	expectedSig := a.signHMAC(payload)
	if subtle.ConstantTimeCompare([]byte(cSig), []byte(expectedSig)) != 1 {
		return ErrOAuthStateInvalid
	}
	if cProv != providerID {
		return ErrOAuthStateInvalid
	}
	if subtle.ConstantTimeCompare([]byte(cState), []byte(queryState)) != 1 {
		return ErrOAuthStateInvalid
	}
	expUnix, err := strconv.ParseInt(cExpStr, 10, 64)
	if err != nil || time.Now().Unix() > expUnix {
		return ErrOAuthStateInvalid
	}
	return nil
}

func (a *AuthService) CompleteOAuthCallback(ctx context.Context, providerID, code, queryState, cookieVal, requestBaseURL string) (appdb.User, appdb.Connection, string, time.Time, error) {
	if err := a.VerifyOAuthState(providerID, queryState, cookieVal); err != nil {
		return appdb.User{}, appdb.Connection{}, "", time.Time{}, err
	}
	prov, ok := a.GetProvider(providerID)
	if !ok {
		return appdb.User{}, appdb.Connection{}, "", time.Time{}, ErrOAuthProviderNotFound
	}
	if a.appDB == nil || a.cipher == nil {
		return appdb.User{}, appdb.Connection{}, "", time.Time{}, errors.New("oauth persistence is not configured")
	}

	redirectURI := a.BuildOAuthRedirectURI(requestBaseURL, providerID)
	oauthTok, err := prov.ExchangeCode(ctx, code, redirectURI)
	if err != nil {
		return appdb.User{}, appdb.Connection{}, "", time.Time{}, err
	}
	remoteUser, err := prov.GetUser(ctx, oauthTok.AccessToken)
	if err != nil {
		return appdb.User{}, appdb.Connection{}, "", time.Time{}, err
	}
	if !prov.AllowRule().IsAllowed(remoteUser.Login, remoteUser.RemoteID) {
		return appdb.User{}, appdb.Connection{}, "", time.Time{}, ErrOAuthUserNotAllowed
	}

	encAccess, err := a.cipher.Encrypt(oauthTok.AccessToken)
	if err != nil {
		return appdb.User{}, appdb.Connection{}, "", time.Time{}, err
	}
	encRefresh := ""
	if oauthTok.RefreshToken != "" {
		encRefresh, err = a.cipher.Encrypt(oauthTok.RefreshToken)
		if err != nil {
			return appdb.User{}, appdb.Connection{}, "", time.Time{}, err
		}
	}

	user, conn, err := a.appDB.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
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
		return appdb.User{}, appdb.Connection{}, "", time.Time{}, err
	}

	ttl := time.Duration(a.cfg.Auth.TokenTTLHours) * time.Hour
	if ttl <= 0 {
		ttl = 168 * time.Hour
	}
	exp := time.Now().Add(ttl)
	sessionTok, err := a.signToken(user.ID, user.ID, "oauth", "session", exp)
	if err != nil {
		return appdb.User{}, appdb.Connection{}, "", time.Time{}, err
	}
	return user, conn, sessionTok, exp, nil
}

// WithAccessToken 執行需遠端授權 Token 的操作，採「用到才刷新」與單用戶互斥鎖保護（處理 GitLab 一次性 Refresh Token 與並發請求）。
func (a *AuthService) WithAccessToken(ctx context.Context, userID string, fn func(accessToken string, conn appdb.Connection, prov gitprovider.Provider) error) error {
	if a.appDB == nil || a.cipher == nil {
		return ErrReauthRequired
	}
	conn, err := a.appDB.GetConnectionByUserID(userID)
	if err != nil || conn.EncAccessToken == "" {
		return ErrReauthRequired
	}
	prov, ok := a.ProviderForConnection(conn)
	if !ok {
		return ErrReauthRequired
	}
	accessToken, err := a.cipher.Decrypt(conn.EncAccessToken)
	if err != nil || accessToken == "" {
		return ErrReauthRequired
	}

	// 將過期（剩餘 <= 60 秒）先行刷新
	if conn.TokenExpiresAt > 0 && time.Now().Add(60*time.Second).Unix() >= conn.TokenExpiresAt {
		if newTok, newConn, refErr := a.refreshUserTokenLocked(ctx, userID, accessToken, prov); refErr == nil {
			accessToken = newTok
			conn = newConn
		}
	}

	err = fn(accessToken, conn, prov)
	if errors.Is(err, gitprovider.ErrUnauthorized) {
		newTok, newConn, refErr := a.refreshUserTokenLocked(ctx, userID, accessToken, prov)
		if refErr != nil {
			return ErrReauthRequired
		}
		return fn(newTok, newConn, prov)
	}
	return err
}

// AccessTokenForUser 回傳目前使用者的有效 Git Access Token（必要時以伺服器端 refresh token 刷新）。
// 供 service 配對的裝置憑證換取新 Token 用。
func (a *AuthService) AccessTokenForUser(ctx context.Context, userID string) (string, int64, error) {
	var outToken string
	var outExpiresAt int64
	err := a.WithAccessToken(ctx, userID, func(token string, conn appdb.Connection, _ gitprovider.Provider) error {
		outToken = token
		outExpiresAt = conn.TokenExpiresAt
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	return outToken, outExpiresAt, nil
}

func (a *AuthService) refreshUserTokenLocked(ctx context.Context, userID, failedAccessToken string, prov gitprovider.Provider) (string, appdb.Connection, error) {
	mu := a.getUserLock(userID)
	mu.Lock()
	defer mu.Unlock()

	// Double-checked locking：若其他併發請求已刷新，直接採用資料庫中的新 token
	conn, err := a.appDB.GetConnectionByUserID(userID)
	if err != nil || conn.EncAccessToken == "" {
		return "", appdb.Connection{}, ErrReauthRequired
	}
	curAccess, err := a.cipher.Decrypt(conn.EncAccessToken)
	if err == nil && curAccess != "" && curAccess != failedAccessToken {
		return curAccess, conn, nil
	}
	// 一鍵 OAuth（service 配對）：本機沒有 client secret，改以裝置憑證向 service 換新的 Access Token
	if newTok, updated, ok := a.refreshViaServicePairLocked(ctx, userID, conn); ok {
		return newTok, updated, nil
	}
	if conn.EncRefreshToken == "" {
		return "", appdb.Connection{}, ErrReauthRequired
	}
	curRefresh, err := a.cipher.Decrypt(conn.EncRefreshToken)
	if err != nil || curRefresh == "" {
		return "", appdb.Connection{}, ErrReauthRequired
	}

	newTok, err := prov.RefreshToken(ctx, curRefresh)
	if err != nil {
		return "", appdb.Connection{}, ErrReauthRequired
	}

	encAccess, err := a.cipher.Encrypt(newTok.AccessToken)
	if err != nil {
		return "", appdb.Connection{}, err
	}
	nextRefresh := newTok.RefreshToken
	if nextRefresh == "" {
		nextRefresh = curRefresh
	}
	encRefresh, err := a.cipher.Encrypt(nextRefresh)
	if err != nil {
		return "", appdb.Connection{}, err
	}
	if err := a.appDB.UpdateConnectionTokens(conn.ID, encAccess, encRefresh, newTok.ExpiresAt); err != nil {
		return "", appdb.Connection{}, err
	}
	updated, err := a.appDB.GetConnectionByUserID(userID)
	if err != nil {
		return "", appdb.Connection{}, err
	}
	return newTok.AccessToken, updated, nil
}

func (a *AuthService) getUserLock(userID string) *sync.Mutex {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	if a.userLocks == nil {
		a.userLocks = make(map[string]*sync.Mutex)
	}
	m, ok := a.userLocks[userID]
	if !ok {
		m = &sync.Mutex{}
		a.userLocks[userID] = m
	}
	return m
}

func (a *AuthService) signHMAC(msg string) string {
	mac := hmac.New(sha256.New, []byte(a.cfg.Auth.JWTSecret))
	mac.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *AuthService) signToken(subject, userID, mode, scope string, expiresAt time.Time) (string, error) {
	claims := Claims{
		Scope:  scope,
		UserID: userID,
		Mode:   mode,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   subject,
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(a.cfg.Auth.JWTSecret))
}

func (a *AuthService) verifyScopedToken(tokenStr, expectedScope string) (*Claims, error) {
	parsed, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method")
		}
		return []byte(a.cfg.Auth.JWTSecret), nil
	})
	if err != nil {
		return nil, ErrTokenInvalid
	}
	claims, ok := parsed.Claims.(*Claims)
	if !ok || !parsed.Valid || claims.Scope != expectedScope {
		return nil, ErrTokenInvalid
	}
	return claims, nil
}

// verifySecret 同時支援設定檔寫 bcrypt 雜湊（$2a$/$2b$）或純文字密碼
func verifySecret(configured, input string) bool {
	if len(configured) >= 59 && (configured[:4] == "$2a$" || configured[:4] == "$2b$" || configured[:4] == "$2y$") {
		return bcrypt.CompareHashAndPassword([]byte(configured), []byte(input)) == nil
	}
	return subtle.ConstantTimeCompare([]byte(configured), []byte(input)) == 1
}
