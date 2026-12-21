package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"time"
)

// 重啟（Start）時若 "local" 已有作用中的 Git 工作區，不可預熱本機筆記庫：
// 否則 entries["local"] 被空的本機 vault 佔住，第一個筆記請求會拿到空清單，
// 使用者必須手動切換筆記庫才會載入 Git 工作副本。
func TestStartWithActiveGitWorkspaceSkipsLocalVaultPreheat(t *testing.T) {
	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	vaultPath := filepath.Join(tmp, "vault")
	if err := os.MkdirAll(vaultPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultPath, "local-only.md"), []byte("# local\n"), 0o644); err != nil {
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
		Workspace:   config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:       config.VaultConfig{Path: vaultPath},
		Index:       config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		PrivateZone: config.PrivateZoneConfig{Enabled: false, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, nil)
	mgr := NewWorkspaceManager(cfg, db, auth, gitops.NewClient("", 10*time.Second), nil)
	defer mgr.Close()

	encTok, err := cipher.Encrypt("pat-token")
	if err != nil {
		t.Fatal(err)
	}
	_, conn, err := db.UpsertLocalConnection(appdb.LocalConnectionParams{
		UserID:         "local",
		ProviderID:     "pat/gitea/example.test",
		ProviderType:   "gitea",
		Host:           "example.test",
		BaseURL:        "https://example.test",
		RemoteUserID:   "1",
		Login:          "tester",
		EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	repoDir, err := mgr.WorkspaceRepoDir("local", conn.ID, "tester/notes")
	if err != nil {
		t.Fatal(err)
	}
	initLocalGitRepo(t, repoDir)
	ws, err := db.UpsertWorkspace(appdb.Workspace{
		UserID:       "local",
		ConnectionID: conn.ID,
		RepoFullName: "tester/notes",
		CloneURL:     "https://example.test/tester/notes.git",
		Branch:       "main",
		IsPrivate:    true,
		LocalPath:    repoDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := mgr.Start(ctx); err != nil {
		t.Fatalf("Start with active git workspace: %v", err)
	}

	vault, wsID, release, err := mgr.AcquireVault(ctx, "local")
	if err != nil {
		t.Fatalf("AcquireVault after Start: %v", err)
	}
	defer release()
	if wsID != ws.ID {
		t.Fatalf("expected git workspace %s after Start, got %s", ws.ID, wsID)
	}
	if !sameLocalPath(vault.RootPath(), repoDir) {
		t.Fatalf("expected vault root %s, got %s", repoDir, vault.RootPath())
	}
	if _, err := vault.GetNote("local-only.md", false); err == nil {
		t.Fatal("local vault note must not be served while a git workspace is active")
	}
}

// 桌面單機模式（auth 關閉）只有 "local" 一個身分：
// 未選 Git 儲存庫時應走本機筆記庫；以 PAT 選庫後同一個 "local" 必須能切換到 Git 工作區，
// 否則 clone／commit／push 與筆記讀寫會全部落在本機 vault 上。
func TestDesktopLocalUserCanOwnGitWorkspace(t *testing.T) {
	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	vaultPath := filepath.Join(tmp, "vault")
	if err := os.MkdirAll(vaultPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultPath, "local-note.md"), []byte("# local\n"), 0o644); err != nil {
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
		Workspace:   config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:       config.VaultConfig{Path: vaultPath},
		Index:       config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		PrivateZone: config.PrivateZoneConfig{Enabled: false, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, nil)
	mgr := NewWorkspaceManager(cfg, db, auth, gitops.NewClient("", 10*time.Second), nil)
	defer mgr.Close()

	ctx := context.Background()

	// 1. 尚未連線／選庫：身分 "local" 就是本機筆記庫
	sum, err := mgr.WorkspaceSummary("local")
	if err != nil {
		t.Fatalf("summary before connect: %v", err)
	}
	if sum.ID != "local" {
		t.Fatalf("expected local vault summary, got %+v", sum)
	}
	if _, err := mgr.requireGitWorkspace("local"); err == nil {
		t.Fatal("expected ErrWorkspaceNotSelected before any git workspace")
	}

	// 2. PAT 連線（不呼叫遠端，直接寫入加密後的連線）
	encTok, err := cipher.Encrypt("pat-token")
	if err != nil {
		t.Fatal(err)
	}
	_, conn, err := db.UpsertLocalConnection(appdb.LocalConnectionParams{
		UserID:         "local",
		ProviderID:     "pat/gitea/example.test",
		ProviderType:   "gitea",
		Host:           "example.test",
		BaseURL:        "https://example.test",
		RemoteUserID:   "1",
		Login:          "tester",
		EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 3. 模擬先前已 clone 的工作副本
	repoDir, err := mgr.WorkspaceRepoDir("local", conn.ID, "tester/notes")
	if err != nil {
		t.Fatalf("desktop local user must be allowed to own repo dirs: %v", err)
	}
	initLocalGitRepo(t, repoDir)
	if _, err := db.UpsertWorkspace(appdb.Workspace{
		UserID:       "local",
		ConnectionID: conn.ID,
		RepoFullName: "tester/notes",
		CloneURL:     "https://example.test/tester/notes.git",
		Branch:       "main",
		IsPrivate:    true,
		LocalPath:    repoDir,
	}); err != nil {
		t.Fatal(err)
	}

	// 4. 選庫（本機已有副本 → 同步切換，不打遠端）
	ws, ok, err := mgr.TrySelectReusableLocal(ctx, "local", "tester/notes")
	if err != nil || !ok || ws == nil {
		t.Fatalf("desktop select failed: ok=%v ws=%+v err=%v", ok, ws, err)
	}
	if ws.RepoFullName != "tester/notes" {
		t.Fatalf("unexpected repo after select: %+v", ws)
	}

	// 5. 摘要與 Git 工作區都切到 clone 的儲存庫
	sum, err = mgr.WorkspaceSummary("local")
	if err != nil {
		t.Fatalf("summary after select: %v", err)
	}
	if sum.ID == "local" || sum.RepoFullName != "tester/notes" {
		t.Fatalf("expected git workspace summary, got %+v", sum)
	}
	gitWS, err := mgr.requireGitWorkspace("local")
	if err != nil {
		t.Fatalf("requireGitWorkspace(local) after select: %v", err)
	}
	if !sameLocalPath(gitWS.LocalPath, repoDir) {
		t.Fatalf("unexpected git workspace path: %s", gitWS.LocalPath)
	}

	// 6. Vault 也必須是 clone 的內容（筆記讀寫跟 Git 操作同一個工作區）
	vault, _, release, err := mgr.AcquireVault(ctx, "local")
	if err != nil {
		t.Fatalf("acquire vault after select: %v", err)
	}
	if !sameLocalPath(vault.RootPath(), repoDir) {
		release()
		t.Fatalf("expected vault root %s, got %s", repoDir, vault.RootPath())
	}
	release()

	// 7. 筆記副本清單要帶上磁碟路徑與「已連結遠端」狀態
	reposResp, err := mgr.ListReposLocalOnly(ctx, "local", true)
	if err != nil {
		t.Fatalf("list local workspaces: %v", err)
	}
	if len(reposResp.ClonedWorkspaces) != 1 {
		t.Fatalf("expected 1 cloned workspace, got %+v", reposResp.ClonedWorkspaces)
	}
	if !reposResp.ClonedWorkspaces[0].RemoteLinked {
		t.Fatalf("connected workspace must be marked remoteLinked: %+v", reposResp.ClonedWorkspaces[0])
	}
	if !sameLocalPath(reposResp.ClonedWorkspaces[0].LocalPath, repoDir) {
		t.Fatalf("unexpected local path: %s", reposResp.ClonedWorkspaces[0].LocalPath)
	}

	// 8. 斷線（清 token）不得刪除本機副本，且清單要標示未連結遠端
	if err := mgr.Disconnect("local"); err != nil {
		t.Fatalf("disconnect local: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "README.md")); err != nil {
		t.Fatalf("disconnect must keep local clone: %v", err)
	}
	after, err := mgr.ListReposLocalOnly(ctx, "local", true)
	if err != nil {
		t.Fatalf("list local workspaces after disconnect: %v", err)
	}
	if len(after.ClonedWorkspaces) != 1 || after.ClonedWorkspaces[0].RemoteLinked {
		t.Fatalf("disconnected workspace must be marked not linked: %+v", after.ClonedWorkspaces)
	}

	// 9. 桌面 "local" 身分可刪除自己的筆記副本（曾誤擋為 ErrWorkspaceNotSelected）
	removed, err := mgr.RemoveLocalCopy(ctx, "local", "tester/notes", true)
	if err != nil {
		t.Fatalf("remove local copy for local user: %v", err)
	}
	if !removed.ActiveRemoved {
		t.Fatalf("expected active removal flag, got %+v", removed)
	}
	if _, err := os.Stat(repoDir); !os.IsNotExist(err) {
		t.Fatalf("repo dir must be removed, stat err=%v", err)
	}
	if left, err := mgr.ListReposLocalOnly(ctx, "local", true); err != nil || len(left.ClonedWorkspaces) != 0 {
		t.Fatalf("expected empty cloned list after removal, got %+v err=%v", left.ClonedWorkspaces, err)
	}
}
