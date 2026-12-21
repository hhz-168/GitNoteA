package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 改名重試：模擬 Windows 檔案鎖，前幾次失敗後成功，並確認總等待時間符合退避。
func TestRenameWithRetryRetriesUntilSuccess(t *testing.T) {
	origRename, origSleep, origBudget := renameFn, sleepFn, renameRetryBudget
	defer func() { renameFn, sleepFn, renameRetryBudget = origRename, origSleep, origBudget }()

	renameRetryBudget = 5 * time.Second
	var waited time.Duration
	sleepFn = func(d time.Duration) { waited += d }

	calls := 0
	renameFn = func(from, to string) error {
		calls++
		if calls < 4 {
			return errors.New("Access is denied.")
		}
		return nil
	}

	if err := renameWithRetry("from", "to"); err != nil {
		t.Fatalf("expected success after retries, got %v", err)
	}
	if calls != 4 {
		t.Fatalf("expected 4 attempts, got %d", calls)
	}
	// 100ms + 200ms + 400ms
	if waited != 700*time.Millisecond {
		t.Fatalf("expected exponential backoff totalling 700ms, got %v", waited)
	}
}

// 改名重試：目的地已存在屬確定性失敗，必須立刻回報，不可空等。
func TestRenameWithRetryFailsFastWhenDestinationExists(t *testing.T) {
	origRename, origSleep, origBudget := renameFn, sleepFn, renameRetryBudget
	defer func() { renameFn, sleepFn, renameRetryBudget = origRename, origSleep, origBudget }()

	renameRetryBudget = 10 * time.Second
	dir := t.TempDir()
	from := filepath.Join(dir, "src")
	to := filepath.Join(dir, "dst")
	if err := os.MkdirAll(from, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(to, 0o755); err != nil {
		t.Fatal(err)
	}

	slept := 0
	sleepFn = func(time.Duration) { slept++ }
	if err := renameWithRetry(from, to); err == nil {
		t.Fatal("expected error when destination exists")
	}
	if slept != 0 {
		t.Fatalf("must not sleep when destination exists, slept %d times", slept)
	}
}

// 改名重試：預算用完後回報最後一個錯誤（不無限重試）。
func TestRenameWithRetryStopsAtBudget(t *testing.T) {
	origRename, origSleep, origBudget := renameFn, sleepFn, renameRetryBudget
	defer func() { renameFn, sleepFn, renameRetryBudget = origRename, origSleep, origBudget }()

	renameRetryBudget = 0 // 預算為 0：第一次失敗即回報
	slept := 0
	sleepFn = func(time.Duration) { slept++ }
	renameFn = func(string, string) error { return errors.New("Access is denied.") }

	if err := renameWithRetry("from", "to"); err == nil {
		t.Fatal("expected error")
	}
	if slept != 0 {
		t.Fatalf("must not sleep when retry budget is exhausted, slept %d times", slept)
	}

	// 有預算時重試次數必須有上限（指數退避會把間隔拉大，不會是熱迴圈）
	renameRetryBudget = 900 * time.Millisecond
	sleepFn = origSleep
	attempts := 0
	start := time.Now()
	renameFn = func(string, string) error {
		attempts++
		return errors.New("Access is denied.")
	}
	if err := renameWithRetry("from", "to"); err == nil {
		t.Fatal("expected error")
	}
	if attempts < 2 || attempts > 10 {
		t.Fatalf("expected a bounded number of attempts, got %d", attempts)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("retry must stop near budget, waited %v", elapsed)
	}
}

// 改名失敗時必須保留 .partial，並在重試時直接續用（不重新下載）。
func TestCloneWithOptionsKeepsPartialOnRenameFailureAndResumes(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bare := initBareRepoWithInitialCommit(t, "main")
	cloneURL := "file://" + filepath.ToSlash(bare)
	client := NewClient(filepath.Join(t.TempDir(), "hooks"), 30*time.Second, WithAllowFileProtocolForTest())
	dest := filepath.Join(t.TempDir(), "repos", "conn", "alice__notes--abcd")

	origRename, origSleep, origBudget := renameFn, sleepFn, renameRetryBudget
	renameFn = func(string, string) error { return errors.New("Access is denied.") }
	sleepFn = func(time.Duration) {}
	renameRetryBudget = 0
	defer func() { renameFn, sleepFn, renameRetryBudget = origRename, origSleep, origBudget }()

	err := client.CloneWithOptions(ctx, cloneURL, "main", dest, nil, CloneOptions{})
	if !errors.Is(err, ErrCloneRenameLocked) {
		t.Fatalf("expected ErrCloneRenameLocked, got %v", err)
	}
	partial := dest + PartialSuffix
	if _, statErr := os.Stat(partial); statErr != nil {
		t.Fatalf(".partial must be kept after rename failure, stat err=%v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(partial, ".git", completeMarkerName)); statErr != nil {
		t.Fatalf("completion marker missing, stat err=%v", statErr)
	}

	// 第二次：改名恢復正常，應直接完成且不再下載
	renameFn = origRename
	var phases []string
	err = client.CloneWithOptions(ctx, cloneURL, "main", dest, nil, CloneOptions{
		OnProgress: func(phase string, pct int) {
			phases = append(phases, phase)
		},
	})
	if err != nil {
		t.Fatalf("resume clone failed: %v", err)
	}
	for _, p := range phases {
		if p != "Updating files" {
			t.Fatalf("resume must not re-download, got progress phase %q (all: %v)", p, phases)
		}
	}
	if _, statErr := os.Stat(dest); statErr != nil {
		t.Fatalf("destination missing after resume: %v", statErr)
	}
	if _, statErr := os.Stat(partial); !os.IsNotExist(statErr) {
		t.Fatalf(".partial should be gone after resume success, stat err=%v", statErr)
	}
}

// 沒有完成標記的殘留 .partial（上次下載中斷）必須被清除重建，不可誤用。
func TestCloneWithOptionsIgnoresIncompletePartial(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bare := initBareRepoWithInitialCommit(t, "main")
	client := NewClient(filepath.Join(t.TempDir(), "hooks"), 30*time.Second, WithAllowFileProtocolForTest())
	dest := filepath.Join(t.TempDir(), "repo")
	partial := dest + PartialSuffix
	if err := os.MkdirAll(filepath.Join(partial, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 只有 marker 但 origin 不同時也不可續用
	if err := os.WriteFile(filepath.Join(partial, ".git", completeMarkerName), []byte("https://other/remote.git"), 0o644); err != nil {
		t.Fatal(err)
	}
	if reusablePartial(partial, "file:///x.git") {
		t.Fatal("partial with different origin must not be reusable")
	}
	if err := client.CloneWithOptions(ctx, "file://"+filepath.ToSlash(bare), "main", dest, nil, CloneOptions{}); err != nil {
		t.Fatalf("clone failed: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dest, "README.md")); statErr != nil {
		t.Fatalf("expected fresh clone content, stat err=%v", statErr)
	}
}

// 位元組進度追蹤：TotalBytes>0 時會回報遞增的 Receiving objects。
func TestTrackCloneBytesReportsProgress(t *testing.T) {
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var got []int
	stop := trackCloneBytes(dir, 1000, func(phase string, pct int) {
		if phase != "Receiving objects" {
			t.Errorf("unexpected phase %q", phase)
		}
		got = append(got, pct)
	})
	_ = os.WriteFile(filepath.Join(gitDir, "pack"), make([]byte, 500), 0o644)
	time.Sleep(600 * time.Millisecond)
	_ = os.WriteFile(filepath.Join(gitDir, "pack"), make([]byte, 1500), 0o644)
	time.Sleep(600 * time.Millisecond)
	stop()
	stop() // 可重複呼叫

	if len(got) < 2 {
		t.Fatalf("expected at least 2 progress reports, got %v", got)
	}
	for i := 1; i < len(got); i++ {
		if got[i] < got[i-1] {
			t.Fatalf("progress must be monotonic, got %v", got)
		}
	}
	if got[len(got)-1] > 99 {
		t.Fatalf("progress must not exceed 99%%, got %d", got[len(got)-1])
	}
	// 1500 bytes 對上 1000 bytes 的預估量會超過 100%，必須被夾在 99
	if got[len(got)-1] != 99 {
		t.Fatalf("expected clamp to 99, got %v", got)
	}
}
