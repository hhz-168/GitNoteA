package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadFromFileOAuthProvidersAndAllowRules(t *testing.T) {
	t.Setenv("WEBNOTE_TEST_TOKEN_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

	yamlContent := `
auth:
  enabled: true
  password_login_enabled: false
  public_base_url: "https://note.company.com/"
  token_encryption_key: "${WEBNOTE_TEST_TOKEN_KEY}"
  providers:
    - id: company-gitea
      type: gitea
      name: "公司 Gitea"
      base_url: "http://gitea.internal:3000"
      client_id: "gitea-cid"
      client_secret: "gitea-sec"
      allow: any
    - id: github
      type: github
      name: "GitHub"
      client_id: "gh-cid"
      client_secret: "gh-sec"
      allow:
        users: ["Alice", "bob"]
`
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadFromFile(cfgPath)
	if err != nil {
		t.Fatalf("LoadFromFile failed: %v", err)
	}
	if cfg.Auth.IsPasswordLoginEnabled() {
		t.Fatal("expected password_login_enabled=false")
	}
	if cfg.Auth.PublicBaseURL != "https://note.company.com" {
		t.Fatalf("unexpected public_base_url: %q", cfg.Auth.PublicBaseURL)
	}
	if cfg.Auth.TokenEncryptionKey != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Fatalf("expected expanded token_encryption_key, got %q", cfg.Auth.TokenEncryptionKey)
	}
	if len(cfg.Auth.Providers) != 2 {
		t.Fatalf("expected 2 providers, got %d", len(cfg.Auth.Providers))
	}

	gitea := cfg.Auth.Providers[0]
	if !gitea.Allow.Any || !gitea.Allow.IsAllowed("anyone", "123") {
		t.Fatal("expected gitea allow: any to permit any user")
	}

	gh := cfg.Auth.Providers[1]
	if gh.BaseURL != "https://github.com" {
		t.Fatalf("expected default github base_url, got %q", gh.BaseURL)
	}
	if gh.Allow.Any || !gh.Allow.IsAllowed("alice", "1") || gh.Allow.IsAllowed("eve", "2") {
		t.Fatalf("unexpected github whitelist behavior: %+v", gh.Allow)
	}
}

func TestLoadFromFileAllowsGitHubDotComAllowAny(t *testing.T) {
	yamlContent := `
auth:
  token_encryption_key: "super-secret-passphrase-123456"
  providers:
    - id: github
      type: github
      client_id: "cid"
      client_secret: "sec"
      allow: any
`
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromFile(cfgPath)
	if err != nil {
		t.Fatalf("expected github.com with allow: any to succeed, got: %v", err)
	}
	gh := cfg.Auth.Providers[0]
	if !gh.Allow.Any || !gh.Allow.IsAllowed("anyone", "1") {
		t.Fatalf("expected github allow: any to permit any user: %+v", gh.Allow)
	}
}

func TestLoadFromFileAllowsGitHubUsersWhitelist(t *testing.T) {
	yamlContent := `
auth:
  token_encryption_key: "super-secret-passphrase-123456"
  providers:
    - id: github
      type: github
      client_id: "cid"
      client_secret: "sec"
      allow:
        users: ["alice", "bob"]
`
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromFile(cfgPath)
	if err != nil {
		t.Fatalf("expected github users whitelist to succeed, got: %v", err)
	}
	gh := cfg.Auth.Providers[0]
	if gh.Allow.Any || !gh.Allow.IsAllowed("alice", "1") || gh.Allow.IsAllowed("eve", "2") {
		t.Fatalf("unexpected github whitelist behavior: %+v", gh.Allow)
	}
}

func TestExpandBraceEnvPreservesBcryptHash(t *testing.T) {
	bcryptHash := "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"
	if got := expandBraceEnv(bcryptHash); got != bcryptHash {
		t.Fatalf("bcrypt hash corrupted: got %q", got)
	}
}
