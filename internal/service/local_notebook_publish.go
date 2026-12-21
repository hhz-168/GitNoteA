package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/model"
)

// ErrLocalNotebookRequired 表示目前沒有可連結遠端的本機副本。
var ErrLocalNotebookRequired = errors.New("目前沒有可同步的本機筆記")

// PublishLocalNotebook 把目前啟用的本機副本真正「連結」到 Git。
func (m *WorkspaceManager) PublishLocalNotebook(ctx context.Context, userID string, req model.CreateRepoRequest) (*model.WorkspaceSummary, error) {
	if m == nil || !m.Standalone() {
		return nil, ErrLocalVaultNotStandalone
	}
	if m.appDB == nil {
		return nil, ErrLocalNotebookRequired
	}
	if ws, err := m.appDB.GetWorkspaceByUserID(userID); err == nil && IsLocalOnlyWorkspace(ws) {
		return m.publishLocalCopy(ctx, userID, ws, req)
	}
	// 相容：升級前尚未建立任何本機副本 workspace 紀錄的舊版單機「本機筆記」。
	// 不可用 LocalNotebookEnabled 判斷：它同時包含具名本機副本，若目前開著 Git 工作區
	// 且 DB 內只有具名副本，會誤把整個筆記庫根目錄當成本機筆記發佈出去。
	if !m.hasLocalOnlyWorkspace() && m.legacyLocalNotebookConfigured() && dirExists(m.LocalVaultPath()) {
		return m.publishLocalCopy(ctx, userID, appdb.Workspace{
			ID:           LocalNotebookID,
			UserID:       "local",
			RepoFullName: LocalNotebookName,
			Branch:       "local",
			IsPrivate:    true,
			LocalPath:    m.LocalVaultPath(),
		}, req)
	}
	return nil, ErrLocalNotebookRequired
}

// PublishLocalCopy 把指定的本機副本連結到 Git；workspaceID 為空時使用目前啟用的本機副本。
//
// 建立遠端私人筆記庫 → clone → 只把這一份本機副本的筆記搬進去 → commit、push；
// 成功後移除這份副本（原檔在 push 成功後才移除，其他本機副本不受影響）。
// 任何一步失敗都會切回原本的本機副本並移除半成品 clone；遠端庫因為 Provider
// 沒有刪除 API 會留下（空庫）。
func (m *WorkspaceManager) PublishLocalCopy(ctx context.Context, userID, workspaceID string, req model.CreateRepoRequest) (*model.WorkspaceSummary, error) {
	if m == nil || !m.Standalone() {
		return nil, ErrLocalVaultNotStandalone
	}
	if m.appDB == nil {
		return nil, ErrLocalNotebookRequired
	}
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		return m.PublishLocalNotebook(ctx, userID, req)
	}
	ws, err := m.appDB.GetWorkspaceByID(workspaceID)
	if err != nil || ws.UserID != userID || !IsLocalOnlyWorkspace(ws) {
		return nil, ErrLocalNotebookRequired
	}
	return m.publishLocalCopy(ctx, userID, ws, req)
}

func (m *WorkspaceManager) publishLocalCopy(ctx context.Context, userID string, localWS appdb.Workspace, req model.CreateRepoRequest) (*model.WorkspaceSummary, error) {
	if strings.TrimSpace(req.Name) == "" {
		return nil, fmt.Errorf("%w: 請輸入儲存庫名稱", gitops.ErrInvalidGitParam)
	}
	if localWS.LocalPath == "" || !dirExists(localWS.LocalPath) {
		return nil, ErrWorkspaceMissing
	}

	localRoot := localWS.LocalPath
	isDefaultRoot := sameLocalPath(localRoot, m.LocalVaultPath())

	created, err := m.CreateRepo(ctx, userID, req)
	if err != nil {
		return nil, err
	}

	// 遠端庫一旦建立就刪不掉；從這裡開始任何失敗都要把 active workspace 切回原本的本機副本、
	// 移除半成品 clone，讓使用者維持原本可用的本機副本（原檔都還在）。
	abort := func(cause error) (*model.WorkspaceSummary, error) {
		m.abortLocalNotebookPublish(context.WithoutCancel(ctx), userID, created.FullName, localWS.ID)
		return nil, cause
	}

	summary, err := m.SelectAndCloneWorkspace(ctx, userID, created.FullName)
	if err != nil {
		return abort(err)
	}
	ws, err := m.requireGitWorkspace(userID)
	if err != nil {
		return abort(err)
	}

	copied, err := copyLocalNotebookInto(localRoot, ws.LocalPath, m.localNotebookCopySkip())
	if err != nil {
		return abort(fmt.Errorf("複製本機筆記失敗: %w", err))
	}
	if vault, _, release, vErr := m.AcquireVault(ctx, userID); vErr == nil {
		_, _ = vault.SyncIndex()
		release()
	}

	// commit 成功才 push；NothingToCommit 代表本機副本是空的（新建庫的初始化提交已由
	// finishNewRepo 推過去了），一樣可以進入搬移收尾。
	if _, err := m.GitCommit(ctx, userID, "同步本機筆記", true); err != nil {
		if !errors.Is(err, gitops.ErrNothingToCommit) {
			return abort(err)
		}
	} else if _, err := m.GitPush(ctx, userID); err != nil {
		return abort(err)
	}

	// push 成功：本機副本已完整存在於遠端與 clone，才把本機原檔移除並收掉這份副本紀錄。
	if err := removeMigratedLocalFiles(localRoot, copied); err != nil {
		// 檔案已安全存在於 clone 與遠端；刪不掉只留下多餘檔案，不把使用者卡在失敗狀態。
		slog.Warn("local notebook migrated but some source files remain", "vault", localRoot, "err", err)
	}
	if err := m.cleanupPublishedLocalCopy(localWS, isDefaultRoot); err != nil {
		slog.Warn("failed to clean up published local copy", "wsID", localWS.ID, "err", err)
	}
	if st, err := m.GitStatus(ctx, userID); err == nil && summary != nil {
		summary.Status = &st
	}
	return summary, nil
}

// cleanupPublishedLocalCopy 在 push 成功後移除已發佈的本機副本。
// 預設本機筆記位於筆記庫根目錄（含 repos/、locals/ 等），只清設定、不可刪整個根目錄；
// 其他本機副本位於 locals/<名稱>，整包刪除即可。
func (m *WorkspaceManager) cleanupPublishedLocalCopy(localWS appdb.Workspace, isDefaultRoot bool) error {
	m.evictUserIfWorkspace(localWS.UserID, localWS.ID)
	m.removeLocalCopyIndex(localWS.UserID, localWS.ID)

	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if isDefaultRoot {
		recordErr(m.disableLocalNotebook())
	} else if err := gitops.RemoveAllWithRetry(localWS.LocalPath); err != nil {
		// 檔案已完整存在於遠端與 clone；目錄刪不掉只留下殘檔，但紀錄仍要收掉，
		// 否則清單會多出一份已發佈、內容被清空的空殼副本。
		slog.Warn("failed to remove published local copy directory", "path", localWS.LocalPath, "err", err)
		recordErr(fmt.Errorf("移除已發佈的本機副本目錄失敗: %w", err))
	}
	if err := m.appDB.DeleteWorkspace(localWS.UserID, localWS.ID); err != nil && !errors.Is(err, appdb.ErrNotFound) {
		recordErr(err)
	}
	return firstErr
}

// removeLocalCopyIndex 移除指定工作區的索引資料庫（含 WAL/SHM）。
func (m *WorkspaceManager) removeLocalCopyIndex(userID, workspaceID string) {
	idxPath, err := m.workspaceIndexDBPath(userID, workspaceID)
	if err != nil {
		return
	}
	for _, p := range []string{idxPath, idxPath + "-wal", idxPath + "-shm"} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			slog.Warn("failed to remove workspace index file", "path", p, "err", err)
		}
	}
}

// evictUserIfWorkspace 若該用戶目前快取的是指定工作區，卸載它。
func (m *WorkspaceManager) evictUserIfWorkspace(userID, workspaceID string) {
	m.mu.Lock()
	entry, ok := m.entries[userID]
	match := ok && entry.workspaceID == workspaceID
	m.mu.Unlock()
	if match {
		m.evictUser(userID)
	}
}

// abortLocalNotebookPublish 回到可用的本機副本狀態：移除半成品 clone、再切回原本的本機副本。
//
// 必須先移除 clone 再還原 active：RemoveLocalCopy 以 repoFullName 比對，若先讓本機副本變成
// active，同名時會優先命中的是本機副本而不是半成品 clone。
func (m *WorkspaceManager) abortLocalNotebookPublish(ctx context.Context, userID, repoFullName, localWorkspaceID string) {
	if repoFullName != "" {
		if _, err := m.RemoveLocalCopy(ctx, userID, repoFullName, true); err != nil && !errors.Is(err, ErrWorkspaceNotFound) {
			slog.Warn("failed to remove half-published workspace clone", "repo", repoFullName, "err", err)
		}
	}
	restored := false
	if localWorkspaceID != "" && m.appDB != nil {
		// 舊版升級前的預設本機筆記可能還沒有 workspace 紀錄（localWorkspaceID 為 LocalNotebookID
		// 但 DB 查不到），此時不可直接寫入 active_workspace_id，改由下方流程建立紀錄。
		if _, err := m.appDB.GetWorkspaceByID(localWorkspaceID); err == nil {
			if setErr := m.appDB.SetActiveWorkspace(userID, localWorkspaceID); setErr == nil {
				restored = true
			} else if !errors.Is(setErr, appdb.ErrNotFound) {
				slog.Warn("failed to restore local copy after publish failure", "err", setErr)
			}
		}
	}
	if !restored {
		if err := m.SwitchToLocal(userID); err != nil {
			slog.Warn("failed to switch back to local notebook after publish failure", "err", err)
			if m.appDB != nil {
				_ = m.appDB.ClearActiveWorkspace(userID)
			}
		}
	}
	m.evictUser(userID)
}

func (m *WorkspaceManager) localNotebookCopySkip() map[string]bool {
	skip := map[string]bool{
		"repos":        true,
		".git":         true,
		".trash":       true,
		".obsidian":    true,
		".cursor":      true,
		"node_modules": true,
	}
	for _, dir := range m.localIgnoreDirs() {
		name := strings.ToLower(strings.TrimSpace(dir))
		if name == "" || name == "attachments" {
			continue
		}
		skip[name] = true
	}
	return skip
}

// copyLocalNotebookInto 把本機筆記複製進 clone，回傳實際複製的相對檔案路徑，
// 供 push 成功後只移除「確定已搬過去」的原檔（.trash、忽略目錄、symlink 一律不動）。
func copyLocalNotebookInto(srcRoot, dstRoot string, skipTop map[string]bool) ([]string, error) {
	if srcRoot == "" || dstRoot == "" {
		return nil, errors.New("筆記路徑不完整")
	}
	srcAbs, err := filepath.Abs(srcRoot)
	if err != nil {
		return nil, err
	}
	dstAbs, err := filepath.Abs(dstRoot)
	if err != nil {
		return nil, err
	}
	if sameLocalPath(srcAbs, dstAbs) {
		return nil, errors.New("本機筆記與遠端副本路徑相同")
	}
	var copied []string
	walkErr := filepath.WalkDir(srcAbs, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcAbs, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		top := strings.ToLower(strings.Split(relSlash, "/")[0])
		if skipTop[top] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dstAbs, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if err := copyNotebookFile(path, target); err != nil {
			return err
		}
		copied = append(copied, relSlash)
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return copied, nil
}

func copyNotebookFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// removeMigratedLocalFiles 移除已搬進 Git 副本的本機原檔；只處理 copied 內的路徑，
// 且只刪檔案、不刪 `repos/` 或任何未複製的內容。刪空的父目錄會一併收掉。
func removeMigratedLocalFiles(srcRoot string, copied []string) error {
	srcAbs, err := filepath.Abs(srcRoot)
	if err != nil {
		return err
	}
	var failed []string
	parentDirs := make(map[string]struct{})
	for _, rel := range copied {
		if rel == "" {
			continue
		}
		abs := filepath.Join(srcAbs, filepath.FromSlash(rel))
		if !isPathWithinRoot(srcAbs, abs) {
			continue
		}
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			failed = append(failed, rel)
			continue
		}
		for dir := filepath.Dir(abs); !sameLocalPath(dir, srcAbs) && isPathWithinRoot(srcAbs, dir); dir = filepath.Dir(dir) {
			parentDirs[dir] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(parentDirs))
	for dir := range parentDirs {
		ordered = append(ordered, dir)
	}
	// 由深到淺移除；非空目錄會自然失敗，剛好留下還有未搬移檔案（如 .trash、忽略目錄）的資料夾。
	sort.Slice(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	for _, dir := range ordered {
		_ = os.Remove(dir)
	}
	if len(failed) > 0 {
		return fmt.Errorf("有 %d 個本機檔案無法移除（遠端副本已存在）", len(failed))
	}
	return nil
}
