package gitops

import (
	"bytes"
	"os"
	"path"
	"runtime"
	"path/filepath"
	"sort"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/utils/merkletrie"
)

// treeChange 描述單一路徑的樹狀變更（from 或 to 可為 nil）。
type treeChange struct {
	name string
	from *object.TreeEntry
	to   *object.TreeEntry
}

// flattenTree 將 tree 攤平成 path -> TreeEntry。
func flattenTree(t *object.Tree) (map[string]object.TreeEntry, error) {
	out := make(map[string]object.TreeEntry)
	if t == nil {
		return out, nil
	}
	files := t.Files()
	defer files.Close()
	err := files.ForEach(func(f *object.File) error {
		out[filepath.ToSlash(f.Name)] = object.TreeEntry{
			Name: filepath.ToSlash(f.Name),
			Mode: f.Mode,
			Hash: f.Hash,
		}
		return nil
	})
	return out, err
}

// safeRelPath 檢查並正規化 repo 相對路徑，拒絕逃逸與 .git 路徑。
func safeRelPath(name string) (string, bool) {
	n := filepath.ToSlash(strings.TrimSpace(name))
	if n == "" || strings.ContainsRune(n, '\x00') || strings.HasPrefix(n, "/") {
		return "", false
	}
	clean := path.Clean(n)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	if clean == ".git" || strings.HasPrefix(clean, ".git/") {
		return "", false
	}
	if clean == ".trash" || strings.HasPrefix(clean, ".trash/") {
		return "", false
	}
	return clean, true
}

// writeFileAtomic 先寫暫存檔再 rename，避免中斷留下半個檔案。
func writeFileAtomic(repoDir, rel string, data []byte, mode os.FileMode) error {
	abs := filepath.Join(repoDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	tmp := abs + ".webnote-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// backupFile 在刪除前把使用者自訂內容備份到 .git/webnote/protect/<stamp>/。
func backupFile(repoDir, rel string, data []byte) {
	stamp := time.Now().Format("20060102-150405")
	dst := filepath.Join(repoDir, ".git", "webnote", "protect", stamp, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(dst, data, 0o644)
}

// tryRemoveEmptyDirs 由 rel 的所在目錄往上刪除空目錄（不超出 repoDir）。
func tryRemoveEmptyDirs(repoDir, rel string) {
	dir := filepath.Dir(filepath.Join(repoDir, filepath.FromSlash(rel)))
	root := filepath.Clean(repoDir)
	for {
		clean := filepath.Clean(dir)
		if clean == root || !strings.HasPrefix(clean, root+string(os.PathSeparator)) {
			return
		}
		entries, err := os.ReadDir(clean)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(clean); err != nil {
			return
		}
		dir = filepath.Dir(clean)
	}
}

func setIndexEntry(idx *index.Index, name string, hash plumbing.Hash, mode filemode.FileMode, size int) {
	setIndexEntryStat(idx, name, hash, mode, int64(size), time.Now())
}

// setIndexEntryStat 更新 index entry。size/mtime 必須是「工作樹檔案」的實際值，
// 因為 git 以 stat 資訊做為「未變更」的快速判斷（blob 大小可能因 EOL 正規化而不同）。
func setIndexEntryStat(idx *index.Index, name string, hash plumbing.Hash, mode filemode.FileMode, size int64, mtime time.Time) {
	if size < 0 {
		size = 0
	}
	if e, err := idx.Entry(name); err == nil {
		e.Hash = hash
		e.Mode = mode
		e.ModifiedAt = mtime
		e.Size = uint32(size)
		return
	}
	idx.Add(name)
	if e, err := idx.Entry(name); err == nil {
		e.Hash = hash
		e.Mode = mode
		e.CreatedAt = time.Now()
		e.ModifiedAt = mtime
		e.Size = uint32(size)
	}
}

// applyEntryChanges 依 changes 更新工作樹與 index。
// 刪除前會驗證工作樹內容仍等於舊 blob；不同則備份並跳過（不覆蓋使用者內容）。
func applyEntryChanges(repoDir string, r *gogit.Repository, idx *index.Index, changes []treeChange) ([]string, error) {
	var skipped []string
	sort.Slice(changes, func(i, j int) bool { return changes[i].name < changes[j].name })
	for _, ch := range changes {
		rel, ok := safeRelPath(ch.name)
		if !ok {
			continue
		}
		if ch.to == nil {
			// 刪除
			abs := filepath.Join(repoDir, filepath.FromSlash(rel))
			if data, err := os.ReadFile(abs); err == nil {
				if ch.from != nil && ch.from.Mode != filemode.Submodule {
					oldData, blobErr := readBlobBytes(r, ch.from.Hash)
					if blobErr == nil && !eolEqualBytes(data, oldData) {
						backupFile(repoDir, rel, data)
						skipped = append(skipped, rel)
						continue
					}
				}
				if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
					return skipped, err
				}
				tryRemoveEmptyDirs(repoDir, rel)
			}
			if idx != nil {
				_, _ = idx.Remove(rel)
			}
			continue
		}

		if ch.to.Mode == filemode.Submodule {
			// 不支援 submodule：跳過
			skipped = append(skipped, rel)
			continue
		}
		data, err := readBlobBytes(r, ch.to.Hash)
		if err != nil {
			return skipped, err
		}
		abs := filepath.Join(repoDir, filepath.FromSlash(rel))
		if ch.to.Mode == filemode.Symlink {
			_ = os.MkdirAll(filepath.Dir(abs), 0o755)
			_ = os.Remove(abs)
			if err := os.Symlink(string(data), abs); err != nil {
				// 不支援 symlink 的環境（例如部分 Windows）退回寫入內容
				if werr := writeFileAtomic(repoDir, rel, data, 0o644); werr != nil {
					return skipped, werr
				}
			}
		} else if err := writeFileAtomic(repoDir, rel, data, filemodeToOS(ch.to.Mode)); err != nil {
			return skipped, err
		}
		if idx != nil {
			setIndexEntry(idx, rel, ch.to.Hash, ch.to.Mode, len(data))
		}
	}
	if idx != nil {
		if err := r.Storer.SetIndex(idx); err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}

// repoAutoCRLF 判斷 repo 是否設定 core.autocrlf（true / input）。
// 用於決定「新增檔案」stage 時是否要將 CRLF 正規化為 LF（對齊 git 的 checkin 行為）。
func repoAutoCRLF(repoDir string) bool {
	raw, err := os.ReadFile(filepath.Join(repoDir, ".git", "config"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		l := strings.ToLower(strings.TrimSpace(line))
		if !strings.HasPrefix(l, "autocrlf") {
			continue
		}
		_, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(v) {
		case "true", "input":
			return true
		}
	}
	return false
}

// blobIsLFText 判斷既有 blob 是否為「不含 NUL 且已是 LF」的文字檔。
func blobIsLFText(r *gogit.Repository, h plumbing.Hash) bool {
	if h == plumbing.ZeroHash {
		return false
	}
	data, err := readBlobBytes(r, h)
	if err != nil {
		return false
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	return !bytes.Contains(data, []byte("\r\n"))
}

// stageWorktreeFile 以「讀內容 → EOL 正規化 → 寫 blob → 更新 index」的方式 stage。
//
// 不使用 wt.Add：go-git 的 Add 每呼叫一次都會重掃整個工作樹並重寫一次 index，
// 1 萬檔就會變成 O(n²)（實測 27 分鐘）。這裡只做單檔處理，最後由呼叫端 SetIndex 一次。
//
// EOL 規則：已追蹤且既有 blob 為 LF 文字 → 正規化（維持 repo 既有慣例）；
// 新增檔案則只在 core.autocrlf=true|input 時正規化，避免破壞刻意存 CRLF 的檔案。
func stageWorktreeFile(repoDir string, r *gogit.Repository, idx *index.Index, rel string, autoCRLF bool) (plumbing.Hash, error) {
	abs := filepath.Join(repoDir, filepath.FromSlash(rel))
	info, err := os.Lstat(abs)
	if err != nil {
		return plumbing.ZeroHash, err
	}

	mode := filemode.Regular
	var data []byte
	if info.Mode()&os.ModeSymlink != 0 {
		mode = filemode.Symlink
		target, lerr := os.Readlink(abs)
		if lerr != nil {
			return plumbing.ZeroHash, lerr
		}
		data = []byte(target)
	} else {
		if info.Mode().Perm()&0o111 != 0 {
			mode = filemode.Executable
		}
		// Windows 讀不到執行位：既有條目若是 100755，沿用它，避免把附件的執行位改寫成 100644
		if runtime.GOOS == "windows" && mode == filemode.Regular {
			if e, eerr := idx.Entry(rel); eerr == nil && e.Mode == filemode.Executable {
				mode = filemode.Executable
			}
		}
		data, err = os.ReadFile(abs)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		normalize := autoCRLF
		if e, eerr := idx.Entry(rel); eerr == nil && blobIsLFText(r, e.Hash) {
			normalize = true
		}
		if normalize && bytes.IndexByte(data, 0) < 0 {
			data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
		}
	}

	hash, err := storeBlob(r, data)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	// stat 資訊取工作樹檔案本身（EOL 正規化後 blob 大小可能較小）。
	setIndexEntryStat(idx, rel, hash, mode, info.Size(), info.ModTime())
	return hash, nil
}

// safeApplyTree 只針對 diff 路徑更新工作樹（不使用 HardReset / Force Checkout）。
func (c *Client) safeApplyTree(repoDir string, r *gogit.Repository, oldTree, newTree *object.Tree) ([]string, error) {
	idx, err := r.Storer.Index()
	if err != nil {
		return nil, err
	}
	changes, err := object.DiffTree(oldTree, newTree)
	if err != nil {
		return nil, err
	}
	tcs := make([]treeChange, 0, len(changes))
	for _, ch := range changes {
		act, actErr := ch.Action()
		if actErr != nil {
			return nil, actErr
		}
		tc := treeChange{name: nameOfChange(ch)}
		switch act {
		case merkletrie.Delete:
			from := ch.From.TreeEntry
			tc.from = &from
		case merkletrie.Insert:
			to := ch.To.TreeEntry
			tc.to = &to
		default:
			from := ch.From.TreeEntry
			to := ch.To.TreeEntry
			tc.from = &from
			tc.to = &to
		}
		tcs = append(tcs, tc)
	}
	return applyEntryChanges(repoDir, r, idx, tcs)
}

func nameOfChange(ch *object.Change) string {
	if ch.To.Name != "" {
		return ch.To.Name
	}
	return ch.From.Name
}

// applyMaps 依 oldMap -> newMap 的差異更新工作樹與 index。
func applyMaps(repoDir string, r *gogit.Repository, idx *index.Index, oldMap, newMap map[string]object.TreeEntry) ([]string, error) {
	names := make(map[string]struct{}, len(oldMap)+len(newMap))
	for n := range oldMap {
		names[n] = struct{}{}
	}
	for n := range newMap {
		names[n] = struct{}{}
	}
	var changes []treeChange
	for n := range names {
		oldE, hadOld := oldMap[n]
		newE, hasNew := newMap[n]
		switch {
		case hadOld && !hasNew:
			e := oldE
			changes = append(changes, treeChange{name: n, from: &e})
		case !hadOld && hasNew:
			e := newE
			changes = append(changes, treeChange{name: n, to: &e})
		case hadOld && hasNew && (oldE.Hash != newE.Hash || oldE.Mode != newE.Mode):
			from := oldE
			to := newE
			changes = append(changes, treeChange{name: n, from: &from, to: &to})
		}
	}
	return applyEntryChanges(repoDir, r, idx, changes)
}
