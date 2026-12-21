package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/gitops"
)

func newMultiLocalFixture(t *testing.T) (*WorkspaceManager, string) {
	t.Helper()
	tmp := t.TempDir()
	vaultPath := filepath.Join(tmp, "vault")
	if err := os.MkdirAll(vaultPath, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: filepath.Join(tmp, "users"), IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:       config.VaultConfig{Path: vaultPath},
		Index:       config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		PrivateZone: config.PrivateZoneConfig{Enabled: false, FolderPrefix: "_private"},
	}
	mgr := NewWorkspaceManager(cfg, db, nil, gitops.NewClient("", 10*time.Second), nil)
	t.Cleanup(mgr.Close)
	return mgr, vaultPath
}

func writeTestNote(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\ntitle: " + name + "\n---\n\n" + body
	if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMultipleLocalCopiesHaveIsolatedFoldersAndIndexes(t *testing.T) {
	ctx := context.Background()
	mgr, vaultRoot := newMultiLocalFixture(t)

	if _, err := mgr.EnableLocalNotebook(); err != nil {
		t.Fatalf("EnableLocalNotebook: %v", err)
	}
	writeTestNote(t, vaultRoot, "default-note", "default body")

	a, err := mgr.CreateLocalCopy(ctx, "import-a")
	if err != nil {
		t.Fatalf("CreateLocalCopy a: %v", err)
	}
	b, err := mgr.CreateLocalCopy(ctx, "import-b")
	if err != nil {
		t.Fatalf("CreateLocalCopy b: %v", err)
	}
	wantA := filepath.Join(vaultRoot, "locals", "import-a")
	wantB := filepath.Join(vaultRoot, "locals", "import-b")
	if !a.LocalOnly || !b.LocalOnly || a.ID == "" || b.ID == "" {
		t.Fatalf("unexpected copy summaries: a=%+v b=%+v", a, b)
	}
	for _, dir := range []string{wantA, wantB} {
		if _, statErr := os.Stat(dir); statErr != nil {
			t.Fatalf("copy directory %s missing: %v", dir, statErr)
		}
	}
	if _, err := mgr.CreateLocalCopy(ctx, "import-a"); !errors.Is(err, ErrLocalCopyWithNameExists) {
		t.Fatalf("duplicate copy name should fail, got %v", err)
	}
	if _, err := mgr.CreateLocalCopy(ctx, `bad/name`); !errors.Is(err, ErrLocalCopyNameInvalid) {
		t.Fatalf("invalid copy name should fail, got %v", err)
	}

	writeTestNote(t, wantA, "note-a", "alpha only in a")
	writeTestNote(t, wantB, "note-b", "beta only in b")

	resp, err := mgr.ListReposLocalOnly(ctx, "local", true)
	if err != nil {
		t.Fatalf("ListReposLocalOnly: %v", err)
	}
	if len(resp.ClonedWorkspaces) != 3 {
		t.Fatalf("expected 3 local copies, got %+v", resp.ClonedWorkspaces)
	}
	for _, cw := range resp.ClonedWorkspaces {
		if !cw.LocalOnly || cw.RemoteLinked {
			t.Fatalf("local copy should be unlinked: %+v", cw)
		}
	}
	if resp.CurrentWorkspace == nil || !resp.CurrentWorkspace.LocalOnly || resp.CurrentWorkspace.RepoFullName != "import-b" {
		t.Fatalf("current workspace should be import-b, got %+v", resp.CurrentWorkspace)
	}

	aIdx, err := mgr.workspaceIndexDBPath("local", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	bIdx, err := mgr.workspaceIndexDBPath("local", b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sameLocalPath(aIdx, bIdx) {
		t.Fatal("each local copy must have its own index database")
	}

	// 切到 a：索引只看到 a 的筆記
	if _, err := mgr.SelectLocalCopy(ctx, a.ID); err != nil {
		t.Fatalf("SelectLocalCopy a: %v", err)
	}
	vaultA, wsIDA, releaseA, err := mgr.AcquireVault(ctx, "local")
	if err != nil {
		t.Fatalf("AcquireVault a: %v", err)
	}
	if !sameLocalPath(vaultA.RootPath(), wantA) || wsIDA != a.ID {
		t.Fatalf("vault a root=%s id=%s, want %s/%s", vaultA.RootPath(), wsIDA, wantA, a.ID)
	}
	_, totalA, _, err := vaultA.ListNotebookTree(false)
	if err != nil {
		t.Fatalf("ListNotebookTree a: %v", err)
	}
	releaseA()
	if totalA != 1 {
		t.Fatalf("copy a should index exactly its own note, total=%d", totalA)
	}

	// 切到 b：索引只看到 b 的筆記
	if _, err := mgr.SelectLocalCopy(ctx, b.ID); err != nil {
		t.Fatalf("SelectLocalCopy b: %v", err)
	}
	vaultB, wsIDB, releaseB, err := mgr.AcquireVault(ctx, "local")
	if err != nil {
		t.Fatalf("AcquireVault b: %v", err)
	}
	if !sameLocalPath(vaultB.RootPath(), wantB) || wsIDB != b.ID {
		t.Fatalf("vault b root=%s id=%s, want %s/%s", vaultB.RootPath(), wsIDB, wantB, b.ID)
	}
	_, totalB, _, err := vaultB.ListNotebookTree(false)
	if err != nil {
		t.Fatalf("ListNotebookTree b: %v", err)
	}
	releaseB()
	if totalB != 1 {
		t.Fatalf("copy b should index exactly its own note, total=%d", totalB)
	}

	// 切回預設本機筆記：仍是原本的筆記庫根目錄與內容
	if _, err := mgr.SelectLocalCopy(ctx, ""); err != nil {
		t.Fatalf("SelectLocalCopy default: %v", err)
	}
	vaultDefault, _, releaseDefault, err := mgr.AcquireVault(ctx, "local")
	if err != nil {
		t.Fatalf("AcquireVault default: %v", err)
	}
	if !sameLocalPath(vaultDefault.RootPath(), vaultRoot) {
		t.Fatalf("default vault root=%s, want %s", vaultDefault.RootPath(), vaultRoot)
	}
	_, totalDefault, _, err := vaultDefault.ListNotebookTree(false)
	if err != nil {
		t.Fatalf("ListNotebookTree default: %v", err)
	}
	releaseDefault()
	if totalDefault != 1 {
		t.Fatalf("default copy should index its own note, total=%d", totalDefault)
	}
}

func TestRemoveLocalCopyDeletesCopyButProtectsDefault(t *testing.T) {
	ctx := context.Background()
	mgr, vaultRoot := newMultiLocalFixture(t)
	if _, err := mgr.EnableLocalNotebook(); err != nil {
		t.Fatalf("EnableLocalNotebook: %v", err)
	}
	if _, err := mgr.RemoveLocalCopy(ctx, "local", LocalNotebookName, true); !errors.Is(err, ErrDefaultLocalCopyProtected) {
		t.Fatalf("default local copy must be protected, got %v", err)
	}
	writeTestNote(t, vaultRoot, "keep-default", "must survive")

	copySum, err := mgr.CreateLocalCopy(ctx, "temp-import")
	if err != nil {
		t.Fatalf("CreateLocalCopy: %v", err)
	}
	copyDir := filepath.Join(vaultRoot, "locals", "temp-import")
	writeTestNote(t, copyDir, "temp-note", "delete me")
	if _, err := mgr.SelectLocalCopy(ctx, ""); err != nil {
		t.Fatalf("switch back to default: %v", err)
	}

	res, err := mgr.RemoveLocalCopy(ctx, "local", "temp-import", true)
	if err != nil {
		t.Fatalf("RemoveLocalCopy custom: %v", err)
	}
	if res.ActiveRemoved {
		t.Fatal("removed copy was not active")
	}
	if _, statErr := os.Stat(copyDir); !os.IsNotExist(statErr) {
		t.Fatalf("custom copy directory should be removed, stat err=%v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(vaultRoot, "keep-default.md")); statErr != nil {
		t.Fatalf("default local notes must remain: %v", statErr)
	}
	resp, err := mgr.ListReposLocalOnly(ctx, "local", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ClonedWorkspaces) != 1 || resp.ClonedWorkspaces[0].ID != LocalNotebookID {
		t.Fatalf("only default local copy should remain, got %+v", resp.ClonedWorkspaces)
	}
	if copySum.ID == "" {
		t.Fatal("created copy should have an id")
	}
}
