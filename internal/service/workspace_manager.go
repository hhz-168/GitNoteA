package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/pkg/fswatcher"
	"github.com/houzin/webnote/pkg/ftsindex"
	"github.com/houzin/webnote/pkg/mdnote"
)

var (
	ErrWorkspaceNotSelected = errors.New("尚未選擇或建立 Git 筆記庫")
	ErrWorkspaceMissing     = errors.New("工作區本地目錄不存在，請重新選擇筆記庫")
	ErrPublicRepoForbidden  = errors.New("系統政策限制僅可選擇私人儲存庫 (private repo)")
	ErrRepoTooLarge         = errors.New("遠端儲存庫大小超過系統設定上限")
	ErrRepoNoPushPerm       = errors.New("沒有該儲存庫的寫入 (push) 權限")
	ErrWorkspaceDirConflict = errors.New("工作區目標目錄已存在其他資料，為保護本機檔案已中止操作")
	// ErrBranchNotFound：clone 時指定的遠端分支不存在（可能已被刪除或改名）。
	ErrBranchNotFound = errors.New("遠端儲存庫找不到指定的分支")
	// ErrWorkspaceDirty：要刪除的本地副本仍有未提交／未 Push 的內容，需二次確認。
	ErrWorkspaceDirty = errors.New("工作區有尚未同步的變更")
	// ErrWorkspaceBusy：該工作區正被進行中的操作使用，請稍後再試。
	ErrWorkspaceBusy = errors.New("工作區正被使用中，請稍後再試")
	// ErrWorkspaceAccountMismatch：目前啟用的遠端 Git 帳號與該筆記庫所屬帳號不同，需先切換帳號。
	ErrWorkspaceAccountMismatch = errors.New("目前啟用的遠端 Git 帳號與此筆記庫不一致，請回選庫頁切換回該帳號後再同步")
	// ErrWorkspaceNotFound：本機沒有該儲存庫的工作副本。
	ErrWorkspaceNotFound = errors.New("找不到該儲存庫的本地副本")
	// ErrLocalVaultPathInvalid：桌面版選擇的本機筆記庫路徑不合法（非絕對路徑／無法建立）。
	ErrLocalVaultPathInvalid = errors.New("筆記庫路徑不合法，請選擇一個可寫入的資料夾")
	// ErrLocalVaultSwitchBlocked：目前正在使用 Git 筆記庫，需先切回本機筆記庫才能更換資料夾。
	ErrLocalVaultSwitchBlocked = errors.New("目前使用 Git 筆記庫，請先切回本機筆記庫再更換資料夾")
	// ErrLocalVaultNotStandalone：只有桌面單機模式（未啟用帳號系統）可以更換筆記庫資料夾。
	ErrLocalVaultNotStandalone = errors.New("只有桌面單機模式可以更換本機筆記庫資料夾")
	// ErrLocalVaultSwitchBusy：本機筆記庫仍有請求在使用中，稍後再試。
	ErrLocalVaultSwitchBusy = errors.New("筆記庫正在使用中，請稍後再試")
)

var validSafeIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
var unsafeRepoSlugChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// userIndexSync 追蹤每位用戶進行中的背景 SyncIndex（同時最多一個，可被新切庫取消）。
type userIndexSync struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type loadedWorkspace struct {
	userID      string
	workspaceID string
	mode        string // "local" | "git"
	localPath   string
	store       *ftsindex.Store
	vault       *VaultService
	watcher     *fswatcher.Watcher
	// watcherCancel 停止本機筆記庫的 fsnotify watcher（切到 Git 工作區或關閉時必須停掉，
	// 否則它會繼續往已釋放的索引寫入）。
	watcherCancel context.CancelFunc
	lastUsed      time.Time
	activeOps     int
	evicted       bool
}

// WorkspaceManager 統一管理 Local 單機筆記庫與多用戶 Git 筆記庫（每工作區獨立目錄與索引、懶加載、閒置回收 handle 不刪工作副本）。
type WorkspaceManager struct {
	cfg          config.Config
	appDB        *appdb.DB
	authSvc      *AuthService
	git          gitops.Engine
	sseBroadcast func(userID, eventType, relPath string)

	// 遠端儲存庫可見性快取（僅記憶體，不改動資料庫 schema）：key = userID|connID|repo（小寫）
	// 於列出儲存庫與選庫時更新；用來讓已 Clone 工作區也能顯示 internal（DB 只存 is_private）。
	visMu    sync.RWMutex
	visCache map[string]string

	mu        sync.Mutex
	entries   map[string]*loadedWorkspace
	gitLocks  map[string]*sync.Mutex
	cloneSem  chan struct{}
	stopCh    chan struct{}
	closeOnce sync.Once

	// 背景 clone 任務（每用戶同時最多一個進行中）；所有欄位由 jobMu 保護
	jobMu      sync.Mutex
	activeJobs map[string]*cloneJob // userID -> 進行中任務
	lastJobs   map[string]*cloneJob // userID -> 最近完成任務
	jobsByID   map[string]*cloneJob
	jobsClosed bool
	jobWG      sync.WaitGroup
	ssePublish func(userID string, msg model.SSEMessage)
	baseCtx    context.Context // 任務專用 context，不綁定任何 HTTP request
	baseCancel context.CancelFunc

	// 每用戶同時最多一個背景 SyncIndex；新切庫會取消並等待舊任務釋放 SQLite 句柄
	indexSyncMu sync.Mutex
	indexSync   map[string]*userIndexSync // userID -> 進行中同步

	// 背景「切換本機筆記庫」任務（單機模式一次一個）；由 vaultSwitchMu 保護
	vaultSwitchMu  sync.Mutex
	vaultSwitchJob *vaultSwitchJob

	// assembleGitStatusCalls：assembleClonedWorkspaces 實際呼叫 git.Status 的次數（測試／觀測用）。
	assembleGitStatusCalls atomic.Int64
	// indexSyncStarts：背景 SyncIndex 啟動次數（測試用）。
	indexSyncStarts atomic.Int64
	// indexSyncCancels：背景 SyncIndex 被取代／取消次數（測試用）。
	indexSyncCancels atomic.Int64

	// newRepos 記錄剛建立、尚未完成第一次提交的遠端筆記庫（小寫 full name）。
	newRepos sync.Map

	// vaultPathMu 保護本機筆記庫路徑（桌面版可在執行中切換資料夾）。
	// cfg 只在啟動時複製一次，其他欄位（Workspace.RootDir 等）不會變動，
	// 因此只需針對 Vault.Path 這一個欄位加鎖。
	vaultPathMu   sync.RWMutex
	switchVaultMu sync.Mutex
}

func NewWorkspaceManager(
	cfg config.Config,
	appDB *appdb.DB,
	authSvc *AuthService,
	gitClient gitops.Engine,
	sseBroadcast func(userID, eventType, relPath string),
) *WorkspaceManager {
	maxClones := cfg.Workspace.MaxConcurrentClones
	if maxClones <= 0 {
		maxClones = 2
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &WorkspaceManager{
		activeJobs:   make(map[string]*cloneJob),
		lastJobs:     make(map[string]*cloneJob),
		jobsByID:     make(map[string]*cloneJob),
		baseCtx:      baseCtx,
		baseCancel:   baseCancel,
		cfg:          cfg,
		appDB:        appDB,
		authSvc:      authSvc,
		git:          gitClient,
		sseBroadcast: sseBroadcast,
		visCache:     make(map[string]string),
		entries:      make(map[string]*loadedWorkspace),
		gitLocks:     make(map[string]*sync.Mutex),
		indexSync:    make(map[string]*userIndexSync),
		cloneSem:     make(chan struct{}, maxClones),
		stopCh:       make(chan struct{}),
	}
}

func (m *WorkspaceManager) GitAvailable() bool {
	return m.git != nil && m.git.Available()
}

// Standalone 回報是否為桌面單機模式（未啟用 WebNote 帳號體系）。
// 只有這種模式允許從 UI 更換本機筆記庫資料夾。
func (m *WorkspaceManager) Standalone() bool {
	return !m.cfg.Auth.Enabled
}

// AllowPublicRepos 回報系統是否允許使用 public / internal 儲存庫（allow_public_repos）。
// false 時前端僅能選擇私人儲存庫，並顯示對應提示。
func (m *WorkspaceManager) AllowPublicRepos() bool {
	return m.cfg.Workspace.AllowPublicRepos
}

// HasActiveGitWorkspace 回報該身分目前是否使用 Git 工作區（桌面版 UI 用來提示需先切回本機）。
func (m *WorkspaceManager) HasActiveGitWorkspace(userID string) bool {
	return m.hasActiveGitWorkspace(userID)
}

// LocalVaultPath 回傳目前生效的本機筆記庫路徑。
func (m *WorkspaceManager) LocalVaultPath() string {
	m.vaultPathMu.RLock()
	defer m.vaultPathMu.RUnlock()
	return m.cfg.Vault.Path
}

// LocalVaultName 回傳本機筆記庫的顯示名稱（資料夾名稱）。
func (m *WorkspaceManager) LocalVaultName() string {
	return filepath.Base(m.LocalVaultPath())
}

// ReposRoot 回傳 Git 筆記副本的根目錄：單機模式下放在本機筆記庫底下的 repos/。
//
// 放在 vault 之下讓使用者能直接在自己的資料夾看到所有 Git 副本；index DB 等中繼資料
// 仍留在 Workspace.RootDir，不進 vault。非單機模式沿用以 RootDir 為根的舊結構。
func (m *WorkspaceManager) ReposRoot() string {
	if m.Standalone() {
		return filepath.Join(m.LocalVaultPath(), "repos")
	}
	return filepath.Join(m.cfg.Workspace.RootDir, "local", "repos")
}

// allowedWorkspaceRoot 判斷路徑是否落在允許的 workspace 根目錄內（RootDir、repos 根、
// 單機模式的本機副本 root 與 locals 根）。
func (m *WorkspaceManager) allowedWorkspaceRoot(p string) bool {
	if isPathWithinRoot(m.cfg.Workspace.RootDir, p) || isPathWithinRoot(m.ReposRoot(), p) {
		return true
	}
	if m.Standalone() {
		return samePath(filepath.Clean(p), filepath.Clean(m.LocalVaultPath())) || isPathWithinRoot(m.LocalsRoot(), p)
	}
	return false
}

// localIgnoreDirs 回傳本機筆記庫掃描時的忽略目錄。單機模式下 Git 副本放在 vault/repos/、
// 本機副本放在 vault/locals/，必須排除這些目錄，否則 local 索引會把它們重複收錄。
func (m *WorkspaceManager) localIgnoreDirs() []string {
	dirs := append([]string(nil), m.cfg.Vault.IgnoreDirs...)
	if m.Standalone() {
		for _, reserved := range []string{"repos", "locals"} {
			found := false
			for _, d := range dirs {
				if strings.EqualFold(d, reserved) {
					found = true
					break
				}
			}
			if !found {
				dirs = append(dirs, reserved)
			}
		}
	}
	return dirs
}

func (m *WorkspaceManager) setLocalVaultPath(path string) {
	m.vaultPathMu.Lock()
	m.cfg.Vault.Path = path
	m.vaultPathMu.Unlock()
}

// SwitchLocalVault 在執行中切換本機筆記庫資料夾（桌面單機模式）。
//
// 採「整包搬」：不論目前在本機或 Git 筆記庫，換 vault 時把整個舊 vault 內容（本機筆記＋
// repos 內所有 Git 副本）一起搬到新 vault，並把所有 workspace 的 LocalPath 改指向新位置。
// 因此不需要「先切回本機筆記庫」。
// 回傳實際生效的絕對路徑。
func (m *WorkspaceManager) SwitchLocalVault(ctx context.Context, newPath string) (string, error) {
	return m.SwitchLocalVaultWithProgress(ctx, newPath, nil, nil)
}

// moveProgressFunc 回報搬移進度（done/total 與目前庫名）。
type moveProgressFunc func(done, total int, current string)

// SwitchLocalVaultWithProgress 同 SwitchLocalVault，但可回報搬移與索引階段的進度。
// moveProgress/onIndexing 可為 nil（供背景任務顯示進度條）。
func (m *WorkspaceManager) SwitchLocalVaultWithProgress(
	ctx context.Context,
	newPath string,
	moveProgress moveProgressFunc,
	onIndexing func(),
) (string, error) {
	if !m.Standalone() {
		return "", ErrLocalVaultNotStandalone
	}
	trimmed := strings.TrimSpace(newPath)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return "", ErrLocalVaultPathInvalid
	}
	target := filepath.Clean(trimmed)
	if err := os.MkdirAll(target, 0o755); err != nil {
		return "", fmt.Errorf("%w: %v", ErrLocalVaultPathInvalid, err)
	}
	if fi, err := os.Stat(target); err != nil || !fi.IsDir() {
		return "", ErrLocalVaultPathInvalid
	}
	// 不再因「正在使用 Git 筆記庫」而阻擋：整包搬會把副本一起帶走，之後可再切回。

	// 切換本身序列化，避免兩個請求同時重建索引。
	m.switchVaultMu.Lock()
	defer m.switchVaultMu.Unlock()

	previous := m.LocalVaultPath()
	if samePath(previous, target) {
		return target, nil
	}

	// 卸載目前 local 索引與 watcher（讓出 SQLite 句柄），再搬移整個 vault。
	if entry := m.currentLocalEntry(); entry != nil {
		if samePath(entry.localPath, target) {
			return target, nil
		}
		if !m.detachLocalVaultAndWait(5 * time.Second) {
			return "", ErrLocalVaultSwitchBusy
		}
	}

	// 整包搬：舊 vault 內所有內容（本機筆記＋repos＋locals 本機副本）搬到新 vault，並更新 DB 路徑。
	if m.Standalone() {
		if err := m.moveVaultContents(ctx, previous, target, moveProgress); err != nil {
			return "", err
		}
	}

	m.setLocalVaultPath(target)
	// 持久化到 DB，否則重啟會讀回舊 vault（重要：背景任務不像 handler 會自己寫設定）。
	if m.appDB != nil {
		_ = m.appDB.SetSystemSetting(appdb.SettingLocalVaultPath, target)
	}
	if onIndexing != nil {
		onIndexing()
	}
	// 卸載舊快取並重新掛載目前作用中的工作區（本機副本、Git 副本或舊版本機 vault），全量重建索引。
	// 重建索引放在有上限的 context，避免大 vault 卡死整個切換任務。
	idxCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	m.evictUser("local")
	vault, _, release, _, err := m.acquireVaultInternal(idxCtx, "local")
	if err != nil {
		// 索引失敗不把 vault 退回（檔案已搬到新位置），僅回報錯誤；使用者可稍後「重建索引」。
		return "", fmt.Errorf("切換後重建索引失敗：%w", err)
	}
	_, rebuildErr := vault.RebuildIndex()
	release()
	if rebuildErr != nil {
		return "", fmt.Errorf("切換後重建索引失敗：%w", rebuildErr)
	}
	return target, nil
}

// moveVaultContents 把整個舊 vault 的內容搬到新 vault（整包搬），並更新 DB 中所有 LocalPath。
//
// 會搬：本機筆記、repos/（所有 Git 副本）等所有項目；目標已存在的同名項目則略過（不覆寫）。
// 逐一項目回報進度（done/total），完成後把所有以舊 vault 為前綴的路徑改成新 vault。
func (m *WorkspaceManager) moveVaultContents(ctx context.Context, oldVault, newVault string, progress moveProgressFunc) error {
	if samePath(oldVault, newVault) {
		return nil
	}
	if !dirExists(oldVault) {
		return nil
	}
	if err := os.MkdirAll(newVault, 0o755); err != nil {
		return fmt.Errorf("建立新 vault 失敗：%w", err)
	}
	entries, err := os.ReadDir(oldVault)
	if err != nil {
		return fmt.Errorf("讀取舊 vault 失敗：%w", err)
	}
	// 排除新 vault 若位於舊 vault 之內（避免自我搬移）。
	var items []os.DirEntry
	for _, e := range entries {
		child := filepath.Join(oldVault, e.Name())
		if samePath(child, newVault) || strings.HasPrefix(filepath.Clean(newVault), filepath.Clean(child)+string(filepath.Separator)) {
			continue
		}
		items = append(items, e)
	}

	total := len(items)
	if progress != nil {
		progress(0, total, "")
	}
	for i, e := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		src := filepath.Join(oldVault, e.Name())
		dst := filepath.Join(newVault, e.Name())
		if _, statErr := os.Stat(dst); statErr == nil {
			slog.Warn("vault 搬移目標已存在，略過", "dst", dst)
		} else if err := moveDir(src, dst); err != nil {
			return fmt.Errorf("搬移 %s 失敗：%w", e.Name(), err)
		}
		if progress != nil {
			progress(i+1, total, e.Name())
		}
	}
	// 更新 DB：所有以舊 vault 為前綴的路徑 → 新 vault。
	m.repointPathsUnder(oldVault, newVault)
	return nil
}

// repointPathsUnder 把 DB 中所有 LocalPath 以 oldRoot 為前綴者改成 newRoot 為前綴。
func (m *WorkspaceManager) repointPathsUnder(oldRoot, newRoot string) {
	if m.appDB == nil {
		return
	}
	wss, err := m.appDB.ListAllWorkspaces()
	if err != nil {
		return
	}
	oldClean := filepath.Clean(oldRoot)
	for _, ws := range wss {
		cur := filepath.Clean(ws.LocalPath)
		if !pathHasPrefix(cur, oldClean) {
			continue
		}
		rel, relErr := filepath.Rel(oldClean, cur)
		if relErr != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		newPath := filepath.Join(newRoot, rel)
		_ = m.appDB.UpdateWorkspaceLocalPath(ws.ID, newPath)
	}
}

// pathHasPrefix 回報 p 是否以 prefix 為路徑前綴（分大小寫不敏感於 Windows 的概略實作）。
func pathHasPrefix(p, prefix string) bool {
	if sameLocalPath(p, prefix) {
		return true
	}
	if len(p) <= len(prefix) {
		return false
	}
	return strings.EqualFold(p[:len(prefix)], prefix) && (p[len(prefix)] == filepath.Separator)
}

// moveReposToVault 把舊 vault 底下的 repos/ 搬到新 vault 底下（切換本機筆記庫時）。
// 逐個 connection/workspace 搬移並推送進度；成功搬移的 workspace 會更新 DB 的 LocalPath。
// 回傳錯誤時呼叫端負責還原舊鋪。
func (m *WorkspaceManager) moveReposToVault(ctx context.Context, oldVault, newVault string, progress moveProgressFunc) error {
	_, err := m.migrateReposDir(ctx, filepath.Join(oldVault, "repos"), filepath.Join(newVault, "repos"), progress)
	return err
}

// MigrateLegacyRepos 把舊位置（RootDir/local/repos，Git 副本改放 vault 之前的結構）底下的
// clone 副本搬到目前本機筆記庫的 ReposRoot，並更新各 workspace 的 LocalPath。
// 供設定頁「一鍵遷移舊副本」使用；回傳搬移的副本數。
func (m *WorkspaceManager) MigrateLegacyRepos(ctx context.Context) (int, error) {
	if !m.Standalone() {
		return 0, ErrLocalVaultNotStandalone
	}
	legacyRepos := filepath.Join(m.cfg.Workspace.RootDir, "local", "repos")
	target := m.ReposRoot()
	if samePath(legacyRepos, target) {
		return 0, nil
	}
	return m.migrateReposDir(ctx, legacyRepos, target, nil)
}

// migrateReposDir 把 srcRepos（<conn>/<slug>）底下的副本搬到 dstRepos，逐個推送進度並更新 DB。
// 來源不存在時視為無事可做。progress 可為 nil；每搬完一項會回報 (done, total, current)。
func (m *WorkspaceManager) migrateReposDir(ctx context.Context, oldRepos, newRepos string, progress moveProgressFunc) (int, error) {
	if samePath(oldRepos, newRepos) {
		return 0, nil
	}
	if !dirExists(oldRepos) {
		return 0, nil
	}
	if err := os.MkdirAll(newRepos, 0o755); err != nil {
		return 0, fmt.Errorf("建立新 repos 目錄失敗：%w", err)
	}

	// 收集要搬的副本：<conn>/<slug>。單機只有 local 用戶。
	type moveItem struct {
		rel    string
		absSrc string
	}
	var items []moveItem
	conns, err := os.ReadDir(oldRepos)
	if err != nil {
		return 0, fmt.Errorf("讀取舊 repos 失敗：%w", err)
	}
	for _, c := range conns {
		if !c.IsDir() || strings.HasPrefix(c.Name(), ".") {
			continue
		}
		connDir := filepath.Join(oldRepos, c.Name())
		entries, eErr := os.ReadDir(connDir)
		if eErr != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasSuffix(e.Name(), gitops.PartialSuffix) {
				continue
			}
			items = append(items, moveItem{
				rel:    filepath.Join(c.Name(), e.Name()),
				absSrc: filepath.Join(connDir, e.Name()),
			})
		}
	}

	total := len(items)
	moved := 0
	m.publishVaultMove(SSEEventVaultMoveProgress, map[string]any{"done": 0, "total": total, "current": ""})
	if progress != nil {
		progress(0, total, "")
	}
	for i, it := range items {
		if err := ctx.Err(); err != nil {
			return moved, err
		}
		dst := filepath.Join(newRepos, it.rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return moved, fmt.Errorf("建立目標目錄失敗：%w", err)
		}
		if dirExists(dst) {
			// 目標已存在：略過（避免覆寫），但若 DB 仍指舊路徑則修正為目標。
			slog.Warn("repos 搬移目標已存在，略過", "dst", dst)
			m.repointWorkspace(it.absSrc, dst)
		} else if err := moveDir(it.absSrc, dst); err != nil {
			return moved, fmt.Errorf("搬移 %s 失敗：%w", it.rel, err)
		} else {
			moved++
			m.repointWorkspace(it.absSrc, dst)
		}
		m.publishVaultMove(SSEEventVaultMoveProgress, map[string]any{
			"done": i + 1, "total": total, "current": it.rel,
		})
		if progress != nil {
			progress(i+1, total, it.rel)
		}
	}
	// 舊 repos 目錄若空則移除（殘留父層 connection 目錄一併清）。
	_ = os.RemoveAll(oldRepos)
	m.publishVaultMove(SSEEventVaultMoveDone, map[string]any{"done": total, "total": total})
	return moved, nil
}

// repointWorkspace 把 LocalPath == oldPath 的 workspace 更新為 newPath。
func (m *WorkspaceManager) repointWorkspace(oldPath, newPath string) {
	if m.appDB == nil {
		return
	}
	if wss, err := m.appDB.ListWorkspacesByUserID("local"); err == nil {
		for _, ws := range wss {
			if samePath(ws.LocalPath, oldPath) {
				_ = m.appDB.UpdateWorkspaceLocalPath(ws.ID, newPath)
			}
		}
	}
}

// moveDir 搬移目錄：同磁碟用 rename（快），跨磁碟時退回複製後刪除。
func moveDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyDirRecursive(src, dst); err != nil {
		_ = os.RemoveAll(dst)
		return err
	}
	return os.RemoveAll(src)
}

func copyDirRecursive(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, rErr := filepath.Rel(src, path)
		if rErr != nil {
			return rErr
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		data, rdErr := os.ReadFile(path)
		if rdErr != nil {
			return rdErr
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

// publishVaultMove 推送切換 vault 時的搬移進度（單機固定 user=local）。
func (m *WorkspaceManager) publishVaultMove(eventType string, data map[string]any) {
	if m.ssePublish == nil {
		return
	}
	m.ssePublish("local", model.SSEMessage{Type: eventType, Data: data})
}

func (m *WorkspaceManager) currentLocalEntry() *loadedWorkspace {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries["local"]
}

// detachLocalVaultAndWait 卸載 local 筆記庫；若仍有請求在使用它，最多等待 timeout。
func (m *WorkspaceManager) detachLocalVaultAndWait(timeout time.Duration) bool {
	m.mu.Lock()
	entry, ok := m.entries["local"]
	if !ok {
		m.mu.Unlock()
		return true
	}
	delete(m.entries, "local")
	entry.evicted = true
	stopWatch := entry.watcherCancel
	entry.watcherCancel = nil
	var toClose *ftsindex.Store
	if entry.activeOps == 0 && entry.store != nil {
		toClose = entry.store
		entry.store = nil
	}
	m.mu.Unlock()

	if stopWatch != nil {
		stopWatch()
	}
	if toClose != nil {
		_ = toClose.Close()
	}

	deadline := time.Now().Add(timeout)
	for {
		m.mu.Lock()
		idle := entry.activeOps == 0
		m.mu.Unlock()
		if idle {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// Start 執行舊版共用工作目錄安全遷移、初始化 Local 模式（若啟用/存在）並啟動閒置工作區記憶體回收排程。
func (m *WorkspaceManager) Start(ctx context.Context) error {
	// 啟動時（尚無任何 clone 任務）清理先前中斷遺留的 *.partial 暫存目錄
	if n := m.CleanupStalePartials(); n > 0 {
		slog.Info("cleaned stale partial clone directories", "count", n)
	}
	if m.appDB != nil {
		// 舊路徑遷移失敗（例如跨磁碟、目錄被占用）不應讓整個服務起不來：保留原位與舊 DB
		// LocalPath，工作副本仍可離線使用；使用者可改用設定頁的「一鍵遷移舊副本」重試。
		if err := m.MigrateLegacyWorkspaces(); err != nil {
			slog.Warn("migrate legacy workspaces failed (continuing)", "err", err)
		}
	}

	if err := m.bootstrapLocalNotebook(); err != nil {
		slog.Warn("bootstrap local notebook record failed (continuing)", "err", err)
	}

	vaultPath := m.LocalVaultPath()
	// 桌面單機版：同一 "local" 身分若已有作用中的工作區（Git 副本或本機副本），筆記要來自該
	// 工作區。不可預熱舊版本機筆記庫，否則會被快取成 entries["local"]，重啟後第一個請求就會
	// 拿到空清單（需手動切換筆記庫才會改載入真正的工作區）。
	if m.hasActiveWorkspaceRow("local") {
		// 跳過舊版本機筆記庫初始化
	} else if !m.cfg.HasOAuthProviders() || (m.cfg.Auth.IsPasswordLoginEnabled() && dirExists(vaultPath)) {
		if _, err := os.Stat(vaultPath); err != nil {
			if !m.cfg.HasOAuthProviders() {
				return fmt.Errorf("vault path not accessible (%s): %w", vaultPath, err)
			}
		} else {
			if err := m.initLocalWorkspace(ctx); err != nil {
				return err
			}
		}
	}

	idleTTL := time.Duration(m.cfg.Workspace.IdleTTLMinutes) * time.Minute
	if idleTTL <= 0 {
		idleTTL = 30 * time.Minute
	}
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.stopCh:
				return
			case <-ticker.C:
				m.ReapIdle(idleTTL)
			}
		}
	}()
	return nil
}

// MigrateLegacyWorkspaces 將舊版單一共用目錄 (data/users/<uid>/repo) 與 index.db 安全遷移至每工作區專屬路徑。
// 此流程會先備份資料庫與舊工作區副本，再以 os.Rename 搬遷（不刪除任何既有資料），且具冪等性可重複執行。
func (m *WorkspaceManager) MigrateLegacyWorkspaces() error {
	if m.appDB == nil {
		return nil
	}
	allWS, err := m.appDB.ListAllWorkspaces()
	if err != nil {
		return err
	}
	if len(allWS) == 0 {
		return nil
	}

	stamp := time.Now().Format("20060102-150405")
	backedUpDB := false
	ensureDBBackup := func() error {
		if backedUpDB || m.appDB.Path() == "" || m.appDB.Path() == ":memory:" {
			return nil
		}
		bakPath := fmt.Sprintf("%s.bak-migrate-%s", m.appDB.Path(), stamp)
		if _, statErr := os.Stat(bakPath); statErr == nil {
			bakPath = fmt.Sprintf("%s.bak-migrate-%s-%d", m.appDB.Path(), stamp, time.Now().UnixNano())
		}
		if err := m.appDB.BackupTo(bakPath); err != nil {
			return fmt.Errorf("backup app.db before migration: %w", err)
		}
		slog.Info("created pre-migration app.db backup", "path", bakPath)
		backedUpDB = true
		return nil
	}

	for _, ws := range allWS {
		// 本機副本（未連結 Git）不屬於 repos/ 結構，不搬進 WorkspaceRepoDir。
		if IsLocalOnlyWorkspace(ws) {
			continue
		}
		targetDir, err := m.WorkspaceRepoDir(ws.UserID, ws.ConnectionID, ws.RepoFullName)
		if err != nil {
			slog.Warn("skip migrating workspace with invalid identifiers", "wsID", ws.ID, "err", err)
			continue
		}

		curClean := filepath.Clean(ws.LocalPath)
		targetClean := filepath.Clean(targetDir)

		if !sameLocalPath(curClean, targetClean) {
			curExists := dirExists(curClean)
			targetExists := dirExists(targetClean)

			switch {
			case curExists && !targetExists:
				if err := ensureDBBackup(); err != nil {
					return err
				}
				m.evictUser(ws.UserID)

				backupDir := filepath.Join(m.cfg.Workspace.RootDir, ".legacy-backup-"+stamp, ws.UserID, ws.ID)
				if err := copyDirPreserve(curClean, backupDir); err != nil {
					return fmt.Errorf("backup legacy workspace dir %s: %w", curClean, err)
				}
				if err := os.MkdirAll(filepath.Dir(targetClean), 0o755); err != nil {
					return err
				}
				// 跨磁碟（例如 C: → D:）rename 會失敗；moveDir 會退回 copy+remove。
				if err := moveDir(curClean, targetClean); err != nil {
					return fmt.Errorf("move legacy workspace dir %s -> %s: %w", curClean, targetClean, err)
				}
				if err := m.appDB.UpdateWorkspaceLocalPath(ws.ID, targetClean); err != nil {
					return fmt.Errorf("update workspace local_path %s: %w", ws.ID, err)
				}
				slog.Info("migrated legacy workspace directory", "wsID", ws.ID, "repo", ws.RepoFullName, "from", curClean, "to", targetClean, "backup", backupDir)

			case !curExists && targetExists:
				// 上次可能已搬移目錄但尚未更新資料庫，冪等補齊 local_path
				if err := ensureDBBackup(); err != nil {
					return err
				}
				if err := m.appDB.UpdateWorkspaceLocalPath(ws.ID, targetClean); err != nil {
					return fmt.Errorf("sync migrated workspace local_path %s: %w", ws.ID, err)
				}
				slog.Info("synced migrated workspace local_path", "wsID", ws.ID, "to", targetClean)

			case curExists && targetExists:
				// 兩者並存時絕不刪除任何一方，僅在目標目錄已為相符 Git repo 時記錄警示並保持安全
				slog.Warn("both legacy and target workspace directories exist; leaving both intact", "wsID", ws.ID, "legacy", curClean, "target", targetClean)
			}
		}

		// 若為該用戶目前啟用工作區，安全搬遷舊版單一 index.db -> index-<workspace_id>.db
		activeWS, activeErr := m.appDB.GetWorkspaceByUserID(ws.UserID)
		if activeErr == nil && activeWS.ID == ws.ID {
			legacyIdx := filepath.Join(m.cfg.Workspace.RootDir, ws.UserID, "index.db")
			targetIdx, idxErr := m.workspaceIndexDBPath(ws.UserID, ws.ID)
			if idxErr == nil && fileExists(legacyIdx) && !fileExists(targetIdx) {
				if err := ensureDBBackup(); err != nil {
					return err
				}
				m.evictUser(ws.UserID)
				backupIdx := filepath.Join(m.cfg.Workspace.RootDir, ".legacy-backup-"+stamp, ws.UserID, "index.db")
				_ = copySQLiteWithSidecars(legacyIdx, backupIdx)
				if err := renameSQLiteWithSidecars(legacyIdx, targetIdx); err != nil {
					slog.Warn("failed to rename legacy index.db; will rebuild per-workspace index on demand", "wsID", ws.ID, "err", err)
				} else {
					slog.Info("migrated legacy workspace index", "wsID", ws.ID, "to", targetIdx)
				}
			}
		}
	}
	return nil
}

func (m *WorkspaceManager) initLocalWorkspace(ctx context.Context) error {
	return m.initLocalWorkspaceWith(ctx, false)
}

// initLocalWorkspaceWith 掛載本機筆記庫；forceRebuild=true 時無條件全量重建索引
// （切換筆記庫資料夾後，舊索引記錄的是另一個 vault 的檔案，增量同步沒有意義）。
func (m *WorkspaceManager) initLocalWorkspaceWith(ctx context.Context, forceRebuild bool) error {
	m.mu.Lock()
	if _, ok := m.entries["local"]; ok {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	rootPath := m.LocalVaultPath()
	store, err := ftsindex.Open(m.cfg.Index.DBPath)
	if err != nil {
		return fmt.Errorf("open local fts5 index: %w", err)
	}
	vault := NewVaultServiceWithOptions(VaultOptions{
		RootPath:            rootPath,
		VaultName:           filepath.Base(rootPath),
		Mode:                "local",
		IgnoreDirs:          m.localIgnoreDirs(),
		AuthEnabled:         m.cfg.Auth.Enabled,
		PrivateZoneEnabled:  m.cfg.PrivateZone.Enabled,
		PrivateFolderPrefix: m.cfg.PrivateZone.FolderPrefix,
	}, store, func(eventType, relPath string) {
		if m.sseBroadcast != nil {
			m.sseBroadcast("local", eventType, relPath)
		}
	})

	startIdx := time.Now()
	// 既有索引走增量 Sync（並在 Open 時已 TRUNCATE 膨脹的 WAL）；空庫、切換 vault、或 schema 需回填時全量重建
	var count int
	var errIdx error
	if forceRebuild || store.NeedsFullRebuild() {
		count, errIdx = vault.RebuildIndex()
	} else if n, cErr := store.CountMeta(); cErr == nil && n > 0 {
		count, errIdx = vault.SyncIndex()
	} else {
		count, errIdx = vault.RebuildIndex()
	}
	if errIdx != nil {
		_ = store.Close()
		return fmt.Errorf("initial local vault index: %w", errIdx)
	}
	slog.Info("local vault indexed successfully", "notes", count, "vault", rootPath, "elapsed", time.Since(startIdx))

	var watcher *fswatcher.Watcher
	var watcherCancel context.CancelFunc
	if ctx != nil {
		// watcher 綁在 manager 的生命週期（而非單次 HTTP 請求）上，才能持續即時同步；
		// 切換工作區時由 evictUser 取消。
		watchCtx := ctx
		if m.baseCtx != nil {
			watchCtx, watcherCancel = context.WithCancel(m.baseCtx)
		}
		// 單機模式 repos/ 內含所有 Git 副本（可能上萬檔），watcher 必須排除它，否則建立遞迴監看會極慢／卡住。
		w, err := fswatcher.New(rootPath, m.localIgnoreDirs(), 300*time.Millisecond, vault.HandleFSChange)
		if err != nil {
			slog.Warn("fsnotify watcher unavailable, falling back to manual rebuild only", "err", err)
			if watcherCancel != nil {
				watcherCancel()
				watcherCancel = nil
			}
		} else {
			vault.SetDirWatcher(w)
			w.Start(watchCtx)
			watcher = w
			slog.Info("fsnotify realtime watcher active", "vault", rootPath)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.entries["local"]; exists {
		_ = store.Close()
		if watcherCancel != nil {
			watcherCancel()
		}
		return nil
	}
	m.entries["local"] = &loadedWorkspace{
		userID:        "local",
		workspaceID:   "local",
		mode:          "local",
		localPath:     rootPath,
		store:         store,
		vault:         vault,
		watcher:       watcher,
		watcherCancel: watcherCancel,
		lastUsed:      time.Now(),
	}
	return nil
}

// AcquireVault 取得對應使用者（local 或 oauth userID）目前啟用工作區的 VaultService，使用完畢必須呼叫回傳的 release()。
func (m *WorkspaceManager) AcquireVault(ctx context.Context, userID string) (*VaultService, string, func(), error) {
	vault, wsID, release, _, err := m.acquireVaultInternal(ctx, userID)
	return vault, wsID, release, err
}

// AcquireVaultByWorkspaceID 依指定 workspace 開啟 Vault（供分享讀取；可與擁有者目前啟用庫不同）。
// 若該用戶快取中已是同一 workspace 則重用；否則開啟短暫 vault（不覆寫使用者快取）。
func (m *WorkspaceManager) AcquireVaultByWorkspaceID(ctx context.Context, workspaceID string) (*VaultService, appdb.Workspace, func(), error) {
	_ = ctx
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" || workspaceID == "local" {
		vault, _, release, err := m.AcquireVault(ctx, "local")
		if err != nil {
			return nil, appdb.Workspace{}, func() {}, err
		}
		return vault, appdb.Workspace{ID: "local", UserID: "local", LocalPath: vault.RootPath()}, release, nil
	}
	if m.appDB == nil {
		return nil, appdb.Workspace{}, func() {}, ErrWorkspaceNotSelected
	}
	ws, err := m.appDB.GetWorkspaceByID(workspaceID)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return nil, appdb.Workspace{}, func() {}, ErrWorkspaceMissing
		}
		return nil, appdb.Workspace{}, func() {}, err
	}
	if !m.allowedWorkspaceRoot(ws.LocalPath) {
		return nil, appdb.Workspace{}, func() {}, ErrInvalidRelPath
	}
	if !dirExists(ws.LocalPath) {
		return nil, appdb.Workspace{}, func() {}, ErrWorkspaceMissing
	}

	m.mu.Lock()
	if entry, ok := m.entries[ws.UserID]; ok && entry.workspaceID == ws.ID {
		entry.activeOps++
		entry.lastUsed = time.Now()
		v := entry.vault
		m.mu.Unlock()
		return v, ws, m.makeReleaser(ws.UserID, entry), nil
	}
	m.mu.Unlock()

	indexDBPath, err := m.workspaceIndexDBPath(ws.UserID, ws.ID)
	if err != nil {
		return nil, appdb.Workspace{}, func() {}, err
	}
	store, err := ftsindex.Open(indexDBPath)
	if err != nil {
		return nil, appdb.Workspace{}, func() {}, fmt.Errorf("open share workspace fts5 index: %w", err)
	}
	vault := NewVaultServiceWithOptions(VaultOptions{
		RootPath:            ws.LocalPath,
		VaultName:           ws.RepoFullName,
		Mode:                "git",
		IgnoreDirs:          m.cfg.Vault.IgnoreDirs,
		AuthEnabled:         m.cfg.Auth.Enabled,
		PrivateZoneEnabled:  m.cfg.PrivateZone.Enabled,
		PrivateFolderPrefix: m.cfg.PrivateZone.FolderPrefix,
	}, store, nil)

	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = store.Close()
		})
	}
	return vault, ws, release, nil
}

// errMountedWorkspaceChanged 表示準備掛載期間 entries[userID] 已被另一個工作區佔據；
// 呼叫端應重讀 DB 目前的作用中工作區後重試。
var errMountedWorkspaceChanged = errors.New("mounted workspace changed")

func (m *WorkspaceManager) acquireVaultInternal(ctx context.Context, userID string) (*VaultService, string, func(), bool, error) {
	if userID == "" {
		userID = "local"
	}
	// 併發切換（例如兩個請求先後切到不同副本）時，mountWorkspaceVault 會發現快取被
	// 另一個工作區佔據而回傳 errMountedWorkspaceChanged；重讀 DB 重試即可。
	for attempt := 0; attempt < 3; attempt++ {
		vault, wsID, release, rebuilt, err := m.acquireVaultOnce(ctx, userID)
		if !errors.Is(err, errMountedWorkspaceChanged) {
			return vault, wsID, release, rebuilt, err
		}
	}
	return nil, "", func() {}, false, fmt.Errorf("%w: 工作區在掛載期間不斷被切換", ErrWorkspaceBusy)
}

func (m *WorkspaceManager) acquireVaultOnce(ctx context.Context, userID string) (*VaultService, string, func(), bool, error) {
	// 先看 DB 目前的作用中工作區（單機模式的 "local" 可能在本機副本與 Git 副本間切換）。
	var activeRow *appdb.Workspace
	if m.appDB != nil {
		if ws, err := m.appDB.GetWorkspaceByUserID(userID); err == nil {
			activeRow = &ws
		}
	}

	m.mu.Lock()
	if entry, ok := m.entries[userID]; ok {
		stale := false
		if activeRow != nil {
			stale = entry.workspaceID != activeRow.ID
		} else if userID == "local" && entry.workspaceID != "local" {
			// active workspace 被清除：不可繼續回傳舊的工作區快取。
			stale = true
		}
		if !stale {
			entry.activeOps++
			entry.lastUsed = time.Now()
			v := entry.vault
			wsID := entry.workspaceID
			m.mu.Unlock()
			return v, wsID, m.makeReleaser(userID, entry), false, nil
		}
	}
	m.mu.Unlock()

	if activeRow != nil {
		if activeRow.LocalPath == "" || !m.allowedWorkspaceRoot(activeRow.LocalPath) {
			return nil, "", func() {}, false, ErrInvalidRelPath
		}
		if !dirExists(activeRow.LocalPath) {
			return nil, "", func() {}, false, ErrWorkspaceMissing
		}
		// 舊版 entries["local"]（筆記庫根目錄）快取可能是別的工作區，切換前先卸載並等請求結束。
		m.mu.Lock()
		entry, ok := m.entries[userID]
		legacyLocal := ok && entry.workspaceID == "local" && entry.mode == "local"
		m.mu.Unlock()
		if legacyLocal {
			_ = m.detachLocalVaultAndWait(5 * time.Second)
		} else {
			m.evictUser(userID)
		}
		return m.mountWorkspaceVault(ctx, userID, *activeRow)
	}

	if userID == "local" {
		// 尚未建立任何工作區紀錄（升級前的舊資料，或 appDB 不可用的本機模式）：
		// 維持舊行為直接使用筆記庫根目錄。
		if err := m.initLocalWorkspace(ctx); err != nil {
			return nil, "", func() {}, false, err
		}
		m.mu.Lock()
		entry, ok := m.entries["local"]
		if !ok {
			m.mu.Unlock()
			return nil, "", func() {}, false, errors.New("local workspace unavailable")
		}
		entry.activeOps++
		entry.lastUsed = time.Now()
		v := entry.vault
		m.mu.Unlock()
		return v, "local", m.makeReleaser("local", entry), false, nil
	}
	return nil, "", func() {}, false, ErrWorkspaceNotSelected
}

// mountWorkspaceVault 依工作區紀錄掛載 vault 與專屬索引：
// - 本機副本（connection_id 為空）：local 模式、忽略 repos/locals、附 fsnotify watcher；
// - Git 副本：git 模式、獨立索引、配額檢查。
func (m *WorkspaceManager) mountWorkspaceVault(ctx context.Context, userID string, ws appdb.Workspace) (*VaultService, string, func(), bool, error) {
	localOnly := IsLocalOnlyWorkspace(ws)
	indexDBPath, err := m.workspaceIndexDBPath(userID, ws.ID)
	if err != nil {
		return nil, "", func() {}, false, err
	}
	statInfo, indexStatErr := os.Stat(indexDBPath)
	isNewIndex := os.IsNotExist(indexStatErr)

	store, err := ftsindex.Open(indexDBPath)
	if err != nil {
		return nil, "", func() {}, false, fmt.Errorf("open user workspace fts5 index: %w", err)
	}

	mode := "git"
	ignoreDirs := m.cfg.Vault.IgnoreDirs
	vaultOpts := VaultOptions{
		RootPath:            ws.LocalPath,
		VaultName:           ws.RepoFullName,
		AuthEnabled:         m.cfg.Auth.Enabled,
		PrivateZoneEnabled:  m.cfg.PrivateZone.Enabled,
		PrivateFolderPrefix: m.cfg.PrivateZone.FolderPrefix,
	}
	if localOnly {
		mode = "local"
		ignoreDirs = m.localIgnoreDirs()
	} else {
		vaultOpts.QuotaCheck = m.makeQuotaChecker(userID)
	}
	vaultOpts.Mode = mode
	vaultOpts.IgnoreDirs = ignoreDirs

	vault := NewVaultServiceWithOptions(vaultOpts, store, func(eventType, relPath string) {
		if m.sseBroadcast != nil {
			m.sseBroadcast(userID, eventType, relPath)
		}
	})

	rebuiltNow := false
	if isNewIndex || store.NeedsFullRebuild() {
		if _, err := vault.RebuildIndex(); err != nil {
			_ = store.Close()
			return nil, "", func() {}, false, err
		}
		rebuiltNow = true
	} else if localOnly {
		// 本機副本沒有 git 操作可觸發同步：開啟時增量同步一次。
		if n, countErr := store.CountMeta(); countErr == nil && n > 0 {
			if _, err := vault.SyncIndex(); err != nil {
				_ = store.Close()
				return nil, "", func() {}, false, err
			}
		} else if _, err := vault.RebuildIndex(); err != nil {
			_ = store.Close()
			return nil, "", func() {}, false, err
		} else {
			rebuiltNow = true
		}
	} else if indexStatErr == nil {
		vault.SetLastIndexedAt(statInfo.ModTime())
	}

	var watcher *fswatcher.Watcher
	var watcherCancel context.CancelFunc
	if localOnly && m.baseCtx != nil {
		// watcher 的生命週期必須綁在 manager 的 baseCtx，不可用 HTTP request ctx
		// （請求結束就會被取消，且之後沒有 cancel 可停掉它）。
		watchCtx, cancel := context.WithCancel(m.baseCtx)
		w, err := fswatcher.New(ws.LocalPath, ignoreDirs, 300*time.Millisecond, vault.HandleFSChange)
		if err != nil {
			slog.Warn("fsnotify watcher unavailable, falling back to manual rebuild only", "err", err)
			cancel()
		} else {
			vault.SetDirWatcher(w)
			w.Start(watchCtx)
			watcher = w
			watcherCancel = cancel
			slog.Info("fsnotify realtime watcher active", "vault", ws.LocalPath)
		}
	}

	m.mu.Lock()
	if existing, ok := m.entries[userID]; ok {
		if existing.workspaceID != ws.ID {
			// 快取已被另一個工作區佔據（併發切換）：丟棄本次建置好的資源，讓上層重讀 DB 重試。
			m.mu.Unlock()
			_ = store.Close()
			if watcherCancel != nil {
				watcherCancel()
			}
			return nil, "", func() {}, false, errMountedWorkspaceChanged
		}
		existing.activeOps++
		existing.lastUsed = time.Now()
		v := existing.vault
		wsID := existing.workspaceID
		m.mu.Unlock()
		_ = store.Close()
		if watcherCancel != nil {
			watcherCancel()
		}
		return v, wsID, m.makeReleaser(userID, existing), false, nil
	}
	entry := &loadedWorkspace{
		userID:        userID,
		workspaceID:   ws.ID,
		mode:          mode,
		localPath:     ws.LocalPath,
		store:         store,
		vault:         vault,
		watcher:       watcher,
		watcherCancel: watcherCancel,
		lastUsed:      time.Now(),
		activeOps:     1,
	}
	m.entries[userID] = entry
	m.mu.Unlock()
	return vault, ws.ID, m.makeReleaser(userID, entry), rebuiltNow, nil
}

func (m *WorkspaceManager) makeReleaser(userID string, entry *loadedWorkspace) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			var toClose *ftsindex.Store
			m.mu.Lock()
			if cur, ok := m.entries[userID]; ok && cur == entry && cur.activeOps > 0 {
				cur.activeOps--
				cur.lastUsed = time.Now()
			} else if entry.activeOps > 0 {
				entry.activeOps--
			}
			if entry.activeOps == 0 && entry.evicted && entry.store != nil {
				toClose = entry.store
				entry.store = nil
			}
			m.mu.Unlock()
			if toClose != nil {
				_ = toClose.Close()
			}
		})
	}
}

// ReapIdle 回收閒置之 Git 工作區記憶體與 SQLite 句柄，絕不刪除磁碟中的工作副本。
func (m *WorkspaceManager) ReapIdle(idleTTL time.Duration) int {
	m.mu.Lock()
	var toClose []*loadedWorkspace
	now := time.Now()
	for uid, entry := range m.entries {
		if entry.mode == "local" {
			continue
		}
		if entry.activeOps == 0 && now.Sub(entry.lastUsed) >= idleTTL {
			delete(m.entries, uid)
			entry.evicted = true
			toClose = append(toClose, entry)
		}
	}
	m.mu.Unlock()

	for _, e := range toClose {
		if e.store != nil {
			_ = e.store.Close()
			e.store = nil
		}
	}
	return len(toClose)
}

func (m *WorkspaceManager) evictUser(userID string) {
	m.mu.Lock()
	entry, ok := m.entries[userID]
	var toClose *ftsindex.Store
	var stopWatch context.CancelFunc
	if ok {
		delete(m.entries, userID)
		entry.evicted = true
		stopWatch = entry.watcherCancel
		entry.watcherCancel = nil
		if entry.activeOps == 0 && entry.store != nil {
			toClose = entry.store
			entry.store = nil
		}
	}
	m.mu.Unlock()
	if stopWatch != nil {
		stopWatch()
	}
	if toClose != nil {
		_ = toClose.Close()
	}
}

func (m *WorkspaceManager) Close() {
	m.closeOnce.Do(func() {
		close(m.stopCh)
	})
	// 取消進行中的 clone 任務並等待其清理 .partial
	m.shutdownCloneJobs()
	// 取消所有背景 SyncIndex，避免關閉時 SQLite 句柄仍被佔用
	m.indexSyncMu.Lock()
	syncIDs := make([]string, 0, len(m.indexSync))
	for uid := range m.indexSync {
		syncIDs = append(syncIDs, uid)
	}
	m.indexSyncMu.Unlock()
	for _, uid := range syncIDs {
		m.stopUserIndexSync(uid)
	}
	m.mu.Lock()
	all := make([]*loadedWorkspace, 0, len(m.entries))
	var watchStops []context.CancelFunc
	for uid, e := range m.entries {
		delete(m.entries, uid)
		e.evicted = true
		if e.watcherCancel != nil {
			watchStops = append(watchStops, e.watcherCancel)
			e.watcherCancel = nil
		}
		all = append(all, e)
	}
	m.mu.Unlock()
	for _, stop := range watchStops {
		stop()
	}
	for _, e := range all {
		if e.store != nil && e.activeOps == 0 {
			_ = e.store.Close()
			e.store = nil
		}
	}
}

// stopUserIndexSync 取消並等待指定用戶的背景 SyncIndex 結束（釋放 activeOps／SQLite）。
func (m *WorkspaceManager) stopUserIndexSync(userID string) {
	m.indexSyncMu.Lock()
	cur := m.indexSync[userID]
	if cur != nil {
		delete(m.indexSync, userID)
	}
	m.indexSyncMu.Unlock()
	if cur == nil {
		return
	}
	m.indexSyncCancels.Add(1)
	cur.cancel()
	<-cur.done
}

// startUserIndexSync 啟動背景 SyncIndex；同用戶若已有進行中任務會先取消並等待。
// 不持有 Git 鎖；caller 應已釋放 vault 的「API 持有」語意，改由本 goroutine 的 release 負責。
func (m *WorkspaceManager) startUserIndexSync(userID string, vault *VaultService, release func()) {
	m.stopUserIndexSync(userID)

	ctx, cancel := context.WithCancel(m.baseCtx)
	job := &userIndexSync{
		cancel: cancel,
		done:   make(chan struct{}),
	}
	m.indexSyncMu.Lock()
	m.indexSync[userID] = job
	m.indexSyncMu.Unlock()
	m.indexSyncStarts.Add(1)

	go func() {
		defer close(job.done)
		defer release()
		defer cancel()
		if _, err := vault.SyncIndexCtx(ctx); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				slog.Info("background SyncIndex cancelled", "userID", userID, "vault", vault.RootPath())
				return
			}
			slog.Warn("background SyncIndex after workspace switch failed", "err", err, "userID", userID)
			return
		}
		// 若期間已被取代，清掉 map 中自己的條目（避免誤刪新任務）
		m.indexSyncMu.Lock()
		if m.indexSync[userID] == job {
			delete(m.indexSync, userID)
		}
		m.indexSyncMu.Unlock()
	}()
}

func (m *WorkspaceManager) WorkspaceSummary(userID string) (*model.WorkspaceSummary, error) {
	if userID == "" {
		userID = "local"
	}
	if m.appDB != nil {
		ws, err := m.appDB.GetWorkspaceByUserID(userID)
		if err == nil {
			if IsLocalOnlyWorkspace(ws) {
				return m.localWorkspaceSummary(ws), nil
			}
			summary := &model.WorkspaceSummary{
				ID:           ws.ID,
				RepoFullName: ws.RepoFullName,
				Branch:       ws.Branch,
				IsPrivate:    ws.IsPrivate,
				Visibility:   m.workspaceVisibility(userID, ws),
			}
			m.applyConnectionToSummary(userID, summary, ws.ConnectionID)
			return summary, nil
		}
		if !errors.Is(err, appdb.ErrNotFound) {
			return nil, err
		}
	}
	if userID == "local" {
		return &model.WorkspaceSummary{
			ID:           "local",
			RepoFullName: filepath.Base(m.LocalVaultPath()),
			Branch:       "local",
			IsPrivate:    true,
		}, nil
	}
	return nil, ErrWorkspaceNotSelected
}

func (m *WorkspaceManager) connectionProviderName(conn appdb.Connection) string {
	name := gitprovider.PATProviderTypes[conn.ProviderType]
	if m.authSvc != nil {
		if prov, ok := m.authSvc.ProviderForConnection(conn); ok {
			name = prov.Name()
		}
	}
	if strings.TrimSpace(name) == "" {
		name = conn.ProviderType
	}
	return name
}

// applyConnectionToSummary 把工作區所屬遠端帳號資訊填入摘要（同步頁顯示／判斷可否同步）。
func (m *WorkspaceManager) applyConnectionToSummary(userID string, summary *model.WorkspaceSummary, connectionID string) {
	if summary == nil || connectionID == "" || m.appDB == nil {
		return
	}
	conn, err := m.appDB.GetConnectionByID(userID, connectionID)
	if err != nil {
		return
	}
	summary.ConnectionID = conn.ID
	summary.ProviderType = conn.ProviderType
	summary.ProviderName = m.connectionProviderName(conn)
	summary.RemoteLogin = conn.Login
	summary.RemoteBaseURL = conn.BaseURL
	summary.RemoteLinked = strings.TrimSpace(conn.EncAccessToken) != "" || strings.TrimSpace(conn.EncRefreshToken) != ""
	summary.AccountActive = conn.IsActive
}

// ensureWorkspaceConnection 驗證同步操作使用的帳號就是該筆記庫所屬帳號，避免誤用其他帳號的 Token。
func (m *WorkspaceManager) ensureWorkspaceConnection(userID string, ws appdb.Workspace) error {
	if ws.ConnectionID == "" || m.appDB == nil {
		return nil
	}
	conn, err := m.appDB.GetConnectionByUserID(userID)
	if err != nil {
		return ErrReauthRequired
	}
	if conn.ID != ws.ConnectionID {
		return ErrWorkspaceAccountMismatch
	}
	if strings.TrimSpace(conn.EncAccessToken) == "" && strings.TrimSpace(conn.EncRefreshToken) == "" {
		return ErrReauthRequired
	}
	return nil
}

func (m *WorkspaceManager) ListRepos(ctx context.Context, userID string) ([]model.RemoteRepoInfo, error) {
	res, err := m.ListReposWithStatus(ctx, userID)
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

// listReposOpts 控制清單組裝深度。
type listReposOpts struct {
	LocalOnly bool // 跳過遠端 Provider
	MetaOnly  bool // 僅 DB／路徑元資料，不對每個庫跑 git status（Switcher 首屏）
}

// ListReposLocalOnly 僅組裝本機已 Clone 清單，不呼叫遠端 Provider。
// metaOnly=true 時跳過每庫 git status／用戶 Git 鎖，供 Switcher 瞬間出列表。
func (m *WorkspaceManager) ListReposLocalOnly(ctx context.Context, userID string, metaOnly bool) (model.WorkspaceReposResponse, error) {
	return m.listReposWithStatus(ctx, userID, listReposOpts{LocalOnly: true, MetaOnly: metaOnly})
}

// ListReposWithStatus 回傳遠端可寫儲存庫清單、本機已 Clone 工作區清單與當前啟用工作區的 Git 未同步狀態。
// 本機已 Clone 清單永遠從 DB／磁碟組裝，不依賴網路；遠端清單失敗時仍回傳成功（RemoteError 提示離線）。
func (m *WorkspaceManager) ListReposWithStatus(ctx context.Context, userID string) (model.WorkspaceReposResponse, error) {
	return m.listReposWithStatus(ctx, userID, listReposOpts{})
}

// listReposWithStatus：LocalOnly 時跳過遠端 API；MetaOnly 時本機清單不含 git status。
func (m *WorkspaceManager) listReposWithStatus(ctx context.Context, userID string, opts listReposOpts) (model.WorkspaceReposResponse, error) {
	started := time.Now()
	var resp model.WorkspaceReposResponse
	resp.Items = []model.RemoteRepoInfo{}
	resp.ClonedWorkspaces = []model.ClonedWorkspaceInfo{}

	var connID string
	var remoteRepos []gitprovider.RemoteRepo
	var remoteErr error
	var remoteMs time.Duration
	if !opts.LocalOnly {
		remoteStart := time.Now()
		if m.authSvc == nil {
			remoteErr = errors.New("auth service unavailable")
		} else {
			remoteErr = m.authSvc.WithAccessToken(ctx, userID, func(tok string, conn appdb.Connection, prov gitprovider.Provider) error {
				connID = conn.ID
				repos, listErr := prov.ListWritableRepos(ctx, tok)
				if listErr != nil {
					return listErr
				}
				remoteRepos = repos
				return nil
			})
		}
		remoteMs = time.Since(remoteStart)
		if remoteErr != nil {
			resp.RemoteError = formatRemoteListError(remoteErr)
		} else {
			for _, r := range remoteRepos {
				m.rememberVisibility(userID, connID, r.FullName, r.EffectiveVisibility())
			}
		}
	}

	// 無論遠端成敗／是否略過遠端，皆組裝本機已 Clone 清單（離線可切回）
	m.ensureLocalNotebookRowIfEnabled()
	localByRepo := m.assembleClonedWorkspaces(ctx, userID, connID, &resp, opts.MetaOnly)

	slog.Info("listReposWithStatus done",
		"userID", userID,
		"localOnly", opts.LocalOnly,
		"metaOnly", opts.MetaOnly,
		"remoteMs", remoteMs.Milliseconds(),
		"cloned", len(resp.ClonedWorkspaces),
		"totalMs", time.Since(started).Milliseconds(),
	)

	if opts.LocalOnly || remoteErr != nil {
		return resp, nil
	}

	resp.Items = make([]model.RemoteRepoInfo, 0, len(remoteRepos))
	for _, r := range remoteRepos {
		item := toRemoteRepoInfo(r)
		// internal 與 public 同級：可選用，僅顯示可見性風險提示（不再硬禁止）。
		item.VisibilityWarning = repoVisibilityWarning(r)
		if localInfo, ok := localByRepo[strings.ToLower(r.FullName)]; ok {
			item.ClonedLocally = true
			item.IsActive = localInfo.IsActive
			item.DirtyCount = localInfo.DirtyCount
			item.Ahead = localInfo.Ahead
			item.Behind = localInfo.Behind
			item.HasUnsyncedChanges = localInfo.HasUnsyncedChanges
		}
		resp.Items = append(resp.Items, item)
	}
	return resp, nil
}

// assembleClonedWorkspaces 從 DB／磁碟組裝本機已 Clone 清單，並填入 resp 的 ClonedWorkspaces／Current*。
// metaOnly=true：不取用戶 Git 鎖、不跑 IsGitRepo／Status（僅確認路徑與 .git 存在），未同步標記省略。
// 回傳以 repoFullName（小寫）為鍵的對照表，供遠端項目標註 clonedLocally。
func (m *WorkspaceManager) assembleClonedWorkspaces(ctx context.Context, userID, connID string, resp *model.WorkspaceReposResponse, metaOnly bool) map[string]model.ClonedWorkspaceInfo {
	localByRepo := make(map[string]model.ClonedWorkspaceInfo)
	if m.appDB == nil || resp == nil {
		return localByRepo
	}
	started := time.Now()
	dbStart := time.Now()
	workspaces, _ := m.appDB.ListWorkspacesByUserID(userID)
	activeWS, activeErr := m.appDB.GetWorkspaceByUserID(userID)
	dbMs := time.Since(dbStart)

	// 連線仍持有 Token 才算「已連結遠端」；中斷授權只清 Token、保留連線列與本機副本。
	linkedConn := make(map[string]bool)
	connByID := make(map[string]appdb.Connection)
	if conns, err := m.appDB.ListConnectionsByUserID(userID); err == nil {
		for _, c := range conns {
			connByID[c.ID] = c
			linkedConn[c.ID] = strings.TrimSpace(c.EncAccessToken) != "" ||
				strings.TrimSpace(c.EncRefreshToken) != ""
		}
	}

	var statusTotal time.Duration
	statusCalls := 0

	if !metaOnly {
		gLock := m.getGitLock(userID)
		gLock.Lock()
		defer gLock.Unlock()
	}

	for _, w := range workspaces {
		localOnly := IsLocalOnlyWorkspace(w)
		if !m.allowedWorkspaceRoot(w.LocalPath) || !dirExists(w.LocalPath) {
			continue
		}
		if !localOnly {
			if metaOnly {
				// 輕量路徑：只看 .git 是否存在，避免每庫 spawn git rev-parse
				if !gitMetaExists(w.LocalPath) {
					continue
				}
			} else if m.GitAvailable() && !m.git.IsGitRepo(ctx, w.LocalPath) {
				continue
			}
		}

		isActive := activeErr == nil && activeWS.ID == w.ID
		if localOnly {
			info := m.localWorkspaceInfo(w, isActive)
			if isActive {
				resp.CurrentWorkspace = m.localWorkspaceSummary(w)
			}
			resp.ClonedWorkspaces = append(resp.ClonedWorkspaces, info)
			continue
		}

		info := model.ClonedWorkspaceInfo{
			ID:           w.ID,
			RepoFullName: w.RepoFullName,
			Branch:       w.Branch,
			IsPrivate:    w.IsPrivate,
			Visibility:   m.workspaceVisibility(userID, w),
			IsActive:     isActive,
			UpdatedAt:    w.UpdatedAt,
			LocalPath:    w.LocalPath,
			RemoteLinked: linkedConn[w.ConnectionID],
		}
		if c, ok := connByID[w.ConnectionID]; ok {
			info.ConnectionID = c.ID
			info.ProviderType = c.ProviderType
			info.ProviderName = m.connectionProviderName(c)
			info.RemoteLogin = c.Login
			info.RemoteBaseURL = c.BaseURL
			info.AccountActive = c.IsActive
		}
		if !metaOnly && m.GitAvailable() {
			stStart := time.Now()
			m.assembleGitStatusCalls.Add(1)
			if st, stErr := m.git.Status(ctx, w.LocalPath, w.RepoFullName, w.IsPrivate); stErr == nil {
				info.Branch = st.Branch
				info.Dirty = st.Dirty
				info.DirtyCount = len(st.ChangedFiles)
				info.Ahead = st.Ahead
				info.Behind = st.Behind
				info.HasUnsyncedChanges = st.Dirty || st.Ahead > 0
				if isActive {
					stCopy := st
					resp.CurrentStatus = &stCopy
				}
			}
			stMs := time.Since(stStart)
			statusTotal += stMs
			statusCalls++
			slog.Debug("assembleClonedWorkspaces git status",
				"repo", w.RepoFullName,
				"ms", stMs.Milliseconds(),
			)
		}
		if isActive {
			resp.CurrentWorkspace = &model.WorkspaceSummary{
				ID:            w.ID,
				RepoFullName:  w.RepoFullName,
				Branch:        info.Branch,
				IsPrivate:     w.IsPrivate,
				Visibility:    info.Visibility,
				ConnectionID:  info.ConnectionID,
				ProviderType:  info.ProviderType,
				ProviderName:  info.ProviderName,
				RemoteLogin:   info.RemoteLogin,
				RemoteBaseURL: info.RemoteBaseURL,
				RemoteLinked:  info.RemoteLinked,
				AccountActive: info.AccountActive,
			}
		}
		resp.ClonedWorkspaces = append(resp.ClonedWorkspaces, info)
		if connID == "" || w.ConnectionID == connID {
			localByRepo[strings.ToLower(w.RepoFullName)] = info
		}
	}

	slog.Info("assembleClonedWorkspaces done",
		"userID", userID,
		"metaOnly", metaOnly,
		"dbListMs", dbMs.Milliseconds(),
		"gitStatusCalls", statusCalls,
		"gitStatusTotalMs", statusTotal.Milliseconds(),
		"cloned", len(resp.ClonedWorkspaces),
		"totalMs", time.Since(started).Milliseconds(),
	)
	return localByRepo
}

// gitMetaExists 僅檢查路徑下是否有 .git（目錄或 gitfile），不執行 git 指令。
func gitMetaExists(repoDir string) bool {
	info, err := os.Stat(filepath.Join(repoDir, ".git"))
	if err != nil {
		return false
	}
	return info.IsDir() || info.Mode().IsRegular()
}

func formatRemoteListError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ErrReauthRequired) {
		return "授權已過期，無法取得遠端清單，僅顯示伺服器上的工作副本"
	}
	if errors.Is(err, gitprovider.ErrUnauthorized) || errors.Is(err, gitprovider.ErrForbidden) {
		// 平台原文比較精確（例如 Gitea 會說缺哪個 scope），有就一起顯示。
		if detail := gitprovider.ProviderMessage(err); detail != "" {
			return "Token 權限不足，無法讀取遠端儲存庫清單：" + detail
		}
		return "Token 權限不足，無法讀取遠端儲存庫清單，請確認 Token 具備讀取儲存庫的權限"
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		return "無法連線遠端，僅顯示伺服器上的工作副本"
	}
	return "無法連線遠端，僅顯示伺服器上的工作副本（" + msg + "）"
}

func (m *WorkspaceManager) CreateRepo(ctx context.Context, userID string, req model.CreateRepoRequest) (model.RemoteRepoInfo, error) {
	var out model.RemoteRepoInfo
	err := m.authSvc.WithAccessToken(ctx, userID, func(tok string, _ appdb.Connection, prov gitprovider.Provider) error {
		created, err := prov.CreateRepo(ctx, tok, gitprovider.CreateRepoRequest{
			Name:        req.Name,
			Description: req.Description,
		})
		if err != nil {
			return err
		}
		out = toRemoteRepoInfo(*created)
		return nil
	})
	if err == nil && strings.TrimSpace(out.FullName) != "" {
		m.newRepos.Store(strings.ToLower(out.FullName), struct{}{})
	}
	return out, err
}

// finishNewRepo 讓剛建立的筆記庫完成第一次提交並推送，避免一開啟就出現未提交的 .gitignore。
func (m *WorkspaceManager) finishNewRepo(ctx context.Context, userID, repoFullName string, summary *model.WorkspaceSummary) error {
	key := strings.ToLower(strings.TrimSpace(repoFullName))
	if key == "" {
		return nil
	}
	if _, ok := m.newRepos.Load(key); !ok {
		return nil
	}
	if _, err := m.GitCommit(ctx, userID, "初始化筆記庫", true); err != nil && !errors.Is(err, gitops.ErrNothingToCommit) {
		return err
	}
	if _, err := m.GitPush(ctx, userID); err != nil {
		return err
	}
	m.newRepos.Delete(key)
	if summary != nil {
		if st, err := m.GitStatus(ctx, userID); err == nil {
			summary.Status = &st
		}
	}
	return nil
}

// SelectAndCloneWorkspace 選擇或切換 Git 筆記庫：
// - 每個 (user, connection, repo) 使用獨立目錄與獨立 FTS5 索引
// - 若本地已存在有效且 remote 相符的工作副本，直接重用，絕不重新 clone、不 reset、不 clean
// - 僅首次選擇時才 clone；clone 失敗只清理半成品目錄，絕不影響其他 workspace
func (m *WorkspaceManager) SelectAndCloneWorkspace(ctx context.Context, userID, repoFullName string) (*model.WorkspaceSummary, error) {
	return m.selectAndClone(ctx, userID, repoFullName, "", nil)
}

// ListRepoBranches 回傳遠端儲存庫可選的分支清單（預設分支排在第一位）。
// 前端在首次 clone 前呼叫，讓使用者選擇要 clone 的分支；分支選定後固定不可切換。
func (m *WorkspaceManager) ListRepoBranches(ctx context.Context, userID, repoFullName string) (*model.RepoBranchesResponse, error) {
	repoFullName = strings.TrimSpace(repoFullName)
	if err := gitprovider.ValidateRepoFullName(repoFullName); err != nil {
		return nil, err
	}
	if err := validateSafeID(userID); err != nil {
		return nil, ErrInvalidRelPath
	}
	if m.authSvc == nil {
		return nil, ErrReauthRequired
	}
	resp := &model.RepoBranchesResponse{Items: []model.RepoBranchInfo{}}
	err := m.authSvc.WithAccessToken(ctx, userID, func(tok string, _ appdb.Connection, prov gitprovider.Provider) error {
		branches, listErr := prov.ListBranches(ctx, tok, repoFullName)
		if listErr != nil {
			return listErr
		}
		for _, b := range branches {
			if b.IsDefault {
				resp.DefaultBranch = b.Name
			}
			resp.Items = append(resp.Items, model.RepoBranchInfo{Name: b.Name, IsDefault: b.IsDefault})
		}
		if resp.DefaultBranch == "" && len(resp.Items) > 0 {
			resp.DefaultBranch = resp.Items[0].Name
			resp.Items[0].IsDefault = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// 預設分支最前，其餘依名稱（不分大小寫）排序。
	sort.SliceStable(resp.Items, func(i, j int) bool {
		a, b := resp.Items[i], resp.Items[j]
		if a.IsDefault != b.IsDefault {
			return a.IsDefault
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return resp, nil
}

// findReusableLocalWorkspace 尋找本機已存在且可直接啟用的工作副本（不打遠端 API、不需 token）。
func (m *WorkspaceManager) findReusableLocalWorkspace(ctx context.Context, userID, repoFullName string) (appdb.Workspace, bool) {
	if m.appDB == nil || !m.GitAvailable() {
		return appdb.Workspace{}, false
	}
	workspaces, err := m.appDB.ListWorkspacesByUserID(userID)
	if err != nil {
		return appdb.Workspace{}, false
	}
	for _, w := range workspaces {
		if IsLocalOnlyWorkspace(w) {
			continue
		}
		if !strings.EqualFold(w.RepoFullName, repoFullName) {
			continue
		}
		if w.LocalPath == "" || !m.allowedWorkspaceRoot(w.LocalPath) || !dirExists(w.LocalPath) {
			continue
		}
		if !m.git.IsGitRepo(ctx, w.LocalPath) {
			continue
		}
		return w, true
	}
	return appdb.Workspace{}, false
}

// cloneProgressFn 回報選庫任務進度：status 為 model.CloneStatus*，percent < 0 表示不更新百分比。
type cloneProgressFn func(status, detail string, percent int)

func (m *WorkspaceManager) selectAndClone(ctx context.Context, userID, repoFullName, branch string, progress cloneProgressFn) (*model.WorkspaceSummary, error) {
	if progress == nil {
		progress = func(string, string, int) {}
	}
	progress(model.CloneStatusPreparing, "", 0)
	if !m.GitAvailable() {
		return nil, gitops.ErrGitUnavailable
	}
	if err := gitprovider.ValidateRepoFullName(repoFullName); err != nil {
		return nil, err
	}
	if err := validateSafeID(userID); err != nil {
		return nil, ErrInvalidRelPath
	}
	// branch 僅在首次 clone 時生效；本機已有副本時分支已固定，以下重用流程會忽略它。
	branch = strings.TrimSpace(branch)
	if branch != "" {
		if err := gitops.ValidateBranch(branch); err != nil {
			return nil, fmt.Errorf("%w: 分支名稱不合法", gitops.ErrInvalidGitParam)
		}
	}

	gLock := m.getGitLock(userID)
	gLock.Lock()
	gitUnlocked := false
	unlockGit := func() {
		if !gitUnlocked {
			gitUnlocked = true
			gLock.Unlock()
		}
	}
	defer unlockGit()

	var savedWS appdb.Workspace
	var reused bool
	var prevStatus *model.GitStatusResponse

	// 離線友善：若本機已有有效工作副本，直接啟用，不依賴 token／遠端 API
	if existing, ok := m.findReusableLocalWorkspace(ctx, userID, repoFullName); ok {
		progress(model.CloneStatusSwitching, "", 100)
		if curWS, curErr := m.appDB.GetWorkspaceByUserID(userID); curErr == nil && !sameLocalPath(curWS.LocalPath, existing.LocalPath) && dirExists(curWS.LocalPath) {
			if st, stErr := m.git.Status(ctx, curWS.LocalPath, curWS.RepoFullName, curWS.IsPrivate); stErr == nil {
				stCopy := st
				prevStatus = &stCopy
			}
		}
		if err := m.appDB.SetActiveWorkspace(userID, existing.ID); err != nil {
			return nil, err
		}
		ws, err := m.appDB.GetWorkspaceByID(existing.ID)
		if err != nil {
			return nil, err
		}
		savedWS = ws
		reused = true
	} else {
		if m.authSvc == nil {
			return nil, ErrReauthRequired
		}
		err := m.authSvc.WithAccessToken(ctx, userID, func(tok string, conn appdb.Connection, prov gitprovider.Provider) error {
			// 遠端 API 查詢期間不持有 Git 鎖，避免阻塞同一用戶的清單 / 狀態請求
			gLock.Unlock()
			repo, err := prov.GetRepo(ctx, tok, repoFullName)
			gLock.Lock()
			if err != nil {
				return err
			}
			if !repo.CanPush {
				return ErrRepoNoPushPerm
			}
			m.rememberVisibility(userID, conn.ID, repo.FullName, repo.EffectiveVisibility())
			// internal 與 public 同級：皆可 Clone，僅由前端提示可見性風險（不再硬禁止）。
			maxKB := int64(m.cfg.Workspace.MaxRepoSizeMB) * 1024
			if maxKB > 0 && repo.SizeKB > maxKB {
				return fmt.Errorf("%w（目前 %d MB，上限 %d MB）", ErrRepoTooLarge, repo.SizeKB/1024, m.cfg.Workspace.MaxRepoSizeMB)
			}

			expectedRepoDir, err := m.WorkspaceRepoDir(userID, conn.ID, repo.FullName)
			if err != nil {
				return err
			}
			cloneURL := prov.RewriteCloneURL(repo.CloneURL)

			// 檢查先前是否已有同 (user, connection, repo) 的本地工作副本可重用
			var targetDir string
			existingWS, dbErr := m.appDB.GetWorkspaceByRepo(userID, conn.ID, repo.FullName)
			if dbErr == nil && existingWS.LocalPath != "" && m.allowedWorkspaceRoot(existingWS.LocalPath) && dirExists(existingWS.LocalPath) {
				if m.git.IsGitRepo(ctx, existingWS.LocalPath) {
					originURL, originErr := m.git.RemoteOriginURL(ctx, existingWS.LocalPath)
					if originErr == nil && remoteMatchesRepo(originURL, repo.CloneURL, cloneURL) {
						targetDir = existingWS.LocalPath
						reused = true
					}
				}
			}

			if !reused && dirExists(expectedRepoDir) {
				if m.git.IsGitRepo(ctx, expectedRepoDir) {
					originURL, originErr := m.git.RemoteOriginURL(ctx, expectedRepoDir)
					if originErr == nil && remoteMatchesRepo(originURL, repo.CloneURL, cloneURL) {
						targetDir = expectedRepoDir
						reused = true
					} else {
						return ErrWorkspaceDirConflict
					}
				} else if entries, readErr := os.ReadDir(expectedRepoDir); readErr == nil && len(entries) > 0 {
					return ErrWorkspaceDirConflict
				}
			}

			cloneBranch := strings.TrimSpace(repo.DefaultBranch)
			if cloneBranch == "" {
				cloneBranch = "main"
			}
			if !reused && branch != "" {
				// 請求指定的分支需存在於遠端；與預設分支同名時免再列一次。
				if branch != cloneBranch {
					branches, listErr := prov.ListBranches(ctx, tok, repo.FullName)
					if listErr != nil {
						return listErr
					}
					found := false
					for _, b := range branches {
						if b.Name == branch {
							found = true
							break
						}
					}
					if !found {
						return fmt.Errorf("%w: %s", ErrBranchNotFound, branch)
					}
				}
				cloneBranch = branch
			}

			if !reused {
				select {
				case m.cloneSem <- struct{}{}:
				case <-ctx.Done():
					return ctx.Err()
				}
				defer func() { <-m.cloneSem }()

				if err := m.checkDirQuota(filepath.Join(m.cfg.Workspace.RootDir, userID), 0); err != nil {
					return err
				}
				if !m.allowedWorkspaceRoot(expectedRepoDir) {
					return ErrInvalidRelPath
				}
				// 目標若是空目錄（先前遺留），以非遞迴 os.Remove 移除，使 clone 的 rename 能順利進行；非空目錄永遠不會被刪除
				if dirExists(expectedRepoDir) {
					if rmErr := os.Remove(expectedRepoDir); rmErr != nil {
						return ErrWorkspaceDirConflict
					}
				}

				authOpts := &gitops.AuthOptions{
					Username: prov.GitAuthUsername(conn.Login),
					Token:    tok,
					CAFile:   prov.CAFile(),
				}
				progress(model.CloneStatusCloning, "", 0)

				// clone 期間釋放本用戶的 Git 鎖，避免阻塞同一用戶的清單 / 狀態查詢；
				// 同一用戶同時只會有一個 clone 任務（由任務管理器保證），且目標只寫入 .partial 暫存目錄。
				gLock.Unlock()
				cloneErr := m.git.CloneWithOptions(ctx, cloneURL, cloneBranch, expectedRepoDir, authOpts, gitops.CloneOptions{
					// SizeKB 由遠端 API 提供，用於把已下載位元組換算成百分比
					TotalBytes: repo.SizeKB * 1024,
					OnProgress: func(phase string, pct int) {
						label := clonePhaseLabel(phase)
						if overall, ok := overallClonePercent(phase, pct); ok {
							progress(model.CloneStatusCloning, label, overall)
						} else {
							progress(model.CloneStatusCloning, label, -1)
						}
					},
					// 在 .partial 內完成配額檢查與 .gitignore 補齊；失敗只會清除 .partial，不影響任何正式目錄
					BeforeCommit: func(partialDir string) error {
						if err := m.checkDirQuota(filepath.Join(m.cfg.Workspace.RootDir, userID), 0); err != nil {
							return err
						}
						if _, statErr := os.Stat(filepath.Join(partialDir, ".gitignore")); os.IsNotExist(statErr) {
							_ = gitops.EnsureGitIgnoreTrash(partialDir)
						}
						return nil
					},
				})
				gLock.Lock()
				if cloneErr != nil {
					if errors.Is(cloneErr, gitops.ErrGitAuthFailed) {
						return gitprovider.ErrUnauthorized
					}
					return cloneErr
				}
				targetDir = expectedRepoDir
			} else if st, stErr := m.git.Status(ctx, targetDir, repo.FullName, repo.Private); stErr == nil && strings.TrimSpace(st.Branch) != "" {
				// 重用本機既有副本：分支已固定，沿用實際分支，不因本次請求覆寫。
				cloneBranch = st.Branch
			}
			progress(model.CloneStatusSwitching, "", 100)

			// 若使用者正在從另一個工作區切換過來，記錄原工作區的未同步狀態供前端與 API 回應呈現
			if curWS, curErr := m.appDB.GetWorkspaceByUserID(userID); curErr == nil && !sameLocalPath(curWS.LocalPath, targetDir) && dirExists(curWS.LocalPath) {
				if st, stErr := m.git.Status(ctx, curWS.LocalPath, curWS.RepoFullName, curWS.IsPrivate); stErr == nil {
					stCopy := st
					prevStatus = &stCopy
				}
			}

			ws, err := m.appDB.UpsertWorkspace(appdb.Workspace{
				UserID:       userID,
				ConnectionID: conn.ID,
				RepoFullName: repo.FullName,
				CloneURL:     repo.CloneURL,
				Branch:       cloneBranch,
				IsPrivate:    repo.Private,
				LocalPath:    targetDir,
			})
			if err != nil {
				return err
			}
			savedWS = ws
			return nil
		})
		if err != nil {
			return nil, err
		}
	} // else：需走遠端 GetRepo / Clone

	// 先釋放用戶 Git 鎖：後續取消舊 SyncIndex／開索引／git status 不應堵住其他 Git API
	unlockGit()

	// 取消並等待上一輪背景 SyncIndex，避免同 index.db 雙開或 TRUNCATE 互卡
	m.stopUserIndexSync(userID)

	// 切換工作區：釋放舊工作區的記憶體 handle 與 SQLite 句柄（保留舊磁碟副本與舊索引檔案）
	m.evictUser(userID)

	// 載入目標工作區專屬的 FTS5 索引；重用既有副本時背景增量 Sync（不阻塞切庫回應）
	vault, _, release, rebuiltNow, vErr := m.acquireVaultInternal(ctx, userID)
	if vErr == nil {
		if !rebuiltNow {
			m.startUserIndexSync(userID, vault, release)
		} else {
			release()
		}
	}

	// git status 不持有用戶鎖過久；與背景 SyncIndex 並行即可
	var curStatus *model.GitStatusResponse
	if st, stErr := m.git.Status(ctx, savedWS.LocalPath, savedWS.RepoFullName, savedWS.IsPrivate); stErr == nil {
		stCopy := st
		curStatus = &stCopy
	}

	summary := &model.WorkspaceSummary{
		ID:             savedWS.ID,
		RepoFullName:   savedWS.RepoFullName,
		Branch:         savedWS.Branch,
		IsPrivate:      savedWS.IsPrivate,
		Visibility:     m.workspaceVisibility(userID, savedWS),
		Reused:         reused,
		Status:         curStatus,
		PreviousStatus: prevStatus,
	}
	m.applyConnectionToSummary(userID, summary, savedWS.ConnectionID)
	if err := m.finishNewRepo(ctx, userID, savedWS.RepoFullName, summary); err != nil {
		return nil, err
	}
	return summary, nil
}

func noteAssetDirPrefix(noteRel string) string {
	noteRel = strings.ReplaceAll(strings.Trim(noteRel, "/"), "\\", "/")
	sum := sha256.Sum256([]byte(noteRel))
	id := "n" + hex.EncodeToString(sum[:5])
	dir := ""
	if i := strings.LastIndex(noteRel, "/"); i >= 0 {
		dir = noteRel[:i]
	}
	if dir == "" {
		return "attachments/" + id + "/"
	}
	return dir + "/attachments/" + id + "/"
}

// GitDiscardNote 捨棄一篇筆記的未提交變更：
// - .md 本身
// - 該筆記專屬目錄 attachments/<id>/ 下所有變更
// - 筆記內（工作區＋HEAD）引用到的附件／圖片變更
func (m *WorkspaceManager) GitDiscardNote(ctx context.Context, userID, notePath string) (model.GitStatusResponse, error) {
	if !m.GitAvailable() {
		return model.GitStatusResponse{}, gitops.ErrGitUnavailable
	}
	ws, err := m.requireGitWorkspace(userID)
	if err != nil {
		return model.GitStatusResponse{}, err
	}
	rel := strings.ReplaceAll(strings.Trim(notePath, "/"), "\\", "/")
	if rel == "" || !strings.HasSuffix(strings.ToLower(rel), ".md") {
		return model.GitStatusResponse{}, gitops.ErrInvalidGitParam
	}

	gLock := m.getGitLock(userID)
	gLock.Lock()
	defer gLock.Unlock()

	st, err := m.git.Status(ctx, ws.LocalPath, ws.RepoFullName, ws.IsPrivate)
	if err != nil {
		return model.GitStatusResponse{}, err
	}
	paths, restoredFrom := collectNoteDiscardPlan(ctx, m.git, ws.LocalPath, rel, st.ChangedFiles)
	if err := m.git.DiscardPaths(ctx, ws.LocalPath, paths); err != nil {
		return model.GitStatusResponse{}, err
	}

	// 同步搜尋索引與前端：新增的未追蹤筆記被還原後檔案已刪除，若不更新索引，
	// 清單仍會從 FTS 查出已不存在的筆記（Git 工作區沒有 fsnotify watcher）。
	var upserts, deletes []string
	if vault, _, release, vErr := m.AcquireVault(ctx, userID); vErr == nil {
		for _, p := range paths {
			if !strings.EqualFold(filepath.Ext(p), ".md") || p == ".trash" || strings.HasPrefix(p, ".trash/") {
				continue
			}
			// 與掃描時一致：忽略目錄（含 attachments 等）底下的 .md 不當筆記索引
			if vault.shouldIgnoreRelPath(p) {
				continue
			}
			abs := filepath.Join(ws.LocalPath, filepath.FromSlash(p))
			if info, statErr := os.Stat(abs); statErr == nil && !info.IsDir() {
				upserts = append(upserts, p)
			} else {
				deletes = append(deletes, p)
			}
		}
		if len(upserts) > 0 || len(deletes) > 0 {
			if idxErr := vault.ApplyIncrementalIndex(upserts, deletes); idxErr != nil {
				slog.Warn("index sync after discard failed", "userID", userID, "path", rel, "err", idxErr)
			}
		}
		release()
	}
	status, err := m.git.Status(ctx, ws.LocalPath, ws.RepoFullName, ws.IsPrivate)
	if err == nil {
		status.RestoredPath = restoredFrom
		// 目標筆記還原後檔案已不存在（被還原刪除的新增筆記，或搬移後的新路徑被移除）
		// 時明確告知前端，避免前端依賴可能過期的 git status 判斷要不要清掉選取。
		if _, statErr := os.Stat(filepath.Join(ws.LocalPath, filepath.FromSlash(rel))); os.IsNotExist(statErr) {
			status.RemovedPath = rel
		}
	}
	return status, err
}

// collectNoteDiscardPaths 彙整「還原這篇筆記」要動到的相對路徑。
func collectNoteDiscardPaths(
	ctx context.Context,
	git gitops.Engine,
	repoDir, noteRel string,
	changed []model.GitChangedFile,
) []string {
	paths, _ := collectNoteDiscardPlan(ctx, git, repoDir, noteRel, changed)
	return paths
}

// noteRelDir 回傳 vault 相對路徑的目錄（根目錄為空字串）。
func noteRelDir(rel string) string {
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		return rel[:i]
	}
	return ""
}

func parseNoteIDInDir(raw []byte, dir string) string {
	if len(raw) == 0 {
		return ""
	}
	parsed, err := mdnote.ParseBytes(raw, "", dir, time.Time{})
	if err != nil || parsed == nil || !validNoteAssetID(parsed.NoteID) {
		return ""
	}
	return parsed.NoteID
}

// collectNoteDiscardPlan 彙整「還原這篇筆記」要動到的相對路徑，並回傳
// 「這篇是目前不在 HEAD 的新路徑、其實是從某個 HEAD 舊路徑搬移而來」時的舊路徑。
// 搬移後的新路徑在 Git 眼中是未追蹤、舊路徑則是已刪除；只刪新路徑會讓筆記整個消失，
// 必須一併把舊路徑從 HEAD 還原回來。
func collectNoteDiscardPlan(
	ctx context.Context,
	git gitops.Engine,
	repoDir, noteRel string,
	changed []model.GitChangedFile,
) ([]string, string) {
	seen := map[string]struct{}{}
	var out []string
	add := func(p string) {
		p = strings.ReplaceAll(strings.Trim(p, "/"), "\\", "/")
		if p == "" || strings.Contains(p, "..") {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}

	workDir := noteRelDir(noteRel)
	var workRaw []byte
	if abs := filepath.Join(repoDir, filepath.FromSlash(noteRel)); abs != "" {
		workRaw, _ = os.ReadFile(abs)
	}
	var headRaw []byte
	if head, ok, err := git.ReadHeadFile(ctx, repoDir, noteRel); err == nil && ok {
		headRaw = head
	}
	workID := parseNoteIDInDir(workRaw, workDir)
	headID := parseNoteIDInDir(headRaw, workDir)

	// 新路徑不在 HEAD（未追蹤／搬移後的新位置）：找被搬離的 HEAD 舊路徑。
	// 優先以穩定 noteId 比對（舊筆記尚無 noteId 時沿用舊路徑雜湊，與 MoveNote 的 effectiveNoteID 一致）；
	// 若是在檔案系統直接改名／搬移（未經 MoveNote，新檔仍沒有 noteId），改用內容比對，
	// 否則原路徑維持 deleted、新路徑又被刪除，筆記就整個消失。
	originRel := ""
	if len(workRaw) > 0 && len(headRaw) == 0 {
		for _, ch := range changed {
			p := strings.ReplaceAll(strings.Trim(ch.Path, "/"), "\\", "/")
			if ch.Status != "deleted" || p == noteRel || p == "" || strings.Contains(p, "..") {
				continue
			}
			if !strings.EqualFold(filepath.Ext(p), ".md") || p == ".trash" || strings.HasPrefix(p, ".trash/") {
				continue
			}
			oldHead, ok, err := git.ReadHeadFile(ctx, repoDir, p)
			if err != nil || !ok {
				continue
			}
			candID := parseNoteIDInDir(oldHead, noteRelDir(p))
			if !validNoteAssetID(candID) {
				candID = noteAssetID(p)
			}
			matched := false
			if validNoteAssetID(workID) {
				matched = candID == workID
			} else {
				matched = sameNoteContent(workRaw, oldHead, workDir, noteRelDir(p))
			}
			if !matched {
				continue
			}
			originRel = p
			headRaw = oldHead
			headID = candID
			break
		}
	}
	headNoteRel := noteRel
	if originRel != "" {
		headNoteRel = originRel
	}

	add(noteRel)
	if originRel != "" {
		add(originRel)
	}
	prefixes := []string{noteAssetDirPrefix(noteRel)}
	if originRel != "" {
		prefixes = append(prefixes, noteAssetDirPrefix(originRel))
	}
	for _, id := range []string{workID, headID} {
		if id != "" {
			prefixes = append(prefixes, "attachments/"+id+"/")
		}
	}
	// 舊式 <筆記目錄>/attachments/<id>/ 也要收進來：MoveNote 會把它併入根目錄托管位置，
	// 還原時除了刪除新的托管副本，也要把舊式目錄的檔案從 HEAD 還原。
	addLegacyPrefixes := func(noteRelPath, id string) {
		if noteRelPath == "" || !validNoteAssetID(id) {
			return
		}
		dir := noteRelDir(noteRelPath)
		if dir == "" {
			return // 根目錄的 attachments/<id>/ 已包含在 prefixes
		}
		prefixes = append(prefixes, dir+"/attachments/"+id+"/")
	}
	addLegacyPrefixes(noteRel, workID)
	addLegacyPrefixes(noteRel, headID)
	addLegacyPrefixes(headNoteRel, headID)
	addLegacyPrefixes(headNoteRel, workID)
	for _, ch := range changed {
		p := strings.ReplaceAll(ch.Path, "\\", "/")
		if p == noteRel || p == originRel {
			continue
		}
		for _, prefix := range prefixes {
			if strings.HasPrefix(p, prefix) {
				add(p)
				break
			}
		}
	}

	addRefs := func(raw []byte, noteRelForRefs, noteID string) {
		if len(raw) == 0 {
			return
		}
		parsed, err := mdnote.ParseBytes(raw, "", noteRelDir(noteRelForRefs), time.Time{})
		if err != nil || parsed == nil {
			return
		}
		for _, ref := range parsed.ReferencedAssets {
			if vaultRel := resolveNoteAssetVaultRelWithID(noteRelForRefs, noteID, ref); vaultRel != "" {
				add(vaultRel)
			}
		}
	}
	addRefs(workRaw, noteRel, workID)
	addRefs(headRaw, headNoteRel, headID)

	// 跨目錄搬移時可攜式附件會被改名納管：工作區筆記引用的托管附件（新位置，未追蹤）會在上面的
	// addRefs(workRaw...) 收進來刪除；HEAD 舊筆記引用的原相對附件（舊位置）也要收進來還原。

	if len(out) == 0 {
		return []string{noteRel}, originRel
	}
	return out, originRel
}

// sameNoteContent 在缺少 noteId 時判斷兩份筆記內容是否是同一篇（支援檔案系統直接改名／搬移）。
// 先比原始位元組；若搬移時 frontmatter（notebook／modified）被改過，再比標題與正文。
func sameNoteContent(workRaw, headRaw []byte, workDir, headDir string) bool {
	if string(workRaw) == string(headRaw) {
		return true
	}
	wp, err := mdnote.ParseBytes(workRaw, "", workDir, time.Time{})
	if err != nil || wp == nil {
		return false
	}
	hp, err := mdnote.ParseBytes(headRaw, "", headDir, time.Time{})
	if err != nil || hp == nil {
		return false
	}
	if strings.TrimSpace(wp.Title) != strings.TrimSpace(hp.Title) {
		return false
	}
	wb := strings.TrimSpace(wp.Body)
	return wb != "" && wb == strings.TrimSpace(hp.Body)
}

// resolveNoteAssetVaultRelWithID 把筆記內的附件引用轉成 vault 相對路徑（托管型依 noteId 對應根目錄）。
func resolveNoteAssetVaultRelWithID(noteRel, noteID, assetRef string) string {
	ref := normalizeAssetRef(assetRef)
	if ref == "" {
		return ""
	}
	if id, rest, ok := splitManagedAssetRef(ref); ok && noteID != "" && id == noteID {
		return "attachments/" + id + "/" + rest
	}
	noteDir := ""
	if i := strings.LastIndex(noteRel, "/"); i >= 0 {
		noteDir = noteRel[:i]
	}
	joined := ref
	if noteDir != "" {
		joined = noteDir + "/" + ref
	}
	// 托管形式但 noteId 不符時，不可換算成共用托管根目錄（避免 Git 捨棄影響其他筆記的附件）。
	if id, _, ok := splitManagedAssetRef(joined); ok && id != noteID {
		return ""
	}
	return joined
}

// resolveNoteAssetVaultRel 把筆記相對路徑（如 attachments/a.png）轉成 vault 相對路徑。
func resolveNoteAssetVaultRel(noteRel, assetRef string) string {
	return resolveNoteAssetVaultRelWithID(noteRel, "", assetRef)
}

// GitFileDiff 單檔相對 HEAD 的對照。
func (m *WorkspaceManager) GitFileDiff(ctx context.Context, userID, filePath string) (model.GitFileDiffResponse, error) {
	if !m.GitAvailable() {
		return model.GitFileDiffResponse{}, gitops.ErrGitUnavailable
	}
	ws, err := m.requireGitWorkspace(userID)
	if err != nil {
		return model.GitFileDiffResponse{}, err
	}
	gLock := m.getGitLock(userID)
	gLock.Lock()
	defer gLock.Unlock()
	return m.git.FileDiff(ctx, ws.LocalPath, filePath)
}

func (m *WorkspaceManager) GitStatus(ctx context.Context, userID string) (model.GitStatusResponse, error) {
	if !m.GitAvailable() {
		return model.GitStatusResponse{}, gitops.ErrGitUnavailable
	}
	ws, err := m.requireGitWorkspace(userID)
	if err != nil {
		return model.GitStatusResponse{}, err
	}
	gLock := m.getGitLock(userID)
	gLock.Lock()
	defer gLock.Unlock()

	return m.git.Status(ctx, ws.LocalPath, ws.RepoFullName, ws.IsPrivate)
}

func (m *WorkspaceManager) GitFetch(ctx context.Context, userID string) (model.GitStatusResponse, error) {
	if !m.GitAvailable() {
		return model.GitStatusResponse{}, gitops.ErrGitUnavailable
	}
	ws, err := m.requireGitWorkspace(userID)
	if err != nil {
		return model.GitStatusResponse{}, err
	}
	if err := m.ensureWorkspaceConnection(userID, ws); err != nil {
		return model.GitStatusResponse{}, err
	}
	gLock := m.getGitLock(userID)
	gLock.Lock()
	defer gLock.Unlock()

	var st model.GitStatusResponse
	err = m.authSvc.WithAccessToken(ctx, userID, func(tok string, conn appdb.Connection, prov gitprovider.Provider) error {
		res, err := m.git.Fetch(ctx, ws.LocalPath, ws.RepoFullName, ws.IsPrivate, &gitops.AuthOptions{
			Username: prov.GitAuthUsername(conn.Login),
			Token:    tok,
			CAFile:   prov.CAFile(),
		})
		if err != nil {
			if errors.Is(err, gitops.ErrGitAuthFailed) {
				return gitprovider.ErrUnauthorized
			}
			return err
		}
		st = res
		return nil
	})
	return st, err
}

func (m *WorkspaceManager) GitPull(ctx context.Context, userID string, autostash bool) (model.GitPullResponse, error) {
	if !m.GitAvailable() {
		return model.GitPullResponse{}, gitops.ErrGitUnavailable
	}
	ws, err := m.requireGitWorkspace(userID)
	if err != nil {
		return model.GitPullResponse{}, err
	}
	if err := m.ensureWorkspaceConnection(userID, ws); err != nil {
		return model.GitPullResponse{}, err
	}
	gLock := m.getGitLock(userID)
	gLock.Lock()
	defer gLock.Unlock()

	if err := m.checkDirQuota(filepath.Join(m.cfg.Workspace.RootDir, userID), 0); err != nil {
		return model.GitPullResponse{}, err
	}

	var outcome gitops.PullOutcome
	err = m.authSvc.WithAccessToken(ctx, userID, func(tok string, conn appdb.Connection, prov gitprovider.Provider) error {
		authorName, authorEmail := prov.CommitAuthor(gitprovider.RemoteUser{
			RemoteID:    conn.RemoteUserID,
			Login:       conn.Login,
			DisplayName: conn.DisplayName,
			Email:       conn.Email,
		})
		res, err := m.git.Pull(ctx, ws.LocalPath, ws.RepoFullName, ws.IsPrivate, &gitops.AuthOptions{
			Username: prov.GitAuthUsername(conn.Login),
			Token:    tok,
			CAFile:   prov.CAFile(),
		}, authorName, authorEmail, autostash)
		if err != nil {
			if errors.Is(err, gitops.ErrGitAuthFailed) {
				return gitprovider.ErrUnauthorized
			}
			return err
		}
		outcome = res
		return nil
	})
	if err != nil {
		return model.GitPullResponse{}, err
	}

	if len(outcome.UpsertPaths) > 0 || len(outcome.DeletePaths) > 0 {
		vault, _, release, vErr := m.AcquireVault(ctx, userID)
		if vErr == nil {
			_ = vault.ApplyIncrementalIndex(outcome.UpsertPaths, outcome.DeletePaths)
			release()
		}
	}
	return outcome.Response, nil
}

func (m *WorkspaceManager) GitCommit(ctx context.Context, userID, message string, confirmLargeFiles bool) (model.GitCommitResponse, error) {
	if !m.GitAvailable() {
		return model.GitCommitResponse{}, gitops.ErrGitUnavailable
	}
	ws, err := m.requireGitWorkspace(userID)
	if err != nil {
		return model.GitCommitResponse{}, err
	}
	gLock := m.getGitLock(userID)
	gLock.Lock()
	defer gLock.Unlock()

	conn, err := m.appDB.GetConnectionByUserID(userID)
	if err != nil {
		return model.GitCommitResponse{}, ErrReauthRequired
	}
	// OAuth 連線走 registry；桌面 PAT 直連則由 provider_type／base_url 即時建構
	prov, ok := m.authSvc.ProviderForConnection(conn)
	if !ok {
		return model.GitCommitResponse{}, ErrOAuthProviderNotFound
	}
	authorName, authorEmail := prov.CommitAuthor(gitprovider.RemoteUser{
		RemoteID:    conn.RemoteUserID,
		Login:       conn.Login,
		DisplayName: conn.DisplayName,
		Email:       conn.Email,
	})

	return m.git.Commit(ctx, ws.LocalPath, ws.RepoFullName, ws.IsPrivate, message, authorName, authorEmail, confirmLargeFiles)
}

func (m *WorkspaceManager) GitPush(ctx context.Context, userID string) (model.GitPushResponse, error) {
	if !m.GitAvailable() {
		return model.GitPushResponse{}, gitops.ErrGitUnavailable
	}
	ws, err := m.requireGitWorkspace(userID)
	if err != nil {
		return model.GitPushResponse{}, err
	}
	if err := m.ensureWorkspaceConnection(userID, ws); err != nil {
		return model.GitPushResponse{}, err
	}
	gLock := m.getGitLock(userID)
	gLock.Lock()
	defer gLock.Unlock()

	var resp model.GitPushResponse
	err = m.authSvc.WithAccessToken(ctx, userID, func(tok string, conn appdb.Connection, prov gitprovider.Provider) error {
		res, err := m.git.Push(ctx, ws.LocalPath, ws.RepoFullName, ws.IsPrivate, &gitops.AuthOptions{
			Username: prov.GitAuthUsername(conn.Login),
			Token:    tok,
			CAFile:   prov.CAFile(),
		})
		if err != nil {
			if errors.Is(err, gitops.ErrGitAuthFailed) {
				return gitprovider.ErrUnauthorized
			}
			return err
		}
		resp = res
		return nil
	})
	return resp, err
}

// ResetForConnectionSwitch 切換遠端 Git 帳號後調整目前工作區：
// 優先用該連線最近使用的工作區；沒有就清空，回到本機筆記庫／重新選庫。
func (m *WorkspaceManager) ResetForConnectionSwitch(userID, connectionID string) {
	if userID == "" || m.appDB == nil {
		return
	}
	if strings.TrimSpace(connectionID) != "" {
		if wsID, err := m.appDB.GetLatestWorkspaceByConnection(userID, connectionID); err == nil && wsID != "" {
			if err := m.appDB.SetActiveWorkspace(userID, wsID); err == nil {
				m.evictUser(userID)
				return
			}
		}
	}
	_ = m.appDB.ClearActiveWorkspace(userID)
	m.evictUser(userID)
}

// Disconnect 刪除該用戶已加密之 OAuth／PAT Token 並釋放記憶體工作區（絕不刪除磁碟中的 Git 副本與未推送內容）。
// 桌面單機模式的 "local" 身分同樣適用：斷線後仍可離線瀏覽已 clone 的筆記。
func (m *WorkspaceManager) Disconnect(userID string) error {
	if userID == "" || m.appDB == nil {
		return nil
	}
	m.evictUser(userID)
	return m.appDB.ClearConnectionTokens(userID)
}

// WorkspaceDirtyError 表示「要刪除的工作區仍有未同步變更」。
// force=false 時回傳它，讓上層把變更檔清單帶給使用者做第二次確認。
type WorkspaceDirtyError struct {
	ChangedFiles []model.GitChangedFile
	Ahead        int
}

func (e *WorkspaceDirtyError) Error() string {
	parts := make([]string, 0, 2)
	if len(e.ChangedFiles) > 0 {
		parts = append(parts, fmt.Sprintf("%d 個未提交檔案", len(e.ChangedFiles)))
	}
	if e.Ahead > 0 {
		parts = append(parts, fmt.Sprintf("%d 個尚未 Push 的提交", e.Ahead))
	}
	if len(parts) == 0 {
		return ErrWorkspaceDirty.Error()
	}
	return ErrWorkspaceDirty.Error() + "（" + strings.Join(parts, "、") + "）"
}

// Is 讓 errors.Is(err, ErrWorkspaceDirty) 成立。
func (e *WorkspaceDirtyError) Is(target error) bool { return target == ErrWorkspaceDirty }

// RemoveLocalCopyResult 描述一次本地副本刪除的結果。
type RemoveLocalCopyResult struct {
	RepoFullName  string
	FreedBytes    int64
	ActiveRemoved bool // 刪除的是目前啟用的工作區（呼叫端需引導重新選庫）
}

// RemoveLocalCopy 刪除本機已 Clone 的工作副本：資料夾、全文索引檔與 DB 紀錄。
//
// force=false 時若偵測到未同步變更（未提交或未 Push），回傳 *WorkspaceDirtyError，
// 由上層顯示檔案清單讓使用者確認；force=true 才真正刪除，未推送內容將無法復原。
// 「目前啟用中」的工作區亦可刪除，刪除後該用戶回到未選庫狀態。
func (m *WorkspaceManager) RemoveLocalCopy(ctx context.Context, userID, repoFullName string, force bool) (RemoveLocalCopyResult, error) {
	var out RemoveLocalCopyResult
	// 桌面單機模式的 "local" 身分同樣擁有 Git 筆記副本，允許刪除。
	if userID == "" || m.appDB == nil {
		return out, ErrWorkspaceNotSelected
	}
	if err := validateSafeID(userID); err != nil {
		return out, ErrInvalidRelPath
	}
	repoFullName = strings.TrimSpace(repoFullName)
	if repoFullName == "" {
		return out, ErrInvalidRelPath
	}
	out.RepoFullName = repoFullName

	workspaces, err := m.appDB.ListWorkspacesByUserID(userID)
	if err != nil {
		return out, err
	}
	var ws appdb.Workspace
	found := false
	for _, w := range workspaces {
		if strings.EqualFold(w.RepoFullName, repoFullName) {
			ws = w
			found = true
			break
		}
	}
	if !found {
		return out, ErrWorkspaceNotFound
	}
	// 只允許刪除 RootDir、repos 根或 locals 根內的目錄，避免 DB 被寫入異常路徑時誤刪其他資料
	if !m.allowedWorkspaceRoot(ws.LocalPath) {
		return out, ErrInvalidRelPath
	}
	// 容器根目錄（筆記庫根、locals/、repos/、RootDir）本身不可整包刪除，否則會一次刪掉所有副本。
	if sameLocalPath(ws.LocalPath, m.ReposRoot()) ||
		sameLocalPath(ws.LocalPath, m.LocalsRoot()) ||
		sameLocalPath(ws.LocalPath, m.cfg.Workspace.RootDir) {
		return out, ErrInvalidRelPath
	}
	if IsLocalOnlyWorkspace(ws) && (ws.ID == LocalNotebookID || sameLocalPath(ws.LocalPath, m.LocalVaultPath())) {
		return out, ErrDefaultLocalCopyProtected
	}

	activeWS, activeErr := m.appDB.GetWorkspaceByUserID(userID)
	out.ActiveRemoved = activeErr == nil && activeWS.ID == ws.ID

	// 未同步變更檢查：讀不到狀態（目錄已不存在等）時不阻擋，直接進行清理
	// 本機副本不是 Git 工作區，不需要也不應跑 git status；但預設本機筆記位於筆記庫根目錄
	// （底下還有 repos/、locals/ 等其他副本），不可從這裡整包刪除。
	if !force && !IsLocalOnlyWorkspace(ws) && dirExists(ws.LocalPath) && m.GitAvailable() {
		if st, stErr := m.git.Status(ctx, ws.LocalPath, ws.RepoFullName, ws.IsPrivate); stErr == nil {
			if st.Dirty || st.Ahead > 0 {
				return out, &WorkspaceDirtyError{ChangedFiles: st.ChangedFiles, Ahead: st.Ahead}
			}
		}
	}

	// 先釋放本工作區的索引／vault handle，否則 Windows 上目錄常被鎖住而刪不掉
	m.stopUserIndexSync(userID)
	m.mu.Lock()
	if entry, ok := m.entries[userID]; ok && entry.workspaceID == ws.ID && entry.activeOps > 0 {
		m.mu.Unlock()
		return out, ErrWorkspaceBusy
	}
	m.mu.Unlock()
	m.evictUser(userID)

	// 刪除期間持有 Git 鎖，避免同時進行中的 fetch／status 重新打開檔案
	gLock := m.getGitLock(userID)
	gLock.Lock()
	defer gLock.Unlock()

	out.FreedBytes = dirBytesBestEffort(ws.LocalPath)
	if err := gitops.RemoveAllWithRetry(ws.LocalPath); err != nil {
		return out, fmt.Errorf("刪除本地目錄失敗: %w", err)
	}
	m.removeLocalCopyIndex(userID, ws.ID)
	if err := m.appDB.DeleteWorkspace(userID, ws.ID); err != nil {
		return out, err
	}
	slog.Info("removed local workspace copy",
		"userID", userID, "repo", ws.RepoFullName, "path", ws.LocalPath,
		"freedBytes", out.FreedBytes, "active", out.ActiveRemoved)
	return out, nil
}

// dirBytesBestEffort 統計目錄大小（僅用於回報釋放空間，失敗時回 0）。
func dirBytesBestEffort(root string) int64 {
	var total int64
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}

func (m *WorkspaceManager) requireGitWorkspace(userID string) (appdb.Workspace, error) {
	if userID == "" || m.appDB == nil {
		return appdb.Workspace{}, ErrWorkspaceNotSelected
	}
	ws, err := m.appDB.GetWorkspaceByUserID(userID)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			return appdb.Workspace{}, ErrWorkspaceNotSelected
		}
		return appdb.Workspace{}, err
	}
	if IsLocalOnlyWorkspace(ws) {
		return appdb.Workspace{}, ErrWorkspaceNotSelected
	}
	if !dirExists(ws.LocalPath) {
		return appdb.Workspace{}, ErrWorkspaceMissing
	}
	return ws, nil
}

// hasActiveGitWorkspace 回報該身分是否有可載入的 Git 工作區（桌面單機模式的 "local" 身分靠此區分
// 「本機副本」與「已選的 Git 儲存庫」）。
func (m *WorkspaceManager) hasActiveGitWorkspace(userID string) bool {
	if userID == "" || m.appDB == nil {
		return false
	}
	ws, err := m.appDB.GetWorkspaceByUserID(userID)
	if err != nil || IsLocalOnlyWorkspace(ws) {
		return false
	}
	if ws.LocalPath == "" || !dirExists(ws.LocalPath) {
		return false
	}
	return m.allowedWorkspaceRoot(ws.LocalPath)
}

// hasActiveWorkspaceRow 回報該身分是否有任何可載入的作用中工作區（本機副本或 Git 副本）。
func (m *WorkspaceManager) hasActiveWorkspaceRow(userID string) bool {
	if userID == "" || m.appDB == nil {
		return false
	}
	ws, err := m.appDB.GetWorkspaceByUserID(userID)
	if err != nil {
		return false
	}
	if ws.LocalPath == "" || !dirExists(ws.LocalPath) {
		return false
	}
	return m.allowedWorkspaceRoot(ws.LocalPath)
}

// WorkspaceRepoDir 依 (userID, connectionID, repoFullName) 計算隔離且防穿越的唯一工作副本目錄。
func (m *WorkspaceManager) WorkspaceRepoDir(userID, connectionID, repoFullName string) (string, error) {
	if err := validateSafeID(userID); err != nil {
		return "", ErrInvalidRelPath
	}
	if err := validateSafeID(connectionID); err != nil {
		return "", ErrInvalidRelPath
	}
	slug, err := SanitizeRepoDirName(repoFullName)
	if err != nil {
		return "", err
	}
	// 單機模式（桌面，身分固定 local）：放在本機筆記庫底下的 repos/，使用者可直接看到所有 Git 副本。
	// 其他情形（web 多用戶）：維持 RootDir/<uid>/repos 的每用戶隔離。
	var reposBase string
	if m.Standalone() && userID == "local" {
		reposBase = filepath.Join(m.ReposRoot(), connectionID)
	} else {
		reposBase = filepath.Join(m.cfg.Workspace.RootDir, userID, "repos", connectionID)
	}
	repoDir := filepath.Join(reposBase, slug)
	if !isPathWithinRoot(reposBase, repoDir) || !m.allowedWorkspaceRoot(repoDir) {
		return "", ErrInvalidRelPath
	}
	return repoDir, nil
}

func (m *WorkspaceManager) workspaceIndexDBPath(userID, workspaceID string) (string, error) {
	if err := validateSafeID(userID); err != nil {
		return "", ErrInvalidRelPath
	}
	if err := validateSafeID(workspaceID); err != nil {
		return "", ErrInvalidRelPath
	}
	idxPath := filepath.Join(m.cfg.Workspace.RootDir, userID, "index-"+workspaceID+".db")
	if !isPathWithinRoot(m.cfg.Workspace.RootDir, idxPath) {
		return "", ErrInvalidRelPath
	}
	return idxPath, nil
}

// validateSafeID 檢查 ID 可安全作為路徑片段（僅英數、底線、減號）。
// 注意："local" 是允許的 —— 桌面單機模式只有這個身分，且可能擁有 Git 工作區（PAT 直連）。
func validateSafeID(id string) error {
	if !validSafeIDPattern.MatchString(id) {
		return ErrInvalidRelPath
	}
	return nil
}

// SanitizeRepoDirName 將 owner/repo 安全化為單一目錄名稱並加上雜湊後綴防止碰撞、路徑穿越與 Windows 保留字衝突。
func SanitizeRepoDirName(repoFullName string) (string, error) {
	if err := gitprovider.ValidateRepoFullName(repoFullName); err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(repoFullName)
	parts := strings.Split(trimmed, "/")
	safeParts := make([]string, 0, len(parts))
	for _, seg := range parts {
		s := unsafeRepoSlugChars.ReplaceAllString(seg, "_")
		s = strings.ReplaceAll(s, "..", "_")
		s = strings.Trim(s, "._-")
		if s == "" {
			s = "seg"
		}
		if isWindowsReservedName(s) {
			s = "r_" + s
		}
		safeParts = append(safeParts, s)
	}
	slug := strings.Join(safeParts, "__")
	if isWindowsReservedName(slug) {
		slug = "r_" + slug
	}
	if utf8.RuneCountInString(slug) > 64 {
		runes := []rune(slug)
		slug = strings.TrimRight(string(runes[:64]), "._-")
		if slug == "" {
			slug = "repo"
		}
	}
	sum := sha256.Sum256([]byte(trimmed))
	return slug + "--" + hex.EncodeToString(sum[:4]), nil
}

func isWindowsReservedName(name string) bool {
	base := name
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func remoteMatchesRepo(originURL string, candidates ...string) bool {
	normOrigin := normalizeGitRemote(originURL)
	if normOrigin == "" {
		return false
	}
	for _, cand := range candidates {
		normCand := normalizeGitRemote(cand)
		if normCand == "" {
			continue
		}
		if normOrigin == normCand || (runtime.GOOS == "windows" && strings.EqualFold(normOrigin, normCand)) {
			return true
		}
	}
	return false
}

func normalizeGitRemote(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		p := filepath.ToSlash(filepath.Clean(s))
		p = strings.TrimRight(p, "/")
		p = strings.TrimSuffix(p, ".git")
		return p
	}
	u, err := url.Parse(s)
	if err != nil {
		return strings.TrimSuffix(strings.TrimRight(s, "/"), ".git")
	}
	u.User = nil
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func sameLocalPath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if absA, err := filepath.Abs(ca); err == nil {
		ca = absA
	}
	if absB, err := filepath.Abs(cb); err == nil {
		cb = absB
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func copyDirPreserve(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFileBytes(path, target)
	})
}

func copyFileBytes(src, dst string) error {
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
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode()|0o200)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func copySQLiteWithSidecars(srcDB, dstDB string) error {
	for _, suf := range []string{"", "-wal", "-shm"} {
		s := srcDB + suf
		if !fileExists(s) {
			continue
		}
		if err := copyFileBytes(s, dstDB+suf); err != nil {
			return err
		}
	}
	return nil
}

func renameSQLiteWithSidecars(srcDB, dstDB string) error {
	if err := os.MkdirAll(filepath.Dir(dstDB), 0o755); err != nil {
		return err
	}
	if err := os.Rename(srcDB, dstDB); err != nil {
		return err
	}
	for _, suf := range []string{"-wal", "-shm"} {
		s := srcDB + suf
		if fileExists(s) {
			_ = os.Rename(s, dstDB+suf)
		}
	}
	return nil
}

func (m *WorkspaceManager) getGitLock(userID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.gitLocks[userID]
	if !ok {
		l = &sync.Mutex{}
		m.gitLocks[userID] = l
	}
	return l
}

func (m *WorkspaceManager) makeQuotaChecker(userID string) func(additionalBytes int64) error {
	return func(additionalBytes int64) error {
		return m.checkDirQuota(filepath.Join(m.cfg.Workspace.RootDir, userID), additionalBytes)
	}
}

func (m *WorkspaceManager) checkDirQuota(dir string, additionalBytes int64) error {
	limitMB := m.cfg.Workspace.MaxUserDiskMB
	if limitMB <= 0 {
		return nil
	}
	limitBytes := int64(limitMB) * 1024 * 1024
	var used int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			used += info.Size()
		}
		return nil
	})
	if used+additionalBytes > limitBytes {
		return fmt.Errorf("%w（目前使用 %d MB，上限 %d MB）", gitops.ErrDiskQuotaExceed, used/(1024*1024), limitMB)
	}
	return nil
}

func visKey(userID, connID, repoFullName string) string {
	return userID + "|" + connID + "|" + strings.ToLower(repoFullName)
}

func (m *WorkspaceManager) rememberVisibility(userID, connID, repoFullName, visibility string) {
	m.visMu.Lock()
	defer m.visMu.Unlock()
	if m.visCache == nil {
		m.visCache = make(map[string]string)
	}
	m.visCache[visKey(userID, connID, repoFullName)] = visibility
}

// workspaceVisibility 回傳工作區的可見性：資料庫 is_private=true 一律視為 private；
// 否則取最近一次遠端查詢的快取（internal / public）；尚無快取時回傳空字串（前端視為「公開或組織內部」）。
func (m *WorkspaceManager) workspaceVisibility(userID string, ws appdb.Workspace) string {
	if ws.IsPrivate {
		return gitprovider.VisibilityPrivate
	}
	m.visMu.RLock()
	defer m.visMu.RUnlock()
	return m.visCache[visKey(userID, ws.ConnectionID, ws.RepoFullName)]
}

// repoVisibilityWarning 在允許使用（allow_public_repos=true）但儲存庫非 private 時回傳風險提示。
func repoVisibilityWarning(r gitprovider.RemoteRepo) string {
	switch r.EffectiveVisibility() {
	case gitprovider.VisibilityInternal:
		return "注意：此為組織內部儲存庫，登入同一平台的其他用戶都可能看到筆記內容，推送前請確認。"
	case gitprovider.VisibilityPublic:
		return "注意：此為公開儲存庫，筆記內容推送後將對外公開可見。"
	}
	return ""
}

func toRemoteRepoInfo(r gitprovider.RemoteRepo) model.RemoteRepoInfo {
	return model.RemoteRepoInfo{
		ID:            r.ID,
		FullName:      r.FullName,
		Name:          r.Name,
		Private:       r.Private,
		Visibility:    r.EffectiveVisibility(),
		DefaultBranch: r.DefaultBranch,
		SizeKB:        r.SizeKB,
		UpdatedAt:     r.UpdatedAt,
		Description:   r.Description,
	}
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
