package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/service"
)

func newLocalConnectTestRouter(t *testing.T) (*gin.Engine, *appdb.DB) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatalf("open appdb: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cipher, err := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	reg, err := gitprovider.NewRegistry(nil)
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	// auth 關閉＝桌面單機模式：SessionAuthMiddleware 會把身分固定為 "local"
	cfg := config.Config{Auth: config.AuthConfig{Enabled: false}}
	authSvc := service.NewMultiAuthService(cfg, db, cipher, reg)
	wsMgr := service.NewWorkspaceManager(cfg, db, authSvc, gitops.NewClient("", 10*time.Second), func(string, string, string) {})

	r := gin.New()
	(&APIHandler{authSvc: authSvc, appDB: db, wsMgr: wsMgr}).RegisterRoutes(r)
	return r, db
}

func fakeGiteaAPI(t *testing.T, token string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"token is required"}`))
			return
		}
		switch r.URL.Path {
		case "/api/v1/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 7, "login": "bob", "full_name": "Bob Lin"})
		case "/api/v1/user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":             11,
					"full_name":      "bob/notes",
					"name":           "notes",
					"private":        true,
					"clone_url":      "http://example.com/bob/notes.git",
					"default_branch": "main",
					"permissions":    map[string]bool{"push": true},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func doJSON(t *testing.T, r *gin.Engine, method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var out map[string]any
	if w.Body.Len() > 0 {
		_ = json.Unmarshal(w.Body.Bytes(), &out)
	}
	return w, out
}

func TestHandleLocalConnectAPIFlow(t *testing.T) {
	r, _ := newLocalConnectTestRouter(t)
	srv := fakeGiteaAPI(t, "pat-secret")

	// 1) 尚未連線
	w, body := doJSON(t, r, http.MethodGet, "/api/v1/local/connection", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	if body["connected"] != false {
		t.Fatalf("expected connected=false, got %v", body)
	}

	// 2) 錯誤 Token → 401 GIT_AUTH_FAILED，且不得出現 Token 原文
	w, body = doJSON(t, r, http.MethodPost, "/api/v1/local/connect", map[string]string{
		"provider": "gitea", "baseUrl": srv.URL, "token": "wrong-token",
	})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d %s", w.Code, w.Body.String())
	}
	if body["code"] != "GIT_AUTH_FAILED" {
		t.Fatalf("unexpected code: %v", body)
	}
	if strings.Contains(w.Body.String(), "wrong-token") {
		t.Fatalf("response must not leak token")
	}

	// 3) 正確 Token → 200，回傳帳號與 repo 清單
	w, body = doJSON(t, r, http.MethodPost, "/api/v1/local/connect", map[string]string{
		"provider": "gitea", "baseUrl": srv.URL, "token": "pat-secret",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", w.Code, w.Body.String())
	}
	if body["connected"] != true {
		t.Fatalf("expected connected=true, got %v", body)
	}
	account, _ := body["account"].(map[string]any)
	if account == nil || account["login"] != "bob" {
		t.Fatalf("unexpected account: %v", body["account"])
	}
	repos, _ := body["repos"].([]any)
	if len(repos) != 1 {
		t.Fatalf("expected 1 repo, got %v", body["repos"])
	}
	if strings.Contains(w.Body.String(), "pat-secret") {
		t.Fatalf("response must not leak token")
	}

	// 4) 狀態端點：已連線且不含 Token
	w, body = doJSON(t, r, http.MethodGet, "/api/v1/local/connection", nil)
	if w.Code != http.StatusOK || body["connected"] != true {
		t.Fatalf("expected connected, got %d %v", w.Code, body)
	}
	if strings.Contains(w.Body.String(), "pat-secret") {
		t.Fatalf("status must not leak token")
	}

	// 5) 中斷連線 → 狀態回到未連線
	w, _ = doJSON(t, r, http.MethodDelete, "/api/v1/local/connection", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("disconnect status: %d %s", w.Code, w.Body.String())
	}
	_, body = doJSON(t, r, http.MethodGet, "/api/v1/local/connection", nil)
	if body["connected"] != false {
		t.Fatalf("expected disconnected after DELETE, got %v", body)
	}
}

func TestHandleLocalConnectRejectsBadInput(t *testing.T) {
	r, _ := newLocalConnectTestRouter(t)

	w, body := doJSON(t, r, http.MethodPost, "/api/v1/local/connect", map[string]string{
		"provider": "gitea", "baseUrl": "https://example.com", "token": "   ",
	})
	if w.Code != http.StatusBadRequest && w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 4xx for empty token, got %d %s", w.Code, w.Body.String())
	}
	_ = body

	w, body = doJSON(t, r, http.MethodPost, "/api/v1/local/connect", map[string]string{
		"provider": "bitbucket", "baseUrl": "https://bitbucket.org", "token": "x",
	})
	if w.Code != http.StatusBadRequest || body["code"] != "UNSUPPORTED_PROVIDER" {
		t.Fatalf("expected UNSUPPORTED_PROVIDER, got %d %v", w.Code, body)
	}

	w, body = doJSON(t, r, http.MethodPost, "/api/v1/local/connect", map[string]string{
		"provider": "gitea", "baseUrl": "https://user:pass@example.com", "token": "x",
	})
	if w.Code != http.StatusBadRequest || body["code"] != "INVALID_BASE_URL" {
		t.Fatalf("expected INVALID_BASE_URL, got %d %v", w.Code, body)
	}

	w, _ = doJSON(t, r, http.MethodPost, "/api/v1/local/connect", "not-an-object")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed body, got %d", w.Code)
	}
}
