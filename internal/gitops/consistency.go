package gitops

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// EnsureConsistent 執行一次性相容性檢查（開啟工作區時呼叫）。
// 目前僅做「不支援格式」偵測；純 Go 引擎可直接讀取一般 index。
func (c *Client) EnsureConsistent(repoDir string) error {
	// LFS：.gitattributes 含 filter=lfs 時不支援（go-git 無 LFS smudge/clean）。
	for _, name := range []string{".gitattributes", filepath.Join(".git", "info", "attributes")} {
		raw, err := os.ReadFile(filepath.Join(repoDir, name))
		if err == nil && bytes.Contains(raw, []byte("filter=lfs")) {
			return ErrUnsupportedRepoFormat
		}
	}

	cfgRaw, err := os.ReadFile(filepath.Join(repoDir, ".git", "config"))
	if err == nil {
		lower := strings.ToLower(string(cfgRaw))
		if strings.Contains(lower, "objectformat = sha256") || strings.Contains(lower, "objectformat=sha256") {
			return ErrUnsupportedRepoFormat
		}
		if strings.Contains(lower, "refstorage = reftable") || strings.Contains(lower, "refstorage=reftable") {
			return ErrUnsupportedRepoFormat
		}
	}
	return nil
}

// ensureIndexUsable：CLI 可能留下 go-git 讀不動的 index（split index），
// 或 index 損毀。此時只依 HEAD tree 重建 index，不動工作樹內容。
func ensureIndexUsable(repoDir string, r *gogit.Repository) error {
	needsRebuild := false
	if shared, _ := filepath.Glob(filepath.Join(repoDir, ".git", "sharedindex.*")); len(shared) > 0 {
		needsRebuild = true
	}
	if _, err := r.Storer.Index(); err != nil {
		needsRebuild = true
	}
	if !needsRebuild {
		return nil
	}
	return rebuildIndexFromHEAD(r)
}

// rebuildIndexFromHEAD 以 HEAD commit 的 tree 重建 index。
func rebuildIndexFromHEAD(r *gogit.Repository) error {
	head, err := r.Head()
	if err != nil {
		return nil // unborn HEAD：沒有 tree 可重建，維持原狀
	}
	commit, err := r.CommitObject(head.Hash())
	if err != nil {
		return err
	}
	tree, err := commit.Tree()
	if err != nil {
		return err
	}

	now := time.Now()
	idx := &index.Index{Version: 2}
	if err := tree.Files().ForEach(func(f *object.File) error {
		if f.Mode == filemode.Submodule {
			return nil
		}
		size := f.Size
		if size < 0 {
			size = 0
		}
		idx.Entries = append(idx.Entries, &index.Entry{
			Hash:       f.Hash,
			Name:       f.Name,
			CreatedAt:  now,
			ModifiedAt: now,
			Mode:       f.Mode,
			Size:       uint32(size),
		})
		return nil
	}); err != nil {
		return err
	}
	sort.Slice(idx.Entries, func(i, j int) bool { return idx.Entries[i].Name < idx.Entries[j].Name })
	return r.Storer.SetIndex(idx)
}

// Maintenance 為保留的維護 hook；預設不做事（Phase 2 再排程 repack）。
func (c *Client) Maintenance(repoDir string) error { return nil }

// OpenRepo 僅供內部/測試使用：回傳底層 go-git Repository。
func OpenRepo(repoDir string) (*gogit.Repository, error) {
	return gogit.PlainOpen(repoDir)
}
