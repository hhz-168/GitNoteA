package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
)

// gitCLI 在指定目錄執行真正的 git；只用來準備／檢查本機 bare remote，不是產品執行路徑。
func gitCLI(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initBareRemoteForTest(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git CLI not available; migration integration test needs it to inspect the bare remote")
	}
	bare := filepath.Join(t.TempDir(), "remote.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCLI(t, bare, "init", "--bare", "--initial-branch=main")
	return bare
}

// fakeGiteaRepoServer 只實作本流程用到的兩個端點：建立儲存庫與讀取單一儲存庫。
// clone_url 指向本機 bare repo，讓 clone / commit / push 全走真實 go-git 流程。
func fakeGiteaRepoServer(t *testing.T, bare, fullName string, canPush bool) *httptest.Server {
	t.Helper()
	payload := func() []byte {
		body, err := json.Marshal(map[string]any{
			"id":             1,
			"full_name":      fullName,
			"name":           fullName[strings.Index(fullName, "/")+1:],
			"private":        true,
			"clone_url":      bare,
			"default_branch": "main",
			"size":           0,
			"permissions":    map[string]any{"push": canPush},
		})
		if err != nil {
			t.Fatalf("marshal fake repo: %v", err)
		}
		return body
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/user/repos":
			_, _ = w.Write(payload())
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/"):
			_, _ = w.Write(payload())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

type localNotebookFixture struct {
	mgr        *WorkspaceManager
	db         *appdb.DB
	userID     string
	localVault string
}

func newLocalNotebookFixture(t *testing.T, mockURL string) *localNotebookFixture {
	t.Helper()
	tmp := t.TempDir()
	localVault := filepath.Join(tmp, "vault")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cipher, err := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "company-gitea", Type: "gitea", Name: "Gitea",
		BaseURL: mockURL, InternalURL: mockURL,
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace: config.WorkspaceConfig{RootDir: filepath.Join(tmp, "users"), IdleTTLMinutes: 5, MaxConcurrentClones: 1},
		Vault:     config.VaultConfig{Path: localVault, IgnoreDirs: []string{".git", ".trash"}},
		Index:     config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
		Auth:      config.AuthConfig{Enabled: false},
	}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 30*time.Second, gitops.WithAllowFileProtocolForTest())
	mgr := NewWorkspaceManager(cfg, db, auth, gitClient, nil)
	t.Cleanup(mgr.Close)

	encTok, err := cipher.Encrypt("tok")
	if err != nil {
		t.Fatal(err)
	}
	u, _, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID: "company-gitea", ProviderType: "gitea", Host: mockURL,
		RemoteUserID: "1", Login: "alice", DisplayName: "Alice", Email: "alice@example.com",
		EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetSystemSetting(appdb.SettingLocalNotebook, "1"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.initLocalWorkspace(context.Background()); err != nil {
		t.Fatalf("init local workspace: %v", err)
	}
	return &localNotebookFixture{mgr: mgr, db: db, userID: u.ID, localVault: localVault}
}

func TestPublishLocalNotebookMigratesNotesAndClearsLocalMode(t *testing.T) {
	bare := initBareRemoteForTest(t)
	const fullName = "alice/migrated"
	mock := fakeGiteaRepoServer(t, bare, fullName, true)
	defer mock.Close()
	f := newLocalNotebookFixture(t, mock.URL)

	writeNote(t, filepath.Join(f.localVault, "notes", "alpha.md"), "---\ntitle: Alpha\n---\n\nalpha body")
	writeNote(t, filepath.Join(f.localVault, "notes", "beta.md"), "---\ntitle: Beta\n---\n\nbeta body")
	writeNote(t, filepath.Join(f.localVault, "notes", "attachments", "pic.png"), "png")
	writeNote(t, filepath.Join(f.localVault, "repos", "old", "skipped.md"), "---\ntitle: skipped\n---\n")
	writeNote(t, filepath.Join(f.localVault, ".trash", "gone.md"), "---\ntitle: gone\n---\n")

	summary, err := f.mgr.PublishLocalNotebook(context.Background(), f.userID, model.CreateRepoRequest{Name: "migrated"})
	if err != nil {
		t.Fatalf("PublishLocalNotebook: %v", err)
	}
	if summary == nil || summary.RepoFullName != fullName || summary.LocalOnly {
		t.Fatalf("unexpected summary: %+v", summary)
	}

	// 遠端（bare repo）應有筆記，且不含 repos/ 與 .trash/
	tree := gitCLI(t, bare, "ls-tree", "-r", "--name-only", "main")
	for _, want := range []string{"notes/alpha.md", "notes/beta.md", "notes/attachments/pic.png"} {
		if !strings.Contains(tree, want) {
			t.Fatalf("remote tree missing %q:\n%s", want, tree)
		}
	}
	for _, unwanted := range []string{"repos/", ".trash/"} {
		if strings.Contains(tree, unwanted) {
			t.Fatalf("remote tree must not contain %q:\n%s", unwanted, tree)
		}
	}

	// 本機原檔已搬走，但 repos/（其他 clone）與 .trash/ 必須保留
	if _, err := os.Stat(filepath.Join(f.localVault, "notes")); !os.IsNotExist(err) {
		t.Fatalf("migrated local notes should be pruned, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.localVault, "repos", "old", "skipped.md")); err != nil {
		t.Fatalf("repos/ must be preserved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.localVault, ".trash", "gone.md")); err != nil {
		t.Fatalf(".trash/ must be preserved: %v", err)
	}

	// 本機筆記模式應關閉，且目前工作區已切到新 Git 副本
	if f.mgr.LocalNotebookEnabled() {
		t.Fatal("local notebook setting must be cleared after a successful publish")
	}
	if f.mgr.LocalNotebookActive() {
		t.Fatal("local notebook must no longer be the active workspace")
	}
	ws, err := f.mgr.requireGitWorkspace(f.userID)
	if err != nil {
		t.Fatalf("requireGitWorkspace: %v", err)
	}
	if ws.RepoFullName != fullName {
		t.Fatalf("active workspace = %q, want %q", ws.RepoFullName, fullName)
	}
	if _, err := os.Stat(filepath.Join(ws.LocalPath, "notes", "alpha.md")); err != nil {
		t.Fatalf("clone should contain migrated note: %v", err)
	}

	// 清單不應再出現「未連結的本機筆記」
	resp, err := f.mgr.ListReposLocalOnly(context.Background(), f.userID, false)
	if err != nil {
		t.Fatalf("ListReposLocalOnly: %v", err)
	}
	if resp.CurrentWorkspace == nil || resp.CurrentWorkspace.LocalOnly {
		t.Fatalf("current workspace should be the linked Git repo, got %+v", resp.CurrentWorkspace)
	}
	if len(resp.ClonedWorkspaces) != 1 || resp.ClonedWorkspaces[0].LocalOnly {
		t.Fatalf("expected exactly the linked repo in the list, got %+v", resp.ClonedWorkspaces)
	}
}

func TestPublishLocalNotebookFailureKeepsLocalNotes(t *testing.T) {
	bare := initBareRemoteForTest(t)
	const fullName = "alice/denied"
	mock := fakeGiteaRepoServer(t, bare, fullName, false) // 沒有 push 權限：clone 前就失敗
	defer mock.Close()
	f := newLocalNotebookFixture(t, mock.URL)

	note := filepath.Join(f.localVault, "notes", "keep.md")
	writeNote(t, note, "---\ntitle: Keep\n---\n\nmust survive")

	_, err := f.mgr.PublishLocalNotebook(context.Background(), f.userID, model.CreateRepoRequest{Name: "denied"})
	if err == nil {
		t.Fatal("expected publish failure when push permission is missing")
	}
	if !errors.Is(err, ErrRepoNoPushPerm) {
		t.Fatalf("expected ErrRepoNoPushPerm, got %v", err)
	}

	// 失敗後原檔不動，仍可使用本機筆記
	if _, statErr := os.Stat(note); statErr != nil {
		t.Fatalf("local note must remain after failed publish: %v", statErr)
	}
	if !f.mgr.LocalNotebookEnabled() || !f.mgr.LocalNotebookActive() {
		t.Fatal("local notebook mode should remain active after a failed publish")
	}
	if _, statErr := f.mgr.requireGitWorkspace(f.userID); statErr == nil {
		t.Fatal("active workspace must be switched back to local notebook after failure")
	}
}
