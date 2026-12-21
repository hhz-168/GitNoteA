package gitops

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// runGitIn 在指定目錄執行真正的 git，僅作為測試的對照組（驗證互通性）。
func runGitIn(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return out
}

func newTestClient(t *testing.T) *Client {
	t.Helper()
	return NewClient(filepath.Join(t.TempDir(), "empty-hooks"), 30*time.Second, WithAllowFileProtocolForTest())
}

func initEmptyBareRepo(t *testing.T) string {
	t.Helper()
	bareDir := filepath.Join(t.TempDir(), "remote.git")
	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, bareDir, "init", "--bare", "--initial-branch=main")
	return bareDir
}

// C1：空遠端（沒有任何 commit）也能 clone、commit、push。
func TestInteropEmptyRemoteCloneCommitPush(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initEmptyBareRepo(t)
	client := newTestClient(t)
	destDir := filepath.Join(t.TempDir(), "repo")

	if err := client.Clone(ctx, bareDir, "main", destDir, nil); err != nil {
		t.Fatalf("clone empty remote failed: %v", err)
	}
	st, err := client.Status(ctx, destDir, "a/n", true)
	if err != nil || st.Branch != "main" || st.Dirty {
		t.Fatalf("unexpected status after empty clone: %+v err=%v", st, err)
	}

	if err := os.WriteFile(filepath.Join(destDir, "first.md"), []byte("---\ntitle: first\n---\n\nhello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Commit(ctx, destDir, "a/n", true, "first commit", "A", "a@e", false); err != nil {
		t.Fatalf("commit on unborn branch failed: %v", err)
	}
	if _, err := client.Push(ctx, destDir, "a/n", true, nil); err != nil {
		t.Fatalf("push to empty remote failed: %v", err)
	}

	if out := strings.TrimSpace(string(runGitIn(t, bareDir, "rev-parse", "refs/heads/main"))); len(out) != 40 {
		t.Fatalf("remote main not created, got %q", out)
	}
	st, err = client.Status(ctx, destDir, "a/n", true)
	if err != nil || !st.HasUpstream || st.Ahead != 0 || st.Behind != 0 {
		t.Fatalf("expected tracking branch synced after push, got %+v err=%v", st, err)
	}
}

// C2：指定分支不存在時，退回遠端預設分支，而不是直接失敗。
func TestInteropBranchFallbackToRemoteDefault(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := newTestClient(t)
	destDir := filepath.Join(t.TempDir(), "repo")

	if err := client.Clone(ctx, bareDir, "no-such-branch", destDir, nil); err != nil {
		t.Fatalf("expected fallback clone to succeed: %v", err)
	}
	st, err := client.Status(ctx, destDir, "a/n", true)
	if err != nil {
		t.Fatal(err)
	}
	if st.Branch != "main" {
		t.Fatalf("expected fallback to remote default branch main, got %q", st.Branch)
	}
	if _, err := os.Stat(filepath.Join(destDir, "README.md")); err != nil {
		t.Fatalf("expected worktree checkout: %v", err)
	}
}

// C15：CLI 以 core.autocrlf=true clone 的 repo，CRLF 工作檔不算變更、
// 且 commit 只會產生 LF blob（真 git 檢視也乾淨）。
func TestInteropCRLFOnlyChangesAreIgnored(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := newTestClient(t)
	destDir := filepath.Join(t.TempDir(), "repo")

	// 用真 git 建立 C15 的起始狀態：工作樹是 CRLF、index 是 LF blob。
	runGitIn(t, t.TempDir(), "-c", "core.autocrlf=true", "clone", "-q", "-b", "main", bareDir, destDir)
	runGitIn(t, destDir, "config", "core.autocrlf", "true")
	if out := strings.TrimSpace(string(runGitIn(t, destDir, "status", "--porcelain"))); out != "" {
		t.Fatalf("CLI clone should start clean, got:\n%s", out)
	}
	readme := filepath.Join(destDir, "README.md")
	rawReadme, err := os.ReadFile(readme)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawReadme), "\r\n") {
		t.Fatalf("expected CRLF worktree after CLI autocrlf clone, got %q", rawReadme)
	}

	st, err := client.Status(ctx, destDir, "a/n", true)
	if err != nil {
		t.Fatal(err)
	}
	if st.Dirty || len(st.ChangedFiles) != 0 {
		t.Fatalf("CRLF-only change must be ignored, got %+v", st)
	}

	newNote := filepath.Join(destDir, "工作", "新筆記.md")
	if err := os.WriteFile(newNote, []byte("---\ntitle: 新筆記\n---\n\n內容\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Commit(ctx, destDir, "a/n", true, "add note while CRLF dirty", "A", "a@e", false); err != nil {
		t.Fatalf("commit failed: %v", err)
	}
	if blob := string(runGitIn(t, destDir, "cat-file", "-p", "HEAD:README.md")); blob != "# Notes\n" {
		t.Fatalf("CRLF blob must not be committed, got %q", blob)
	}
	if st, err := client.Status(ctx, destDir, "a/n", true); err != nil || st.Dirty {
		t.Fatalf("worktree should stay clean after commit, got %+v err=%v", st, err)
	}
	if out := strings.TrimSpace(string(runGitIn(t, destDir, "status", "--porcelain"))); out != "" {
		t.Fatalf("real git reports diff after commit (C15):\n%s", out)
	}

	// 真正修改內容（仍為 CRLF）：staging 時要正規化成 LF blob。
	if err := os.WriteFile(readme, []byte("# Notes edited\r\nsecond\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st, err := client.Status(ctx, destDir, "a/n", true); err != nil || !st.Dirty {
		t.Fatalf("real content change must be dirty, got %+v err=%v", st, err)
	}
	if _, err := client.Commit(ctx, destDir, "a/n", true, "edit readme", "A", "a@e", false); err != nil {
		t.Fatalf("commit edited CRLF file failed: %v", err)
	}
	if blob := string(runGitIn(t, destDir, "cat-file", "-p", "HEAD:README.md")); blob != "# Notes edited\nsecond\n" {
		t.Fatalf("edited CRLF file must be staged as LF blob, got %q", blob)
	}
	if out := strings.TrimSpace(string(runGitIn(t, destDir, "status", "--porcelain"))); out != "" {
		t.Fatalf("real git reports dirty after EOL-normalized commit:\n%s", out)
	}
}

// C10：.trash 永遠不會被 commit。
func TestInteropTrashNeverCommitted(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := newTestClient(t)
	destDir := filepath.Join(t.TempDir(), "repo")

	if err := client.Clone(ctx, bareDir, "main", destDir, nil); err != nil {
		t.Fatal(err)
	}
	trashDir := filepath.Join(destDir, ".trash", "20260101")
	if err := os.MkdirAll(trashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trashDir, "deleted.md"), []byte("deleted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destDir, "real.md"), []byte("real\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Commit(ctx, destDir, "a/n", true, "commit real only", "A", "a@e", false); err != nil {
		t.Fatal(err)
	}

	tree := string(runGitIn(t, destDir, "ls-tree", "-r", "--name-only", "HEAD"))
	if strings.Contains(tree, ".trash") {
		t.Fatalf(".trash must never be committed, tree:\n%s", tree)
	}
	if !strings.Contains(tree, "real.md") {
		t.Fatalf("real.md missing from commit, tree:\n%s", tree)
	}
}

// C20：backup ref 只保留最新 20 筆。
func TestInteropBackupRefsPruned(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := newTestClient(t)
	destDir := filepath.Join(t.TempDir(), "repo")
	if err := client.Clone(ctx, bareDir, "main", destDir, nil); err != nil {
		t.Fatal(err)
	}

	r, err := gogit.PlainOpen(destDir)
	if err != nil {
		t.Fatal(err)
	}
	head, err := r.Head()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ {
		name := plumbing.ReferenceName(fmt.Sprintf("refs/webnote/backup/20260101-%06d-test", i))
		if err := r.Storer.SetReference(plumbing.NewHashReference(name, head.Hash())); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneBackupRefs(r, 20); err != nil {
		t.Fatal(err)
	}

	count := 0
	refs, err := r.References()
	if err != nil {
		t.Fatal(err)
	}
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		if strings.HasPrefix(string(ref.Name()), "refs/webnote/backup/") {
			count++
		}
		return nil
	})
	if count != 20 {
		t.Fatalf("expected 20 backup refs, got %d", count)
	}
	if _, err := r.Reference("refs/webnote/backup/20260101-000000-test", true); err == nil {
		t.Fatal("oldest backup ref should be pruned")
	}
	if _, err := r.Reference("refs/webnote/backup/20260101-000024-test", true); err != nil {
		t.Fatalf("newest backup ref should be kept: %v", err)
	}
}

// C8：autostash 還原遇到同一行衝突時，遠端版留原路徑、本地版落衝突副本。
func TestInteropAutostashConflictCopy(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := newTestClient(t)
	dirA := filepath.Join(t.TempDir(), "a", "repo")
	dirB := filepath.Join(t.TempDir(), "b", "repo")
	if err := client.Clone(ctx, bareDir, "main", dirA, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Clone(ctx, bareDir, "main", dirB, nil); err != nil {
		t.Fatal(err)
	}

	noteA := filepath.Join(dirA, "工作", "筆記一.md")
	noteB := filepath.Join(dirB, "工作", "筆記一.md")

	// A 修改最後一行並推送
	if err := os.WriteFile(noteA, []byte("---\ntitle: 筆記一\n---\n\n來自 A 的遠端版\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Commit(ctx, dirA, "a/n", true, "A edit", "A", "a@e", false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Push(ctx, dirA, "a/n", true, nil); err != nil {
		t.Fatal(err)
	}

	// B 有未提交的同檔同區修改
	if err := os.WriteFile(noteB, []byte("---\ntitle: 筆記一\n---\n\n來自 B 的本地版\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := client.Pull(ctx, dirB, "a/n", true, nil, "B", "b@e", true)
	if err != nil {
		t.Fatalf("autostash pull failed: %v", err)
	}
	if len(out.Response.Conflicts) != 1 {
		t.Fatalf("expected 1 conflict copy, got %+v", out.Response.Conflicts)
	}
	conflictPath := filepath.Join(dirB, filepath.FromSlash(out.Response.Conflicts[0].ConflictPath))
	origRaw, err := os.ReadFile(noteB)
	if err != nil {
		t.Fatal(err)
	}
	copyRaw, err := os.ReadFile(conflictPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(origRaw), "來自 A 的遠端版") {
		t.Fatalf("original path must keep remote version, got %q", origRaw)
	}
	if !strings.Contains(string(copyRaw), "來自 B 的本地版") {
		t.Fatalf("conflict copy must keep local version, got %q", copyRaw)
	}
	if strings.Contains(string(origRaw), "<<<<<<<") || strings.Contains(string(copyRaw), "<<<<<<<") {
		t.Fatal("conflict markers must not be written into notes")
	}
}

// C3/C6：FF pull 不動 .trash 與 ignored 檔、建立 backup ref；dirty + autostash=false 時工作樹不變。
func TestInteropFastForwardPreservesLocalOnlyFiles(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initBareRepoWithInitialCommit(t, "main")

	// 遠端加入 .gitignore（排除 ignored.md）
	seedDir := filepath.Join(t.TempDir(), "seed")
	runGitIn(t, t.TempDir(), "clone", bareDir, seedDir)
	if err := os.WriteFile(filepath.Join(seedDir, ".gitignore"), []byte("ignored.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, seedDir, "add", ".gitignore")
	runGitIn(t, seedDir, "-c", "user.name=Seed", "-c", "user.email=seed@example.com", "commit", "-m", "gitignore")
	runGitIn(t, seedDir, "push", "origin", "main")

	client := newTestClient(t)
	dirA := filepath.Join(t.TempDir(), "a", "repo")
	dirB := filepath.Join(t.TempDir(), "b", "repo")
	if err := client.Clone(ctx, bareDir, "main", dirA, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Clone(ctx, bareDir, "main", dirB, nil); err != nil {
		t.Fatal(err)
	}

	// A 更新 README 並推送
	if err := os.WriteFile(filepath.Join(dirA, "README.md"), []byte("# Notes updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Commit(ctx, dirA, "a/n", true, "update readme", "A", "a@e", false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Push(ctx, dirA, "a/n", true, nil); err != nil {
		t.Fatal(err)
	}

	// B 的本機專屬檔案：.trash 與 ignored
	trashFile := filepath.Join(dirB, ".trash", "20260101", "x.md")
	if err := os.MkdirAll(filepath.Dir(trashFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trashFile, []byte("trash"), 0o644); err != nil {
		t.Fatal(err)
	}
	ignoredFile := filepath.Join(dirB, "ignored.md")
	if err := os.WriteFile(ignoredFile, []byte("ignored"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := client.Status(ctx, dirB, "a/n", true)
	if err != nil {
		t.Fatal(err)
	}
	if st.Dirty {
		t.Fatalf(".trash and ignored files must not dirty status, got %+v", st.ChangedFiles)
	}

	out, err := client.Pull(ctx, dirB, "a/n", true, nil, "B", "b@e", false)
	if err != nil {
		t.Fatalf("clean FF pull failed: %v", err)
	}
	if out.Response.Strategy != "fast-forward" {
		t.Fatalf("expected fast-forward, got %q", out.Response.Strategy)
	}
	if len(out.UpsertPaths) != 1 || out.UpsertPaths[0] != "README.md" || len(out.DeletePaths) != 0 {
		t.Fatalf("unexpected diff paths: upsert=%v delete=%v", out.UpsertPaths, out.DeletePaths)
	}
	if raw, err := os.ReadFile(trashFile); err != nil || string(raw) != "trash" {
		t.Fatalf(".trash file must survive FF pull, got %q err=%v", raw, err)
	}
	if raw, err := os.ReadFile(ignoredFile); err != nil || string(raw) != "ignored" {
		t.Fatalf("ignored file must survive FF pull, got %q err=%v", raw, err)
	}

	r, err := gogit.PlainOpen(dirB)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := r.References()
	if err != nil {
		t.Fatal(err)
	}
	foundBackup := false
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		if strings.HasPrefix(string(ref.Name()), "refs/webnote/backup/") && strings.HasSuffix(string(ref.Name()), "-pre-pull-ff") {
			foundBackup = true
		}
		return nil
	})
	if !foundBackup {
		t.Fatal("expected refs/webnote/backup/*-pre-pull-ff to be created")
	}

	// C6：dirty + autostash=false → 拒絕且工作樹完全不變
	dirtyFile := filepath.Join(dirB, "工作", "筆記一.md")
	if err := os.WriteFile(dirtyFile, []byte("local edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Pull(ctx, dirB, "a/n", true, nil, "B", "b@e", false); !errors.Is(err, ErrDirtyWorktree) {
		t.Fatalf("expected ErrDirtyWorktree, got %v", err)
	}
	if raw, err := os.ReadFile(dirtyFile); err != nil || string(raw) != "local edit\n" {
		t.Fatalf("dirty worktree must be untouched, got %q err=%v", raw, err)
	}
}

// C4/C5：分叉但不同段落 → 自動合併無衝突副本；同段落 → 衝突副本 + pre-pull-merge backup。
func TestInteropDivergedMergeDifferentSections(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := newTestClient(t)
	dirA := filepath.Join(t.TempDir(), "a", "repo")
	dirB := filepath.Join(t.TempDir(), "b", "repo")
	if err := client.Clone(ctx, bareDir, "main", dirA, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Clone(ctx, bareDir, "main", dirB, nil); err != nil {
		t.Fatal(err)
	}

	noteA := filepath.Join(dirA, "工作", "筆記一.md")
	noteB := filepath.Join(dirB, "工作", "筆記一.md")

	// A 改 frontmatter 標題
	if err := os.WriteFile(noteA, []byte("---\ntitle: A 改標題\n---\n\n初始內容\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Commit(ctx, dirA, "a/n", true, "A title", "A", "a@e", false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Push(ctx, dirA, "a/n", true, nil); err != nil {
		t.Fatal(err)
	}

	// B 改內文（不同段落）
	if err := os.WriteFile(noteB, []byte("---\ntitle: 筆記一\n---\n\nB 改內文\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Commit(ctx, dirB, "a/n", true, "B body", "B", "b@e", false); err != nil {
		t.Fatal(err)
	}

	out, err := client.Pull(ctx, dirB, "a/n", true, nil, "B", "b@e", false)
	if err != nil {
		t.Fatalf("diverged pull failed: %v", err)
	}
	if out.Response.Strategy != "merge" {
		t.Fatalf("expected merge strategy, got %q", out.Response.Strategy)
	}
	if len(out.Response.Conflicts) != 0 {
		t.Fatalf("different sections must merge cleanly, got conflicts %+v", out.Response.Conflicts)
	}
	raw, err := os.ReadFile(noteB)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "A 改標題") || !strings.Contains(string(raw), "B 改內文") {
		t.Fatalf("merged note lost content: %q", raw)
	}

	r, err := gogit.PlainOpen(dirB)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := r.References()
	if err != nil {
		t.Fatal(err)
	}
	foundBackup := false
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		if strings.HasPrefix(string(ref.Name()), "refs/webnote/backup/") && strings.HasSuffix(string(ref.Name()), "-pre-pull-merge") {
			foundBackup = true
		}
		return nil
	})
	if !foundBackup {
		t.Fatal("expected refs/webnote/backup/*-pre-pull-merge to be created")
	}
	if _, err := client.Push(ctx, dirB, "a/n", true, nil); err != nil {
		t.Fatalf("push after clean merge failed: %v", err)
	}
}

// C9：autostash 快照完成後程序若被殺，下次開啟能自動還原，且不重複套用。
func TestInteropAutostashCrashRecovery(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := newTestClient(t)
	destDir := filepath.Join(t.TempDir(), "repo")
	if err := client.Clone(ctx, bareDir, "main", destDir, nil); err != nil {
		t.Fatal(err)
	}

	note := filepath.Join(destDir, "工作", "筆記一.md")
	draft := "---\ntitle: 筆記一\n---\n\n未提交草稿\n"
	if err := os.WriteFile(note, []byte(draft), 0o644); err != nil {
		t.Fatal(err)
	}

	r, wt, err := client.openRepo(destDir)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := snapshotWorktree(destDir, r, wt)
	if err != nil {
		t.Fatal(err)
	}
	if snap == nil {
		t.Fatal("expected a snapshot for dirty worktree")
	}
	// 模擬程序在 cleanForPull 之後被殺：工作樹已回到 HEAD，CURRENT 仍在。
	if raw, _ := os.ReadFile(note); string(raw) == draft {
		t.Fatal("worktree should be cleaned before crash simulation")
	}

	r2, wt2, err := client.openRepo(destDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.recoverAutostash(destDir, r2, wt2); err != nil {
		t.Fatalf("recoverAutostash failed: %v", err)
	}
	if raw, err := os.ReadFile(note); err != nil || string(raw) != draft {
		t.Fatalf("crash recovery must restore draft, got %q err=%v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(destDir, autostashRoot, "CURRENT")); !os.IsNotExist(err) {
		t.Fatal("CURRENT must be removed after recovery")
	}
	// 冪等：再跑一次不應報錯或改動內容。
	if err := client.recoverAutostash(destDir, r2, wt2); err != nil {
		t.Fatalf("second recovery must be a no-op: %v", err)
	}
	if raw, _ := os.ReadFile(note); string(raw) != draft {
		t.Fatalf("second recovery changed content: %q", raw)
	}
}

// C13：401/403 → ErrGitAuthFailed，且錯誤訊息不得含 token。
func TestInteropCloneAuthFailureMapsError(t *testing.T) {
	client := newTestClient(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	const token = "super-secret-token"
	err := client.Clone(context.Background(), srv.URL+"/a/b.git", "main", filepath.Join(t.TempDir(), "repo"), &AuthOptions{Username: "u", Token: token})
	if !errors.Is(err, ErrGitAuthFailed) {
		t.Fatalf("expected ErrGitAuthFailed, got %v", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error message leaks token: %v", err)
	}
}

// C14：clone 到 LFS repo 時要回 ErrUnsupportedRepoFormat，且清掉 .partial。
func TestInteropCloneRejectsLFSRepo(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initEmptyBareRepo(t)
	seedDir := filepath.Join(t.TempDir(), "seed")
	runGitIn(t, t.TempDir(), "clone", bareDir, seedDir)
	if err := os.WriteFile(filepath.Join(seedDir, ".gitattributes"), []byte("*.bin filter=lfs diff=lfs merge=lfs -text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seedDir, "big.bin"), []byte("version https://git-lfs.github.com/spec/v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, seedDir, "add", "-A")
	runGitIn(t, seedDir, "-c", "user.name=Seed", "-c", "user.email=seed@example.com", "commit", "-m", "lfs")
	runGitIn(t, seedDir, "push", "origin", "HEAD:main")

	client := newTestClient(t)
	destDir := filepath.Join(t.TempDir(), "repo")
	err := client.Clone(ctx, bareDir, "main", destDir, nil)
	if !errors.Is(err, ErrUnsupportedRepoFormat) {
		t.Fatalf("expected ErrUnsupportedRepoFormat, got %v", err)
	}
	if _, err := os.Stat(destDir); !os.IsNotExist(err) {
		t.Fatalf("destination must not be committed on format rejection")
	}
	if _, err := os.Stat(destDir + PartialSuffix); !os.IsNotExist(err) {
		t.Fatalf(".partial must be cleaned on format rejection")
	}
}

// C15 補強：CLI 留下的損毀／不相容 index 只重建 index，不動工作樹。
func TestInteropRebuildsUnreadableIndex(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := newTestClient(t)
	destDir := filepath.Join(t.TempDir(), "repo")
	if err := client.Clone(ctx, bareDir, "main", destDir, nil); err != nil {
		t.Fatal(err)
	}

	// 模擬 CLI 的 index 版本 go-git 讀不動：寫入垃圾內容。
	if err := os.WriteFile(filepath.Join(destDir, ".git", "index"), []byte("DIRC\x00garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := client.Status(ctx, destDir, "a/n", true)
	if err != nil {
		t.Fatalf("status must recover from unreadable index: %v", err)
	}
	if st.Dirty {
		t.Fatalf("rebuild must not dirty worktree, got %+v", st.ChangedFiles)
	}
	// 真 git 也要能讀回重建後的 index。
	if out := strings.TrimSpace(string(runGitIn(t, destDir, "status", "--porcelain"))); out != "" {
		t.Fatalf("real git reports dirty after index rebuild:\n%s", out)
	}
}

func TestInteropRejectsUnsupportedFormats(t *testing.T) {
	client := newTestClient(t)

	lfsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(lfsDir, ".gitattributes"), []byte("*.bin filter=lfs diff=lfs merge=lfs -text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureConsistent(lfsDir); !errors.Is(err, ErrUnsupportedRepoFormat) {
		t.Fatalf("expected LFS repo rejected, got %v", err)
	}

	shaDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(shaDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shaDir, ".git", "config"), []byte("[extensions]\n\tobjectFormat = sha256\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureConsistent(shaDir); !errors.Is(err, ErrUnsupportedRepoFormat) {
		t.Fatalf("expected sha256 repo rejected, got %v", err)
	}

	refDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(refDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refDir, ".git", "config"), []byte("[extensions]\n\trefStorage = reftable\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureConsistent(refDir); !errors.Is(err, ErrUnsupportedRepoFormat) {
		t.Fatalf("expected reftable repo rejected, got %v", err)
	}
}
