package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/pkg/ftsindex"
)

// 桌面版的「更換筆記庫資料夾」：切換後索引要指向新資料夾的內容，
// 舊資料夾的筆記不可殘留在搜尋結果裡。
func TestSwitchLocalVaultRebuildsIndex(t *testing.T) {
	tmp := t.TempDir()
	first := filepath.Join(tmp, "vault-a")
	second := filepath.Join(tmp, "vault-b")
	for _, dir := range []string{first, second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeNote(t, filepath.Join(first, "alpha.md"), "# Alpha\n\nonly in vault A")
	writeNote(t, filepath.Join(second, "beta.md"), "# Beta\n\nonly in vault B")

	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cipher, err := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: filepath.Join(tmp, "users"), IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:       config.VaultConfig{Path: first, IgnoreDirs: []string{".git", ".trash"}},
		Index:       config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		Auth:        config.AuthConfig{Enabled: false}, // 桌面單機模式
		PrivateZone: config.PrivateZoneConfig{Enabled: false, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, nil)
	mgr := NewWorkspaceManager(cfg, db, auth, gitops.NewClient("", 10*time.Second), nil)
	defer mgr.Close()

	ctx := context.Background()
	if err := mgr.initLocalWorkspace(ctx); err != nil {
		t.Fatalf("init local workspace: %v", err)
	}

	vault, _, release, err := mgr.AcquireVault(ctx, "local")
	if err != nil {
		t.Fatalf("acquire before switch: %v", err)
	}
	page, err := vault.ListNotes(ftsindex.ListFilter{Limit: 50}, false)
	if err != nil {
		release()
		t.Fatalf("list before switch: %v", err)
	}
	release()
	if page.Total == 0 || len(page.Items) == 0 {
		t.Fatalf("expected vault A notes indexed, got total=%d", page.Total)
	}

	// 切換到 vault B
	effective, err := mgr.SwitchLocalVault(ctx, second)
	if err != nil {
		t.Fatalf("switch vault: %v", err)
	}
	if !samePath(effective, second) {
		t.Fatalf("unexpected effective path: %s", effective)
	}
	if !samePath(mgr.LocalVaultPath(), second) {
		t.Fatalf("LocalVaultPath not updated: %s", mgr.LocalVaultPath())
	}

	vault, _, release, err = mgr.AcquireVault(ctx, "local")
	if err != nil {
		t.Fatalf("acquire after switch: %v", err)
	}
	defer release()
	if !sameLocalPath(vault.RootPath(), second) {
		t.Fatalf("vault root not switched: %s", vault.RootPath())
	}
	page, err = vault.ListNotes(ftsindex.ListFilter{Limit: 50}, false)
	if err != nil {
		t.Fatalf("list after switch: %v", err)
	}
	// 整包搬：舊 vault A 的 alpha.md 會一起搬到 B，因此 B 含 alpha + beta 共 2 篇。
	if page.Total != 2 {
		t.Fatalf("expected 2 notes after whole-vault move (alpha+beta), got total=%d notes=%+v", page.Total, page.Items)
	}
	titles := map[string]bool{}
	for _, it := range page.Items {
		titles[it.Title] = true
	}
	if !titles["Alpha"] || !titles["Beta"] {
		t.Fatalf("expected Alpha and Beta present, got %+v", page.Items)
	}
}
func TestSwitchLocalVaultRejectsInvalidInput(t *testing.T) {
	tmp := t.TempDir()
	vaultPath := filepath.Join(tmp, "vault")
	if err := os.MkdirAll(vaultPath, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cipher, err := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: filepath.Join(tmp, "users"), IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:       config.VaultConfig{Path: vaultPath},
		Index:       config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		Auth:        config.AuthConfig{Enabled: false},
		PrivateZone: config.PrivateZoneConfig{Enabled: false, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, nil)
	mgr := NewWorkspaceManager(cfg, db, auth, gitops.NewClient("", 10*time.Second), nil)
	defer mgr.Close()
	ctx := context.Background()

	if _, err := mgr.SwitchLocalVault(ctx, "relative/path"); err == nil {
		t.Fatal("expected error for relative path")
	} else if err != ErrLocalVaultPathInvalid {
		t.Fatalf("unexpected error for relative path: %v", err)
	}
	if _, err := mgr.SwitchLocalVault(ctx, "   "); err == nil {
		t.Fatal("expected error for blank path")
	}

	// 路徑不存在時會自動建立（首次選擇新資料夾的常見情境）
	fresh := filepath.Join(tmp, "brand-new-vault")
	if _, err := mgr.SwitchLocalVault(ctx, fresh); err != nil {
		t.Fatalf("switch to fresh dir: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh dir must be created: %v", err)
	}
}

// 未啟用單機模式（NAS／Docker 多用戶）不得讓任何使用者更換全域筆記庫路徑。
func TestSwitchLocalVaultRequiresStandalone(t *testing.T) {
	tmp := t.TempDir()
	vaultPath := filepath.Join(tmp, "vault")
	if err := os.MkdirAll(vaultPath, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cipher, err := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: filepath.Join(tmp, "users"), IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:       config.VaultConfig{Path: vaultPath},
		Index:       config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		Auth:        config.AuthConfig{Enabled: true, JWTSecret: "x", TokenTTLHours: 1},
		PrivateZone: config.PrivateZoneConfig{Enabled: false, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, nil)
	mgr := NewWorkspaceManager(cfg, db, auth, gitops.NewClient("", 10*time.Second), nil)
	defer mgr.Close()

	if _, err := mgr.SwitchLocalVault(context.Background(), filepath.Join(tmp, "other")); err != ErrLocalVaultNotStandalone {
		t.Fatalf("expected ErrLocalVaultNotStandalone, got %v", err)
	}
}

// 背景切換任務：切到新 vault 後狀態應為 done，且 repos 已搬過去。
func TestStartVaultSwitchJob(t *testing.T) {
	tmp := t.TempDir()
	first := filepath.Join(tmp, "vault-a")
	second := filepath.Join(tmp, "vault-b")
	for _, dir := range []string{first, second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeNote(t, filepath.Join(first, "a.md"), "# A")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cipher, err := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: filepath.Join(tmp, "users"), IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:       config.VaultConfig{Path: first},
		Index:       config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		Auth:        config.AuthConfig{Enabled: false},
		PrivateZone: config.PrivateZoneConfig{Enabled: false, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, nil)
	mgr := NewWorkspaceManager(cfg, db, auth, gitops.NewClient("", 10*time.Second), nil)
	defer mgr.Close()

	// 在 vault-a 放一個 Git 副本（模擬已 clone）。
	repoDir := filepath.Join(first, "repos", "conn_x", "alice__notes--abcd")
	initLocalGitRepo(t, repoDir)

	job, err := mgr.StartVaultSwitch(second)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if job.Target != second {
		t.Fatalf("target mismatch: %q", job.Target)
	}

	// 等任務完成。
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st, ok := mgr.VaultSwitchStatus()
		if ok && st.Status == VaultSwitchDone {
			break
		}
		if ok && st.Status == VaultSwitchFailed {
			t.Fatalf("switch failed: %s", st.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	st, _ := mgr.VaultSwitchStatus()
	if st.Status != VaultSwitchDone {
		t.Fatalf("switch did not finish, status=%s", st.Status)
	}
	if !samePath(mgr.LocalVaultPath(), second) {
		t.Fatalf("vault not switched: %q", mgr.LocalVaultPath())
	}
	if _, err := os.Stat(filepath.Join(second, "repos", "conn_x", "alice__notes--abcd")); err != nil {
		t.Fatalf("repo not moved: %v", err)
	}
}

// 一鍵遷移：舊位置 RootDir/local/repos 的副本要搬到 <vault>/repos，並更新 DB LocalPath。
func TestMigrateLegacyRepos(t *testing.T) {
	tmp := t.TempDir()
	vaultPath := filepath.Join(tmp, "vault")
	rootDir := filepath.Join(tmp, "users")
	if err := os.MkdirAll(vaultPath, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cipher, err := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: rootDir, IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:       config.VaultConfig{Path: vaultPath},
		Index:       config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		Auth:        config.AuthConfig{Enabled: false},
		PrivateZone: config.PrivateZoneConfig{Enabled: false, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, nil)
	mgr := NewWorkspaceManager(cfg, db, auth, gitops.NewClient("", 10*time.Second), nil)
	defer mgr.Close()

	// 舊位置：RootDir/local/repos/conn_x/<slug>
	legacyDir := filepath.Join(rootDir, "local", "repos", "conn_x", "alice__notes--abcd")
	initLocalGitRepo(t, legacyDir)

	moved, err := mgr.MigrateLegacyRepos(context.Background())
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if moved != 1 {
		t.Fatalf("expected 1 moved, got %d", moved)
	}
	wantDst := filepath.Join(vaultPath, "repos", "conn_x", "alice__notes--abcd")
	if _, err := os.Stat(wantDst); err != nil {
		t.Fatalf("expected copy at %s: %v", wantDst, err)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy dir should be gone, stat err=%v", err)
	}

	// 再跑一次：無事可做。
	if again, err := mgr.MigrateLegacyRepos(context.Background()); err != nil || again != 0 {
		t.Fatalf("second migrate should be no-op, moved=%d err=%v", again, err)
	}
}

func writeNote(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
