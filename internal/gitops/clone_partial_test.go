package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 進度解析函式：給定 git stderr 進度行，回傳階段與百分比。
func TestParseGitProgress(t *testing.T) {
	cases := []struct {
		line    string
		phase   string
		percent int
		ok      bool
	}{
		{"Receiving objects:  45% (9/20), 1.2 MiB | 2.0 MiB/s", "Receiving objects", 45, true},
		{"Receiving objects: 100% (20/20), 3.4 MiB | 5.0 MiB/s, done.", "Receiving objects", 100, true},
		{"remote: Counting objects:  12% (3/25)", "Counting objects", 12, true},
		{"remote: Compressing objects: 100% (10/10), done.", "Compressing objects", 100, true},
		{"Resolving deltas:   0% (0/5)", "Resolving deltas", 0, true},
		{"Updating files:  50% (5/10)", "Updating files", 50, true},
		{"  Receiving objects:   7% (1/14)  ", "Receiving objects", 7, true},
		{"Cloning into 'foo.partial'...", "", 0, false},
		{"warning: You appear to have cloned an empty repository.", "", 0, false},
		{"Receiving objects: 101% (x)", "", 0, false},
		{"", "", 0, false},
	}
	for _, tc := range cases {
		phase, pct, ok := ParseGitProgress(tc.line)
		if ok != tc.ok || phase != tc.phase || pct != tc.percent {
			t.Errorf("ParseGitProgress(%q) = (%q, %d, %v), want (%q, %d, %v)", tc.line, phase, pct, ok, tc.phase, tc.percent, tc.ok)
		}
	}
}

// 成功 clone：先寫 .partial、驗證後改名，最終不留 .partial，且 origin 乾淨。
func TestCloneWithOptionsAtomicRenameSuccess(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bare := initBareRepoWithInitialCommit(t, "main")
	client := NewClient(filepath.Join(t.TempDir(), "hooks"), 30*time.Second, WithAllowFileProtocolForTest())

	parent := t.TempDir()
	dest := filepath.Join(parent, "repos", "conn", "alice__notes--abcd")

	// 殘留的舊 .partial（例如上次中斷）會被清掉重建
	stale := dest + PartialSuffix
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(stale, "junk.txt"), []byte("junk"), 0o644)

	var phases []string
	hookSawPartial := ""
	err := client.CloneWithOptions(ctx, "file://"+filepath.ToSlash(bare), "main", dest, nil, CloneOptions{
		OnProgress: func(phase string, pct int) {
			if pct < 0 || pct > 100 {
				t.Errorf("invalid percent %d", pct)
			}
			phases = append(phases, phase)
		},
		BeforeCommit: func(partialDir string) error {
			hookSawPartial = partialDir
			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Errorf("destination must not exist before rename, stat err=%v", err)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("CloneWithOptions failed: %v", err)
	}
	if hookSawPartial != stale {
		t.Fatalf("BeforeCommit should receive .partial dir %q, got %q", stale, hookSawPartial)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf(".partial must be gone after success, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "README.md")); err != nil {
		t.Fatalf("README.md missing in final dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "junk.txt")); !os.IsNotExist(err) {
		t.Fatalf("stale junk must not leak into final dir")
	}
	if !client.IsGitRepo(ctx, dest) {
		t.Fatal("final dir should be a valid git repo")
	}
	t.Logf("progress phases observed via stderr stream: %d", len(phases))
}

// d. clone 失敗：只刪除本次 .partial，既有工作副本與同層其他目錄保持不變。
func TestCloneWithOptionsFailureOnlyRemovesPartial(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	client := NewClient(filepath.Join(t.TempDir(), "hooks"), 30*time.Second, WithAllowFileProtocolForTest())

	parent := filepath.Join(t.TempDir(), "repos", "conn")
	existing := filepath.Join(parent, "existing-copy")
	if err := os.MkdirAll(filepath.Join(existing, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	precious := filepath.Join(existing, "precious.md")
	if err := os.WriteFile(precious, []byte("do not touch"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(parent, "broken")

	err := client.CloneWithOptions(ctx, filepath.Join(t.TempDir(), "no-such-remote.git"), "main", dest, nil, CloneOptions{})
	if err == nil {
		t.Fatal("expected clone from nonexistent remote to fail")
	}
	if _, statErr := os.Stat(dest + PartialSuffix); !os.IsNotExist(statErr) {
		t.Fatalf(".partial must be removed on failure, stat err=%v", statErr)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("destination must not exist after failure, stat err=%v", statErr)
	}
	raw, readErr := os.ReadFile(precious)
	if readErr != nil || string(raw) != "do not touch" {
		t.Fatalf("existing working copy must be untouched, got %q err=%v", raw, readErr)
	}
}

// BeforeCommit 失敗（例如配額超限）：.partial 被清除，正式目錄不會出現。
func TestCloneWithOptionsBeforeCommitErrorCleansPartial(t *testing.T) {
	requireGit(t)
	bare := initBareRepoWithInitialCommit(t, "main")
	client := NewClient(filepath.Join(t.TempDir(), "hooks"), 30*time.Second, WithAllowFileProtocolForTest())
	dest := filepath.Join(t.TempDir(), "repo")

	sentinel := errors.New("quota exceeded")
	err := client.CloneWithOptions(context.Background(), bare, "main", dest, nil, CloneOptions{
		BeforeCommit: func(string) error { return sentinel },
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
	for _, p := range []string{dest, dest + PartialSuffix} {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("%s should not exist, stat err=%v", p, statErr)
		}
	}
}

// 正式目錄已存在（即使是空目錄）時不覆蓋；既有內容保持不變，且不產生 .partial。
func TestCloneWithOptionsRefusesExistingDestination(t *testing.T) {
	requireGit(t)
	bare := initBareRepoWithInitialCommit(t, "main")
	client := NewClient(filepath.Join(t.TempDir(), "hooks"), 30*time.Second, WithAllowFileProtocolForTest())

	dest := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	err := client.CloneWithOptions(context.Background(), bare, "main", dest, nil, CloneOptions{})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected already-exists error, got %v", err)
	}
	if _, statErr := os.Stat(dest + PartialSuffix); !os.IsNotExist(statErr) {
		t.Fatalf("no .partial expected, stat err=%v", statErr)
	}
}

// 取消 context（模擬中斷）：clone 失敗並清除 .partial。
func TestCloneWithOptionsCanceledContextCleansPartial(t *testing.T) {
	requireGit(t)
	bare := initBareRepoWithInitialCommit(t, "main")
	client := NewClient(filepath.Join(t.TempDir(), "hooks"), 30*time.Second, WithAllowFileProtocolForTest())
	dest := filepath.Join(t.TempDir(), "repo")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := client.CloneWithOptions(ctx, bare, "main", dest, nil, CloneOptions{}); err == nil {
		t.Fatal("expected canceled clone to fail")
	}
	for _, p := range []string{dest, dest + PartialSuffix} {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("%s should not exist after canceled clone, stat err=%v", p, statErr)
		}
	}
}
