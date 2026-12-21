package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/gitops"
)

// initBareRemoteWithBranches 建立一個有 main 與 feature 兩個分支（README 內容不同）的本機 bare remote。
func initBareRemoteWithBranches(t *testing.T) string {
	t.Helper()
	bare := initBareRemoteForTest(t)
	work := filepath.Join(t.TempDir(), "seed")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCLI(t, work, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("main branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCLI(t, work, "add", "-A")
	gitCLI(t, work, "-c", "user.name=Test", "-c", "user.email=test@local", "commit", "-m", "main")
	gitCLI(t, work, "remote", "add", "origin", bare)
	gitCLI(t, work, "push", "origin", "main")
	gitCLI(t, work, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("feature branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCLI(t, work, "add", "-A")
	gitCLI(t, work, "-c", "user.name=Test", "-c", "user.email=test@local", "commit", "-m", "feature")
	gitCLI(t, work, "push", "origin", "feature")
	return bare
}

// fakeGiteaBranchServer 在既有 fakeGiteaRepoServer 的基礎上多提供分支清單端點。
func fakeGiteaBranchServer(t *testing.T, bare, fullName string) *httptest.Server {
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
			"permissions":    map[string]any{"push": true},
		})
		if err != nil {
			t.Fatalf("marshal fake repo: %v", err)
		}
		return body
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/"+fullName+"/branches":
			_, _ = w.Write([]byte(`[{"name":"zeta"},{"name":"feature"},{"name":"main"}]`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/"):
			_, _ = w.Write(payload())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestListRepoBranchesOrdersDefaultFirst(t *testing.T) {
	bare := initBareRemoteWithBranches(t)
	mock := fakeGiteaBranchServer(t, bare, "alice/notes")
	defer mock.Close()
	f := newLocalNotebookFixture(t, mock.URL)

	resp, err := f.mgr.ListRepoBranches(context.Background(), f.userID, "alice/notes")
	if err != nil {
		t.Fatalf("ListRepoBranches: %v", err)
	}
	if resp.DefaultBranch != "main" {
		t.Fatalf("expected default branch main, got %q", resp.DefaultBranch)
	}
	want := []string{"main", "feature", "zeta"}
	if len(resp.Items) != len(want) {
		t.Fatalf("expected %d branches, got %+v", len(want), resp.Items)
	}
	for i, name := range want {
		if resp.Items[i].Name != name {
			t.Fatalf("branch[%d] = %q, want %q (items=%+v)", i, resp.Items[i].Name, name, resp.Items)
		}
	}
	if !resp.Items[0].IsDefault || resp.Items[1].IsDefault || resp.Items[2].IsDefault {
		t.Fatalf("only the default branch should be flagged: %+v", resp.Items)
	}
}

func TestSelectAndCloneUsesChosenBranchAndKeepsItFixed(t *testing.T) {
	bare := initBareRemoteWithBranches(t)
	mock := fakeGiteaBranchServer(t, bare, "alice/notes")
	defer mock.Close()
	f := newLocalNotebookFixture(t, mock.URL)

	summary, err := f.mgr.selectAndClone(context.Background(), f.userID, "alice/notes", "feature", nil)
	if err != nil {
		t.Fatalf("selectAndClone with branch: %v", err)
	}
	if summary.Branch != "feature" {
		t.Fatalf("expected workspace branch feature, got %q", summary.Branch)
	}
	stored, err := f.db.GetWorkspaceByID(summary.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Branch != "feature" {
		t.Fatalf("stored branch = %q, want feature", stored.Branch)
	}
	if got := gitCLI(t, stored.LocalPath, "rev-parse", "--abbrev-ref", "HEAD"); got != "feature" {
		t.Fatalf("HEAD branch = %q, want feature", got)
	}
	readme, err := os.ReadFile(filepath.Join(stored.LocalPath, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "feature branch") {
		t.Fatalf("expected feature branch content, got %q", string(readme))
	}

	// 本機已有副本：即使之後請求其他分支，也只重用該副本，分支維持不變（不可切換）。
	again, err := f.mgr.selectAndClone(context.Background(), f.userID, "alice/notes", "main", nil)
	if err != nil {
		t.Fatalf("selectAndClone reuse: %v", err)
	}
	if again.Branch != "feature" {
		t.Fatalf("branch must stay fixed on reuse, got %q", again.Branch)
	}
}

func TestSelectAndCloneRejectsUnknownBranch(t *testing.T) {
	bare := initBareRemoteWithBranches(t)
	mock := fakeGiteaBranchServer(t, bare, "alice/notes")
	defer mock.Close()
	f := newLocalNotebookFixture(t, mock.URL)

	if _, err := f.mgr.selectAndClone(context.Background(), f.userID, "alice/notes", "nope", nil); !errors.Is(err, ErrBranchNotFound) {
		t.Fatalf("expected ErrBranchNotFound, got %v", err)
	}
	if _, err := f.mgr.selectAndClone(context.Background(), f.userID, "alice/notes", "bad..name", nil); !errors.Is(err, gitops.ErrInvalidGitParam) {
		t.Fatalf("expected ErrInvalidGitParam, got %v", err)
	}
}
