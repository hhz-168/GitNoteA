package handler

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/internal/service"
)

func writeTempCAPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test-ca"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IsCA:         true,
		KeyUsage:     x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "corp-ca.pem")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		t.Fatal(err)
	}
	return path
}

func setupAdminProviderTest(t *testing.T) (*gin.Engine, *service.AuthService, *service.ProviderSettingsService) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	tmp := t.TempDir()

	appDB, err := appdb.Open(filepath.Join(tmp, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = appDB.Close() })

	cipher, err := crypto.NewTokenCipher("admin-provider-test-secret-key")
	if err != nil {
		t.Fatal(err)
	}

	pwEnabled := true
	cfg := config.Config{
		Vault: config.VaultConfig{Path: filepath.Join(tmp, "vault")},
		Auth: config.AuthConfig{
			Enabled:              true,
			PasswordLoginEnabled: &pwEnabled,
			Username:             "houzin",
			Password:             "houzin123",
			JWTSecret:            "admin-handler-jwt-secret",
			TokenTTLHours:        24,
			PublicBaseURL:        "http://localhost:8080",
			TokenEncryptionKey:   "admin-provider-test-secret-key",
			Admins:               []string{"extra-admin"},
		},
		Workspace: config.WorkspaceConfig{
			RootDir:           filepath.Join(tmp, "users"),
			IdleTTLMinutes:    30,
			GitTimeoutSeconds: 30,
		},
		PrivateZone: config.PrivateZoneConfig{Enabled: false},
	}

	reg, err := gitprovider.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	authSvc := service.NewMultiAuthService(cfg, appDB, cipher, reg)
	if err := authSvc.LoadRuntimeSettingsFromDB(); err != nil {
		t.Fatal(err)
	}
	ps := service.NewProviderSettingsService(cfg, appDB, cipher, reg)
	ps.SetPublicBaseURLFunc(authSvc.PublicBaseURL)
	if err := ps.ReloadRegistry(); err != nil {
		t.Fatal(err)
	}

	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 30*time.Second)
	sseHub := NewSSEHub()
	wsMgr := service.NewWorkspaceManager(cfg, appDB, authSvc, gitClient, sseHub.BroadcastForUser)
	t.Cleanup(func() { wsMgr.Close() })
	officeSvc := service.NewMultiTenantOfficeService(cfg.OnlyOffice, func(uid string) (*service.VaultService, string, func(), error) {
		return wsMgr.AcquireVault(context.Background(), uid)
	})

	r := gin.New()
	h := NewAPIHandler(authSvc, wsMgr, appDB, officeSvc, sseHub)
	h.SetProviderSettings(ps)
	h.RegisterRoutes(r)
	return r, authSvc, ps
}

func loginCookie(t *testing.T, r *gin.Engine, user, pass string) *http.Cookie {
	t.Helper()
	body := `{"username":"` + user + `","password":"` + pass + `"}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("login %s failed: %d %s", user, w.Code, w.Body.String())
	}
	for _, ck := range w.Result().Cookies() {
		if ck.Name == sessionTokenCookie && ck.Value != "" {
			return ck
		}
	}
	t.Fatal("missing session cookie")
	return nil
}

// customAdminCookie 先把系統管理員從預設 admin/admin 改成自訂密碼再登入；
// 仍用預設帳密時管理 API 會被 ADMIN_PASSWORD_CHANGE_REQUIRED 擋下。
func customAdminCookie(t *testing.T, r *gin.Engine, authSvc *service.AuthService) *http.Cookie {
	t.Helper()
	if _, err := authSvc.UpdateSystemAdminCredentials("admin", "test-admin-pass"); err != nil {
		t.Fatalf("set admin credentials: %v", err)
	}
	return loginCookie(t, r, "admin", "test-admin-pass")
}

func TestAdminProvidersCRUDAndSecretNeverLeaked(t *testing.T) {
	r, authSvc, _ := setupAdminProviderTest(t)
	adminCK := customAdminCookie(t, r, authSvc)

	// auth/check isAdmin
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/check", nil)
		req.AddCookie(adminCK)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("auth check: %d %s", w.Code, w.Body.String())
		}
		var check model.AuthCheckResponse
		if err := json.Unmarshal(w.Body.Bytes(), &check); err != nil {
			t.Fatal(err)
		}
		if !check.IsAdmin {
			t.Fatal("expected admin/admin to be isAdmin")
		}
	}

	createBody := map[string]any{
		"id":           "company-gitea",
		"type":         "gitea",
		"name":         "公司 Gitea",
		"baseUrl":      "http://gitea.test:3000",
		"clientId":     "cid-1",
		"clientSecret": "super-secret-value",
		"allow":        map[string]any{"any": true},
		"enabled":      true,
	}
	raw, _ := json.Marshal(createBody)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/providers", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(adminCK)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "super-secret-value") {
		t.Fatal("client secret leaked in create response")
	}
	var created model.AdminOAuthProvider
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !created.HasClientSecret || created.CallbackURL == "" {
		t.Fatalf("expected hasClientSecret and callbackUrl, got %+v", created)
	}

	// 公開 providers 應列出
	{
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/providers", nil))
		if !strings.Contains(w.Body.String(), "company-gitea") {
			t.Fatalf("public providers missing enabled item: %s", w.Body.String())
		}
	}

	// PATCH disabled → 公開列表消失（熱更新）
	patchRaw, _ := json.Marshal(map[string]any{"enabled": false})
	preq := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/providers/company-gitea", bytes.NewReader(patchRaw))
	preq.Header.Set("Content-Type", "application/json")
	preq.AddCookie(adminCK)
	pw := httptest.NewRecorder()
	r.ServeHTTP(pw, preq)
	if pw.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", pw.Code, pw.Body.String())
	}
	{
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/providers", nil))
		if strings.Contains(w.Body.String(), "company-gitea") {
			t.Fatalf("disabled provider still public: %s", w.Body.String())
		}
	}

	// PUT 空 secret 保留；allow 改白名單
	upd := map[string]any{
		"type":         "gitea",
		"name":         "公司 Gitea 2",
		"baseUrl":      "http://gitea.test:3000",
		"clientId":     "cid-1",
		"clientSecret": "",
		"allow":        map[string]any{"any": false, "users": []string{"alice"}},
		"enabled":      true,
	}
	updRaw, _ := json.Marshal(upd)
	ureq := httptest.NewRequest(http.MethodPut, "/api/v1/admin/providers/company-gitea", bytes.NewReader(updRaw))
	ureq.Header.Set("Content-Type", "application/json")
	ureq.AddCookie(adminCK)
	uw := httptest.NewRecorder()
	r.ServeHTTP(uw, ureq)
	if uw.Code != http.StatusOK {
		t.Fatalf("update: %d %s", uw.Code, uw.Body.String())
	}
	if strings.Contains(uw.Body.String(), "super-secret-value") {
		t.Fatal("secret leaked on update")
	}
	var updated model.AdminOAuthProvider
	_ = json.Unmarshal(uw.Body.Bytes(), &updated)
	if !updated.HasClientSecret || updated.Allow.Any || len(updated.Allow.Users) != 1 {
		t.Fatalf("unexpected update result: %+v", updated)
	}

	// 非管理員帳密不可本機登入（本機登入僅供管理員）；回應須與密碼錯誤完全相同，
	// 不能透露「這組帳密其實是對的」。
	{
		post := func(body string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)
			return w
		}
		nonAdmin := post(`{"username":"houzin","password":"houzin123"}`)
		wrongPass := post(`{"username":"houzin","password":"definitely-wrong"}`)
		if nonAdmin.Code != http.StatusUnauthorized || wrongPass.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for both, got non-admin=%d wrong=%d", nonAdmin.Code, wrongPass.Code)
		}
		if nonAdmin.Body.String() != wrongPass.Body.String() {
			t.Fatalf("non-admin response must equal wrong-password response:\n%s\n%s", nonAdmin.Body.String(), wrongPass.Body.String())
		}
	}

	// DELETE 軟刪
	dreq := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/providers/company-gitea", nil)
	dreq.AddCookie(adminCK)
	dw := httptest.NewRecorder()
	r.ServeHTTP(dw, dreq)
	if dw.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", dw.Code, dw.Body.String())
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/providers", nil)
		req.AddCookie(adminCK)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "company-gitea") {
			t.Fatalf("deleted provider still listed: %s", w.Body.String())
		}
	}
}

func TestBootstrapImportFromYAMLAndHotReloadAllow(t *testing.T) {
	r, authSvc, ps := setupAdminProviderTest(t)

	imported, err := ps.BootstrapFromYAMLIfEmpty([]config.OAuthProviderConfig{{
		ID:           "github",
		Type:         "github",
		Name:         "GitHub",
		ClientID:     "gh-cid",
		ClientSecret: "gh-sec",
		Allow:        config.AllowRule{Any: true},
	}})
	if err != nil || imported != 1 {
		t.Fatalf("bootstrap import: imported=%d err=%v", imported, err)
	}
	if err := ps.ReloadRegistry(); err != nil {
		t.Fatal(err)
	}

	adminCK := customAdminCookie(t, r, authSvc)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/providers", nil)
	req.AddCookie(adminCK)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"github"`) {
		t.Fatalf("list after import: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "gh-sec") {
		t.Fatal("imported secret leaked")
	}

	// 再次 bootstrap 不重複匯入
	imported2, err := ps.BootstrapFromYAMLIfEmpty([]config.OAuthProviderConfig{{
		ID: "other", Type: "github", ClientID: "x", ClientSecret: "y", Allow: config.AllowRule{Any: true},
	}})
	if err != nil || imported2 != 0 {
		t.Fatalf("expected no re-import, got %d %v", imported2, err)
	}
}

func TestAdminUpdateProviderPreservesCAFileAndScopes(t *testing.T) {
	r, authSvc, _ := setupAdminProviderTest(t)
	adminCK := customAdminCookie(t, r, authSvc)

	caPath := writeTempCAPEM(t)

	createBody := map[string]any{
		"id":           "corp-gitea",
		"type":         "gitea",
		"name":         "Corp",
		"baseUrl":      "https://gitea.corp.test",
		"clientId":     "cid",
		"clientSecret": "sec",
		"caFile":       caPath,
		"scopes":       "read:user,read:repository",
		"allow":        map[string]any{"any": true},
		"enabled":      true,
	}
	raw, _ := json.Marshal(createBody)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/providers", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(adminCK)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}

	// 編輯時未送 caFile／scopes（空字串）應保留原值
	upd := map[string]any{
		"type":         "gitea",
		"name":         "Corp 2",
		"baseUrl":      "https://gitea.corp.test",
		"clientId":     "cid",
		"clientSecret": "",
		"allow":        map[string]any{"any": true},
		"enabled":      true,
	}
	updRaw, _ := json.Marshal(upd)
	ureq := httptest.NewRequest(http.MethodPut, "/api/v1/admin/providers/corp-gitea", bytes.NewReader(updRaw))
	ureq.Header.Set("Content-Type", "application/json")
	ureq.AddCookie(adminCK)
	uw := httptest.NewRecorder()
	r.ServeHTTP(uw, ureq)
	if uw.Code != http.StatusOK {
		t.Fatalf("update: %d %s", uw.Code, uw.Body.String())
	}
	var updated model.AdminOAuthProvider
	if err := json.Unmarshal(uw.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.CAFile != caPath {
		t.Fatalf("caFile cleared on edit: got %q want %q", updated.CAFile, caPath)
	}
	if updated.Scopes != "read:user,read:repository" {
		t.Fatalf("scopes cleared on edit: %q", updated.Scopes)
	}
	if updated.Name != "Corp 2" {
		t.Fatalf("name not updated: %+v", updated)
	}
}

func TestAdminSystemSettingsCredentialsAndPublicBaseURL(t *testing.T) {
	r, authSvc, _ := setupAdminProviderTest(t)
	adminCK := loginCookie(t, r, "admin", "admin")

	// GET 預設
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/system-settings", nil)
		req.AddCookie(adminCK)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("get settings: %d %s", w.Code, w.Body.String())
		}
		var resp model.AdminSystemSettingsResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.UsingDefaultCredentials || resp.AdminUsername != "admin" {
			t.Fatalf("expected default credentials, got %+v", resp)
		}
		if strings.Contains(strings.ToLower(w.Body.String()), "password") {
			t.Fatalf("response must not contain password fields: %s", w.Body.String())
		}
		if resp.PublicBaseURL != "http://localhost:8080" {
			t.Fatalf("publicBaseUrl: %q", resp.PublicBaseURL)
		}
	}

	// 改密碼與 public base url
	newPass := "new-admin-pass"
	body := map[string]any{
		"adminUsername": "rootadmin",
		"adminPassword": newPass,
		"publicBaseUrl": "https://note.example.com",
	}
	raw, _ := json.Marshal(body)
	ureq := httptest.NewRequest(http.MethodPut, "/api/v1/admin/system-settings", bytes.NewReader(raw))
	ureq.Header.Set("Content-Type", "application/json")
	ureq.AddCookie(adminCK)
	uw := httptest.NewRecorder()
	r.ServeHTTP(uw, ureq)
	if uw.Code != http.StatusOK {
		t.Fatalf("update settings: %d %s", uw.Code, uw.Body.String())
	}
	if strings.Contains(uw.Body.String(), newPass) {
		t.Fatal("password leaked in response")
	}
	var updated model.AdminSystemSettingsResponse
	_ = json.Unmarshal(uw.Body.Bytes(), &updated)
	if updated.UsingDefaultCredentials || updated.AdminUsername != "rootadmin" {
		t.Fatalf("unexpected settings: %+v", updated)
	}
	if updated.PublicBaseURL != "https://note.example.com" {
		t.Fatalf("publicBaseUrl not updated: %q", updated.PublicBaseURL)
	}
	if authSvc.PublicBaseURL() != "https://note.example.com" {
		t.Fatalf("runtime public base url not hot-updated: %q", authSvc.PublicBaseURL())
	}

	// 舊密碼失效
	{
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"admin"}`))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("old bootstrap credentials should fail, got %d %s", w.Code, w.Body.String())
		}
	}
	// 新帳密可登
	newCK := loginCookie(t, r, "rootadmin", newPass)

	// callback 應反映新 base url：先建 provider 再檢查
	createBody := map[string]any{
		"id": "gh", "type": "github", "name": "GH", "clientId": "c", "clientSecret": "s",
		"allow": map[string]any{"any": true}, "enabled": true,
	}
	craw, _ := json.Marshal(createBody)
	creq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/providers", bytes.NewReader(craw))
	creq.Header.Set("Content-Type", "application/json")
	creq.AddCookie(newCK)
	cw := httptest.NewRecorder()
	r.ServeHTTP(cw, creq)
	if cw.Code != http.StatusCreated {
		t.Fatalf("create provider: %d %s", cw.Code, cw.Body.String())
	}
	var created model.AdminOAuthProvider
	_ = json.Unmarshal(cw.Body.Bytes(), &created)
	if created.CallbackURL != "https://note.example.com/api/v1/auth/oauth/gh/callback" {
		t.Fatalf("callback not using new public base url: %q", created.CallbackURL)
	}
}
