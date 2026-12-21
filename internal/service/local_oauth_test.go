package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitprovider"
)

// 單機 OAuth：授權完成後應以固定 "local" 身分保存可刷新的連線，
// 且 exchange 使用的 redirect_uri 必須是固定回呼服務路徑（非 web 的 /auth/oauth）。
func TestCompleteLocalOAuthStoresRefreshableLocalConnection(t *testing.T) {
	var gotRedirectURI atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			_ = r.ParseForm()
			gotRedirectURI.Store(r.Form.Get("redirect_uri"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-local",
				"refresh_token": "ref-local",
				"expires_in":    3600,
			})
		case "/api/v4/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       202,
				"username": "localuser",
				"name":     "Local User",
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
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID:           "self-gl",
		Type:         "gitlab",
		Name:         "Self GitLab",
		BaseURL:      srv.URL,
		InternalURL:  srv.URL,
		ClientID:     "cid",
		ClientSecret: "csec",
		Allow:        config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatal(err)
	}

	auth := NewMultiAuthService(config.Config{
		Auth: config.AuthConfig{JWTSecret: "unit-test-jwt-secret"},
	}, db, cipher, reg)

	authURL, cookieVal, err := auth.BeginLocalOAuth("self-gl", "http://127.0.0.1:53682")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	wantRedirect := "http://127.0.0.1:53682/api/v1/local/oauth/self-gl/callback"
	if got := u.Query().Get("redirect_uri"); got != wantRedirect {
		t.Fatalf("authorize redirect_uri = %q, want %q", got, wantRedirect)
	}
	state := u.Query().Get("state")

	if _, err := auth.CompleteLocalOAuth(context.Background(), "local", "self-gl", "code", "tampered", cookieVal, "http://127.0.0.1:53682"); err == nil {
		t.Fatal("expected state validation failure")
	}

	res, err := auth.CompleteLocalOAuth(context.Background(), "local", "self-gl", "code", state, cookieVal, "http://127.0.0.1:53682")
	if err != nil {
		t.Fatalf("CompleteLocalOAuth failed: %v", err)
	}
	if got, _ := gotRedirectURI.Load().(string); got != wantRedirect {
		t.Fatalf("exchange redirect_uri = %q, want %q", got, wantRedirect)
	}
	if res.Conn.ProviderID != "self-gl" || res.Conn.EncRefreshToken == "" || res.Conn.TokenExpiresAt == 0 {
		t.Fatalf("unexpected connection: provider=%q refreshSet=%v exp=%d",
			res.Conn.ProviderID, res.Conn.EncRefreshToken != "", res.Conn.TokenExpiresAt)
	}

	conn, remoteUser, ok := auth.LocalConnectionStatus("local")
	if !ok || conn == nil || remoteUser == nil || remoteUser.Login != "localuser" {
		t.Fatalf("LocalConnectionStatus = ok:%v user:%v", ok, remoteUser)
	}

	if err := auth.WithAccessToken(context.Background(), "local", func(token string, _ appdb.Connection, prov gitprovider.Provider) error {
		if token != "tok-local" || prov.ID() != "self-gl" {
			t.Fatalf("WithAccessToken token=%q provider=%q", token, prov.ID())
		}
		return nil
	}); err != nil {
		t.Fatalf("WithAccessToken failed: %v", err)
	}
}
