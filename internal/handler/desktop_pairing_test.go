package handler

import (
	"context"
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
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/service"
)

func TestValidPairCode(t *testing.T) {
	cases := []struct {
		code string
		want bool
	}{
		{strings.Repeat("a", 43), true},
		{strings.Repeat("A1_-", 8), true}, // 32 chars
		{strings.Repeat("a", 31), false},
		{strings.Repeat("a", 129), false},
		{"has space in the code but long enough to pass length check", false},
	}
	for _, c := range cases {
		if got := validPairCode(c.code); got != c.want {
			t.Fatalf("validPairCode(%q) = %v, want %v", c.code, got, c.want)
		}
	}
}

func TestDesktopPairStoreSingleUseAndExpiry(t *testing.T) {
	s := newDesktopPairStore(60 * time.Millisecond)
	code := strings.Repeat("k", 43)

	if _, ok := s.take(code); ok {
		t.Fatalf("empty store must not return an entry")
	}

	s.put(code, desktopPairEntry{Token: "tok-1", ProviderType: "github"})
	entry, ok := s.take(code)
	if !ok || entry.Token != "tok-1" || entry.ProviderType != "github" {
		t.Fatalf("take after put = %+v, ok=%v", entry, ok)
	}
	if _, ok := s.take(code); ok {
		t.Fatalf("pair code must be single-use")
	}

	s.put(code, desktopPairEntry{Token: "tok-2"})
	time.Sleep(80 * time.Millisecond)
	if _, ok := s.take(code); ok {
		t.Fatalf("expired pair code must not be returned")
	}
}

func TestRequireDesktopRejectsNonStandalone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &APIHandler{}
	r := gin.New()
	r.GET("/desktop-only", h.requireDesktop, func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/desktop-only", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for web mode, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "DESKTOP_ONLY") {
		t.Fatalf("expected DESKTOP_ONLY code, got %s", w.Body.String())
	}
}

// OAuth 登入建立的 connection 可能沒有 base_url（舊資料）；配對時應退回 provider 設定，
// 否則裝置端拿到空網址會報「Git 平台網址不合法」。
func TestDesktopPairAuthorizeFallsBackToProviderBaseURL(t *testing.T) {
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
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "gitea-self", Type: "gitea", Name: "Gitea",
		BaseURL: "http://192.168.8.8:30009", ClientID: "cid", ClientSecret: "csec",
		Allow: config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	authSvc := service.NewMultiAuthService(config.Config{Auth: config.AuthConfig{Enabled: false}}, db, cipher, reg)
	encTok, err := cipher.Encrypt("tok-1")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if _, _, err := db.UpsertLocalConnection(appdb.LocalConnectionParams{
		UserID: "local", ProviderID: "gitea-self", ProviderType: "gitea",
		Host: "192.168.8.8:30009", BaseURL: "", RemoteUserID: "7", Login: "houzin",
		EncAccessToken: encTok,
	}); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	h := &APIHandler{authSvc: authSvc, appDB: db, pairStore: newDesktopPairStore(time.Minute)}
	r := gin.New()
	r.POST("/authorize", func(c *gin.Context) {
		c.Set("userID", "local")
		h.handleDesktopPairAuthorize(c)
	})
	code := strings.Repeat("a", 43)
	raw, _ := json.Marshal(map[string]string{"code": code})
	req := httptest.NewRequest(http.MethodPost, "/authorize", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("authorize status: %d %s", w.Code, w.Body.String())
	}
	entry, ok := h.pairStore.take(code)
	if !ok {
		t.Fatalf("expected pair entry")
	}
	if entry.BaseURL != "http://192.168.8.8:30009" || entry.ProviderType != "gitea" {
		t.Fatalf("unexpected pair entry: %+v", entry)
	}

	// 官方平台未帶網址時，裝置端用平台預設網址建構連線
	res, err := authSvc.ConnectLocalFromServiceToken(context.Background(), "gh-user", service.LocalServiceTokenRequest{
		ProviderType: "github", Login: "alice", Token: "gh-token",
	})
	if err != nil {
		t.Fatalf("ConnectLocalFromServiceToken: %v", err)
	}
	if res.Conn.BaseURL != "https://github.com" {
		t.Fatalf("expected default github base URL, got %q", res.Conn.BaseURL)
	}
}
