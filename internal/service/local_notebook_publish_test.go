package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/model"
)

func TestCopyLocalNotebookSkipsReposAndTrash(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "testdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "testdir", "note.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "testdir", "attachments"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "testdir", "attachments", "a.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "attachments"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "attachments", "root.png"), []byte("root"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "repos", "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "repos", "other", "secret.md"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, ".trash"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".trash", "gone.md"), []byte("gone"), 0o644); err != nil {
		t.Fatal(err)
	}

	skip := map[string]bool{"repos": true, ".git": true, ".trash": true, "attachments": false}
	copied, err := copyLocalNotebookInto(src, dst, skip)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "testdir", "note.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Fatalf("copied note = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dst, "testdir", "attachments", "a.png")); err != nil {
		t.Fatalf("attachment missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "attachments", "root.png")); err != nil {
		t.Fatalf("root attachment missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "repos")); !os.IsNotExist(err) {
		t.Fatal("repos directory must stay out of the published notebook")
	}
	if _, err := os.Stat(filepath.Join(dst, ".trash")); !os.IsNotExist(err) {
		t.Fatal("trash must stay out of the published notebook")
	}
	if _, err := os.Stat(filepath.Join(src, "testdir", "note.md")); err != nil {
		t.Fatal("local notes must remain in place until the upload succeeds")
	}
	if len(copied) != 3 {
		t.Fatalf("copied files = %v, want 3 note/attachment files", copied)
	}
}

func TestRemoveMigratedLocalFilesOnlyRemovesCopiedFiles(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "testdir", "attachments"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "testdir", "note.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "testdir", "attachments", "a.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 檔名本身含 ".." 也必須能被搬走，不能被路徑防護誤判。
	if err := os.WriteFile(filepath.Join(src, "testdir", "a..b.md"), []byte("dots"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "repos", "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "repos", "keep", "clone.md"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, ".trash", "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".trash", "old", "gone.md"), []byte("gone"), 0o644); err != nil {
		t.Fatal(err)
	}

	copied := []string{"testdir/note.md", "testdir/attachments/a.png", "testdir/a..b.md"}
	if err := removeMigratedLocalFiles(src, copied); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(src, "testdir")); !os.IsNotExist(err) {
		t.Fatal("emptied note directory should be pruned")
	}
	if _, err := os.Stat(filepath.Join(src, "repos", "keep", "clone.md")); err != nil {
		t.Fatalf("repos must never be touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(src, ".trash", "old", "gone.md")); err != nil {
		t.Fatalf("trash must never be touched: %v", err)
	}
}

func TestPublishLocalNotebookRequiresLocalNotebook(t *testing.T) {
	tmp := t.TempDir()
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Config{
		Workspace: config.WorkspaceConfig{RootDir: filepath.Join(tmp, "users"), IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:     config.VaultConfig{Path: filepath.Join(tmp, "vault")},
		Index:     config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
	}
	mgr := NewWorkspaceManager(cfg, db, nil, gitops.NewClient("", 10*time.Second), nil)
	defer mgr.Close()

	_, err = mgr.PublishLocalNotebook(context.Background(), "local", model.CreateRepoRequest{Name: "notes"})
	if err != ErrLocalNotebookRequired {
		t.Fatalf("expected ErrLocalNotebookRequired, got %v", err)
	}
}

// 有具名本機副本、但目前開著 Git 工作區時，PublishLocalNotebook 不可落到舊版相容分支：
// 不可把整個筆記庫根目錄當成本機筆記發佈，也不可動到根目錄檔案或副本紀錄。
func TestPublishLocalNotebookSkipsLegacyFallbackWhenNamedCopyExists(t *testing.T) {
	mgr, vaultRoot := newMultiLocalFixture(t)
	writeTestNote(t, vaultRoot, "root-note", "root body")
	if _, err := mgr.CreateLocalCopy(context.Background(), "named"); err != nil {
		t.Fatalf("CreateLocalCopy: %v", err)
	}
	if err := mgr.appDB.SetSystemSetting(appdb.SettingLocalNotebook, "1"); err != nil {
		t.Fatal(err)
	}
	// 模擬目前作用中的工作區是 Git 工作區（非本機副本）
	_, conn, err := mgr.appDB.UpsertLocalConnection(appdb.LocalConnectionParams{
		UserID:       "local",
		ProviderID:   "provider-1",
		ProviderType: "gitea",
		Host:         "git.example.test",
		Login:        "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.appDB.UpsertWorkspace(appdb.Workspace{
		UserID:       "local",
		ConnectionID: conn.ID,
		RepoFullName: "alice/notes",
		Branch:       "main",
		IsPrivate:    true,
		LocalPath:    filepath.Join(vaultRoot, "repos", conn.ID, "alice__notes"),
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.PublishLocalNotebook(context.Background(), "local", model.CreateRepoRequest{Name: "pub"}); err != ErrLocalNotebookRequired {
		t.Fatalf("expected ErrLocalNotebookRequired, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(vaultRoot, "root-note.md")); statErr != nil {
		t.Fatalf("vault root note must be untouched: %v", statErr)
	}
	if !mgr.hasLocalOnlyWorkspace() {
		t.Fatal("named local copy record must be preserved")
	}
}
