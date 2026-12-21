package service

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/model"
)

const (
	// LocalNotebookID 是預設「本機筆記」副本的工作區識別（沿用舊識別以相容既有資料）。
	LocalNotebookID = "local-notebook"
	// LocalNotebookName 是預設本機筆記副本的穩定名稱；畫面顯示名稱由前端依語系決定。
	LocalNotebookName = "local-notes"
)

var (
	// ErrLocalCopyWithNameExists 表示已有同名的本機副本。
	ErrLocalCopyWithNameExists = errors.New("已有同名的本機副本，請換一個名稱")
	// ErrLocalCopyNameInvalid 表示本機副本名稱不合法。
	ErrLocalCopyNameInvalid = errors.New("本機副本名稱不合法")
	// ErrDefaultLocalCopyProtected 表示預設本機筆記（筆記庫根目錄）不可直接刪除。
	ErrDefaultLocalCopyProtected = errors.New("預設本機筆記不可直接刪除，可改用發佈到遠端，或改用其他本機副本")
)

// IsLocalOnlyWorkspace 回報工作區是否為未連結 Git 遠端的本機副本
// （本機副本在 workspaces 表內以 connection_id 為空表示）。
func IsLocalOnlyWorkspace(ws appdb.Workspace) bool {
	return strings.TrimSpace(ws.ConnectionID) == ""
}

// LocalsRoot 回傳單機模式本機副本的根目錄：<筆記庫根>/locals/。
// 新匯入的本機副本各自是一個獨立資料夾，不再全部塞進同一個本機筆記庫。
func (m *WorkspaceManager) LocalsRoot() string {
	if m.Standalone() {
		return filepath.Join(m.LocalVaultPath(), "locals")
	}
	return filepath.Join(m.cfg.Workspace.RootDir, "local", "locals")
}

// legacyLocalNotebookConfigured 回報舊版「先存在本機」設定是否仍為開啟。
func (m *WorkspaceManager) legacyLocalNotebookConfigured() bool {
	if m == nil || m.appDB == nil {
		return false
	}
	v, err := m.appDB.GetSystemSetting(appdb.SettingLocalNotebook)
	return err == nil && strings.TrimSpace(v) == "1"
}

// hasLocalOnlyWorkspace 回報 DB 內是否已有任何未連結 Git 的本機副本紀錄。
func (m *WorkspaceManager) hasLocalOnlyWorkspace() bool {
	if m == nil || m.appDB == nil {
		return false
	}
	wss, err := m.appDB.ListWorkspacesByUserID("local")
	if err != nil {
		return false
	}
	for _, w := range wss {
		if IsLocalOnlyWorkspace(w) {
			return true
		}
	}
	return false
}

// LocalNotebookEnabled 回報桌面單機模式是否已有本機筆記副本
// （舊「先存在本機」設定仍在，或 DB 內已有任何未連結 Git 的本機副本）。
func (m *WorkspaceManager) LocalNotebookEnabled() bool {
	if m == nil || m.appDB == nil || !m.Standalone() {
		return false
	}
	return m.legacyLocalNotebookConfigured() || m.hasLocalOnlyWorkspace()
}

// LocalNotebookActive 回報目前開啟的是未連結遠端的本機筆記副本。
func (m *WorkspaceManager) LocalNotebookActive() bool {
	if m == nil || m.appDB == nil || !m.Standalone() {
		return false
	}
	if ws, err := m.appDB.GetWorkspaceByUserID("local"); err == nil {
		return IsLocalOnlyWorkspace(ws)
	}
	// 尚未建立 workspace 紀錄（升級前舊狀態）：沿用設定判斷。
	v, err := m.appDB.GetSystemSetting(appdb.SettingLocalNotebook)
	return err == nil && strings.TrimSpace(v) == "1"
}

// localWorkspaceSummary 把本機副本的 workspace 紀錄轉成工作區摘要。
func (m *WorkspaceManager) localWorkspaceSummary(ws appdb.Workspace) *model.WorkspaceSummary {
	branch := ws.Branch
	if strings.TrimSpace(branch) == "" {
		branch = "local"
	}
	return &model.WorkspaceSummary{
		ID:            ws.ID,
		RepoFullName:  ws.RepoFullName,
		Branch:        branch,
		IsPrivate:     true,
		RemoteLinked:  false,
		AccountActive: true,
		LocalOnly:     true,
	}
}

// localWorkspaceInfo 把本機副本的 workspace 紀錄轉成副本清單項目。
func (m *WorkspaceManager) localWorkspaceInfo(ws appdb.Workspace, isActive bool) model.ClonedWorkspaceInfo {
	branch := ws.Branch
	if strings.TrimSpace(branch) == "" {
		branch = "local"
	}
	return model.ClonedWorkspaceInfo{
		ID:             ws.ID,
		RepoFullName:   ws.RepoFullName,
		Branch:         branch,
		IsPrivate:      true,
		IsActive:       isActive,
		UpdatedAt:      ws.UpdatedAt,
		LocalPath:      ws.LocalPath,
		RemoteLinked:   false,
		LocalOnly:      true,
		IsDefaultLocal: ws.ID == LocalNotebookID || sameLocalPath(ws.LocalPath, m.LocalVaultPath()),
		AccountActive:  true,
	}
}

// legacyLocalNotebookSummary 是尚未建立 workspace 紀錄時的相容摘要（舊版本機 vault）。
func (m *WorkspaceManager) legacyLocalNotebookSummary() *model.WorkspaceSummary {
	return &model.WorkspaceSummary{
		ID:            LocalNotebookID,
		RepoFullName:  LocalNotebookName,
		Branch:        "local",
		IsPrivate:     true,
		RemoteLinked:  false,
		AccountActive: true,
		LocalOnly:     true,
	}
}

// LocalNotebookSummary 回傳預設本機筆記副本的工作區摘要。
func (m *WorkspaceManager) LocalNotebookSummary() *model.WorkspaceSummary {
	if m == nil || m.appDB == nil {
		return m.legacyLocalNotebookSummary()
	}
	if ws, err := m.appDB.GetWorkspaceByUserID("local"); err == nil && IsLocalOnlyWorkspace(ws) {
		return m.localWorkspaceSummary(ws)
	}
	if ws, err := m.appDB.GetWorkspaceByID(LocalNotebookID); err == nil {
		return m.localWorkspaceSummary(ws)
	}
	return m.legacyLocalNotebookSummary()
}

// ensureLocalNotebookWorkspace 確保「預設本機筆記」副本的 workspace 紀錄存在（指向筆記庫根目錄）。
// 不會改變目前啟用的工作區。
func (m *WorkspaceManager) ensureLocalNotebookWorkspace() (*appdb.Workspace, error) {
	if m.appDB == nil {
		return nil, errors.New("app database unavailable")
	}
	if ws, err := m.appDB.GetWorkspaceByID(LocalNotebookID); err == nil {
		root := m.LocalVaultPath()
		if !dirExists(ws.LocalPath) && dirExists(root) && m.allowedWorkspaceRoot(root) && !sameLocalPath(ws.LocalPath, root) {
			if updErr := m.appDB.UpdateWorkspaceLocalPath(ws.ID, root); updErr == nil {
				ws.LocalPath = root
			}
		}
		return &ws, nil
	} else if !errors.Is(err, appdb.ErrNotFound) {
		return nil, err
	}
	root := m.LocalVaultPath()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	ws, err := m.appDB.InsertWorkspace(appdb.Workspace{
		ID:           LocalNotebookID,
		UserID:       "local",
		ConnectionID: "",
		RepoFullName: LocalNotebookName,
		Branch:       "local",
		IsPrivate:    true,
		LocalPath:    root,
	})
	if err != nil {
		return nil, err
	}
	return &ws, nil
}

// ensureLocalNotebookRowIfEnabled 在列出副本前補齊升級前的預設本機筆記紀錄
// （舊版只有 local_notebook=1 設定、沒有 workspace 資料列）。
func (m *WorkspaceManager) ensureLocalNotebookRowIfEnabled() {
	if m == nil || m.appDB == nil || !m.Standalone() {
		return
	}
	if _, err := m.appDB.GetWorkspaceByID(LocalNotebookID); err == nil {
		return
	}
	v, err := m.appDB.GetSystemSetting(appdb.SettingLocalNotebook)
	if err != nil || strings.TrimSpace(v) != "1" {
		return
	}
	if _, err := m.ensureLocalNotebookWorkspace(); err != nil {
		slog.Warn("ensure default local notebook workspace failed", "err", err)
	}
}

// bootstrapLocalNotebook 於啟動時把舊版「本機筆記」設定升級成一條本機副本紀錄。
// 若使用者原本正停在本機筆記（沒有任何作用中的工作區）才把它設為 active，否則維持原工作區。
func (m *WorkspaceManager) bootstrapLocalNotebook() error {
	if m == nil || m.appDB == nil || !m.Standalone() {
		return nil
	}
	v, err := m.appDB.GetSystemSetting(appdb.SettingLocalNotebook)
	if err != nil || strings.TrimSpace(v) != "1" {
		return nil
	}
	ws, err := m.ensureLocalNotebookWorkspace()
	if err != nil {
		return err
	}
	if _, err := m.appDB.GetWorkspaceByUserID("local"); errors.Is(err, appdb.ErrNotFound) {
		if setErr := m.appDB.SetActiveWorkspace("local", ws.ID); setErr != nil {
			return setErr
		}
	}
	return nil
}

// switchToLocalWorkspace 把指定的本機副本設為 active 並卸載舊快取（下次存取時重新掛載）。
func (m *WorkspaceManager) switchToLocalWorkspace(ws appdb.Workspace) error {
	if !IsLocalOnlyWorkspace(ws) || ws.UserID != "local" {
		return ErrWorkspaceNotSelected
	}
	if ws.LocalPath == "" || !m.allowedWorkspaceRoot(ws.LocalPath) {
		return ErrInvalidRelPath
	}
	if !dirExists(ws.LocalPath) {
		return ErrWorkspaceMissing
	}
	if err := m.appDB.SetActiveWorkspace("local", ws.ID); err != nil {
		return err
	}
	m.evictUser("local")
	return nil
}

// EnableLocalNotebook 建立（或重新開啟）預設的「本機筆記」副本（筆記庫根目錄）並切換過去。
func (m *WorkspaceManager) EnableLocalNotebook() (*model.WorkspaceSummary, error) {
	if m == nil || !m.Standalone() {
		return nil, ErrLocalVaultNotStandalone
	}
	if m.appDB == nil {
		return nil, errors.New("app database unavailable")
	}
	root := m.LocalVaultPath()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	if err := m.appDB.SetSystemSetting(appdb.SettingLocalNotebook, "1"); err != nil {
		return nil, err
	}
	// 沿用目前資料夾，避免首次啟動的「尚未選資料夾」把使用者留在選庫頁。
	if _, err := m.appDB.GetSystemSetting(appdb.SettingLocalVaultPath); err != nil {
		if setErr := m.appDB.SetSystemSetting(appdb.SettingLocalVaultPath, root); setErr != nil {
			return nil, setErr
		}
	}
	ws, err := m.ensureLocalNotebookWorkspace()
	if err != nil {
		return nil, err
	}
	if err := m.switchToLocalWorkspace(*ws); err != nil {
		return nil, err
	}
	return m.localWorkspaceSummary(*ws), nil
}

// SwitchToLocal 切換到預設本機筆記副本（桌面單機模式）。
// 非單機（多用戶）模式維持舊行為：清空目前啟用的工作區。
func (m *WorkspaceManager) SwitchToLocal(userID string) error {
	if userID == "" || m.appDB == nil {
		return nil
	}
	if m.Standalone() {
		ws, err := m.ensureLocalNotebookWorkspace()
		if err != nil {
			return err
		}
		if err := m.appDB.SetSystemSetting(appdb.SettingLocalNotebook, "1"); err != nil {
			return err
		}
		return m.switchToLocalWorkspace(*ws)
	}
	if err := m.appDB.ClearActiveWorkspace(userID); err != nil {
		return err
	}
	m.evictUser(userID)
	return nil
}

// SelectLocalCopy 切換到指定的本機副本；workspaceID 為空時切到預設本機筆記。
func (m *WorkspaceManager) SelectLocalCopy(ctx context.Context, workspaceID string) (*model.WorkspaceSummary, error) {
	_ = ctx
	if m == nil || !m.Standalone() {
		return nil, ErrLocalVaultNotStandalone
	}
	if m.appDB == nil {
		return nil, errors.New("app database unavailable")
	}
	workspaceID = strings.TrimSpace(workspaceID)
	var ws appdb.Workspace
	if workspaceID == "" {
		wsPtr, err := m.ensureLocalNotebookWorkspace()
		if err != nil {
			return nil, err
		}
		ws = *wsPtr
	} else {
		found, err := m.appDB.GetWorkspaceByID(workspaceID)
		if err != nil {
			if errors.Is(err, appdb.ErrNotFound) {
				return nil, ErrWorkspaceNotFound
			}
			return nil, err
		}
		ws = found
	}
	if err := m.switchToLocalWorkspace(ws); err != nil {
		return nil, err
	}
	return m.localWorkspaceSummary(ws), nil
}

// CreateLocalCopy 在 <筆記庫根>/locals/ 下建立一條新的未連結本機副本並切換過去。
// 每次「暫不連結、只留本機」匯入都會建立自己的副本目錄，避免筆記全堆在同一個本機筆記庫。
func (m *WorkspaceManager) CreateLocalCopy(ctx context.Context, name string) (*model.WorkspaceSummary, error) {
	_ = ctx
	if m == nil || !m.Standalone() {
		return nil, ErrLocalVaultNotStandalone
	}
	if m.appDB == nil {
		return nil, errors.New("app database unavailable")
	}
	display, dirName, err := normalizeLocalCopyName(name)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(display, LocalNotebookName) {
		return nil, ErrLocalCopyWithNameExists
	}
	existing, err := m.appDB.ListWorkspacesByUserID("local")
	if err != nil {
		return nil, err
	}
	for _, w := range existing {
		if IsLocalOnlyWorkspace(w) && strings.EqualFold(w.RepoFullName, display) {
			return nil, ErrLocalCopyWithNameExists
		}
	}
	root := m.LocalsRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	target := filepath.Join(root, dirName)
	if _, statErr := os.Stat(target); statErr == nil {
		return nil, ErrLocalCopyWithNameExists
	} else if !os.IsNotExist(statErr) {
		return nil, statErr
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return nil, err
	}
	ws, err := m.appDB.InsertWorkspace(appdb.Workspace{
		UserID:       "local",
		ConnectionID: "",
		RepoFullName: display,
		Branch:       "local",
		IsPrivate:    true,
		LocalPath:    target,
	})
	if err != nil {
		_ = os.RemoveAll(target)
		// 併發建立同名副本時由 DB 的部分唯一索引擋下；轉成同一種領域錯誤讓前端可提示改名。
		if existing, listErr := m.appDB.ListWorkspacesByUserID("local"); listErr == nil {
			for _, w := range existing {
				if IsLocalOnlyWorkspace(w) && strings.EqualFold(w.RepoFullName, display) {
					return nil, ErrLocalCopyWithNameExists
				}
			}
		}
		return nil, err
	}
	if err := m.switchToLocalWorkspace(ws); err != nil {
		// 切換失敗（例如目標目錄被刪）時把剛建立的副本收乾淨，避免留下無法從畫面操作的孤兒紀錄。
		_ = m.appDB.DeleteWorkspace("local", ws.ID)
		m.removeLocalCopyIndex("local", ws.ID)
		_ = os.RemoveAll(target)
		return nil, err
	}
	return m.localWorkspaceSummary(ws), nil
}

// normalizeLocalCopyName 驗證並正規化本機副本名稱。
// 名稱直接作為 locals/ 底下的資料夾名稱，因此需同時避開 Windows 不合法字元與保留字。
func normalizeLocalCopyName(raw string) (display, dirName string, err error) {
	name := strings.TrimSpace(raw)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return "", "", ErrLocalCopyNameInvalid
	}
	if name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return "", "", ErrLocalCopyNameInvalid
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return "", "", ErrLocalCopyNameInvalid
	}
	if strings.ContainsAny(name, `\/:*?"<>|`) {
		return "", "", ErrLocalCopyNameInvalid
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", "", ErrLocalCopyNameInvalid
		}
	}
	if isWindowsReservedName(name) {
		return "", "", ErrLocalCopyNameInvalid
	}
	return name, name, nil
}

// disableLocalNotebook 關閉「先存在本機」設定（預設本機筆記已發佈／移除後呼叫）。
func (m *WorkspaceManager) disableLocalNotebook() error {
	if m == nil || m.appDB == nil {
		return nil
	}
	return m.appDB.DeleteSystemSetting(appdb.SettingLocalNotebook)
}
