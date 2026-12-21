package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/internal/service"
)

// newPrivateZoneToggleRouter 建立 Local 模式（帳密登入）測試路由，並預先放入一篇 _private 筆記；
// privateEnabled 控制 private_zone.enabled。回傳 router 與登入 JWT。
func newPrivateZoneToggleRouter(t *testing.T, privateEnabled bool) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	vaultDir := t.TempDir()
	privDir := filepath.Join(vaultDir, "_private", "家")
	if err := os.MkdirAll(privDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(privDir, "bank.md"), []byte("---\ntitle: bank\n---\n超級機密關鍵字zzsecret\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Vault: config.VaultConfig{
			Path:       vaultDir,
			IgnoreDirs: []string{".git", ".trash", "attachments"},
		},
		Index: config.IndexConfig{DBPath: filepath.Join(t.TempDir(), "index.db")},
		Auth: config.AuthConfig{
			Enabled:       true,
			Username:      "houzin",
			Password:      "houzin123",
			Admins:        []string{"houzin"},
			JWTSecret:     "private-toggle-secret",
			TokenTTLHours: 24,
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      privateEnabled,
			FolderPrefix: "_private",
			PIN:          "888888",
			TTLMinutes:   15,
		},
	}

	authSvc := service.NewAuthService(cfg)
	sseHub := NewSSEHub()
	wsMgr := service.NewWorkspaceManager(cfg, nil, authSvc, gitops.NewClient("", 10*time.Second), sseHub.BroadcastForUser)
	if err := wsMgr.Start(context.Background()); err != nil {
		t.Fatalf("WorkspaceManager Start failed: %v", err)
	}
	t.Cleanup(wsMgr.Close)

	officeSvc := service.NewMultiTenantOfficeService(cfg.OnlyOffice, func(uid string) (*service.VaultService, string, func(), error) {
		return wsMgr.AcquireVault(context.Background(), uid)
	})
	r := gin.New()
	NewAPIHandler(authSvc, wsMgr, nil, officeSvc, sseHub).RegisterRoutes(r)

	lw := httptest.NewRecorder()
	r.ServeHTTP(lw, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"username":"houzin","password":"houzin123"}`)))
	if lw.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", lw.Code, lw.Body.String())
	}
	var lr model.LoginResponse
	_ = json.Unmarshal(lw.Body.Bytes(), &lr)
	return r, lr.Token
}

func privateToggleDo(r *gin.Engine, method, target, jwt, privToken, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	if privToken != "" {
		req.Header.Set("X-Private-Token", privToken)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// 私密區停用：_private 為一般資料夾，不需 PIN / X-Private-Token 即可讀寫、搜尋、列出
func TestPrivateZoneDisabledAllowsPrivateFolderWithoutPIN(t *testing.T) {
	r, jwt := newPrivateZoneToggleRouter(t, false)

	// /auth/check：privateZoneEnabled=false、privateUnlocked=true
	chk := privateToggleDo(r, http.MethodGet, "/api/v1/auth/check", jwt, "", "")
	if chk.Code != http.StatusOK {
		t.Fatalf("auth/check failed: %d %s", chk.Code, chk.Body.String())
	}
	var cr model.AuthCheckResponse
	_ = json.Unmarshal(chk.Body.Bytes(), &cr)
	if cr.PrivateZoneEnabled || !cr.PrivateUnlocked {
		t.Fatalf("expected privateZoneEnabled=false privateUnlocked=true, got %+v", cr)
	}

	// 無 X-Private-Token 讀取既有 _private 筆記
	get := privateToggleDo(r, http.MethodGet, "/api/v1/notes/detail?path="+url.QueryEscape("_private/家/bank.md"), jwt, "", "")
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), "zzsecret") {
		t.Fatalf("read _private note without PIN should succeed: %d %s", get.Code, get.Body.String())
	}
	if strings.Contains(get.Body.String(), `"isPrivate":true`) {
		t.Fatalf("note must not be flagged isPrivate when disabled: %s", get.Body.String())
	}

	// 無 PIN 新增、更新 _private 筆記
	create := privateToggleDo(r, http.MethodPost, "/api/v1/notes", jwt, "", `{"notebook":"_private/家","title":"new","content":"hello"}`)
	if create.Code != http.StatusOK && create.Code != http.StatusCreated {
		t.Fatalf("create in _private without PIN should succeed: %d %s", create.Code, create.Body.String())
	}
	var created model.NoteDetail
	_ = json.Unmarshal(create.Body.Bytes(), &created)
	if created.Path == "" {
		t.Fatalf("created note has empty path: %s", create.Body.String())
	}
	upd := privateToggleDo(r, http.MethodPut, "/api/v1/notes?path="+url.QueryEscape(created.Path), jwt, "", `{"title":"new","content":"updated"}`)
	if upd.Code != http.StatusOK {
		t.Fatalf("update in _private without PIN should succeed: %d %s", upd.Code, upd.Body.String())
	}

	// 列出筆記
	list := privateToggleDo(r, http.MethodGet, "/api/v1/notes?includePrivate=true", jwt, "", "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), "bank") {
		t.Fatalf("list should include _private notes: %d %s", list.Code, list.Body.String())
	}

	// 搜尋
	search := privateToggleDo(r, http.MethodGet, "/api/v1/search?q=zzsecret", jwt, "", "")
	if search.Code != http.StatusOK || !strings.Contains(search.Body.String(), "bank") || !strings.Contains(search.Body.String(), `"hiddenPrivateCount":0`) {
		t.Fatalf("search should find _private note without PIN: %d %s", search.Code, search.Body.String())
	}

	// unlock / setup 保留但回 400 + PRIVATE_ZONE_DISABLED
	for _, ep := range []string{"/api/v1/auth/private/unlock", "/api/v1/auth/private/setup"} {
		rec := privateToggleDo(r, http.MethodPost, ep, jwt, "", `{"pin":"888888"}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "PRIVATE_ZONE_DISABLED") {
			t.Fatalf("%s should return 400 PRIVATE_ZONE_DISABLED, got %d %s", ep, rec.Code, rec.Body.String())
		}
	}
}

// 私密區啟用：原有 PIN 行為不變（未解鎖 403 PRIVATE_LOCKED，解鎖後可讀寫）
func TestPrivateZoneEnabledKeepsPINBehavior(t *testing.T) {
	r, jwt := newPrivateZoneToggleRouter(t, true)

	chk := privateToggleDo(r, http.MethodGet, "/api/v1/auth/check", jwt, "", "")
	var cr model.AuthCheckResponse
	_ = json.Unmarshal(chk.Body.Bytes(), &cr)
	if !cr.PrivateZoneEnabled || cr.PrivateUnlocked {
		t.Fatalf("expected privateZoneEnabled=true privateUnlocked=false, got %+v", cr)
	}

	// 未解鎖：讀 / 寫皆 403 PRIVATE_LOCKED
	get := privateToggleDo(r, http.MethodGet, "/api/v1/notes/detail?path="+url.QueryEscape("_private/家/bank.md"), jwt, "", "")
	if get.Code != http.StatusForbidden || !strings.Contains(get.Body.String(), "PRIVATE_LOCKED") {
		t.Fatalf("locked read must be 403 PRIVATE_LOCKED: %d %s", get.Code, get.Body.String())
	}
	create := privateToggleDo(r, http.MethodPost, "/api/v1/notes", jwt, "", `{"notebook":"_private/家","title":"x","content":"y"}`)
	if create.Code != http.StatusForbidden {
		t.Fatalf("locked create must be 403: %d %s", create.Code, create.Body.String())
	}

	// 錯誤 PIN
	bad := privateToggleDo(r, http.MethodPost, "/api/v1/auth/private/unlock", jwt, "", `{"pin":"000000"}`)
	if bad.Code != http.StatusForbidden || !strings.Contains(bad.Body.String(), "INVALID_PRIVATE_PIN") {
		t.Fatalf("wrong pin must be 403 INVALID_PRIVATE_PIN: %d %s", bad.Code, bad.Body.String())
	}

	// 正確 PIN 解鎖
	ok := privateToggleDo(r, http.MethodPost, "/api/v1/auth/private/unlock", jwt, "", `{"pin":"888888"}`)
	if ok.Code != http.StatusOK {
		t.Fatalf("unlock failed: %d %s", ok.Code, ok.Body.String())
	}
	var ur model.PrivateUnlockResponse
	_ = json.Unmarshal(ok.Body.Bytes(), &ur)
	if ur.PrivateToken == "" {
		t.Fatalf("empty private token: %s", ok.Body.String())
	}

	get2 := privateToggleDo(r, http.MethodGet, "/api/v1/notes/detail?path="+url.QueryEscape("_private/家/bank.md"), jwt, ur.PrivateToken, "")
	if get2.Code != http.StatusOK || !strings.Contains(get2.Body.String(), "zzsecret") {
		t.Fatalf("unlocked read should succeed: %d %s", get2.Code, get2.Body.String())
	}
	create2 := privateToggleDo(r, http.MethodPost, "/api/v1/notes", jwt, ur.PrivateToken, `{"notebook":"_private/家","title":"x","content":"y"}`)
	if create2.Code != http.StatusOK && create2.Code != http.StatusCreated {
		t.Fatalf("unlocked create should succeed: %d %s", create2.Code, create2.Body.String())
	}
}
