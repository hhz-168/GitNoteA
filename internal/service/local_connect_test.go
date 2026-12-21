package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitprovider"
)

// fakeGitea 回傳一個最小可用的 Gitea API（只實作 PAT 直連會用到的兩個端點）。
// wantTokens 為空表示任何 Authorization 都接受；可傳多組以模擬 Token 輪替。
func fakeGitea(t *testing.T, wantTokens ...string) *httptest.Server {
	t.Helper()
	authOK := func(r *http.Request) bool {
		if len(wantTokens) == 0 {
			return true
		}
		auth := r.Header.Get("Authorization")
		for _, tok := range wantTokens {
			if auth == "Bearer "+tok {
				return true
			}
		}
		return false
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authOK(r) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"token is required"}`))
			return
		}
		switch r.URL.Path {
		case "/api/v1/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         7,
				"login":      "bob",
				"full_name":  "Bob Lin",
				"email":      "bob@example.com",
				"avatar_url": "https://example.com/bob.png",
			})
		case "/api/v1/user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":             11,
					"full_name":      "bob/notes",
					"name":           "notes",
					"private":        true,
					"clone_url":      srv.URL + "/bob/notes.git",
					"default_branch": "main",
					"permissions":    map[string]bool{"push": true},
				},
				{
					"id":          12,
					"full_name":   "bob/readonly",
					"name":        "readonly",
					"private":     false,
					"permissions": map[string]bool{"push": false},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newLocalConnectTestAuth(t *testing.T) (*AuthService, *appdb.DB, *crypto.TokenCipher) {
	t.Helper()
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
	return NewMultiAuthService(cfg, db, cipher, reg), db, cipher
}

func TestConnectLocalPATPersistsEncryptedToken(t *testing.T) {
	authSvc, db, cipher := newLocalConnectTestAuth(t)
	srv := fakeGitea(t, "pat-secret")

	res, err := authSvc.ConnectLocalPAT(context.Background(), "local", LocalConnectRequest{
		ProviderType: "gitea",
		BaseURL:      srv.URL,
		Token:        "pat-secret",
	})
	if err != nil {
		t.Fatalf("ConnectLocalPAT: %v", err)
	}
	if res.User.ID != "local" {
		t.Fatalf("expected local user, got %q", res.User.ID)
	}
	if res.Conn.Login != "bob" || res.Conn.RemoteUserID != "7" {
		t.Fatalf("unexpected connection: %+v", res.Conn)
	}
	if res.Conn.BaseURL != srv.URL {
		t.Fatalf("base url not persisted: %q", res.Conn.BaseURL)
	}
	if !gitprovider.IsPATProviderID(res.Conn.ProviderID) {
		t.Fatalf("expected PAT provider id, got %q", res.Conn.ProviderID)
	}
	if res.Conn.EncAccessToken == "" || res.Conn.EncAccessToken == "pat-secret" {
		t.Fatalf("token must be stored encrypted, got %q", res.Conn.EncAccessToken)
	}
	plain, err := cipher.Decrypt(res.Conn.EncAccessToken)
	if err != nil || plain != "pat-secret" {
		t.Fatalf("decrypt failed: %v (%q)", err, plain)
	}

	// 重新從資料庫讀出也必須是密文
	stored, err := db.GetConnectionByUserID("local")
	if err != nil {
		t.Fatalf("GetConnectionByUserID: %v", err)
	}
	if stored.EncAccessToken != res.Conn.EncAccessToken || strings.Contains(stored.EncAccessToken, "pat-secret") {
		t.Fatalf("database must not contain plaintext token")
	}
	if stored.BaseURL != srv.URL {
		t.Fatalf("base_url roundtrip failed: %q", stored.BaseURL)
	}
}

func TestConnectLocalPATRejectsBadToken(t *testing.T) {
	authSvc, db, _ := newLocalConnectTestAuth(t)
	srv := fakeGitea(t, "good-token")

	_, err := authSvc.ConnectLocalPAT(context.Background(), "local", LocalConnectRequest{
		ProviderType: "gitea",
		BaseURL:      srv.URL,
		Token:        "bad-token",
	})
	if !errors.Is(err, ErrLocalConnectAuthFailed) {
		t.Fatalf("expected ErrLocalConnectAuthFailed, got %v", err)
	}
	if strings.Contains(err.Error(), "bad-token") {
		t.Fatalf("error must not leak token: %v", err)
	}
	if _, err := db.GetConnectionByUserID("local"); !errors.Is(err, appdb.ErrNotFound) {
		t.Fatalf("failed connect must not persist a connection, got %v", err)
	}
}

func TestConnectLocalPATValidatesInput(t *testing.T) {
	authSvc, _, _ := newLocalConnectTestAuth(t)

	cases := []struct {
		name string
		req  LocalConnectRequest
		want error
	}{
		{"unsupported type", LocalConnectRequest{ProviderType: "bitbucket", BaseURL: "https://bitbucket.org", Token: "x"}, ErrLocalConnectUnsupported},
		{"bad url", LocalConnectRequest{ProviderType: "gitea", BaseURL: "ftp://example.com", Token: "x"}, ErrLocalConnectInvalidURL},
		{"empty token", LocalConnectRequest{ProviderType: "gitea", BaseURL: "https://example.com", Token: "  "}, ErrLocalConnectAuthFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := authSvc.ConnectLocalPAT(context.Background(), "local", tc.req); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}

func TestReconnectLocalPATUpdatesSameConnection(t *testing.T) {
	authSvc, db, cipher := newLocalConnectTestAuth(t)
	srv := fakeGitea(t, "token-1", "token-2")

	first, err := authSvc.ConnectLocalPAT(context.Background(), "local", LocalConnectRequest{
		ProviderType: "gitea", BaseURL: srv.URL, Token: "token-1",
	})
	if err != nil {
		t.Fatalf("first connect: %v", err)
	}

	// 同一平台、同一主機、同一遠端帳號，換一組 token → 應更新同一筆，而不是新增
	second, err := authSvc.ConnectLocalPAT(context.Background(), "local", LocalConnectRequest{
		ProviderType: "gitea", BaseURL: srv.URL, Token: "token-2",
	})
	if err != nil {
		t.Fatalf("second connect: %v", err)
	}
	if first.Conn.ID != second.Conn.ID {
		t.Fatalf("expected same connection row, got %q vs %q", first.Conn.ID, second.Conn.ID)
	}
	plain, err := cipher.Decrypt(second.Conn.EncAccessToken)
	if err != nil || plain != "token-2" {
		t.Fatalf("token not rotated: %v (%q)", err, plain)
	}
	if second.Conn.BaseURL != srv.URL {
		t.Fatalf("base url not updated: %q", second.Conn.BaseURL)
	}
	stored, err := db.GetConnectionByUserID("local")
	if err != nil {
		t.Fatalf("GetConnectionByUserID: %v", err)
	}
	if stored.ID != first.Conn.ID {
		t.Fatalf("expected the single local connection to be updated in place, got %q", stored.ID)
	}
}

func TestLocalConnectStatusAndListRepos(t *testing.T) {
	authSvc, _, _ := newLocalConnectTestAuth(t)
	srv := fakeGitea(t, "pat-secret")

	if _, _, ok := authSvc.LocalConnectionStatus("local"); ok {
		t.Fatalf("expected no connection before connect")
	}

	if _, err := authSvc.ConnectLocalPAT(context.Background(), "local", LocalConnectRequest{
		ProviderType: "gitea", BaseURL: srv.URL, Token: "pat-secret",
	}); err != nil {
		t.Fatalf("connect: %v", err)
	}

	conn, ru, ok := authSvc.LocalConnectionStatus("local")
	if !ok || conn == nil || ru == nil {
		t.Fatalf("expected connection status")
	}
	if ru.Login != "bob" || conn.EncAccessToken == "" {
		t.Fatalf("unexpected status: %+v %+v", conn, ru)
	}

	repos, err := authSvc.ListLocalConnectRepos(context.Background(), "local")
	if err != nil {
		t.Fatalf("ListLocalConnectRepos: %v", err)
	}
	if len(repos) != 1 || repos[0].FullName != "bob/notes" {
		t.Fatalf("unexpected repos: %+v", repos)
	}

	// WithAccessToken 必須能把 PAT 連線解析成 provider（OAuth registry 是空的）
	var seenUser string
	err = authSvc.WithAccessToken(context.Background(), "local", func(tok string, _ appdb.Connection, prov gitprovider.Provider) error {
		u, uErr := prov.GetUser(context.Background(), tok)
		if uErr != nil {
			return uErr
		}
		seenUser = u.Login
		return nil
	})
	if err != nil {
		t.Fatalf("WithAccessToken: %v", err)
	}
	if seenUser != "bob" {
		t.Fatalf("expected bob, got %q", seenUser)
	}
}

func TestDisconnectLocalClearsToken(t *testing.T) {
	authSvc, db, _ := newLocalConnectTestAuth(t)
	srv := fakeGitea(t, "pat-secret")

	if _, err := authSvc.ConnectLocalPAT(context.Background(), "local", LocalConnectRequest{
		ProviderType: "gitea", BaseURL: srv.URL, Token: "pat-secret",
	}); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := authSvc.DisconnectLocal("local"); err != nil {
		t.Fatalf("DisconnectLocal: %v", err)
	}

	conn, err := db.GetConnectionByUserID("local")
	if err != nil {
		t.Fatalf("connection row must remain after disconnect: %v", err)
	}
	if conn.EncAccessToken != "" {
		t.Fatalf("token must be cleared")
	}
	err = authSvc.WithAccessToken(context.Background(), "local", func(string, appdb.Connection, gitprovider.Provider) error { return nil })
	if !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("expected ErrReauthRequired after disconnect, got %v", err)
	}
	if _, _, ok := authSvc.LocalConnectionStatus("local"); ok {
		t.Fatalf("connection must be reported as disconnected after token clear")
	}
}

func TestMultipleLocalConnectionsSwitchAndRevoke(t *testing.T) {
	authSvc, db, _ := newLocalConnectTestAuth(t)
	srvA := fakeGitea(t, "tok-a")
	srvB := fakeGitea(t, "tok-b")

	first, err := authSvc.ConnectLocalPAT(context.Background(), "local", LocalConnectRequest{
		ProviderType: "gitea", BaseURL: srvA.URL, Token: "tok-a",
	})
	if err != nil {
		t.Fatalf("connect A: %v", err)
	}
	// 同一遠端帳號、不同主機 → 視為兩個已登錄帳號
	second, err := authSvc.ConnectLocalPAT(context.Background(), "local", LocalConnectRequest{
		ProviderType: "gitea", BaseURL: srvB.URL, Token: "tok-b",
	})
	if err != nil {
		t.Fatalf("connect B: %v", err)
	}
	if first.Conn.ID == second.Conn.ID {
		t.Fatalf("different hosts must create separate connections")
	}

	conns, err := db.ListConnectionsByUserID("local")
	if err != nil || len(conns) != 2 {
		t.Fatalf("expected 2 connections, got %d (%v)", len(conns), err)
	}
	for _, c := range conns {
		if c.ID == second.Conn.ID && !c.IsActive {
			t.Fatalf("latest connect must become active")
		}
	}
	items, err := authSvc.ListGitConnections("local")
	if err != nil || len(items) != 2 {
		t.Fatalf("expected 2 listed connections, got %d (%v)", len(items), err)
	}

	// 切換回第一個帳號
	if err := db.SetActiveConnection("local", first.Conn.ID); err != nil {
		t.Fatalf("activate A: %v", err)
	}
	active, err := db.GetConnectionByUserID("local")
	if err != nil || active.ID != first.Conn.ID {
		t.Fatalf("active connection should be A, got %q (%v)", active.ID, err)
	}

	// 撤銷第二個帳號的授權 → 從清單消失，但連線列與工作區仍保留
	if err := db.ClearConnectionTokensByID("local", second.Conn.ID); err != nil {
		t.Fatalf("revoke B: %v", err)
	}
	items, err = authSvc.ListGitConnections("local")
	if err != nil || len(items) != 1 || items[0].ID != first.Conn.ID {
		t.Fatalf("revoked connection must be hidden, got %+v (%v)", items, err)
	}
	if _, err := db.GetConnectionByID("local", second.Conn.ID); err != nil {
		t.Fatalf("revoked connection row must remain for workspaces: %v", err)
	}
}

func TestServicePairDevicesPerConnection(t *testing.T) {
	authSvc, _, _ := newLocalConnectTestAuth(t)

	if err := authSvc.SaveServicePairDevice("conn-1", "https://note.example.com/", "tok-1", "alice", "github", "https://github.com/"); err != nil {
		t.Fatalf("save conn-1: %v", err)
	}
	if err := authSvc.SaveServicePairDevice("conn-2", "https://note.example.com", "tok-2", "bob", "gitlab", "https://gitlab.com"); err != nil {
		t.Fatalf("save conn-2: %v", err)
	}
	// 同一連線再次配對（例如換帳號重登）應覆寫原紀錄，不新增一筆。
	if err := authSvc.SaveServicePairDevice("conn-1", "https://note.example.com", "tok-1b", "alice2", "github", "https://github.com"); err != nil {
		t.Fatalf("re-save conn-1: %v", err)
	}
	devices := authSvc.loadServicePairDevices()
	if len(devices) != 2 {
		t.Fatalf("expected 2 devices, got %d: %+v", len(devices), devices)
	}
	dev, ok := servicePairDeviceForConn(devices, "https://note.example.com", appdb.Connection{
		ID: "conn-1", Login: "alice2", ProviderType: "github", BaseURL: "https://github.com",
	})
	if !ok || dev.DeviceToken != "tok-1b" {
		t.Fatalf("conn-1 device = %+v ok=%v, want tok-1b", dev, ok)
	}

	// 清除單一連線不影響其他平台連線。
	authSvc.ClearServicePairDeviceByConnection("conn-1")
	devices = authSvc.loadServicePairDevices()
	if len(devices) != 1 || devices[0].ConnID != "conn-2" {
		t.Fatalf("after clearing conn-1, got %+v", devices)
	}

	// 舊版沒有 ConnID 的資料仍可用帳號欄位比對。
	if _, ok := servicePairDeviceForConn([]servicePairDevice{{
		ServiceURL: "https://note.example.com", DeviceToken: "legacy", Login: "bob", ProviderType: "gitlab", BaseURL: "https://gitlab.com",
	}}, "https://note.example.com", appdb.Connection{
		ID: "conn-2", Login: "bob", ProviderType: "gitlab", BaseURL: "https://gitlab.com/",
	}); !ok {
		t.Fatalf("legacy device should match by account fields")
	}
}
