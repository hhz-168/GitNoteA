package gitops

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not installed; skipping gitops test")
	}
}

func initBareRepoWithInitialCommit(t *testing.T, initialBranch string) string {
	t.Helper()
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "remote.git")
	seedDir := filepath.Join(tmp, "seed")

	run := func(dir string, args ...string) {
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
	}

	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(bareDir, "init", "--bare", "--initial-branch="+initialBranch)

	run(tmp, "clone", bareDir, seedDir)
	run(seedDir, "checkout", "-B", initialBranch)
	_ = os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("# Notes\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(seedDir, "工作"), 0o755)
	_ = os.WriteFile(filepath.Join(seedDir, "工作", "筆記一.md"), []byte("---\ntitle: 筆記一\n---\n\n初始內容\n"), 0o644)
	run(seedDir, "add", "-A")
	run(seedDir, "-c", "user.name=Seed", "-c", "user.email=seed@example.com", "commit", "-m", "initial")
	run(seedDir, "push", "-u", "origin", initialBranch)

	return bareDir
}

func TestValidateCloneURLBlocksFileByDefault(t *testing.T) {
	if err := ValidateCloneURL("file:///tmp/repo.git", false); err == nil {
		t.Fatal("expected file:// rejected when allowFile=false")
	}
	if err := ValidateCloneURL("ssh://git@github.com/a/b.git", false); err == nil {
		t.Fatal("expected ssh:// rejected")
	}
	if err := ValidateCloneURL("https://user:pass@github.com/a/b.git", false); err == nil {
		t.Fatal("expected embedded credentials rejected")
	}
	if err := ValidateCloneURL("https://github.com/a/b.git", false); err != nil {
		t.Fatalf("expected https URL allowed, got %v", err)
	}
}

func TestGitOpsFullWorkflowAndConflictHandling(t *testing.T) {
	requireGit(t)
	ctx := context.Background()

	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := NewClient(filepath.Join(t.TempDir(), "empty-hooks"), 30*time.Second, WithAllowFileProtocolForTest())
	if !client.Available() {
		t.Fatal("expected git available")
	}

	userADir := filepath.Join(t.TempDir(), "userA", "repo")
	userBDir := filepath.Join(t.TempDir(), "userB", "repo")

	// 1. User A 與 User B 各自 Clone
	if err := client.Clone(ctx, bareDir, "main", userADir, nil); err != nil {
		t.Fatalf("Clone A failed: %v", err)
	}
	if err := client.Clone(ctx, bareDir, "main", userBDir, nil); err != nil {
		t.Fatalf("Clone B failed: %v", err)
	}

	// 驗證 .trash 被本地排除，不弄髒剛 clone 的工作樹
	_ = os.MkdirAll(filepath.Join(userADir, ".trash", "123"), 0o755)
	_ = os.WriteFile(filepath.Join(userADir, ".trash", "123", "deleted.md"), []byte("trash"), 0o644)

	stA, err := client.Status(ctx, userADir, "alice/notes", true)
	if err != nil {
		t.Fatal(err)
	}
	if stA.Dirty || stA.Branch != "main" {
		t.Fatalf("expected clean main branch ignoring .trash, got %+v", stA)
	}

	// 2. User A 修改筆記並手動 Commit & Push
	noteA := filepath.Join(userADir, "工作", "筆記一.md")
	_ = os.WriteFile(noteA, []byte("---\ntitle: 筆記一\n---\n\n來自 User A 的修改\n"), 0o644)

	if _, err := client.Commit(ctx, userADir, "alice/notes", true, "update from A", "Alice", "alice@users.noreply.example", false); err != nil {
		t.Fatalf("Commit A failed: %v", err)
	}
	if _, err := client.Push(ctx, userADir, "alice/notes", true, nil); err != nil {
		t.Fatalf("Push A failed: %v", err)
	}

	// 3. User B Fetch 後看到 behind=1，執行 fast-forward Pull
	stB, err := client.Fetch(ctx, userBDir, "alice/notes", true, nil)
	if err != nil || stB.Behind != 1 {
		t.Fatalf("expected B behind=1, got %+v err=%v", stB, err)
	}
	pullB, err := client.Pull(ctx, userBDir, "alice/notes", true, nil, "Bob", "bob@users.noreply.example", false)
	if err != nil || pullB.Response.Strategy != "fast-forward" {
		t.Fatalf("expected fast-forward pull for B, got %+v err=%v", pullB, err)
	}
	if len(pullB.UpsertPaths) == 0 || pullB.UpsertPaths[0] != "工作/筆記一.md" {
		t.Fatalf("expected diff path 工作/筆記一.md, got %+v", pullB.UpsertPaths)
	}

	// 4. 製造分叉衝突：B 本地有未提交變更想 pull -> 先被拒；B 提交自己對同檔的修改，A 也提交同檔修改並先 push
	noteB := filepath.Join(userBDir, "工作", "筆記一.md")
	_ = os.WriteFile(noteB, []byte("---\ntitle: 筆記一\n---\n\n來自 User B 的衝突版\n"), 0o644)

	// 先讓 A push 新版到遠端
	_ = os.WriteFile(noteA, []byte("---\ntitle: 筆記一\n---\n\n來自 User A 的新版\n"), 0o644)
	if _, err := client.Commit(ctx, userADir, "alice/notes", true, "A second edit", "Alice", "alice@users.noreply.example", false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Push(ctx, userADir, "alice/notes", true, nil); err != nil {
		t.Fatal(err)
	}

	// 工作區髒時直接 pull (autostash=false) 必須拒絕
	if _, err := client.Pull(ctx, userBDir, "alice/notes", true, nil, "Bob", "bob@users.noreply.example", false); !errors.Is(err, ErrDirtyWorktree) {
		t.Fatalf("expected ErrDirtyWorktree, got %v", err)
	}

	// B 先 commit 自己的版本，再 push 必須被拒（non-fast-forward）
	if _, err := client.Commit(ctx, userBDir, "alice/notes", true, "B local commit", "Bob", "bob@users.noreply.example", false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Push(ctx, userBDir, "alice/notes", true, nil); !errors.Is(err, ErrPushRejected) {
		t.Fatalf("expected ErrPushRejected, got %v", err)
	}

	// B 執行 Pull -> 觸發 merge 並自動產生「筆記一 (衝突 ...).md」，不覆蓋任何一方
	divPull, err := client.Pull(ctx, userBDir, "alice/notes", true, nil, "Bob", "bob@users.noreply.example", false)
	if err != nil {
		t.Fatalf("diverged pull failed: %v", err)
	}
	if divPull.Response.Strategy != "merge" || len(divPull.Response.Conflicts) != 1 {
		t.Fatalf("expected merge with 1 conflict copy, got %+v", divPull.Response)
	}
	conflictRel := divPull.Response.Conflicts[0].ConflictPath
	if !strings.Contains(conflictRel, "筆記一 (衝突 ") || !strings.HasSuffix(conflictRel, ".md") {
		t.Fatalf("unexpected conflict copy name: %q", conflictRel)
	}

	origRaw, _ := os.ReadFile(noteB)
	copyRaw, _ := os.ReadFile(filepath.Join(userBDir, filepath.FromSlash(conflictRel)))
	if !strings.Contains(string(origRaw), "來自 User A 的新版") || !strings.Contains(string(copyRaw), "來自 User B 的衝突版") {
		t.Fatalf("conflict resolution lost content: orig=%q copy=%q", origRaw, copyRaw)
	}
	if strings.Contains(string(origRaw), "<<<<<<<") || strings.Contains(string(copyRaw), "<<<<<<<") {
		t.Fatal("conflict markers must not remain in note files")
	}

	// Merge 解決後 B 應可順利 Push
	if _, err := client.Push(ctx, userBDir, "alice/notes", true, nil); err != nil {
		t.Fatalf("Push after merge failed: %v", err)
	}

	// 5. 測試 >100MB 單檔警告
	bigFile := filepath.Join(userADir, "huge.bin")
	f, err := os.Create(bigFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxGitHubFileBytes + 1024); err != nil {
		_ = f.Close()
		t.Skip("filesystem does not support sparse truncate")
	}
	_ = f.Close()

	stBig, err := client.Status(ctx, userADir, "alice/notes", true)
	if err != nil || len(stBig.LargeFiles) != 1 {
		t.Fatalf("expected 1 large file warning in status, got %+v err=%v", stBig.LargeFiles, err)
	}
	if _, err := client.Commit(ctx, userADir, "alice/notes", true, "big", "Alice", "a@b", false); !errors.Is(err, ErrLargeFileWarn) {
		t.Fatalf("expected ErrLargeFileWarn without confirmLargeFiles, got %v", err)
	}
}

func TestGitOpsAutostashAndHTTPAuthHeader(t *testing.T) {
	requireGit(t)
	ctx := context.Background()

	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := NewClient(filepath.Join(t.TempDir(), "empty-hooks"), 30*time.Second, WithAllowFileProtocolForTest())

	dirA := filepath.Join(t.TempDir(), "a", "repo")
	dirB := filepath.Join(t.TempDir(), "b", "repo")
	if err := client.Clone(ctx, bareDir, "main", dirA, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Clone(ctx, bareDir, "main", dirB, nil); err != nil {
		t.Fatal(err)
	}

	// A 新增一篇筆記並推送
	_ = os.WriteFile(filepath.Join(dirA, "工作", "遠端新筆記.md"), []byte("---\ntitle: 遠端新筆記\n---\n\nhello\n"), 0o644)
	if _, err := client.Commit(ctx, dirA, "a/n", true, "add remote note", "A", "a@e", false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Push(ctx, dirA, "a/n", true, nil); err != nil {
		t.Fatal(err)
	}

	// B 有本地未提交的新筆記，使用 autostash=true 進行 Pull
	_ = os.WriteFile(filepath.Join(dirB, "工作", "本地未提交.md"), []byte("---\ntitle: 本地未提交\n---\n\ndraft\n"), 0o644)
	res, err := client.Pull(ctx, dirB, "a/n", true, nil, "B", "b@e", true)
	if err != nil {
		t.Fatalf("autostash pull failed: %v", err)
	}
	if res.Response.Strategy != "fast-forward" {
		t.Fatalf("expected fast-forward, got %+v", res.Response)
	}
	if _, err := os.Stat(filepath.Join(dirB, "工作", "遠端新筆記.md")); err != nil {
		t.Fatalf("expected remote note pulled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirB, "工作", "本地未提交.md")); err != nil {
		t.Fatalf("expected stashed local note restored: %v", err)
	}
}

func TestGitOpsCloneRefusesToOverwriteExistingNonEmptyDir(t *testing.T) {
	requireGit(t)
	ctx := context.Background()

	bareDir := initBareRepoWithInitialCommit(t, "main")
	client := NewClient(filepath.Join(t.TempDir(), "empty-hooks"), 30*time.Second, WithAllowFileProtocolForTest())

	destDir := filepath.Join(t.TempDir(), "existing")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}
	keepFile := filepath.Join(destDir, "uncommitted.md")
	if err := os.WriteFile(keepFile, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := client.Clone(ctx, bareDir, "main", destDir, nil); err == nil {
		t.Fatal("expected Clone to refuse overwriting non-empty existing directory")
	}
	raw, err := os.ReadFile(keepFile)
	if err != nil || string(raw) != "precious" {
		t.Fatalf("existing file must remain intact, got %q err=%v", raw, err)
	}
}
