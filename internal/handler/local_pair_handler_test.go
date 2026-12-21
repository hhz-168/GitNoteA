package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

func newLocalPairTestRouter(t *testing.T) (*gin.Engine, *service.AuthService) {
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
	cfg := config.Config{Auth: config.AuthConfig{Enabled: false}}
	authSvc := service.NewMultiAuthService(cfg, db, cipher, reg)
	wsMgr := service.NewWorkspaceManager(cfg, db, authSvc, gitops.NewClient("", 10*time.Second), func(string, string, string) {})

	r := gin.New()
	(&APIHandler{authSvc: authSvc, appDB: db, wsMgr: wsMgr}).RegisterRoutes(r)
	return r, authSvc
}

func TestHandleLocalPairServiceFlow(t *testing.T) {
	r, authSvc := newLocalPairTestRouter(t)

	// 1) 未額外設定時，預設即使用內建 GitNoteA 服務網址（桌面 UI 不再要求填寫 service 網址）
	w, body := doJSON(t, r, http.MethodPost, "/api/v1/local/pair/start", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("default service start: %d %v", w.Code, body)
	}
	defaultPairURL, _ := body["pairUrl"].(string)
	if !strings.HasPrefix(defaultPairURL, config.DefaultServiceURL+"/desktop/pair#code=") {
		t.Fatalf("expected default service pair url, got %q", defaultPairURL)
	}

	var ready atomic.Bool
	var refreshCalled atomic.Bool
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/v1/desktop/pair/refresh" {
			if req.Header.Get("Authorization") != "Bearer device-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			refreshCalled.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":     "refreshed-token",
				"expiresAt": time.Now().Add(time.Hour).Unix(),
			})
			return
		}
		if !strings.HasPrefix(req.URL.Path, "/api/v1/desktop/pair/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !ready.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":      "ready",
			"token":       "paired-token",
			"deviceToken": "device-secret",
			// 剩餘時間小於 60 秒 → 下一次 WithAccessToken 會先觸發刷新（驗證經 service 換新 Token）
			"expiresAt": time.Now().Add(30 * time.Second).Unix(),
			"provider": map[string]any{
				"id": "gitea-self", "type": "gitea", "baseUrl": "https://git.example.com",
			},
			"account": map[string]any{
				"login": "bob", "displayName": "Bob Lin",
				"providerType": "gitea", "baseUrl": "https://git.example.com",
			},
		})
	}))
	defer svc.Close()

	if _, err := authSvc.UpdateServiceConfig(svc.URL, true); err != nil {
		t.Fatalf("configure service: %v", err)
	}

	// 2) 啟動配對：回傳配對碼與 service 授權頁網址
	w, body = doJSON(t, r, http.MethodPost, "/api/v1/local/pair/start", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("start status: %d %s", w.Code, w.Body.String())
	}
	code, _ := body["code"].(string)
	pairURL, _ := body["pairUrl"].(string)
	if code == "" || pairURL != svc.URL+"/desktop/pair#code="+code {
		t.Fatalf("unexpected start payload: %v", body)
	}

	// 3) service 尚未允許 → pending
	_, body = doJSON(t, r, http.MethodGet, "/api/v1/local/pair/"+code, nil)
	if body["status"] != "pending" {
		t.Fatalf("expected pending, got %v", body)
	}

	// 4) service 允許後取回 Token → ready，存成本機連線，且回應不得含 Token 原文
	ready.Store(true)
	w, body = doJSON(t, r, http.MethodGet, "/api/v1/local/pair/"+code, nil)
	if w.Code != http.StatusOK || body["status"] != "ready" {
		t.Fatalf("expected ready, got %d %v", w.Code, body)
	}
	if strings.Contains(w.Body.String(), "paired-token") {
		t.Fatalf("poll response must not leak token")
	}
	account, _ := body["account"].(map[string]any)
	if account == nil || account["login"] != "bob" || account["providerType"] != "gitea" {
		t.Fatalf("unexpected account: %v", body["account"])
	}

	w, body = doJSON(t, r, http.MethodGet, "/api/v1/local/connection", nil)
	if w.Code != http.StatusOK || body["connected"] != true {
		t.Fatalf("expected connected, got %d %v", w.Code, body)
	}
	if strings.Contains(w.Body.String(), "paired-token") {
		t.Fatalf("status endpoint must not leak token")
	}

	// 4b) Token 將到期 → WithAccessToken 以配對裝置憑證向 service 換新 Token
	gotToken := ""
	err := authSvc.WithAccessToken(context.Background(), "local", func(token string, _ appdb.Connection, _ gitprovider.Provider) error {
		gotToken = token
		return nil
	})
	if err != nil {
		t.Fatalf("WithAccessToken refresh via service: %v", err)
	}
	if !refreshCalled.Load() || gotToken != "refreshed-token" {
		t.Fatalf("expected refresh via service, called=%v token=%q", refreshCalled.Load(), gotToken)
	}

	// 5) 配對碼只用一次：再次輪詢 → expired
	_, body = doJSON(t, r, http.MethodGet, "/api/v1/local/pair/"+code, nil)
	if body["status"] != "expired" {
		t.Fatalf("expected expired on reuse, got %v", body)
	}

	// 6) 未知配對碼 → expired
	_, body = doJSON(t, r, http.MethodGet, "/api/v1/local/pair/not-a-real-code", nil)
	if body["status"] != "expired" {
		t.Fatalf("expected expired for unknown code, got %v", body)
	}
}

func TestHandleDesktopPairRefresh(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatalf("open appdb: %v", err)
	}
	defer func() { _ = db.Close() }()
	cipher, err := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	reg, err := gitprovider.NewRegistry(nil)
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	cfg := config.Config{Auth: config.AuthConfig{Enabled: false}}
	authSvc := service.NewMultiAuthService(cfg, db, cipher, reg)
	if _, err := authSvc.ConnectLocalFromServiceToken(context.Background(), "local", service.LocalServiceTokenRequest{
		ProviderType: "gitea", BaseURL: "https://git.example.com", Login: "bob",
		Token: "tok-1", ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	sum := sha256.Sum256([]byte("dev-token"))
	if err := db.UpsertDesktopPairDevice(hex.EncodeToString(sum[:]), "local"); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	r := gin.New()
	(&APIHandler{authSvc: authSvc, appDB: db}).RegisterRoutes(r)

	// 無效裝置憑證 → 401
	w, body := doJSON(t, r, http.MethodPost, "/api/v1/desktop/pair/refresh", map[string]string{"deviceToken": "wrong"})
	if w.Code != http.StatusUnauthorized || body["code"] != "INVALID_DEVICE_TOKEN" {
		t.Fatalf("expected INVALID_DEVICE_TOKEN, got %d %v", w.Code, body)
	}

	// 有效裝置憑證（body 或 Bearer 皆可）→ 回傳目前有效 Token
	req := httptest.NewRequest(http.MethodPost, "/api/v1/desktop/pair/refresh", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer dev-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status: %d %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["token"] != "tok-1" {
		t.Fatalf("unexpected refresh payload: %v", out)
	}
}

func TestHandleLocalPairUpstreamFailure(t *testing.T) {
	r, authSvc := newLocalPairTestRouter(t)
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer svc.Close()
	if _, err := authSvc.UpdateServiceConfig(svc.URL, true); err != nil {
		t.Fatalf("configure service: %v", err)
	}

	_, body := doJSON(t, r, http.MethodPost, "/api/v1/local/pair/start", nil)
	code, _ := body["code"].(string)
	if code == "" {
		t.Fatalf("start failed: %v", body)
	}
	_, body = doJSON(t, r, http.MethodGet, "/api/v1/local/pair/"+code, nil)
	if body["status"] != "error" || body["code"] != "PAIR_UPSTREAM_FAILED" {
		t.Fatalf("expected upstream error, got %v", body)
	}
}
