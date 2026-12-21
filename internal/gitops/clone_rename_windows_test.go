//go:build windows

package gitops

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// openExclusive 以「不共享」模式開啟檔案，模擬防毒／索引服務佔用 handle：
// 這正是 Windows 上目錄改名回 ERROR_ACCESS_DENIED 的原因。
func openExclusive(path string) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return syscall.CreateFile(p, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
}

// 真實重現使用者回報的情境：.partial 被其他程式獨佔，改名先是失敗，
// 等對方釋放後必須自動重試成功（而不是浪費整次下載）。
func TestCloneWithOptionsRecoversFromExclusiveLockOnPartial(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	bare := initBareRepoWithInitialCommit(t, "main")
	cloneURL := "file://" + filepath.ToSlash(bare)
	client := NewClient(filepath.Join(t.TempDir(), "hooks"), 30*time.Second, WithAllowFileProtocolForTest())
	dest := filepath.Join(t.TempDir(), "repos", "conn", "alice__notes--abcd")

	var handle syscall.Handle
	released := make(chan struct{})
	var releaseErr error

	err := client.CloneWithOptions(ctx, cloneURL, "main", dest, nil, CloneOptions{
		BeforeCommit: func(partialDir string) error {
			h, oerr := openExclusive(filepath.Join(partialDir, ".git", "HEAD"))
			if oerr != nil {
				return oerr
			}
			handle = h
			// 1.2 秒後才釋放：舊版 1 秒的重試預算會在此失敗
			go func() {
				time.Sleep(1200 * time.Millisecond)
				releaseErr = syscall.CloseHandle(handle)
				close(released)
			}()
			return nil
		},
	})
	<-released
	if releaseErr != nil {
		t.Fatalf("closing exclusive handle: %v", releaseErr)
	}
	if err != nil {
		t.Fatalf("clone should recover once the lock is released, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dest, "README.md")); statErr != nil {
		t.Fatalf("final dir missing content: %v", statErr)
	}
	if _, statErr := os.Stat(dest + PartialSuffix); !os.IsNotExist(statErr) {
		t.Fatalf(".partial should be gone after successful rename, stat err=%v", statErr)
	}
}
