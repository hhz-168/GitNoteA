package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/config"
)

// testConfig 建立一份不依賴 cwd／環境變數的最小設定。
func testConfig(t *testing.T, root string) *config.Config {
	t.Helper()
	return &config.Config{
		Server: config.ServerConfig{Host: "127.0.0.1", Port: 0},
		Vault:  config.VaultConfig{Path: filepath.Join(root, "vault"), IgnoreDirs: []string{".obsidian", ".git", ".trash", "attachments"}},
		Index:  config.IndexConfig{DBPath: filepath.Join(root, "data", "index.db")},
		App:    config.AppConfig{DBPath: filepath.Join(root, "data", "app.db")},
		Workspace: config.WorkspaceConfig{
			RootDir:             filepath.Join(root, "data", "users"),
			IdleTTLMinutes:      10,
			MaxRepoSizeMB:       500,
			MaxUserDiskMB:       1024,
			GitTimeoutSeconds:   30,
			MaxConcurrentClones: 1,
		},
		Auth: config.AuthConfig{
			Enabled:       true,
			JWTSecret:     "app-test-jwt-secret",
			TokenTTLHours: 24,
		},
	}
}

func TestRunStandaloneDisablesAuthAndDefaultsVaultUnderDataDir(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(t, root) // Auth.Enabled = true，模擬伺服器設定被帶進桌面模式
	customVault := filepath.Join(root, "chosen-vault")

	instance, err := Run(context.Background(), Options{
		Config:     cfg,
		DataDir:    filepath.Join(root, "appdata"),
		VaultPath:  customVault,
		Standalone: true,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	defer instance.Close(context.Background())

	if instance.Config().Auth.Enabled {
		t.Fatal("standalone mode must disable WebNote auth")
	}
	if got := instance.Config().Vault.Path; got != customVault {
		t.Fatalf("explicit VaultPath must win over data-dir default, got %s", got)
	}

	// 單機模式：未登入即為 local 身分（前端據此直接進工作台）。
	var check struct {
		Authenticated bool   `json:"authenticated"`
		AuthEnabled   bool   `json:"authEnabled"`
		Mode          string `json:"mode"`
		UserID        string `json:"userId"`
	}
	if code := doJSON(t, http.MethodGet, instance.URL()+"/api/v1/auth/check", "", &check); code != http.StatusOK {
		t.Fatalf("auth/check failed: %d", code)
	}
	if !check.Authenticated || check.AuthEnabled || check.Mode != "local" || check.UserID != "local" {
		t.Fatalf("unexpected standalone auth check: %+v", check)
	}
}

func doJSON(t *testing.T, method, url string, body string, out any) int {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if out != nil && res.StatusCode < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s returned non-JSON: %s", method, url, raw)
		}
	}
	return res.StatusCode
}

// D0 驗收：Listen="127.0.0.1:0" 時回報 OS 配發的埠號，服務可用，Close 可重複呼叫。
func TestRunWithDynamicPortAndHandshake(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(t, root)

	var (
		handshakeCalls int
		reportedPort   int
		reportedAddr   string
	)
	instance, err := Run(context.Background(), Options{
		Config:  cfg,
		DataDir: filepath.Join(root, "appdata"),
		Listen:  "127.0.0.1:0",
		OnListening: func(port int, addr string) {
			handshakeCalls++
			reportedPort = port
			reportedAddr = addr
		},
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if handshakeCalls != 1 {
		t.Fatalf("expected exactly one OnListening call, got %d", handshakeCalls)
	}
	if instance.Port == 0 || reportedPort != instance.Port {
		t.Fatalf("expected OS-assigned port, got App.Port=%d reported=%d", instance.Port, reportedPort)
	}
	if reportedAddr != instance.Addr {
		t.Fatalf("addr mismatch: %s vs %s", reportedAddr, instance.Addr)
	}

	// DataDir 覆寫：DB 必須落在 appdata 底下，vault 未指定時也要落在 appdata 底下並自動建立
	// （避免沿用設定檔裡寫死的開發機路徑）。
	for _, p := range []string{
		filepath.Join(root, "appdata", "app.db"),
		filepath.Join(root, "appdata", "index.db"),
		filepath.Join(root, "appdata", "users"),
		filepath.Join(root, "appdata", "token.key"),
		filepath.Join(root, "appdata", "vault"),
	} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatalf("expected %s to exist: %v", p, statErr)
		}
	}
	if got := instance.Config().Vault.Path; got != filepath.Join(root, "appdata", "vault") {
		t.Fatalf("DataDir without VaultPath must default vault under data dir, got %s", got)
	}
	if got := instance.Config().App.DBPath; got != filepath.Join(root, "appdata", "app.db") {
		t.Fatalf("DataDir must override app.db path, got %s", got)
	}

	base := instance.URL()
	if base != fmt.Sprintf("http://127.0.0.1:%d", instance.Port) {
		t.Fatalf("unexpected URL %s", base)
	}

	// 服務真的可用：admin 登入後取得 system/status。
	var login struct {
		Token string `json:"token"`
	}
	if code := doJSON(t, http.MethodPost, base+"/api/v1/auth/login", `{"username":"admin","password":"admin"}`, &login); code != http.StatusOK {
		t.Fatalf("admin login failed: %d", code)
	}
	req, _ := http.NewRequest(http.MethodGet, base+"/api/v1/system/status", nil)
	req.Header.Set("Authorization", "Bearer "+login.Token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("system/status: %d", res.StatusCode)
	}

	// API 未知路徑不可被 SPA fallback 吃掉（WebFS 為 nil 時也一樣）。
	if code := doJSON(t, http.MethodGet, base+"/api/v1/does-not-exist", "", nil); code != http.StatusNotFound {
		t.Fatalf("unknown API path should be 404, got %d", code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := instance.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	// 重複呼叫不可 panic／不可回錯。
	if err := instance.Close(ctx); err != nil {
		t.Fatalf("second Close should be a no-op, got %v", err)
	}

	// 埠號必須釋放。
	client := http.Client{Timeout: 500 * time.Millisecond}
	if _, err := client.Get(base + "/api/v1/auth/providers"); err == nil {
		t.Fatal("server still accepting connections after Close")
	}
}

// ctx 結束時應自動關閉（sidecar 收到 SIGTERM 的情境）。
func TestRunClosesOnContextCancel(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	instance, err := Run(ctx, Options{
		Config:  testConfig(t, root),
		DataDir: filepath.Join(root, "appdata"),
		Listen:  "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	base := instance.URL()

	cancel()
	deadline := time.Now().Add(10 * time.Second)
	client := http.Client{Timeout: 300 * time.Millisecond}
	for time.Now().Before(deadline) {
		if _, reqErr := client.Get(base + "/api/v1/auth/providers"); reqErr != nil {
			return // 已停止
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("server did not shut down after context cancellation")
}

// 設定錯誤必須回傳錯誤而不是 os.Exit（可嵌入的前提）。
func TestRunReportsConfigErrors(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(t, root)
	cfg.Auth.Providers = []config.OAuthProviderConfig{{ID: "gh", Type: "github"}}
	cfg.Auth.TokenEncryptionKey = "" // 有 provider 卻沒有金鑰

	// 傳統伺服器模式（沒有 DataDir）：仍必須由環境變數／設定檔明確提供金鑰。
	if _, err := Run(context.Background(), Options{Config: cfg, Listen: "127.0.0.1:0"}); err == nil {
		t.Fatal("expected error when providers are configured without token_encryption_key")
	} else if !strings.Contains(err.Error(), "token_encryption_key") {
		t.Fatalf("unexpected error message: %v", err)
	}

	// 桌面／嵌入模式（有 DataDir）：金鑰由 App 自動產生保管，錯誤不應再是「缺金鑰」。
	if _, err := Run(context.Background(), Options{
		Config:  cfg,
		DataDir: filepath.Join(root, "appdata"),
		Listen:  "127.0.0.1:0",
	}); err == nil {
		t.Fatal("expected provider bootstrap error for incomplete provider config")
	} else if strings.Contains(err.Error(), "token_encryption_key") {
		t.Fatalf("desktop mode must auto-generate the token encryption key, got: %v", err)
	}

	// 埠號被佔用時也要回錯誤。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot allocate a port: %v", err)
	}
	defer ln.Close()
	if _, err := Run(context.Background(), Options{
		Config:  testConfig(t, t.TempDir()),
		DataDir: filepath.Join(t.TempDir(), "appdata"),
		Listen:  ln.Addr().String(),
	}); err == nil {
		t.Fatal("expected error when the port is already in use")
	}
}
