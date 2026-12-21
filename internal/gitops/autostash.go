package gitops

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/houzin/webnote/internal/merge3"
	"github.com/houzin/webnote/internal/model"
)

const autostashRoot = ".git/webnote/autostash"

type stashEntry struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"` // file | deleted
	Untracked bool   `json:"untracked,omitempty"`
	Content   []byte `json:"content,omitempty"`
	Base      []byte `json:"base,omitempty"`
}

type stashManifest struct {
	Version int          `json:"version"`
	Entries []stashEntry `json:"entries"`
}

type autostashSnapshot struct {
	dir     string
	entries []stashEntry
}

// snapshotWorktree 把目前 dirty 檔案寫入 .git/webnote/autostash，並把工作樹/索引還原到 HEAD。
func snapshotWorktree(repoDir string, r *gogit.Repository, wt *gogit.Worktree) (*autostashSnapshot, error) {
	raw, err := wt.StatusWithOptions(gogit.StatusOptions{Strategy: gogit.Preload})
	if err != nil {
		return nil, err
	}
	tree := headTree(r)
	entries := make([]stashEntry, 0, len(raw))
	for p, fs := range raw {
		if isTrashPath(p) {
			continue
		}
		rel, ok := safeRelPath(p)
		if !ok {
			continue
		}
		abs := filepath.Join(repoDir, filepath.FromSlash(rel))
		untracked := fs.Staging == gogit.Untracked || fs.Worktree == gogit.Untracked
		e := stashEntry{Path: rel, Untracked: untracked, Kind: "file"}
		if !untracked && fs.Worktree == gogit.Deleted {
			e.Kind = "deleted"
			if tree != nil {
				if f, ferr := tree.File(rel); ferr == nil {
					if c, cerr := f.Contents(); cerr == nil {
						e.Base = []byte(c)
					}
				}
			}
		} else {
			data, rerr := os.ReadFile(abs)
			if rerr != nil {
				continue
			}
			e.Content = data
			if tree != nil {
				if f, ferr := tree.File(rel); ferr == nil {
					if c, cerr := f.Contents(); cerr == nil {
						e.Base = []byte(c)
					}
				}
			}
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return nil, nil
	}

	name := strconv.FormatInt(time.Now().UnixNano(), 10)
	dir := filepath.Join(repoDir, autostashRoot, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	rawManifest, err := json.Marshal(stashManifest{Version: 1, Entries: entries})
	if err != nil {
		return nil, err
	}
	if err := writeResolvedFile(filepath.Join(dir, "manifest.json"), rawManifest); err != nil {
		return nil, err
	}
	// CURRENT 最後原子寫入：有 CURRENT 才代表這份快照可被恢復。
	current := filepath.Join(repoDir, autostashRoot, "CURRENT")
	if err := writeResolvedFile(current, []byte(name)); err != nil {
		return nil, err
	}

	// 清理工作樹：untracked 先移出，tracked 還原成 HEAD 內容，最後把 index 重設為 HEAD。
	for _, e := range entries {
		abs := filepath.Join(repoDir, filepath.FromSlash(e.Path))
		switch {
		case e.Untracked:
			_ = os.Remove(abs)
		case e.Kind == "deleted":
			_ = writeFileAtomic(repoDir, e.Path, e.Base, 0o644)
		default:
			if e.Base != nil {
				_ = writeFileAtomic(repoDir, e.Path, e.Base, 0o644)
			} else {
				_ = os.Remove(abs)
			}
		}
	}
	if h, ok := headHash(r); ok {
		_ = wt.Reset(&gogit.ResetOptions{Commit: h, Mode: gogit.MixedReset})
	}
	return &autostashSnapshot{dir: dir, entries: entries}, nil
}

// restoreWorktree 把 autostash 內容套回工作樹；衝突時保留遠端版並另存本地版副本。
func restoreWorktree(repoDir string, r *gogit.Repository, wt *gogit.Worktree) ([]model.GitConflictCopy, []string, []string, error) {
	current := filepath.Join(repoDir, autostashRoot, "CURRENT")
	nameBytes, err := os.ReadFile(current)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil, nil
		}
		return nil, nil, nil, err
	}
	dir := filepath.Join(repoDir, autostashRoot, string(nameBytes))
	rawManifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		if os.IsNotExist(err) {
			_ = os.Remove(current)
			return nil, nil, nil, nil
		}
		return nil, nil, nil, err
	}
	var manifest stashManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		return nil, nil, nil, err
	}

	var conflicts []model.GitConflictCopy
	var upserts, deletes []string
	now := time.Now()
	for _, e := range manifest.Entries {
		rel, ok := safeRelPath(e.Path)
		if !ok {
			continue
		}
		abs := filepath.Join(repoDir, filepath.FromSlash(rel))
		if e.Kind == "deleted" {
			cur, rerr := os.ReadFile(abs)
			if os.IsNotExist(rerr) {
				continue
			}
			if rerr == nil && (bytes.Equal(cur, e.Base) || eolEqualBytes(cur, e.Base)) {
				if err := os.Remove(abs); err == nil {
					deletes = append(deletes, rel)
				}
			}
			continue
		}
		cur, rerr := os.ReadFile(abs)
		exists := rerr == nil
		switch {
		case !exists:
			if err := writeFileAtomic(repoDir, rel, e.Content, 0o644); err != nil {
				return conflicts, upserts, deletes, err
			}
			upserts = append(upserts, rel)
		case bytes.Equal(cur, e.Content):
			// 已相同，無需處理
		case e.Base != nil && (bytes.Equal(cur, e.Base) || eolEqualBytes(cur, e.Base)):
			if err := writeFileAtomic(repoDir, rel, e.Content, 0o644); err != nil {
				return conflicts, upserts, deletes, err
			}
			upserts = append(upserts, rel)
		case e.Untracked && e.Base == nil:
			// 遠端也新增了同路徑：保留遠端，本地版落衝突副本
			copyRel := uniqueConflictRelPath(repoDir, rel, now)
			if err := writeFileAtomic(repoDir, copyRel, e.Content, 0o644); err != nil {
				return conflicts, upserts, deletes, err
			}
			conflicts = append(conflicts, model.GitConflictCopy{OriginalPath: rel, ConflictPath: copyRel})
			upserts = append(upserts, rel, copyRel)
		default:
			base := e.Base
			if base == nil {
				base = []byte{}
			}
			res, merr := merge3.Merge(base, cur, e.Content, merge3.Options{})
			if merr == nil && res.Clean {
				if err := writeFileAtomic(repoDir, rel, res.Content, 0o644); err != nil {
					return conflicts, upserts, deletes, err
				}
				upserts = append(upserts, rel)
			} else {
				copyRel := uniqueConflictRelPath(repoDir, rel, now)
				if err := writeFileAtomic(repoDir, copyRel, e.Content, 0o644); err != nil {
					return conflicts, upserts, deletes, err
				}
				conflicts = append(conflicts, model.GitConflictCopy{OriginalPath: rel, ConflictPath: copyRel})
				upserts = append(upserts, rel, copyRel)
			}
		}
	}

	_ = os.Remove(current)
	_ = os.RemoveAll(dir)
	return conflicts, upserts, deletes, nil
}

// recoverAutostash 在 Pull 開頭處理上次中斷留下的 autostash（冪等）。
func (c *Client) recoverAutostash(repoDir string, r *gogit.Repository, wt *gogit.Worktree) error {
	if _, err := os.Stat(filepath.Join(repoDir, autostashRoot, "CURRENT")); err != nil {
		return nil
	}
	_, _, _, err := restoreWorktree(repoDir, r, wt)
	return err
}

// writeResolvedFile 以「暫存檔 + rename」方式寫入檔案。
func writeResolvedFile(abs string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	tmp := abs + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
