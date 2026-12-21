package gitops

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	gogit "github.com/go-git/go-git/v5"
	"github.com/houzin/webnote/internal/model"
)

// DiscardPaths 捨棄工作區指定路徑的未提交變更：
// - 已追蹤：對這些路徑做 HardReset（回到 HEAD）
// - 未追蹤：刪除檔案（目錄則整棵刪掉）
//
// 只處理明確傳入的路徑，不做整庫 hard reset。
func (c *Client) DiscardPaths(ctx context.Context, repoDir string, paths []string) error {
	_ = ctx
	clean := make([]string, 0, len(paths))
	seen := map[string]struct{}{}
	for _, p := range paths {
		rel := normalizeRepoRel(p)
		if rel == "" || isTrashPath(rel) {
			continue
		}
		if _, ok := seen[rel]; ok {
			continue
		}
		seen[rel] = struct{}{}
		clean = append(clean, rel)
	}
	if len(clean) == 0 {
		return nil
	}

	r, wt, err := c.openRepo(repoDir)
	if err != nil {
		return err
	}

	status, err := wt.Status()
	if err != nil {
		return err
	}

	var tracked []string
	for _, rel := range clean {
		abs := filepath.Join(repoDir, filepath.FromSlash(rel))
		if status.IsUntracked(rel) {
			_ = os.RemoveAll(abs)
			continue
		}
		tracked = append(tracked, rel)
	}
	if len(tracked) == 0 {
		return nil
	}

	head, err := r.Head()
	if err != nil {
		return err
	}
	return wt.Reset(&gogit.ResetOptions{
		Commit: head.Hash(),
		Mode:   gogit.HardReset,
		Files:  tracked,
	})
}

// ReadHeadFile 讀取 HEAD tree 上的檔案內容。檔案不在 HEAD（未追蹤／未提交新增）時
// 回傳 (nil, false, nil)。
func (c *Client) ReadHeadFile(ctx context.Context, repoDir, path string) ([]byte, bool, error) {
	_ = ctx
	rel := normalizeRepoRel(path)
	if rel == "" {
		return nil, false, fmt.Errorf("%w: 無效路徑", ErrInvalidGitParam)
	}
	r, _, err := c.openRepo(repoDir)
	if err != nil {
		return nil, false, err
	}
	tree := headTree(r)
	if tree == nil {
		return nil, false, nil
	}
	f, err := tree.File(rel)
	if err != nil {
		return nil, false, nil
	}
	data, err := f.Contents()
	if err != nil {
		return nil, false, err
	}
	return []byte(data), true, nil
}

// FileDiff 回傳單一相對路徑相對 HEAD 的文字 diff 素材（舊／新全文）。
// 前端負責呈現；二進位檔會標 Binary，不塞內容。
func (c *Client) FileDiff(ctx context.Context, repoDir, path string) (model.GitFileDiffResponse, error) {
	_ = ctx
	rel := normalizeRepoRel(path)
	out := model.GitFileDiffResponse{Path: rel}
	if rel == "" || isTrashPath(rel) {
		return out, fmt.Errorf("%w: 無效路徑", ErrInvalidGitParam)
	}

	r, wt, err := c.openRepo(repoDir)
	if err != nil {
		return out, err
	}

	status, err := wt.Status()
	if err != nil {
		return out, err
	}
	fs := status.File(rel)
	out.Status = classifyFileStatus(fs)
	if out.Status == "" {
		out.Status = "clean"
	}

	tree := headTree(r)
	if tree != nil {
		if f, ferr := tree.File(rel); ferr == nil {
			if data, rerr := f.Contents(); rerr == nil {
				if looksBinaryString(data) {
					out.Binary = true
				} else {
					out.OldText = data
				}
			}
		}
	}

	abs := filepath.Join(repoDir, filepath.FromSlash(rel))
	if data, rerr := os.ReadFile(abs); rerr == nil {
		if looksBinaryBytes(data) {
			out.Binary = true
			out.NewText = ""
			out.OldText = ""
		} else if !out.Binary {
			out.NewText = string(data)
		}
	} else if out.Status == "deleted" {
		out.NewText = ""
	}

	if out.Binary {
		out.OldText = ""
		out.NewText = ""
	}
	return out, nil
}

func normalizeRepoRel(p string) string {
	p = strings.TrimSpace(p)
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	p = strings.Trim(p, "/")
	if p == "" || strings.Contains(p, "..") {
		return ""
	}
	return p
}

func looksBinaryBytes(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	if !utf8.Valid(data) {
		return true
	}
	return false
}

func looksBinaryString(s string) bool {
	return looksBinaryBytes([]byte(s))
}
