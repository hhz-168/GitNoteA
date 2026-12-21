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
)

func TestEnableLocalNotebookListsUnlinkedCopy(t *testing.T) {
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

	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: filepath.Join(tmp, "users"), IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:       config.VaultConfig{Path: vaultPath},
		Index:       config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		PrivateZone: config.PrivateZoneConfig{Enabled: false, FolderPrefix: "_private"},
	}
	mgr := NewWorkspaceManager(cfg, db, nil, gitops.NewClient("", 10*time.Second), nil)
	defer mgr.Close()

	if mgr.LocalNotebookEnabled() {
		t.Fatal("local notebook should stay off until the user chooses it")
	}

	sum, err := mgr.EnableLocalNotebook()
	if err != nil {
		t.Fatalf("EnableLocalNotebook: %v", err)
	}
	if sum == nil || !sum.LocalOnly || sum.RemoteLinked {
		t.Fatalf("unexpected local notebook summary: %+v", sum)
	}
	if !mgr.LocalNotebookEnabled() || !mgr.LocalNotebookActive() {
		t.Fatal("local notebook should be enabled and active")
	}

	resp, err := mgr.ListReposLocalOnly(context.Background(), "local", true)
	if err != nil {
		t.Fatalf("ListReposLocalOnly: %v", err)
	}
	if len(resp.ClonedWorkspaces) == 0 || !resp.ClonedWorkspaces[0].LocalOnly {
		t.Fatalf("local notebook missing from copies: %+v", resp.ClonedWorkspaces)
	}
	if resp.ClonedWorkspaces[0].RemoteLinked {
		t.Fatal("local notebook must be marked unlinked")
	}
	if resp.CurrentWorkspace == nil || !resp.CurrentWorkspace.LocalOnly {
		t.Fatalf("current workspace should be the local notebook: %+v", resp.CurrentWorkspace)
	}

	vault, _, release, err := mgr.AcquireVault(context.Background(), "local")
	if err != nil {
		t.Fatalf("AcquireVault: %v", err)
	}
	defer release()
	if vault.RootPath() != vaultPath {
		t.Fatalf("local notebook root = %s, want %s", vault.RootPath(), vaultPath)
	}
}
