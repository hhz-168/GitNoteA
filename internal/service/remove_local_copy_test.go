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
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
)

// removeLocalFixture 建立「一個使用者 + 一個已 Clone 工作區（真實 git repo）」的環境。
type removeLocalFixture struct {
	mgr  *WorkspaceManager
	db   *appdb.DB
	dir  string
	ws   appdb.Workspace
	user appdb.User
}

func newRemoveLocalFixture(t *testing.T, dirty bool) *removeLocalFixture {
	t.Helper()
	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cipher, _ := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "gitea", Type: "gitea", Name: "Gitea",
		BaseURL: "http://127.0.0.1:1", InternalURL: "http://127.0.0.1:1",
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Workspace: config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5}}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	mgr := NewWorkspaceManager(cfg, db, auth, gitops.NewClient(filepath.Join(tmp, "hooks"), 10*time.Second), nil)
	t.Cleanup(mgr.Close)

	encTok, _ := cipher.Encrypt("tok")
	u, conn, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID: "gitea", ProviderType: "gitea", Host: "http://127.0.0.1:1",
		RemoteUserID: "1", Login: "alice", EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(wsRoot, u.ID, "repos", conn.ID, "alice__notes--aaaa")
	initLocalGitRepo(t, dir)
	if dirty {
		if err := os.WriteFile(filepath.Join(dir, "draft.md"), []byte("未提交"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := db.UpsertWorkspace(appdb.Workspace{
		UserID: u.ID, ConnectionID: conn.ID, RepoFullName: "alice/notes",
		CloneURL: "http://127.0.0.1:1/alice/notes.git", Branch: "main", IsPrivate: true, LocalPath: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetActiveWorkspace(u.ID, ws.ID); err != nil {
		t.Fatal(err)
	}
	// 建一個索引檔，驗證刪除時會一併清掉
	idxPath, err := mgr.workspaceIndexDBPath(u.ID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(idxPath, []byte("idx"), 0o644); err != nil {
		t.Fatal(err)
	}

	return &removeLocalFixture{mgr: mgr, db: db, dir: dir, ws: ws, user: u}
}

// 有未同步變更時 force=false 必須拒絕並帶出檔案清單，且完全不動磁碟。
func TestRemoveLocalCopyRefusesDirtyWithoutForce(t *testing.T) {
	f := newRemoveLocalFixture(t, true)

	_, err := f.mgr.RemoveLocalCopy(context.Background(), f.user.ID, "alice/notes", false)
	if !errors.Is(err, ErrWorkspaceDirty) {
		t.Fatalf("expected ErrWorkspaceDirty, got %v", err)
	}
	var dirty *WorkspaceDirtyError
	if !errors.As(err, &dirty) {
		t.Fatalf("expected *WorkspaceDirtyError, got %T", err)
	}
	if len(dirty.ChangedFiles) != 1 || dirty.ChangedFiles[0].Path != "draft.md" {
		t.Fatalf("expected draft.md in changed files, got %+v", dirty.ChangedFiles)
	}
	if _, statErr := os.Stat(filepath.Join(f.dir, "draft.md")); statErr != nil {
		t.Fatalf("dirty file must be untouched, stat err=%v", statErr)
	}
	if _, err := f.db.GetWorkspaceByRepo(f.user.ID, f.ws.ConnectionID, "alice/notes"); err != nil {
		t.Fatalf("workspace record must stay, err=%v", err)
	}
}

// force=true 時即使有變更也刪除：目錄、索引檔、DB 紀錄全部清掉。
func TestRemoveLocalCopyForceDeletesEverything(t *testing.T) {
	f := newRemoveLocalFixture(t, true)
	idxPath, _ := f.mgr.workspaceIndexDBPath(f.user.ID, f.ws.ID)

	res, err := f.mgr.RemoveLocalCopy(context.Background(), f.user.ID, "alice/notes", true)
	if err != nil {
		t.Fatalf("RemoveLocalCopy failed: %v", err)
	}
	if !res.ActiveRemoved {
		t.Fatal("expected ActiveRemoved=true when deleting the active workspace")
	}
	if res.FreedBytes <= 0 {
		t.Fatalf("expected positive freed bytes, got %d", res.FreedBytes)
	}
	if _, statErr := os.Stat(f.dir); !os.IsNotExist(statErr) {
		t.Fatalf("repo dir should be gone, stat err=%v", statErr)
	}
	if _, statErr := os.Stat(idxPath); !os.IsNotExist(statErr) {
		t.Fatalf("index db should be gone, stat err=%v", statErr)
	}
	if _, err := f.db.GetWorkspaceByID(f.ws.ID); err == nil {
		t.Fatal("workspace record should be deleted")
	}
	// 作用中指標必須被清空，否則後續請求會指向不存在的庫
	if _, err := f.db.GetWorkspaceByUserID(f.user.ID); !errors.Is(err, appdb.ErrNotFound) {
		t.Fatalf("active workspace pointer should be cleared, got %v", err)
	}
	// 清單不應再出現該庫
	resp, err := f.mgr.ListReposLocalOnly(context.Background(), f.user.ID, false)
	if err != nil {
		t.Fatalf("ListReposLocalOnly: %v", err)
	}
	if len(resp.ClonedWorkspaces) != 0 {
		t.Fatalf("expected empty cloned list, got %+v", resp.ClonedWorkspaces)
	}
}

// 乾淨的庫不需 force 即可刪除；repo 名稱比對不分大小寫。
func TestRemoveLocalCopyCleanRepoWithoutForce(t *testing.T) {
	f := newRemoveLocalFixture(t, false)

	res, err := f.mgr.RemoveLocalCopy(context.Background(), f.user.ID, "ALICE/Notes", false)
	if err != nil {
		t.Fatalf("RemoveLocalCopy failed: %v", err)
	}
	if !res.ActiveRemoved {
		t.Fatal("expected ActiveRemoved=true")
	}
	if _, statErr := os.Stat(f.dir); !os.IsNotExist(statErr) {
		t.Fatalf("repo dir should be gone, stat err=%v", statErr)
	}
}

// 不存在的庫回傳 ErrWorkspaceNotFound；非法名稱不應被當成路徑。
func TestRemoveLocalCopyRejectsUnknownAndUnsafeInput(t *testing.T) {
	f := newRemoveLocalFixture(t, false)

	if _, err := f.mgr.RemoveLocalCopy(context.Background(), f.user.ID, "alice/nope", true); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("expected ErrWorkspaceNotFound, got %v", err)
	}
	if _, err := f.mgr.RemoveLocalCopy(context.Background(), f.user.ID, "   ", true); !errors.Is(err, ErrInvalidRelPath) {
		t.Fatalf("expected ErrInvalidRelPath for blank name, got %v", err)
	}
	if _, err := f.mgr.RemoveLocalCopy(context.Background(), "../bad", "alice/notes", true); !errors.Is(err, ErrInvalidRelPath) {
		t.Fatalf("expected ErrInvalidRelPath for unsafe user id, got %v", err)
	}
	if _, statErr := os.Stat(f.dir); statErr != nil {
		t.Fatalf("repo dir must be untouched, stat err=%v", statErr)
	}
}

// 目錄已被手動刪掉時，仍應清掉 DB 紀錄（不視為失敗）。
func TestRemoveLocalCopyCleansRecordWhenDirAlreadyGone(t *testing.T) {
	f := newRemoveLocalFixture(t, false)
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}

	if _, err := f.mgr.RemoveLocalCopy(context.Background(), f.user.ID, "alice/notes", false); err != nil {
		t.Fatalf("RemoveLocalCopy should succeed for missing dir, got %v", err)
	}
	if _, err := f.db.GetWorkspaceByID(f.ws.ID); err == nil {
		t.Fatal("workspace record should be deleted")
	}
}
