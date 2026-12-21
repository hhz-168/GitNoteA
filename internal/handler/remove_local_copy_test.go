package handler

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/model"
)

// end-to-end：clone → 未同步變更被攔截（409 WORKSPACE_DIRTY 帶檔案清單）→ force 刪除
// → 資料夾、DB 紀錄、清單全部消失，且不影響其他用戶。
func TestRemoveLocalCopyEndToEnd(t *testing.T) {
	env := newCloneEnv(t)
	alice := env.as(env.aliceCookie)
	bob := env.as(env.bobCookie)

	localPath := func(repo string) string {
		t.Helper()
		all, err := env.appDB.ListAllWorkspaces()
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range all {
			if w.RepoFullName == repo {
				return w.LocalPath
			}
		}
		t.Fatalf("workspace %s not found in db", repo)
		return ""
	}

	selectOK(t, alice, "alice/repo-a")
	dirA := localPath("alice/repo-a")
	if _, err := os.Stat(dirA); err != nil {
		t.Fatalf("cloned dir missing: %v", err)
	}

	// 另一個用戶的庫必須完全不受影響
	selectOK(t, bob, "bob/notes")
	dirBob := localPath("bob/notes")

	// 製造未提交變更
	if err := os.WriteFile(filepath.Join(dirA, "draft.md"), []byte("# 未提交\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. force=false：409 + changedFiles
	rec := alice(http.MethodPost, "/api/v1/workspace/remove-local", `{"repoFullName":"alice/repo-a"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d %s", rec.Code, rec.Body.String())
	}
	var dirtyBody struct {
		Code         string                 `json:"code"`
		Error        string                 `json:"error"`
		ChangedFiles []model.GitChangedFile `json:"changedFiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dirtyBody); err != nil {
		t.Fatal(err)
	}
	if dirtyBody.Code != "WORKSPACE_DIRTY" {
		t.Fatalf("expected WORKSPACE_DIRTY, got %q (%s)", dirtyBody.Code, rec.Body.String())
	}
	found := false
	for _, f := range dirtyBody.ChangedFiles {
		if f.Path == "draft.md" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected draft.md in changedFiles, got %+v", dirtyBody.ChangedFiles)
	}
	if _, err := os.Stat(filepath.Join(dirA, "draft.md")); err != nil {
		t.Fatalf("dirty worktree must be untouched after refusal, err=%v", err)
	}

	// 2. force=true：真的刪除
	rec = alice(http.MethodPost, "/api/v1/workspace/remove-local", `{"repoFullName":"alice/repo-a","force":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	var ok struct {
		OK         bool  `json:"ok"`
		FreedBytes int64 `json:"freedBytes"`
		WasActive  bool  `json:"wasActive"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ok); err != nil {
		t.Fatal(err)
	}
	if !ok.OK || ok.FreedBytes <= 0 || !ok.WasActive {
		t.Fatalf("unexpected response: %+v", ok)
	}
	if _, err := os.Stat(dirA); !os.IsNotExist(err) {
		t.Fatalf("local dir should be gone, stat err=%v", err)
	}

	// 3. 清單不再列出，遠端項目回到「未 clone」
	var reposResp model.WorkspaceReposResponse
	rec = alice(http.MethodGet, "/api/v1/workspace/repos?localOnly=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list failed: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reposResp); err != nil {
		t.Fatal(err)
	}
	if len(reposResp.ClonedWorkspaces) != 0 {
		t.Fatalf("cloned list should be empty, got %+v", reposResp.ClonedWorkspaces)
	}
	if reposResp.CurrentWorkspace != nil {
		t.Fatalf("current workspace should be cleared, got %+v", reposResp.CurrentWorkspace)
	}

	// 刪掉作用中的庫之後，筆記 API 應回到「尚未選庫」而不是 500
	rec = alice(http.MethodGet, "/api/v1/notes", "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "WORKSPACE_NOT_SELECTED") {
		t.Fatalf("expected 409 WORKSPACE_NOT_SELECTED, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Bob 不受影響
	if _, err := os.Stat(dirBob); err != nil {
		t.Fatalf("bob's workspace must survive: %v", err)
	}
	rec = bob(http.MethodGet, "/api/v1/notes", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("bob notes should still work, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. 重複刪除 → 404
	rec = alice(http.MethodPost, "/api/v1/workspace/remove-local", `{"repoFullName":"alice/repo-a","force":true}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for already removed repo, got %d %s", rec.Code, rec.Body.String())
	}

	// 6. 空名稱 → 400
	rec = alice(http.MethodPost, "/api/v1/workspace/remove-local", `{"repoFullName":"  "}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for blank repo name, got %d %s", rec.Code, rec.Body.String())
	}
}

