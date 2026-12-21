package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitprovider"
	"golang.org/x/crypto/bcrypt"
)

func TestAuthServiceLoginAndPrivateTokenScopeIsolation(t *testing.T) {
	hashedPass, err := bcrypt.GenerateFromPassword([]byte("super-secret"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Auth: config.AuthConfig{
			Enabled:       true,
			Username:      "houzin",
			Password:      string(hashedPass),
			Admins:        []string{"houzin"},
			JWTSecret:     "unit-test-jwt-secret",
			TokenTTLHours: 24,
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      true,
			FolderPrefix: "_private",
			PIN:          "246810",
			TTLMinutes:   15,
		},
	}

	auth := NewAuthService(cfg)

	if _, _, err := auth.Login("houzin", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}

	sessionTok, _, err := auth.Login("houzin", "super-secret")
	if err != nil || sessionTok == "" {
		t.Fatalf("Login failed: %v", err)
	}

	adminTok, _, err := auth.Login(config.BootstrapAdminUsername, config.BootstrapAdminPassword)
	if err != nil || adminTok == "" {
		t.Fatalf("bootstrap admin Login failed: %v", err)
	}

	nonAdminCfg := cfg
	nonAdminCfg.Auth.Username = "viewer"
	nonAdminCfg.Auth.Password = "viewer-pass"
	nonAdminCfg.Auth.Admins = nil
	nonAdminAuth := NewAuthService(nonAdminCfg)
	if _, _, err := nonAdminAuth.Login("viewer", "viewer-pass"); !errors.Is(err, ErrAdminLoginOnly) {
		t.Fatalf("expected ErrAdminLoginOnly for non-admin local login, got %v", err)
	}

	// Session token 不可直接充當 Private Zone token
	if auth.VerifyPrivateToken(sessionTok) {
		t.Fatal("session token must not unlock private zone")
	}

	privTok, _, ttl, err := auth.UnlockPrivateZone("246810")
	if err != nil || ttl != 15 {
		t.Fatalf("UnlockPrivateZone failed: %v", err)
	}
	if !auth.VerifyPrivateToken(privTok) {
		t.Fatal("expected valid private token")
	}

	// Private token 不可充當 Session 登入 token
	if _, err := auth.VerifySessionToken(privTok); err == nil {
		t.Fatal("private token must not pass VerifySessionToken")
	}
}

func TestOAuthFlowWhitelistStateAndConcurrentRefresh(t *testing.T) {
	var refreshCalls atomic.Int32
	var currentValidToken atomic.Value
	currentValidToken.Store("tok-initial")
	var currentRefreshToken atomic.Value
	currentRefreshToken.Store("ref-1")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			_ = r.ParseForm()
			if r.Form.Get("grant_type") == "refresh_token" {
				refreshCalls.Add(1)
				// 模擬一次性的 GitLab refresh token
				if r.Form.Get("refresh_token") != currentRefreshToken.Load().(string) {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				time.Sleep(20 * time.Millisecond)
				currentValidToken.Store("tok-refreshed")
				currentRefreshToken.Store("ref-2")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "tok-refreshed",
					"refresh_token": "ref-2",
					"expires_in":    3600,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-initial",
				"refresh_token": "ref-1",
				"expires_in":    3600,
			})
		case "/api/v4/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       101,
				"username": "alice",
				"name":     "Alice",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, err := crypto.NewTokenCipher("unit-test-encryption-key-32-bytes!!")
	if err != nil {
		t.Fatal(err)
	}

	provCfg := config.OAuthProviderConfig{
		ID:           "company-gl",
		Type:         "gitlab",
		Name:         "Company GitLab",
		BaseURL:      srv.URL,
		InternalURL:  srv.URL,
		ClientID:     "cid",
		ClientSecret: "csec",
		Allow:        config.AllowRule{Users: []string{"alice"}},
	}
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{provCfg})
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Auth: config.AuthConfig{
			Enabled:       true,
			JWTSecret:     "jwt-secret",
			TokenTTLHours: 24,
			PublicBaseURL: "https://note.example.com",
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      true,
			FolderPrefix: "_private",
			TTLMinutes:   15,
		},
	}

	auth := NewMultiAuthService(cfg, db, cipher, reg)

	// 1. State 發行與驗證
	authURL, stateCookie, err := auth.BeginOAuth("company-gl", "https://note.example.com")
	if err != nil || authURL == "" || stateCookie == "" {
		t.Fatalf("BeginOAuth failed: %v", err)
	}
	if err := auth.VerifyOAuthState("company-gl", "tampered", stateCookie); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Fatalf("expected ErrOAuthStateInvalid, got %v", err)
	}

	// 解析 query 中的 state
	state, cookie2, err := auth.IssueOAuthState("company-gl")
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.VerifyOAuthState("other-provider", state, cookie2); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Fatalf("expected provider mismatch to fail, got %v", err)
	}

	user, _, sessTok, _, err := auth.CompleteOAuthCallback(context.Background(), "company-gl", "auth-code", state, cookie2, "https://note.example.com")
	if err != nil || user.ID == "" || sessTok == "" {
		t.Fatalf("CompleteOAuthCallback failed: %v", err)
	}

	// 2. 驗證每用戶 Private Zone PIN 設定與隔離
	configured, err := auth.IsPrivatePINConfigured(user.ID, "oauth")
	if err != nil || configured {
		t.Fatalf("expected pin not configured yet, configured=%v err=%v", configured, err)
	}
	if _, _, _, err := auth.UnlockPrivateZoneForUser(user.ID, "oauth", "1234"); !errors.Is(err, ErrPrivatePINNotSet) {
		t.Fatalf("expected ErrPrivatePINNotSet, got %v", err)
	}
	ptA, _, _, err := auth.SetupPrivatePIN(user.ID, "oauth", "4321", "")
	if err != nil {
		t.Fatalf("SetupPrivatePIN failed: %v", err)
	}
	if !auth.VerifyPrivateTokenForUser(ptA, user.ID) {
		t.Fatal("expected user A private token valid for user A")
	}
	if auth.VerifyPrivateTokenForUser(ptA, "usr_other") {
		t.Fatal("user A private token must NOT unlock user B")
	}

	// 3. 並發觸發 401 -> 測試單用戶鎖只刷新一次（不重複消耗一次性 refresh token）
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- auth.WithAccessToken(context.Background(), user.ID, func(tok string, _ appdb.Connection, _ gitprovider.Provider) error {
				if tok == "tok-initial" {
					return gitprovider.ErrUnauthorized
				}
				if tok != "tok-refreshed" {
					return errors.New("unexpected token: " + tok)
				}
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("concurrent WithAccessToken failed: %v", e)
		}
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 refresh call under concurrency, got %d", refreshCalls.Load())
	}
}

func TestDesktopServiceURLDefaultsIgnoresLegacyDBAndAllowsOverride(t *testing.T) {
	auth := NewAuthService(config.Config{})
	if got := auth.ServiceURL(); got != config.DefaultServiceURL {
		t.Fatalf("default service url = %q, want %q", got, config.DefaultServiceURL)
	}
	if !auth.ServiceEnabled() {
		t.Fatal("default service should be enabled")
	}

	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SetSystemSetting(appdb.SettingServiceURL, "http://127.0.0.1:5173"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSystemSetting(appdb.SettingServiceEnabled, "0"); err != nil {
		t.Fatal(err)
	}
	desktopAuth := NewMultiAuthService(config.Config{}, db, nil, nil)
	if err := desktopAuth.LoadRuntimeSettingsFromDB(); err != nil {
		t.Fatal(err)
	}
	if got := desktopAuth.ServiceURL(); got != config.DefaultServiceURL {
		t.Fatalf("legacy DB url should be ignored, got %q", got)
	}
	if !desktopAuth.ServiceEnabled() {
		t.Fatal("legacy DB disabled flag should be ignored")
	}

	// 使用者明確設定自建授權服務後應持久化，切回預設（空字串）時清除設定。
	if _, err := desktopAuth.UpdateServiceConfig("https://custom.example.com/", true); err != nil {
		t.Fatalf("update custom service: %v", err)
	}
	if got := desktopAuth.ServiceURL(); got != "https://custom.example.com" {
		t.Fatalf("custom service url = %q", got)
	}
	reloaded := NewMultiAuthService(config.Config{}, db, nil, nil)
	if err := reloaded.LoadRuntimeSettingsFromDB(); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.ServiceURL(); got != "https://custom.example.com" {
		t.Fatalf("reloaded custom service url = %q", got)
	}
	if got := reloaded.DefaultServiceURL(); got != config.DefaultServiceURL {
		t.Fatalf("default service url = %q, want %q", got, config.DefaultServiceURL)
	}
	if _, err := reloaded.UpdateServiceConfig("", true); err != nil {
		t.Fatalf("reset service: %v", err)
	}
	if got := reloaded.ServiceURL(); got != config.DefaultServiceURL {
		t.Fatalf("reset service url = %q, want %q", got, config.DefaultServiceURL)
	}
	if _, err := db.GetSystemSetting(appdb.SettingDesktopServiceURL); !errors.Is(err, appdb.ErrNotFound) {
		t.Fatalf("custom service setting should be cleared, err=%v", err)
	}

	override := NewAuthService(config.Config{Auth: config.AuthConfig{ServiceURL: "https://self.example.com/"}})
	if got := override.ServiceURL(); got != "https://self.example.com" {
		t.Fatalf("override service url = %q", got)
	}
}

func TestNoteServiceEnabledPersistsAndRejectsNonAdminLogin(t *testing.T) {
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pwEnabled := true
	cfg := config.Config{Auth: config.AuthConfig{
		Enabled:              true,
		PasswordLoginEnabled: &pwEnabled,
		Username:             "houzin",
		Password:             "houzin123",
		JWTSecret:            "note-service-test-secret",
		TokenTTLHours:        24,
		Admins:               []string{"extra-admin"},
	}}
	auth := NewMultiAuthService(cfg, db, nil, nil)
	if err := auth.LoadRuntimeSettingsFromDB(); err != nil {
		t.Fatal(err)
	}
	if !auth.NoteServiceEnabled() {
		t.Fatal("note service should be enabled by default")
	}

	if _, err := auth.UpdateNoteServiceEnabled(false); err != nil {
		t.Fatalf("disable note service: %v", err)
	}
	if auth.NoteServiceEnabled() {
		t.Fatal("note service should be disabled")
	}
	reloaded := NewMultiAuthService(cfg, db, nil, nil)
	if err := reloaded.LoadRuntimeSettingsFromDB(); err != nil {
		t.Fatal(err)
	}
	if reloaded.NoteServiceEnabled() {
		t.Fatal("disabled note service should persist across reload")
	}
	// 非管理員密碼登入應被直接拒絕；管理員仍可登入管理後台。
	if _, _, err := reloaded.Login("houzin", "houzin123"); !errors.Is(err, ErrNotesServiceDisabled) {
		t.Fatalf("non-admin login while notes disabled = %v, want ErrNotesServiceDisabled", err)
	}
	if _, _, err := reloaded.Login("admin", "admin"); err != nil {
		t.Fatalf("admin login should still work: %v", err)
	}

	if _, err := reloaded.UpdateNoteServiceEnabled(true); err != nil {
		t.Fatalf("re-enable note service: %v", err)
	}
	if _, _, err := reloaded.Login("houzin", "houzin123"); !errors.Is(err, ErrAdminLoginOnly) {
		t.Fatalf("after re-enable, non-admin login err = %v, want ErrAdminLoginOnly", err)
	}
	again := NewMultiAuthService(cfg, db, nil, nil)
	if err := again.LoadRuntimeSettingsFromDB(); err != nil {
		t.Fatal(err)
	}
	if !again.NoteServiceEnabled() {
		t.Fatal("re-enabled note service should persist across reload")
	}
}
