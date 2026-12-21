package gitops

import (
	"os"
	"path/filepath"
	"runtime"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// Windows 檔案模式對齊（僅 runtime.GOOS == "windows" 生效，其他平台行為不變）。
//
// 背景：遠端附件是 100755，Windows 工作樹讀不到執行位，磁碟上一律是 100644。
// go-git（v5.19.4）不讀 core.filemode，且其 stat 快取（utils/merkletrie/filesystem metadataMatches）
// 要求 index 模式等於磁碟模式；index 留著 100755 時，每次 status 都會重新讀檔 hash 整個附件目錄。
//
// 作法：
//   - 條目內容與 HEAD 相同、只差模式 → index 存磁碟模式（100644），讓 stat 快取命中。
//   - commit 前把這類條目暫時改回 HEAD 模式（100755），讓新 commit 的 tree 保留原本模式。
//   - 狀態層把「index 與 HEAD 只差模式」的條目視為未變更。

type headFile struct {
	hash plumbing.Hash
	mode filemode.FileMode
}

func isRegularFileMode(m filemode.FileMode) bool {
	return m == filemode.Regular || m == filemode.Executable
}

// loadHeadFiles 把 HEAD tree 攤平成 路徑 → (blob hash, mode)。tree 為 nil 時回傳空 map。
// 只走訪 tree entries，不用 tree.Files()：後者會為每個檔案讀取 blob（附件多時非常慢）。
func loadHeadFiles(r *gogit.Repository, tree *object.Tree) map[string]headFile {
	m := map[string]headFile{}
	// 非 Windows 不需要這張表：直接回空 map，避免每次 status 白走一遍 HEAD tree。
	if runtime.GOOS != "windows" || r == nil || tree == nil {
		return m
	}
	walkHeadTree(r, tree, "", m)
	return m
}

func walkHeadTree(r *gogit.Repository, t *object.Tree, prefix string, m map[string]headFile) {
	for _, e := range t.Entries {
		name := prefix + e.Name
		switch e.Mode {
		case filemode.Dir:
			sub, err := r.TreeObject(e.Hash)
			if err != nil {
				continue
			}
			walkHeadTree(r, sub, name+"/", m)
		case filemode.Regular, filemode.Executable, filemode.Symlink:
			m[name] = headFile{hash: e.Hash, mode: e.Mode}
		}
	}
}

// retargetIndexModes 調整「內容與 HEAD 相同」的條目模式。
// toHead=false：改存磁碟模式（Regular）；toHead=true：改存 HEAD 模式。回傳是否有變更。
func retargetIndexModes(idx *index.Index, heads map[string]headFile, toHead bool) bool {
	if idx == nil {
		return false
	}
	changed := false
	for _, e := range idx.Entries {
		h, ok := heads[e.Name]
		if !ok || h.hash != e.Hash || !isRegularFileMode(h.mode) || !isRegularFileMode(e.Mode) {
			continue
		}
		want := filemode.Regular
		if toHead {
			want = h.mode
		}
		if e.Mode != want {
			e.Mode = want
			changed = true
		}
	}
	return changed
}

// retargetIndexModesForCommit 僅 Windows：commit 前把「內容同 HEAD、只差模式」的條目改回 HEAD 模式。
// 其他平台不動，避免吞掉使用者在 Linux／macOS 上有意的 chmod。
func retargetIndexModesForCommit(idx *index.Index, heads map[string]headFile) {
	if runtime.GOOS != "windows" {
		return
	}
	retargetIndexModes(idx, heads, true)
}

// pinWindowsIndexModes 在 Windows 上把 index 的模式對齊磁碟（見上方說明），有變更才寫回。
func pinWindowsIndexModes(r *gogit.Repository) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	idx, err := r.Storer.Index()
	if err != nil {
		return err
	}
	heads := loadHeadFiles(r, headTree(r))
	if !retargetIndexModes(idx, heads, false) {
		return nil
	}
	return r.Storer.SetIndex(idx)
}

// modeOnlyChange 僅在 Windows 生效：工作樹檔案內容與 HEAD blob 完全相同、只差檔案模式。
// 直接用已載入的 HEAD 表比對 hash，不讀 blob（go-git 讀 packfile 很慢）。
func modeOnlyChange(repoDir string, heads map[string]headFile, rel string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	h, ok := heads[filepath.ToSlash(rel)]
	if !ok || !isRegularFileMode(h.mode) {
		return false
	}
	disk, err := os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(rel)))
	if err != nil {
		return false
	}
	return plumbing.ComputeHash(plumbing.BlobObject, disk) == h.hash
}

// stagedModeOnlyChange 判斷 HEAD→index 的差異是否只有模式（Windows 專用的 pin 造成）。
func stagedModeOnlyChange(fs *gogit.FileStatus, rel string, heads map[string]headFile, idx *index.Index) bool {
	if runtime.GOOS != "windows" || idx == nil || fs == nil {
		return false
	}
	if fs.Staging != gogit.Modified || fs.Worktree != gogit.Unmodified {
		return false
	}
	h, ok := heads[filepath.ToSlash(rel)]
	if !ok {
		return false
	}
	e, err := idx.Entry(filepath.ToSlash(rel))
	if err != nil {
		return false
	}
	return e.Hash == h.hash && isRegularFileMode(h.mode) && isRegularFileMode(e.Mode)
}
