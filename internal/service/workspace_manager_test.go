package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/pkg/ftsindex"
)

func TestVaultMultiInstancePrefixAndSymlinkIsolation(t *testing.T) {
	base := t.TempDir()
	// 故意使用容易發生字串前綴碰撞的目錄名: user1 與 user10
	dir1 := filepath.Join(base, "user1", "repo")
	dir10 := filepath.Join(base, "user10", "repo")
	outside := filepath.Join(base, "outside-secret.txt")
	_ = os.MkdirAll(filepath.Join(dir1, "notes"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir10, "notes"), 0o755)
	_ = os.WriteFile(outside, []byte("TOP SECRET"), 0o644)
	_ = os.WriteFile(filepath.Join(dir1, "notes", "a.md"), []byte("---\ntitle: A\n---\nhello"), 0o644)
	_ = os.WriteFile(filepath.Join(dir10, "notes", "b.md"), []byte("---\ntitle: B\n---\nworld"), 0o644)

	v1 := NewVaultService(config.Config{Vault: config.VaultConfig{Path: dir1}}, nil, nil)
	v10 := NewVaultService(config.Config{Vault: config.VaultConfig{Path: dir10}}, nil, nil)

	if _, err := v1.ResolveAssetAbsPath("notes/a.md", "../../user10/repo/notes/b.md", true); !errors.Is(err, ErrInvalidRelPath) {
		t.Fatalf("expected cross-tenant traversal blocked, got %v", err)
	}
	if _, err := v10.ResolveAssetAbsPath("notes/b.md", "../../../outside-secret.txt", true); !errors.Is(err, ErrInvalidRelPath) {
		t.Fatalf("expected outside traversal blocked, got %v", err)
	}

	// 測試符號連結逃逸防護（若作業系統允許建立 symlink）
	linkPath := filepath.Join(dir1, "notes", "leak.txt")
	if err := os.Symlink(outside, linkPath); err == nil {
		if _, err := v1.ResolveAssetAbsPath("notes/a.md", "leak.txt", true); !errors.Is(err, ErrInvalidRelPath) {
			t.Fatalf("expected symlink escape blocked, got %v", err)
		}
	} else if runtime.GOOS != "windows" {
		t.Logf("symlink skipped: %v", err)
	}
	_ = v10
}

func TestWorkspaceManagerLazyLoadReapDoesNotDeleteRepo(t *testing.T) {
	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, _ := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	reg, _ := gitprovider.NewRegistry(nil)
	cfg := config.Config{
		Workspace: config.WorkspaceConfig{
			RootDir:        wsRoot,
			IdleTTLMinutes: 1,
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      true,
			FolderPrefix: "_private",
		},
	}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 10*time.Second)
	mgr := NewWorkspaceManager(cfg, db, auth, gitClient, nil)
	defer mgr.Close()

	encTok, _ := cipher.Encrypt("tok")
	u, conn, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID:     "gitea",
		ProviderType:   "gitea",
		Host:           "gitea.local",
		RemoteUserID:   "1",
		Login:          "alice",
		EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(wsRoot, u.ID, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	unpushedNote := filepath.Join(repoDir, "未推送草稿.md")
	_ = os.WriteFile(unpushedNote, []byte("---\ntitle: 未推送草稿\n---\n重要草稿"), 0o644)

	if _, err := db.UpsertWorkspace(appdb.Workspace{
		UserID:       u.ID,
		ConnectionID: conn.ID,
		RepoFullName: "alice/notes",
		CloneURL:     "http://gitea.local/alice/notes.git",
		Branch:       "main",
		IsPrivate:    true,
		LocalPath:    repoDir,
	}); err != nil {
		t.Fatal(err)
	}

	vault, _, release, err := mgr.AcquireVault(context.Background(), u.ID)
	if err != nil {
		t.Fatalf("AcquireVault failed: %v", err)
	}
	res, err := vault.ListNotes(ftsindex.ListFilter{Limit: 10}, false)
	if err != nil || res.Total != 1 {
		t.Fatalf("expected 1 indexed note, got %+v err=%v", res, err)
	}

	// 尚在執行中時不應被回收
	if reaped := mgr.ReapIdle(0); reaped != 0 {
		t.Fatalf("active workspace must not be reaped, got %d", reaped)
	}
	release()

	// 釋放後閒置回收應釋放記憶體/SQLite 句柄，但絕不可刪除磁碟工作副本
	if reaped := mgr.ReapIdle(0); reaped != 1 {
		t.Fatalf("expected 1 idle workspace reaped, got %d", reaped)
	}
	if _, err := os.Stat(unpushedNote); err != nil {
		t.Fatalf("local working copy must NOT be deleted on idle reap: %v", err)
	}

	// 再次存取能重新懶加載
	vault2, _, release2, err := mgr.AcquireVault(context.Background(), u.ID)
	if err != nil {
		t.Fatalf("re-acquire failed: %v", err)
	}
	defer release2()
	if _, err := vault2.CreateNote(model.SaveNoteRequest{Title: "新筆記", Content: "hi"}, false); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspacePathSanitizationAndTraversal(t *testing.T) {
	wsRoot := filepath.Join(t.TempDir(), "users")
	mgr := NewWorkspaceManager(config.Config{
		Workspace: config.WorkspaceConfig{RootDir: wsRoot},
	}, nil, nil, nil, nil)
	defer mgr.Close()

	// 合法路徑與 Windows 保留字安全化
	p1, err := mgr.WorkspaceRepoDir("usr_abc123", "conn_xyz", "alice/notes")
	if err != nil {
		t.Fatalf("WorkspaceRepoDir valid failed: %v", err)
	}
	expectedPrefix := filepath.Join(wsRoot, "usr_abc123", "repos", "conn_xyz") + string(filepath.Separator)
	if !strings.HasPrefix(p1, expectedPrefix) {
		t.Fatalf("unexpected repo dir %q, expected prefix %q", p1, expectedPrefix)
	}

	pReserved, err := mgr.WorkspaceRepoDir("usr_abc123", "conn_xyz", "alice/CON")
	if err != nil {
		t.Fatalf("WorkspaceRepoDir reserved name failed: %v", err)
	}
	if !strings.Contains(filepath.Base(pReserved), "r_") {
		t.Fatalf("expected Windows reserved name guarded, got %q", pReserved)
	}

	// 子群組分隔不碰撞
	pSub1, err := mgr.WorkspaceRepoDir("usr_1", "conn_1", "a/b/c")
	if err != nil {
		t.Fatal(err)
	}
	pSub2, err := mgr.WorkspaceRepoDir("usr_1", "conn_1", "a_b/c")
	if err != nil {
		t.Fatal(err)
	}
	if pSub1 == pSub2 {
		t.Fatalf("expected distinct paths for a/b/c and a_b/c, got %q", pSub1)
	}

	// 路徑穿越與非法參數阻擋
	badRepos := []string{
		"../etc/passwd",
		"alice/../bob",
		"alice/repo\\..\\evil",
		"alice/.git",
		"alice/repo:evil",
		"single-segment",
		"",
	}
	for _, r := range badRepos {
		if _, err := mgr.WorkspaceRepoDir("usr_1", "conn_1", r); err == nil {
			t.Fatalf("expected bad repoFullName %q rejected", r)
		}
	}
	// "local" 是桌面單機模式唯一的身分，必須能擁有 Git 工作區（PAT 直連）。
	// 單機模式把 Git 副本放在本機筆記庫底下的 repos/（此測試未設 Vault.Path，故為相對 repos/）。
	localDir, err := mgr.WorkspaceRepoDir("local", "conn_1", "tester/notes")
	if err != nil {
		t.Fatalf("expected desktop local user accepted: %v", err)
	}
	if !strings.HasPrefix(localDir, filepath.Join(mgr.ReposRoot(), "conn_1")) {
		t.Fatalf("unexpected desktop local user repo dir: %q", localDir)
	}
	for _, uid := range []string{"", "../other", "usr/1", "usr\\1", "usr:1"} {
		if _, err := mgr.WorkspaceRepoDir(uid, "conn_1", "alice/notes"); err == nil {
			t.Fatalf("expected bad userID %q rejected", uid)
		}
	}
	for _, cid := range []string{"", "../c", "conn/1", "conn:1"} {
		if _, err := mgr.WorkspaceRepoDir("usr_1", cid, "alice/notes"); err == nil {
			t.Fatalf("expected bad connectionID %q rejected", cid)
		}
	}
}

func TestLegacyMigrationIdempotent(t *testing.T) {
	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	dbPath := filepath.Join(tmp, "app.db")

	// 建立舊版 v1 app.db
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyRepo := filepath.Join(wsRoot, "usr_legacy1", "repo")
	v1SQL := `
CREATE TABLE users (
	id TEXT PRIMARY KEY,
	created_at TEXT NOT NULL,
	private_pin_hash TEXT NOT NULL DEFAULT ''
);
CREATE TABLE connections (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	provider_id TEXT NOT NULL,
	provider_type TEXT NOT NULL,
	host TEXT NOT NULL,
	remote_user_id TEXT NOT NULL,
	login TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	email TEXT NOT NULL DEFAULT '',
	avatar TEXT NOT NULL DEFAULT '',
	enc_access_token TEXT NOT NULL DEFAULT '',
	enc_refresh_token TEXT NOT NULL DEFAULT '',
	token_expires_at INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(provider_id, remote_user_id)
);
CREATE TABLE workspaces (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
	connection_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
	repo_full_name TEXT NOT NULL,
	clone_url TEXT NOT NULL,
	branch TEXT NOT NULL,
	is_private INTEGER NOT NULL DEFAULT 1,
	local_path TEXT NOT NULL,
	created_at TEXT NOT NULL
);
INSERT INTO users (id, created_at) VALUES ('usr_legacy1', '2026-12-04T10:00:00Z');
INSERT INTO connections (id, user_id, provider_id, provider_type, host, remote_user_id, login, enc_access_token, created_at, updated_at)
VALUES ('conn_leg1', 'usr_legacy1', 'gitea', 'gitea', 'gitea.local', '1', 'alice', 'v1:tok', '2026-12-04T10:00:00Z', '2026-12-04T10:00:00Z');
INSERT INTO workspaces (id, user_id, connection_id, repo_full_name, clone_url, branch, is_private, local_path, created_at)
VALUES ('ws_leg1', 'usr_legacy1', 'conn_leg1', 'alice/legacy-notes', 'http://gitea.local/alice/legacy-notes.git', 'main', 1, ?, '2026-12-04T10:05:00Z');
`
	if _, err := rawDB.Exec(v1SQL, legacyRepo); err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	// 建立舊版共用目錄與未提交筆記 + 舊版 index.db
	if err := os.MkdirAll(filepath.Join(legacyRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyNote := filepath.Join(legacyRepo, "LegacyDraft.md")
	if err := os.WriteFile(legacyNote, []byte("---\ntitle: LegacyDraft\n---\nlegacy content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyIdxPath := filepath.Join(wsRoot, "usr_legacy1", "index.db")
	idxStore, err := ftsindex.Open(legacyIdxPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = idxStore.Close()

	db, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, _ := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	reg, _ := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "gitea", Type: "gitea", Name: "Gitea", BaseURL: "http://gitea.local",
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	}})
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5},
		Vault:       config.VaultConfig{Path: filepath.Join(tmp, "vault")},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 10*time.Second)
	mgr := NewWorkspaceManager(cfg, db, auth, gitClient, nil)
	defer mgr.Close()

	if err := mgr.MigrateLegacyWorkspaces(); err != nil {
		t.Fatalf("first MigrateLegacyWorkspaces failed: %v", err)
	}

	expectedDir, err := mgr.WorkspaceRepoDir("usr_legacy1", "conn_leg1", "alice/legacy-notes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(expectedDir, "LegacyDraft.md")); err != nil {
		t.Fatalf("expected LegacyDraft.md migrated to %s: %v", expectedDir, err)
	}
	if dirExists(legacyRepo) {
		t.Fatalf("expected legacy repo path moved via os.Rename: %s", legacyRepo)
	}
	wsAfter, err := db.GetWorkspaceByUserID("usr_legacy1")
	if err != nil || !sameLocalPath(wsAfter.LocalPath, expectedDir) {
		t.Fatalf("expected DB local_path updated to %s, got %+v err=%v", expectedDir, wsAfter, err)
	}
	expectedIdx, _ := mgr.workspaceIndexDBPath("usr_legacy1", "ws_leg1")
	if !fileExists(expectedIdx) {
		t.Fatalf("expected migrated index at %s", expectedIdx)
	}

	// 驗證已建立 app.db 備份與舊目錄備份
	bakMatches, _ := filepath.Glob(dbPath + ".bak-migrate-*")
	if len(bakMatches) != 1 {
		t.Fatalf("expected 1 app.db backup, got %v", bakMatches)
	}
	dirBakMatches, _ := filepath.Glob(filepath.Join(wsRoot, ".legacy-backup-*", "usr_legacy1", "ws_leg1", "LegacyDraft.md"))
	if len(dirBakMatches) != 1 {
		t.Fatalf("expected 1 legacy directory backup, got %v", dirBakMatches)
	}

	// 冪等檢查：第二次執行不可再次建立備份或改變目錄
	time.Sleep(20 * time.Millisecond)
	if err := mgr.MigrateLegacyWorkspaces(); err != nil {
		t.Fatalf("second MigrateLegacyWorkspaces failed: %v", err)
	}
	bakMatches2, _ := filepath.Glob(dbPath + ".bak-migrate-*")
	if len(bakMatches2) != 1 {
		t.Fatalf("expected idempotent migration without extra backups, got %v", bakMatches2)
	}

	// 透過 AcquireVault 應可直接讀到 LegacyDraft.md
	vault, _, release, err := mgr.AcquireVault(context.Background(), "usr_legacy1")
	if err != nil {
		t.Fatalf("AcquireVault after migration failed: %v", err)
	}
	defer release()
	note, err := vault.GetNote("LegacyDraft.md", false)
	if err != nil || !strings.Contains(note.Content, "legacy content") {
		t.Fatalf("expected LegacyDraft.md accessible after migration, got %+v err=%v", note, err)
	}
}

func initLocalGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL="+os.DevNull)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init", "--initial-branch=main")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# notes\n"), 0o644)
	run("add", "-A")
	run("-c", "user.name=Test", "-c", "user.email=test@local", "commit", "-m", "init")
}

// TestListReposLocalOnlySkipsProvider：localOnly 路徑不呼叫遠端 Provider，仍回傳本機已 Clone 清單。
func TestListReposLocalOnlySkipsProvider(t *testing.T) {
	var listCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/user/repos" {
			listCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, _ := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "company-gitea", Type: "gitea", Name: "Gitea",
		BaseURL: mock.URL, InternalURL: mock.URL,
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 10*time.Second)
	mgr := NewWorkspaceManager(cfg, db, auth, gitClient, nil)
	defer mgr.Close()

	encTok, _ := cipher.Encrypt("tok-local-only")
	u, conn, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID: "company-gitea", ProviderType: "gitea", Host: mock.URL,
		RemoteUserID: "1", Login: "alice", EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}

	repoA := filepath.Join(wsRoot, u.ID, "repo-a")
	initLocalGitRepo(t, repoA)
	wsA, err := db.UpsertWorkspace(appdb.Workspace{
		UserID: u.ID, ConnectionID: conn.ID, RepoFullName: "alice/notes-a",
		CloneURL: mock.URL + "/alice/notes-a.git", Branch: "main", IsPrivate: true, LocalPath: repoA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetActiveWorkspace(u.ID, wsA.ID); err != nil {
		t.Fatal(err)
	}

	resp, err := mgr.ListReposLocalOnly(context.Background(), u.ID, false)
	if err != nil {
		t.Fatalf("ListReposLocalOnly: %v", err)
	}
	if listCalls.Load() != 0 {
		t.Fatalf("localOnly must not call ListWritableRepos, got %d calls", listCalls.Load())
	}
	if resp.RemoteError != "" {
		t.Fatalf("localOnly should not set remoteError, got %q", resp.RemoteError)
	}
	if len(resp.Items) != 0 {
		t.Fatalf("localOnly items must be empty, got %d", len(resp.Items))
	}
	if len(resp.ClonedWorkspaces) != 1 {
		t.Fatalf("expected 1 cloned workspace, got %d", len(resp.ClonedWorkspaces))
	}
	if resp.CurrentWorkspace == nil || resp.CurrentWorkspace.RepoFullName != "alice/notes-a" {
		t.Fatalf("expected currentWorkspace alice/notes-a, got %+v", resp.CurrentWorkspace)
	}
}

// TestListReposLocalOnlyMetaSkipsGitStatus：metaOnly 路徑不呼叫 git.Status，仍回傳本機元資料。
func TestListReposLocalOnlyMetaSkipsGitStatus(t *testing.T) {
	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, _ := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "company-gitea", Type: "gitea", Name: "Gitea",
		BaseURL: "http://127.0.0.1:9", InternalURL: "http://127.0.0.1:9",
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 10*time.Second)
	mgr := NewWorkspaceManager(cfg, db, auth, gitClient, nil)
	defer mgr.Close()

	encTok, _ := cipher.Encrypt("tok-meta-only")
	u, conn, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID: "company-gitea", ProviderType: "gitea", Host: "http://127.0.0.1:9",
		RemoteUserID: "1", Login: "alice", EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}

	repoA := filepath.Join(wsRoot, u.ID, "repo-a")
	initLocalGitRepo(t, repoA)
	// 造一個未提交變更：若誤跑 Status，DirtyCount 會 > 0
	if err := os.WriteFile(filepath.Join(repoA, "dirty.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsA, err := db.UpsertWorkspace(appdb.Workspace{
		UserID: u.ID, ConnectionID: conn.ID, RepoFullName: "alice/notes-a",
		CloneURL: "http://127.0.0.1:9/alice/notes-a.git", Branch: "main", IsPrivate: true, LocalPath: repoA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetActiveWorkspace(u.ID, wsA.ID); err != nil {
		t.Fatal(err)
	}

	before := mgr.assembleGitStatusCalls.Load()
	resp, err := mgr.ListReposLocalOnly(context.Background(), u.ID, true)
	if err != nil {
		t.Fatalf("ListReposLocalOnly metaOnly: %v", err)
	}
	if got := mgr.assembleGitStatusCalls.Load() - before; got != 0 {
		t.Fatalf("metaOnly must not call git.Status, got %d calls", got)
	}
	if len(resp.ClonedWorkspaces) != 1 {
		t.Fatalf("expected 1 cloned workspace, got %d", len(resp.ClonedWorkspaces))
	}
	cw := resp.ClonedWorkspaces[0]
	if cw.RepoFullName != "alice/notes-a" || !cw.IsActive {
		t.Fatalf("unexpected cloned meta: %+v", cw)
	}
	if cw.Dirty || cw.DirtyCount != 0 || cw.HasUnsyncedChanges || cw.Ahead != 0 || cw.Behind != 0 {
		t.Fatalf("metaOnly must omit sync badges, got %+v", cw)
	}
	if resp.CurrentStatus != nil {
		t.Fatalf("metaOnly must not set currentStatus, got %+v", resp.CurrentStatus)
	}
	if resp.CurrentWorkspace == nil || resp.CurrentWorkspace.RepoFullName != "alice/notes-a" {
		t.Fatalf("expected currentWorkspace, got %+v", resp.CurrentWorkspace)
	}

	// 對照：非 metaOnly 應呼叫 Status 並看到 dirty
	beforeFull := mgr.assembleGitStatusCalls.Load()
	full, err := mgr.ListReposLocalOnly(context.Background(), u.ID, false)
	if err != nil {
		t.Fatalf("ListReposLocalOnly full: %v", err)
	}
	if got := mgr.assembleGitStatusCalls.Load() - beforeFull; got != 1 {
		t.Fatalf("full localOnly should call git.Status once, got %d", got)
	}
	if len(full.ClonedWorkspaces) != 1 || full.ClonedWorkspaces[0].DirtyCount < 1 {
		t.Fatalf("full localOnly should report dirty, got %+v", full.ClonedWorkspaces)
	}
}

// TestListReposWithStatusOfflineReturnsCloned：遠端 ListWritableRepos 失敗時仍回傳本機已 Clone 清單。
func TestListReposWithStatusOfflineReturnsCloned(t *testing.T) {
	var listCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/user/repos":
			listCalls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"message":"network down"}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/"):
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, _ := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "company-gitea", Type: "gitea", Name: "Gitea",
		BaseURL: mock.URL, InternalURL: mock.URL,
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 10*time.Second)
	mgr := NewWorkspaceManager(cfg, db, auth, gitClient, nil)
	defer mgr.Close()

	encTok, _ := cipher.Encrypt("tok-offline")
	u, conn, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID: "company-gitea", ProviderType: "gitea", Host: mock.URL,
		RemoteUserID: "1", Login: "alice", EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}

	repoA := filepath.Join(wsRoot, u.ID, "repo-a")
	repoB := filepath.Join(wsRoot, u.ID, "repo-b")
	initLocalGitRepo(t, repoA)
	initLocalGitRepo(t, repoB)

	wsA, err := db.UpsertWorkspace(appdb.Workspace{
		UserID: u.ID, ConnectionID: conn.ID, RepoFullName: "alice/notes-a",
		CloneURL: mock.URL + "/alice/notes-a.git", Branch: "main", IsPrivate: true, LocalPath: repoA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertWorkspace(appdb.Workspace{
		UserID: u.ID, ConnectionID: conn.ID, RepoFullName: "alice/notes-b",
		CloneURL: mock.URL + "/alice/notes-b.git", Branch: "main", IsPrivate: true, LocalPath: repoB,
	}); err != nil {
		t.Fatal(err)
	}
	// 讓 A 為目前啟用（Upsert B 會把 active 設成 B）
	if err := db.SetActiveWorkspace(u.ID, wsA.ID); err != nil {
		t.Fatal(err)
	}

	resp, err := mgr.ListReposWithStatus(context.Background(), u.ID)
	if err != nil {
		t.Fatalf("ListReposWithStatus must not fail when remote is down: %v", err)
	}
	if resp.RemoteError == "" {
		t.Fatal("expected remoteError when ListWritableRepos fails")
	}
	if !strings.Contains(resp.RemoteError, "無法連線遠端") {
		t.Fatalf("unexpected remoteError: %q", resp.RemoteError)
	}
	if len(resp.Items) != 0 {
		t.Fatalf("expected empty remote items, got %d", len(resp.Items))
	}
	if len(resp.ClonedWorkspaces) != 2 {
		t.Fatalf("expected 2 cloned workspaces, got %d (%+v)", len(resp.ClonedWorkspaces), resp.ClonedWorkspaces)
	}
	if resp.CurrentWorkspace == nil || resp.CurrentWorkspace.RepoFullName != "alice/notes-a" {
		t.Fatalf("expected currentWorkspace alice/notes-a, got %+v", resp.CurrentWorkspace)
	}
	if listCalls.Load() < 1 {
		t.Fatal("expected remote ListWritableRepos to be attempted")
	}
}

// TestSelectAndCloneReusesLocalWithoutNetwork：切回已存在 local_path 的工作區不需 token／網路。
func TestSelectAndCloneReusesLocalWithoutNetwork(t *testing.T) {
	var getCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/repos/") {
			getCalls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "offline"})
			return
		}
		if r.URL.Path == "/api/v1/user/repos" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, _ := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "company-gitea", Type: "gitea", Name: "Gitea",
		BaseURL: mock.URL, InternalURL: mock.URL,
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5, MaxConcurrentClones: 2},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 10*time.Second)
	mgr := NewWorkspaceManager(cfg, db, auth, gitClient, nil)
	defer mgr.Close()

	encTok, _ := cipher.Encrypt("tok-offline")
	u, conn, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID: "company-gitea", ProviderType: "gitea", Host: mock.URL,
		RemoteUserID: "9", Login: "alice", EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}

	repoA := filepath.Join(wsRoot, u.ID, "notes-a")
	repoB := filepath.Join(wsRoot, u.ID, "notes-b")
	initLocalGitRepo(t, repoA)
	initLocalGitRepo(t, repoB)
	_ = os.WriteFile(filepath.Join(repoB, "only-in-b.md"), []byte("---\ntitle: B\n---\nfrom B\n"), 0o644)

	if _, err := db.UpsertWorkspace(appdb.Workspace{
		UserID: u.ID, ConnectionID: conn.ID, RepoFullName: "alice/notes-a",
		CloneURL: mock.URL + "/alice/notes-a.git", Branch: "main", IsPrivate: true, LocalPath: repoA,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertWorkspace(appdb.Workspace{
		UserID: u.ID, ConnectionID: conn.ID, RepoFullName: "alice/notes-b",
		CloneURL: mock.URL + "/alice/notes-b.git", Branch: "main", IsPrivate: true, LocalPath: repoB,
	}); err != nil {
		t.Fatal(err)
	}

	// mock 會對 GetRepo 回 502；本機重用路徑不應觸發遠端 API
	summary, err := mgr.SelectAndCloneWorkspace(context.Background(), u.ID, "alice/notes-a")
	if err != nil {
		t.Fatalf("select existing local workspace must work offline: %v", err)
	}
	if !summary.Reused {
		t.Fatal("expected reused=true for local switch")
	}
	if summary.RepoFullName != "alice/notes-a" {
		t.Fatalf("unexpected repo: %s", summary.RepoFullName)
	}
	if getCalls.Load() != 0 {
		t.Fatalf("GetRepo must not be called for local reuse, got %d", getCalls.Load())
	}

	active, err := db.GetWorkspaceByUserID(u.ID)
	if err != nil || active.RepoFullName != "alice/notes-a" {
		t.Fatalf("expected active workspace notes-a, got %+v err=%v", active, err)
	}
}
