package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/pkg/fswatcher"
	"github.com/houzin/webnote/pkg/ftsindex"
	"github.com/houzin/webnote/pkg/mdnote"
	"github.com/houzin/webnote/pkg/notethumb"
)

var (
	ErrNoteNotFound   = errors.New("找不到指定的筆記")
	ErrPrivateLocked  = errors.New("此筆記位於私密保護區 (_private)，請先輸入解鎖密碼")
	ErrETagConflict   = errors.New("筆記已在外部（如 Obsidian）被修改，請重新載入後再儲存")
	ErrInvalidRelPath = errors.New("不合法的檔案路徑")
	ErrRemoteFetch    = errors.New("無法把遠端圖片存進附件")
)

// allowPrivateRemoteFetch 只給單元測試連到本機 httptest，正式環境維持關閉。
var allowPrivateRemoteFetch bool

var unsafeFilenameChars = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)

type VaultOptions struct {
	RootPath            string
	VaultName           string
	Mode                string // "local" | "git"
	IgnoreDirs          []string
	AuthEnabled         bool
	PrivateZoneEnabled  bool
	PrivateFolderPrefix string
	QuotaCheck          func(additionalBytes int64) error
}

type VaultService struct {
	rootPath            string
	vaultName           string
	mode                string
	authEnabled         bool
	privateZoneEnabled  bool
	privateFolderPrefix string
	quotaCheck          func(additionalBytes int64) error

	store         *ftsindex.Store
	ignoreDirs    map[string]struct{}
	onSSE         func(eventType, relPath string)
	mu            sync.RWMutex
	recentWrites  map[string]string // relPath -> etag（抑制自身寫入觸發的重複索引）
	dirWatcher    DirWatcher
	lastIndexedAt time.Time

	// 縮圖產製：同 path 單飛 + 全域限流
	thumbMu       sync.Mutex
	thumbInflight map[string]*thumbWait
	thumbSem      chan struct{}
}

type thumbWait struct {
	done chan struct{}
	path string // 產完後的快取絕對路徑；空＝無圖
	err  error
}

// DirWatcher 由 fswatcher 實作，讓搬移資料夾前先釋放檔案監聽 handle。
type DirWatcher interface {
	ReleaseDir(absDir string)
	WatchDir(absDir string)
}

// SetDirWatcher 注入檔案監聽器（建立監聽器之後才能呼叫）。
func (v *VaultService) SetDirWatcher(w DirWatcher) {
	v.dirWatcher = w
}

func NewVaultService(cfg config.Config, store *ftsindex.Store, onSSE func(eventType, relPath string)) *VaultService {
	return NewVaultServiceWithOptions(VaultOptions{
		RootPath:            cfg.Vault.Path,
		VaultName:           filepath.Base(cfg.Vault.Path),
		Mode:                "local",
		IgnoreDirs:          cfg.Vault.IgnoreDirs,
		AuthEnabled:         cfg.Auth.Enabled,
		PrivateZoneEnabled:  cfg.PrivateZone.Enabled,
		PrivateFolderPrefix: cfg.PrivateZone.FolderPrefix,
	}, store, onSSE)
}

func NewVaultServiceWithOptions(opts VaultOptions, store *ftsindex.Store, onSSE func(eventType, relPath string)) *VaultService {
	ig := make(map[string]struct{}, len(opts.IgnoreDirs))
	for _, d := range opts.IgnoreDirs {
		trimmed := strings.ToLower(strings.TrimSpace(d))
		if trimmed != "" {
			ig[trimmed] = struct{}{}
		}
	}
	root := filepath.Clean(opts.RootPath)
	vName := strings.TrimSpace(opts.VaultName)
	if vName == "" {
		vName = filepath.Base(root)
	}
	mode := opts.Mode
	if mode == "" {
		mode = "local"
	}
	return &VaultService{
		rootPath:            root,
		vaultName:           vName,
		mode:                mode,
		authEnabled:         opts.AuthEnabled,
		privateZoneEnabled:  opts.PrivateZoneEnabled,
		privateFolderPrefix: opts.PrivateFolderPrefix,
		quotaCheck:          opts.QuotaCheck,
		store:               store,
		ignoreDirs:          ig,
		onSSE:               onSSE,
		recentWrites:        make(map[string]string),
		thumbInflight:       make(map[string]*thumbWait),
		thumbSem:            make(chan struct{}, 2),
	}
}

func (v *VaultService) RootPath() string { return v.rootPath }

func (v *VaultService) SetLastIndexedAt(t time.Time) {
	v.mu.Lock()
	v.lastIndexedAt = t
	v.mu.Unlock()
}

// SyncIndex 增量同步磁碟 .md 筆記至 FTS5 索引（僅更新新增、內容異動或已刪除的檔案）。
// 優先以 mtime 跳過未變檔案，避免每次切庫都讀取全庫內容。
func (v *VaultService) SyncIndex() (int, error) {
	return v.SyncIndexCtx(context.Background())
}

// SyncIndexCtx 同 SyncIndex，但可被 context 取消（快速連切筆記庫時取代舊同步）。
func (v *VaultService) SyncIndexCtx(ctx context.Context) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	// migrate 新加只能從 frontmatter 回填的欄位時，增量會跳過未變檔 → 強制全量
	if v.store.NeedsFullRebuild() {
		return v.RebuildIndex()
	}

	existing, err := v.store.AllStamps()
	if err != nil {
		return 0, err
	}
	if len(existing) == 0 {
		// 空索引重建可能較久；若已取消則直接返回，避免堵住切庫後續路徑
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return v.RebuildIndex()
	}

	root := v.rootPath
	seen := make(map[string]struct{}, len(existing))
	totalDisk := 0
	changed := 0
	started := time.Now()

	err = filepath.WalkDir(root, func(absPath string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if absPath == root {
				return nil
			}
			nameLower := strings.ToLower(d.Name())
			if strings.HasPrefix(nameLower, ".") {
				return filepath.SkipDir
			}
			if _, ignored := v.ignoreDirs[nameLower]; ignored {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".md") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel, err := filepath.Rel(root, absPath)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		seen[relSlash] = struct{}{}
		totalDisk++

		// mtime 相同則視為未變，跳過讀檔與 ETag（切庫／啟動時的快路徑）
		if stamp, ok := existing[relSlash]; ok {
			if info, infoErr := d.Info(); infoErr == nil && stamp.MTimeUnix == info.ModTime().Unix() {
				return nil
			}
		}

		raw, readErr := os.ReadFile(absPath)
		if readErr != nil {
			return nil
		}
		curETag := mdnote.ComputeETag(raw)
		if stamp, ok := existing[relSlash]; ok && stamp.ETag == curETag {
			return nil
		}

		doc, buildErr := v.buildIndexedDoc(absPath, relSlash)
		if buildErr != nil {
			slog.Warn("skip unparseable note on sync", "path", relSlash, "err", buildErr)
			return nil
		}
		if err := v.upsertIndexed(*doc); err != nil {
			return err
		}
		changed++
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	for oldPath := range existing {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if _, ok := seen[oldPath]; !ok {
			v.invalidateNoteThumb(oldPath)
			if err := v.store.Delete(oldPath); err != nil {
				return 0, err
			}
			changed++
		}
	}

	v.mu.Lock()
	v.lastIndexedAt = time.Now()
	v.mu.Unlock()

	// 增量同步熱路徑只用 PASSIVE，避免 TRUNCATE 長時間堵住 MaxOpenConns=1 的讀查詢
	_ = v.store.Checkpoint(false)

	slog.Info("SyncIndex done",
		"notes", totalDisk,
		"changed", changed,
		"elapsed", time.Since(started),
		"vault", v.rootPath,
	)

	if changed > 0 && v.onSSE != nil {
		v.onSSE("index_rebuilt", "")
	}
	return totalDisk, nil
}

func (v *VaultService) checkQuota(additionalBytes int64) error {
	if v.quotaCheck == nil {
		return nil
	}
	return v.quotaCheck(additionalBytes)
}

// RebuildIndex 完整掃描筆記庫並重建 SQLite FTS5 索引
func (v *VaultService) RebuildIndex() (int, error) {
	root := v.rootPath
	var docs []ftsindex.IndexedDocument

	err := filepath.WalkDir(root, func(absPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if absPath == root {
				return nil
			}
			nameLower := strings.ToLower(d.Name())
			if strings.HasPrefix(nameLower, ".") {
				return filepath.SkipDir
			}
			if _, ignored := v.ignoreDirs[nameLower]; ignored {
				return filepath.SkipDir
			}
			return nil
		}

		if !strings.EqualFold(filepath.Ext(d.Name()), ".md") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}

		rel, err := filepath.Rel(root, absPath)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		doc, err := v.buildIndexedDoc(absPath, relSlash)
		if err != nil {
			slog.Warn("skip unparseable note", "path", relSlash, "err", err)
			return nil
		}
		docs = append(docs, *doc)
		return nil
	})
	if err != nil {
		return 0, err
	}

	if err := v.store.ReplaceAll(docs); err != nil {
		return 0, err
	}
	v.clearThumbCacheDir()
	v.store.ClearNeedsFullRebuild()

	v.mu.Lock()
	v.lastIndexedAt = time.Now()
	v.mu.Unlock()

	// ReplaceAll 內部已 TRUNCATE；再確保一次
	_ = v.store.Checkpoint(true)

	if v.onSSE != nil {
		v.onSSE("index_rebuilt", "")
	}
	return len(docs), nil
}

// ApplyIncrementalIndex 在 Git Pull 等批次檔案異動後，僅對異動的 .md 路徑進行增量索引更新。
func (v *VaultService) ApplyIncrementalIndex(upserts, deletes []string) error {
	for _, rel := range deletes {
		relSlash := normalizeRelPath(rel)
		if relSlash == "" || !strings.EqualFold(filepath.Ext(relSlash), ".md") {
			continue
		}
		v.invalidateNoteThumb(relSlash)
		if err := v.store.Delete(relSlash); err != nil {
			return err
		}
	}

	for _, rel := range upserts {
		relSlash := normalizeRelPath(rel)
		if relSlash == "" || !strings.EqualFold(filepath.Ext(relSlash), ".md") || v.shouldIgnoreRelPath(relSlash) {
			continue
		}
		absPath, err := v.safeVaultAbsPath(relSlash)
		if err != nil {
			continue
		}
		info, statErr := os.Stat(absPath)
		if os.IsNotExist(statErr) || (statErr == nil && info.IsDir()) {
			v.invalidateNoteThumb(relSlash)
			_ = v.store.Delete(relSlash)
			continue
		}
		doc, err := v.buildIndexedDoc(absPath, relSlash)
		if err != nil {
			slog.Warn("skip unparseable note on incremental index", "path", relSlash, "err", err)
			continue
		}
		if err := v.upsertIndexed(*doc); err != nil {
			return err
		}
	}

	v.mu.Lock()
	v.lastIndexedAt = time.Now()
	v.mu.Unlock()

	_ = v.store.Checkpoint(false)

	if v.onSSE != nil {
		v.onSSE("index_rebuilt", "")
	}
	return nil
}

func (v *VaultService) shouldIgnoreRelPath(relSlash string) bool {
	parts := strings.Split(relSlash, "/")
	for _, p := range parts {
		lp := strings.ToLower(p)
		if strings.HasPrefix(lp, ".") {
			return true
		}
		if _, ignored := v.ignoreDirs[lp]; ignored {
			return true
		}
	}
	return false
}

// HandleFSChange 處理來自 fsnotify 的外部檔案變更（如 Obsidian 編輯或 Sync 下載）
func (v *VaultService) HandleFSChange(ev fswatcher.ChangeEvent) {
	relSlash := filepath.ToSlash(ev.RelPath)
	switch ev.Action {
	case fswatcher.ActionDelete:
		v.invalidateNoteThumb(relSlash)
		_ = v.store.Delete(relSlash)
		if v.onSSE != nil {
			v.onSSE("note_deleted", relSlash)
		}
	case fswatcher.ActionUpsert:
		absPath, err := v.safeVaultAbsPath(relSlash)
		if err != nil {
			return
		}
		doc, err := v.buildIndexedDoc(absPath, relSlash)
		if err != nil {
			return
		}

		v.mu.Lock()
		expectedETag, isSelfWrite := v.recentWrites[relSlash]
		if isSelfWrite && expectedETag == doc.ETag {
			delete(v.recentWrites, relSlash)
			v.mu.Unlock()
			return
		}
		v.mu.Unlock()

		if err := v.upsertIndexed(*doc); err == nil && v.onSSE != nil {
			v.onSSE("note_updated", relSlash)
		}
	}
}

func (v *VaultService) Status(includePrivate bool) (model.SystemStatusResponse, error) {
	_, total, err := v.store.NotebookCounts(includePrivate)
	if err != nil {
		return model.SystemStatusResponse{}, err
	}
	v.mu.RLock()
	lastIdx := v.lastIndexedAt
	v.mu.RUnlock()

	resp := model.SystemStatusResponse{
		AuthEnabled:        v.authEnabled,
		PrivateZoneEnabled: v.privateZoneEnabled,
		VaultName:          v.vaultName,
		TotalNotes:         total,
		LastIndexedAt:      lastIdx.Format(time.RFC3339),
		Mode:               v.mode,
	}
	// WAL 過大（約 >40MB / 10000 pages）時提示重建，避免切換資料夾時被索引拖慢
	if _, logPages, _, walErr := v.store.WALInfo(); walErr == nil && logPages > 10000 {
		resp.IndexWarning = "搜尋索引暫存（WAL）過大，切換資料夾／筆記可能變慢。請到選單執行「重建搜尋索引」。"
	}
	return resp, nil
}

// ListNotebookTree 掃描磁碟真實目錄並結合索引計數，回傳多層級筆記本樹。
// 回傳值：樹、可見總筆記數、可見加星數。
func (v *VaultService) ListNotebookTree(privateUnlocked bool) ([]*model.NotebookNode, int, int, error) {
	counts, totalNotes, err := v.store.NotebookCounts(true)
	if err != nil {
		return nil, 0, 0, err
	}

	dirSet := map[string]struct{}{}
	for nb := range counts {
		if nb != "" {
			dirSet[nb] = struct{}{}
		}
	}

	// 同步掃描磁碟上的空筆記本資料夾（讓新建尚未寫筆記的資料夾也能顯示）
	root := v.rootPath
	_ = filepath.WalkDir(root, func(absPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || !d.IsDir() || absPath == root {
			return nil
		}
		nameLower := strings.ToLower(d.Name())
		if strings.HasPrefix(nameLower, ".") {
			return filepath.SkipDir
		}
		if _, ignored := v.ignoreDirs[nameLower]; ignored {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, absPath)
		if err == nil {
			dirSet[filepath.ToSlash(rel)] = struct{}{}
		}
		return nil
	})

	nodeMap := map[string]*model.NotebookNode{}
	roots := []*model.NotebookNode{}

	var ensureNode func(nbPath string) *model.NotebookNode
	ensureNode = func(nbPath string) *model.NotebookNode {
		if existing, ok := nodeMap[nbPath]; ok {
			return existing
		}
		name := filepath.Base(nbPath)
		node := &model.NotebookNode{
			Path:      nbPath,
			Name:      name,
			NoteCount: counts[nbPath],
			IsPrivate: v.IsPrivatePath(nbPath),
			Children:  []*model.NotebookNode{},
		}
		nodeMap[nbPath] = node

		parent := filepath.ToSlash(filepath.Dir(nbPath))
		if parent == "." || parent == "" {
			roots = append(roots, node)
		} else {
			pNode := ensureNode(parent)
			pNode.Children = append(pNode.Children, node)
		}
		return node
	}

	for nb := range dirSet {
		// 若未解鎖 _private，僅顯示最頂層 _private 鎖頭入口，不洩漏內部敏感子筆記本名稱
		if !privateUnlocked && v.IsPrivatePath(nb) && strings.Contains(nb, "/") {
			ensureNode(v.privateFolderPrefix)
			continue
		}
		ensureNode(nb)
	}

	var calcTotals func(nodes []*model.NotebookNode) int
	calcTotals = func(nodes []*model.NotebookNode) int {
		sort.Slice(nodes, func(i, j int) bool {
			if nodes[i].IsPrivate != nodes[j].IsPrivate {
				return !nodes[i].IsPrivate
			}
			return strings.ToLower(nodes[i].Name) < strings.ToLower(nodes[j].Name)
		})
		sum := 0
		for _, n := range nodes {
			childSum := calcTotals(n.Children)
			if !privateUnlocked && n.IsPrivate {
				n.NoteCount = 0
				n.TotalCount = 0
			} else {
				n.TotalCount = n.NoteCount + childSum
			}
			sum += n.TotalCount
		}
		return sum
	}
	calcTotals(roots)

	visibleTotal := totalNotes
	starredCount, err := v.store.StarredCount(true)
	if err != nil {
		return nil, 0, 0, err
	}
	if !privateUnlocked {
		_, visibleTotal, _ = v.store.NotebookCounts(false)
		starredCount, _ = v.store.StarredCount(false)
	}
	return roots, visibleTotal, starredCount, nil
}

func (v *VaultService) CreateNotebook(nbPath string, privateUnlocked bool) (*model.NotebookNode, error) {
	cleaned := strings.Trim(filepath.ToSlash(strings.TrimSpace(nbPath)), "/")
	if cleaned == "" || strings.Contains(cleaned, "..") || strings.Contains(cleaned, ":") {
		return nil, ErrInvalidRelPath
	}
	if v.IsPrivatePath(cleaned) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}
	abs, err := v.safeVaultAbsPath(cleaned)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	return &model.NotebookNode{
		Path:      cleaned,
		Name:      filepath.Base(cleaned),
		IsPrivate: v.IsPrivatePath(cleaned),
		Children:  []*model.NotebookNode{},
	}, nil
}

// DeleteNotebook 把整個筆記本資料夾移入 .trash，裡面的筆記與圖片一起走。
func (v *VaultService) DeleteNotebook(nbPath string, privateUnlocked bool) error {
	cleaned := strings.Trim(filepath.ToSlash(strings.TrimSpace(nbPath)), "/")
	if cleaned == "" || strings.Contains(cleaned, "..") || strings.Contains(cleaned, ":") {
		return ErrInvalidRelPath
	}
	prefix := strings.Trim(filepath.ToSlash(v.privateFolderPrefix), "/")
	if prefix != "" && strings.EqualFold(cleaned, prefix) {
		return fmt.Errorf("%w: 不能刪除私密區根目錄", ErrInvalidRelPath)
	}
	if v.IsPrivatePath(cleaned) && !privateUnlocked {
		return ErrPrivateLocked
	}

	abs, err := v.safeVaultAbsPath(cleaned)
	if err != nil {
		return err
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrNoteNotFound
		}
		return err
	}
	if !info.IsDir() {
		return ErrInvalidRelPath
	}

	// 先收集筆記本內筆記的 noteId：托管附件在 vault 根 attachments/<noteId>/，不隨資料夾移動，
	// 刪除時要一併移進垃圾桶（否則清空垃圾桶後仍殘留，也無法透過 UI 清除）。
	managedIDs := v.collectNotebookManagedAssetIDs(abs)
	trashAbs := filepath.Join(v.rootPath, ".trash", fmt.Sprintf("%d_%s", time.Now().UnixNano(), filepath.Base(abs)))
	if err := os.MkdirAll(filepath.Dir(trashAbs), 0o755); err != nil {
		return err
	}
	if v.dirWatcher != nil {
		v.dirWatcher.ReleaseDir(abs)
	}
	if err := os.Rename(abs, trashAbs); err != nil {
		if v.dirWatcher != nil {
			v.dirWatcher.WatchDir(abs)
		}
		return err
	}
	_ = writeTrashManifest(trashAbs, trashManifest{Kind: "notebook", OriginalPath: cleaned})
	for _, id := range managedIDs {
		src := v.managedAssetDir(id)
		if info, statErr := os.Stat(src); statErr != nil || !info.IsDir() {
			continue
		}
		dst := filepath.Join(trashAbs, trashNotebookManagedDir, id)
		if mergeErr := v.mergeDirInto(src, dst); mergeErr != nil {
			slog.Warn("trash notebook managed asset dir failed", "notebook", cleaned, "id", id, "err", mergeErr)
		}
	}
	if err := v.store.DeleteByPrefix(cleaned); err != nil {
		return err
	}
	if v.onSSE != nil {
		v.onSSE("index_rebuilt", cleaned)
	}
	return nil
}

// collectNotebookManagedAssetIDs 走訪筆記本目錄，收集底下筆記的永久 noteId（含舊筆記的路徑雜湊）。
func (v *VaultService) collectNotebookManagedAssetIDs(nbAbs string) []string {
	seen := map[string]struct{}{}
	_ = filepath.WalkDir(nbAbs, func(absPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if absPath == nbAbs {
				return nil
			}
			lower := strings.ToLower(d.Name())
			if strings.HasPrefix(lower, ".") {
				return filepath.SkipDir
			}
			if _, ignored := v.ignoreDirs[lower]; ignored {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".md") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel, err := filepath.Rel(v.rootPath, absPath)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		raw, err := os.ReadFile(absPath)
		if err != nil {
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(relSlash))
		if dir == "." {
			dir = ""
		}
		parsed, err := mdnote.ParseBytes(raw, "", dir, time.Time{})
		if err != nil || parsed == nil {
			return nil
		}
		if id := effectiveNoteID(relSlash, parsed.NoteID); validNoteAssetID(id) {
			seen[id] = struct{}{}
		}
		return nil
	})
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	return ids
}

// ListTrash 列出 .trash 目前這一層。名稱會去掉刪除時加上的時間前綴。
func (v *VaultService) ListTrash(rel string, privateUnlocked bool) ([]model.TrashItem, error) {
	cleaned := strings.Trim(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	if cleaned == "" {
		cleaned = ".trash"
	}
	if cleaned != ".trash" && !strings.HasPrefix(cleaned, ".trash/") {
		return nil, ErrInvalidRelPath
	}
	if strings.Contains(cleaned, "..") {
		return nil, ErrInvalidRelPath
	}
	if v.IsPrivatePath(cleaned) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}
	abs, err := v.safeVaultAbsPath(cleaned)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return []model.TrashItem{}, nil
		}
		return nil, err
	}

	items := make([]model.TrashItem, 0, len(entries))
	atRoot := cleaned == ".trash"
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		kind := "file"
		size := info.Size()
		switch {
		case entry.IsDir():
			kind = "folder"
			size = 0
		case strings.EqualFold(filepath.Ext(name), ".md"):
			kind = "note"
		default:
			switch classifyAssetKind(name) {
			case "image":
				kind = "image"
			case "pdf":
				kind = "pdf"
			}
		}
		item := model.TrashItem{
			Name:       trashDisplayName(name),
			Path:       cleaned + "/" + name,
			Kind:       kind,
			Size:       size,
			ModifiedAt: info.ModTime().Format(time.RFC3339),
		}
		if atRoot {
			desc := v.describeTrashEntry(abs, entry)
			if desc.Restorable {
				if v.IsPrivatePath(desc.OriginalPath) && !privateUnlocked {
					continue
				}
				item.ID = name
				item.OriginalPath = desc.OriginalPath
				item.Restorable = true
				item.Kind = desc.Kind
				if desc.NoteFile != "" {
					item.Name = desc.NoteFile
					if entry.IsDir() {
						item.Path = cleaned + "/" + name + "/" + desc.NoteFile
					}
				} else if desc.OriginalPath != "" {
					item.Name = filepath.Base(filepath.FromSlash(desc.OriginalPath))
				}
				if desc.Kind == "notebook" {
					item.Kind = "folder"
				}
			}
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Restorable != items[j].Restorable {
			return items[i].Restorable
		}
		if (items[i].Kind == "folder") != (items[j].Kind == "folder") {
			return items[i].Kind == "folder"
		}
		if (items[i].Kind == "note") != (items[j].Kind == "note") {
			return items[i].Kind == "note"
		}
		return items[i].ModifiedAt > items[j].ModifiedAt
	})
	return items, nil
}

func trashDisplayName(name string) string {
	idx := strings.IndexByte(name, '_')
	if idx <= 0 || idx > 19 {
		return name
	}
	for _, r := range name[:idx] {
		if r < '0' || r > '9' {
			return name
		}
	}
	rest := name[idx+1:]
	if rest == "" {
		return name
	}
	return rest
}

func (v *VaultService) ListNotes(f ftsindex.ListFilter, privateUnlocked bool) (model.PaginatedNotes, error) {
	if f.Notebook != "" && v.IsPrivatePath(f.Notebook) && !privateUnlocked {
		return model.PaginatedNotes{}, ErrPrivateLocked
	}
	if !privateUnlocked {
		f.IncludePrivate = false
	}

	docs, total, err := v.store.List(f)
	if err != nil {
		return model.PaginatedNotes{}, err
	}

	items := make([]model.NoteSummary, 0, len(docs))
	for _, d := range docs {
		s := toSummary(d)
		if !v.privateZoneEnabled {
			// 私密區停用時，索引中舊的 isPrivate 旗標不再有意義，一律視為一般筆記
			s.IsPrivate = false
		}
		items = append(items, s)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	return model.PaginatedNotes{
		Items:  items,
		Total:  total,
		Offset: f.Offset,
		Limit:  limit,
	}, nil
}

func (v *VaultService) Search(query string, privateUnlocked bool, limit int) ([]ftsindex.SearchHit, error) {
	return v.SearchScoped(query, ftsindex.SearchScope{}, privateUnlocked, limit)
}

// SearchScoped 只在指定路徑範圍內做全文檢索（分享閱讀用）。
// 範圍條件由索引層套用，範圍外筆記的內容不會離開伺服器。
func (v *VaultService) SearchScoped(query string, scope ftsindex.SearchScope, privateUnlocked bool, limit int) ([]ftsindex.SearchHit, error) {
	hits, err := v.store.SearchScoped(query, scope, privateUnlocked, limit)
	if err != nil {
		return nil, err
	}
	if !v.privateZoneEnabled {
		// 私密區停用時，索引中舊的 isPrivate 旗標不再有意義
		for i := range hits {
			hits[i].IsPrivate = false
		}
	}
	return hits, nil
}

func (v *VaultService) CountPrivateMatches(query string) (int, error) {
	return v.store.CountPrivateMatches(query)
}

func (v *VaultService) ListTags(privateUnlocked bool) ([]ftsindex.TagCount, error) {
	return v.store.ListTags(privateUnlocked)
}

func (v *VaultService) GetNote(relPath string, privateUnlocked bool) (*model.NoteDetail, error) {
	relSlash := normalizeRelPath(relPath)
	if relSlash == "" {
		return nil, ErrInvalidRelPath
	}
	if v.IsPrivatePath(relSlash) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}

	absPath, err := v.safeVaultAbsPath(relSlash)
	if err != nil {
		return nil, err
	}
	parsed, _, err := mdnote.ParseFile(absPath, relSlash)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoteNotFound
		}
		return nil, err
	}

	attachments := v.collectNoteAttachments(relSlash, absPath, parsed.NoteID, parsed.ReferencedAssets)
	thumbStatus := ftsindex.ThumbNone
	if strings.TrimSpace(parsed.ThumbnailAsset) != "" {
		thumbStatus = ftsindex.ThumbPending
	}
	if meta, ok, _ := v.store.GetMeta(relSlash); ok {
		thumbStatus = meta.ThumbStatus
		if thumbStatus == "" {
			if strings.TrimSpace(meta.ThumbnailAsset) == "" {
				thumbStatus = ftsindex.ThumbNone
			} else {
				thumbStatus = ftsindex.ThumbPending
			}
		}
	}
	return &model.NoteDetail{
		NoteSummary: model.NoteSummary{
			Path:           relSlash,
			Title:          parsed.Title,
			Notebook:       parsed.Notebook,
			Tags:           parsed.Tags,
			Starred:        parsed.Starred,
			Created:        parsed.Created,
			Modified:       parsed.Modified,
			Excerpt:        parsed.Excerpt,
			ThumbnailAsset: parsed.ThumbnailAsset,
			ThumbStatus:    thumbStatus,
			HasAttachments: len(attachments) > 0,
			IsPrivate:      v.IsPrivatePath(relSlash),
			ETag:           parsed.ETag,
		},
		Content:     parsed.Body,
		ExtraMeta:   parsed.ExtraMeta,
		Attachments: attachments,
	}, nil
}

func (v *VaultService) CreateNote(req model.SaveNoteRequest, privateUnlocked bool) (*model.NoteDetail, error) {
	notebook := strings.Trim(filepath.ToSlash(strings.TrimSpace(req.Notebook)), "/")
	if strings.Contains(notebook, "..") || strings.Contains(notebook, ":") {
		return nil, ErrInvalidRelPath
	}
	if v.IsPrivatePath(notebook) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}

	safeName := sanitizeFilename(req.Title)
	if safeName == "" {
		safeName = "未命名筆記"
	}

	relDir := notebook
	candidateRel := safeName + ".md"
	if relDir != "" {
		candidateRel = relDir + "/" + candidateRel
	}

	for idx := 2; idx < 500; idx++ {
		absCheck, err := v.safeVaultAbsPath(candidateRel)
		if err != nil {
			return nil, err
		}
		if _, statErr := os.Stat(absCheck); os.IsNotExist(statErr) {
			break
		}
		numbered := fmt.Sprintf("%s (%d).md", safeName, idx)
		if relDir != "" {
			candidateRel = relDir + "/" + numbered
		} else {
			candidateRel = numbered
		}
	}

	nowStr := time.Now().Format(mdnote.TimeLayout)
	rawBytes, err := mdnote.SerializeWithNoteID(nil, strings.TrimSpace(req.Title), notebook, nowStr, nowStr, req.Tags, req.Content, req.Starred, newNoteID())
	if err != nil {
		return nil, err
	}

	if err := v.checkQuota(int64(len(rawBytes))); err != nil {
		return nil, err
	}

	absTarget, err := v.safeVaultAbsPath(candidateRel)
	if err != nil {
		return nil, err
	}

	etag := mdnote.ComputeETag(rawBytes)
	v.markSelfWrite(candidateRel, etag)

	if _, err := mdnote.WriteFileAtomic(absTarget, rawBytes); err != nil {
		return nil, err
	}

	if doc, err := v.buildIndexedDoc(absTarget, candidateRel); err == nil {
		_ = v.upsertIndexed(*doc)
	}
	return v.GetNote(candidateRel, privateUnlocked)
}

func (v *VaultService) UpdateNote(relPath string, req model.SaveNoteRequest, privateUnlocked bool) (*model.NoteDetail, error) {
	relSlash := normalizeRelPath(relPath)
	if relSlash == "" {
		return nil, ErrInvalidRelPath
	}
	if relSlash == ".trash" || strings.HasPrefix(relSlash, ".trash/") {
		return nil, fmt.Errorf("%w: 垃圾桶中的筆記不能編輯，請先還原", ErrInvalidRelPath)
	}
	if v.IsPrivatePath(relSlash) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}

	absPath, err := v.safeVaultAbsPath(relSlash)
	if err != nil {
		return nil, err
	}

	existingRaw, err := os.ReadFile(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoteNotFound
		}
		return nil, err
	}

	if req.ExpectedETag != "" && mdnote.ComputeETag(existingRaw) != req.ExpectedETag {
		return nil, ErrETagConflict
	}

	existingParsed, err := mdnote.ParseBytes(existingRaw, strings.TrimSpace(req.Title), "", time.Now())
	if err != nil {
		return nil, err
	}

	dir := filepath.ToSlash(filepath.Dir(relSlash))
	if dir == "." {
		dir = ""
	}
	nowStr := time.Now().Format(mdnote.TimeLayout)
	// 第一次儲存舊筆記時就把穩定 noteId 寫進 frontmatter（沒有 noteId 的舊筆記沿用目前路徑雜湊，
	// 與上傳附件時使用的 effective noteId 一致），之後搬移就不再依賴路徑。
	noteID := existingParsed.NoteID
	if !validNoteAssetID(noteID) {
		noteID = noteAssetID(relSlash)
	}
	newBytes, err := mdnote.SerializeWithNoteID(
		existingRaw,
		strings.TrimSpace(req.Title),
		dir,
		existingParsed.Created,
		nowStr,
		req.Tags,
		req.Content,
		req.Starred,
		noteID,
	)
	if err != nil {
		return nil, err
	}

	delta := int64(len(newBytes)) - int64(len(existingRaw))
	if delta > 0 {
		if err := v.checkQuota(delta); err != nil {
			return nil, err
		}
	}

	etag := mdnote.ComputeETag(newBytes)
	v.markSelfWrite(relSlash, etag)

	if _, err := mdnote.WriteFileAtomic(absPath, newBytes); err != nil {
		return nil, err
	}

	if doc, err := v.buildIndexedDoc(absPath, relSlash); err == nil {
		_ = v.upsertIndexed(*doc)
	}
	return v.GetNote(relSlash, privateUnlocked)
}

// MoveNote 支援將筆記移動至其他筆記本或重新命名檔案。
// 附件策略：
//   - 托管型附件（frontmatter 有 noteId，實體在 vault 根目錄 attachments/<noteId>/）
//     完全不用動，也不會改寫內文連結。
//   - 匯入或舊式的可攜式相對附件，只有在「跨目錄搬移」時才延遲納管：
//     獨占檔案搬進托管目錄、共用檔案複製一份，並改寫本篇的連結。
//   - 目錄本身改名由 RenameNotebook 整棵子樹 rename，不在這裡逐檔處理。
func (v *VaultService) MoveNote(relPath string, req model.MoveNoteRequest, privateUnlocked bool) (*model.NoteDetail, error) {
	srcRel := normalizeRelPath(relPath)
	if srcRel == "" {
		return nil, ErrInvalidRelPath
	}
	targetNB := strings.Trim(filepath.ToSlash(strings.TrimSpace(req.TargetNotebook)), "/")
	if strings.Contains(targetNB, "..") || strings.Contains(targetNB, ":") {
		return nil, ErrInvalidRelPath
	}

	if (v.IsPrivatePath(srcRel) || v.IsPrivatePath(targetNB)) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}

	srcAbs, err := v.safeVaultAbsPath(srcRel)
	if err != nil {
		return nil, err
	}
	parsed, _, err := mdnote.ParseFile(srcAbs, srcRel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoteNotFound
		}
		return nil, err
	}

	newTitle := strings.TrimSpace(req.NewTitle)
	if newTitle == "" {
		newTitle = parsed.Title
	}
	fileBase := filepath.Base(srcRel)
	if req.NewTitle != "" {
		safe := sanitizeFilename(newTitle)
		if safe != "" {
			fileBase = safe + ".md"
		}
	}

	dstRel := fileBase
	if targetNB != "" {
		dstRel = targetNB + "/" + fileBase
	}
	if dstRel == srcRel && newTitle == parsed.Title {
		return v.GetNote(srcRel, privateUnlocked)
	}

	// 目標資料夾已有同名筆記時自動改成「檔名 (2).md」「檔名 (3).md」…，不覆蓋也不中斷：
	// 拖曳搬移常會遇到兩個資料夾都有「筆記.md」，明確報錯會讓批次搬移卡住。
	dstRel, err = v.uniqueNoteDestination(dstRel, srcRel)
	if err != nil {
		return nil, err
	}
	dstAbs, err := v.safeVaultAbsPath(dstRel)
	if err != nil {
		return nil, err
	}

	srcDir := filepath.Dir(srcAbs)
	dstDir := filepath.Dir(dstAbs)

	// 決定穩定 noteId：已有就用；沒有時沿用目前路徑雜湊（與舊式 attachments/<hash>/ 一致），
	// 原本 attachments/<hash>/... 的連結不用改寫，只是把目錄搬到根目錄托管。
	noteID := effectiveNoteID(srcRel, parsed.NoteID)

	// 若舊式 <筆記目錄>/attachments/<noteId>/ 還在（例如先前只是更新過筆記、或目錄改名過），
	// 先搬到根目錄托管位置，這樣 refs attachments/<noteId>/... 搬到哪裡都能解析。
	if legacySrc := filepath.Join(srcDir, "attachments", noteID); validNoteAssetID(noteID) {
		if info, statErr := os.Stat(legacySrc); statErr == nil && info.IsDir() {
			if err := v.mergeDirInto(legacySrc, v.managedAssetDir(noteID)); err != nil {
				slog.Warn("adopt legacy asset dir failed", "note", srcRel, "dir", legacySrc, "err", err)
			}
		}
	}

	body := parsed.Body
	// 跨目錄搬移：把仍為相對路徑的可攜式附件延遲納管，避免相對連結斷掉。
	if srcDir != dstDir {
		rewrites := v.adoptPortableAssets(srcRel, srcDir, noteID, parsed.ReferencedAssets)
		if len(rewrites) > 0 {
			body = rewriteNoteAssetRefs(body, rewrites)
		}
	}

	existingRaw, err := os.ReadFile(srcAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoteNotFound
		}
		return nil, err
	}
	nowStr := time.Now().Format(mdnote.TimeLayout)
	newBytes, err := mdnote.SerializeWithNoteID(existingRaw, newTitle, targetNB, parsed.Created, nowStr, parsed.Tags, body, parsed.Starred, noteID)
	if err != nil {
		return nil, err
	}

	// 大小寫不敏感檔案系統上，僅大小寫不同的路徑指向同一個檔：不可在寫入後刪掉 srcAbs，
	// 否則會把剛寫好的筆記刪掉。這種情況改以 rename 套用新的大小寫。
	sameFile := false
	if dstAbs != srcAbs {
		if di, derr := os.Stat(dstAbs); derr == nil {
			if si, serr := os.Stat(srcAbs); serr == nil && os.SameFile(di, si) {
				sameFile = true
			}
		}
	}

	etag := mdnote.ComputeETag(newBytes)
	v.markSelfWrite(dstRel, etag)

	if _, err := mdnote.WriteFileAtomic(dstAbs, newBytes); err != nil {
		return nil, err
	}
	if dstAbs != srcAbs {
		if sameFile {
			_ = os.Rename(srcAbs, dstAbs)
		} else {
			_ = os.Remove(srcAbs)
		}
		v.invalidateNoteThumb(srcRel)
		_ = v.store.Delete(srcRel)
	}
	if doc, err := v.buildIndexedDoc(dstAbs, dstRel); err == nil {
		_ = v.upsertIndexed(*doc)
	}
	return v.GetNote(dstRel, privateUnlocked)
}

// DeleteNote 安全刪除：移入 Vault 的 .trash/ 目錄
func (v *VaultService) DeleteNote(relPath string, privateUnlocked bool) error {
	relSlash := normalizeRelPath(relPath)
	if relSlash == "" {
		return ErrInvalidRelPath
	}
	if v.IsPrivatePath(relSlash) && !privateUnlocked {
		return ErrPrivateLocked
	}

	absPath, err := v.safeVaultAbsPath(relSlash)
	if err != nil {
		return err
	}
	if _, err := os.Stat(absPath); os.IsNotExist(err) {
		return ErrNoteNotFound
	}

	parsed, _, err := mdnote.ParseFile(absPath, relSlash)
	if err != nil {
		return err
	}

	base := strings.TrimSuffix(filepath.Base(absPath), filepath.Ext(absPath))
	entryDir := filepath.Join(v.rootPath, ".trash", fmt.Sprintf("%d_%s", time.Now().UnixNano(), base))
	if err := os.MkdirAll(entryDir, 0o755); err != nil {
		return err
	}
	if err := writeTrashManifest(entryDir, trashManifest{Kind: "note", OriginalPath: relSlash}); err != nil {
		_ = os.RemoveAll(entryDir)
		return err
	}
	if err := os.Rename(absPath, filepath.Join(entryDir, filepath.Base(absPath))); err != nil {
		_ = os.RemoveAll(entryDir)
		return err
	}
	noteDir := filepath.Dir(absPath)
	noteID := effectiveNoteID(relSlash, parsed.NoteID)
	v.trashManagedAssetDir(noteID, entryDir)
	// 舊式 <筆記目錄>/attachments/<id>/ 若還存在也一起收（與托管目錄可能二選一或同時存在）。
	// 不比較 noteAssetID(relSlash)：筆記有 frontmatter noteId（或改名後）時兩者不同，仍要清掉舊式目錄。
	v.trashNoteAssetDir(noteDir, noteID, entryDir)
	if legacyID := noteAssetID(relSlash); legacyID != noteID {
		v.trashNoteAssetDir(noteDir, legacyID, entryDir)
	}
	v.trashExclusiveAssets(relSlash, noteDir, noteID, parsed.ReferencedAssets, entryDir)

	v.invalidateNoteThumb(relSlash)
	return v.store.Delete(relSlash)
}

func (v *VaultService) trashNoteAssetDir(noteDir, id, entryDir string) {
	if !validNoteAssetID(id) {
		return
	}
	abs := filepath.Join(noteDir, "attachments", id)
	v.moveDirIntoTrash(abs, id, entryDir)
}

// trashManagedAssetDir 把根目錄托管附件 attachments/<noteId>/ 移進垃圾桶項目。
func (v *VaultService) trashManagedAssetDir(id, entryDir string) {
	if !validNoteAssetID(id) {
		return
	}
	v.moveDirIntoTrash(v.managedAssetDir(id), id, entryDir)
}

func (v *VaultService) moveDirIntoTrash(abs, id, entryDir string) {
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return
	}
	trashAbs := filepath.Join(entryDir, "attachments", id)
	if err := os.MkdirAll(filepath.Dir(trashAbs), 0o755); err != nil {
		return
	}
	if _, statErr := os.Stat(trashAbs); statErr == nil {
		_ = v.mergeDirInto(abs, trashAbs)
		return
	}
	if err := os.Rename(abs, trashAbs); err != nil {
		_ = v.mergeDirInto(abs, trashAbs)
	}
}

// trashExclusiveAssets 把可攜式（相對筆記目錄）附件中「沒有其他筆記引用」的檔案移進垃圾桶。
// 托管型附件由 trashManagedAssetDir 整個目錄處理，這裡跳過。
func (v *VaultService) trashExclusiveAssets(noteRel, noteDir, noteID string, refs []string, entryDir string) {
	seen := map[string]struct{}{}
	var refCounts map[string]int
	for _, ref := range refs {
		norm := normalizeAssetRef(ref)
		if norm == "" {
			continue
		}
		if id, _, ok := splitManagedAssetRef(norm); ok && noteID != "" && id == noteID {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}

		abs := filepath.Clean(filepath.Join(noteDir, filepath.FromSlash(norm)))
		if !isPathWithinRoot(v.rootPath, abs) {
			continue
		}
		if err := checkSymlinkWithinRoot(v.rootPath, abs); err != nil {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			continue
		}
		if refCounts == nil {
			refCounts = v.collectVaultAssetRefCounts(noteRel)
		}
		if rel, relErr := filepath.Rel(v.rootPath, abs); relErr == nil && refCounts[filepath.ToSlash(rel)] > 0 {
			continue
		}

		trashAbs := filepath.Join(entryDir, filepath.FromSlash(norm))
		if err := os.MkdirAll(filepath.Dir(trashAbs), 0o755); err != nil {
			continue
		}
		_ = os.Rename(abs, trashAbs)
	}
}

// collectVaultAssetRefCounts 統計全庫（略過 .trash 等隱藏／忽略目錄）各 .md 引用的附件 vault 相對路徑次數。
// excludeRel 用於排除呼叫端自己（例如正在搬移／刪除的筆記）。
func (v *VaultService) collectVaultAssetRefCounts(excludeRel string) map[string]int {
	counts := map[string]int{}
	_ = filepath.WalkDir(v.rootPath, func(absPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if absPath == v.rootPath {
				return nil
			}
			nameLower := strings.ToLower(d.Name())
			if strings.HasPrefix(nameLower, ".") {
				return filepath.SkipDir
			}
			if _, ignored := v.ignoreDirs[nameLower]; ignored {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".md") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel, err := filepath.Rel(v.rootPath, absPath)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == excludeRel {
			return nil
		}
		raw, err := os.ReadFile(absPath)
		if err != nil {
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(relSlash))
		if dir == "." {
			dir = ""
		}
		base := filepath.Base(relSlash)
		parsed, err := mdnote.ParseBytes(raw, strings.TrimSuffix(base, filepath.Ext(base)), dir, time.Time{})
		if err != nil {
			return nil
		}
		noteID := effectiveNoteID(relSlash, parsed.NoteID)
		for _, ref := range parsed.ReferencedAssets {
			if vaultRel, ok := resolveAssetVaultRel(relSlash, noteID, ref); ok {
				counts[vaultRel]++
			}
		}
		return nil
	})
	return counts
}

// ResolveAssetAbsPath 安全解析附件實體路徑，支援兩種引用：
//  1. 托管型：attachments/<noteId>/... 且 noteId 等於該筆記 frontmatter 的 noteId
//     → 實體在 vault 根目錄 attachments/<noteId>/（優先）；
//  2. 可攜式：相對於筆記所在目錄（匯入／舊資料相容）。
//
// 一律防止目錄穿越並強制驗證 _private 鎖。
func (v *VaultService) ResolveAssetAbsPath(noteRelPath, assetRelPath string, privateUnlocked bool) (string, error) {
	noteSlash := normalizeRelPath(noteRelPath)
	normRef := normalizeAssetRef(assetRelPath)
	if noteSlash == "" || normRef == "" {
		return "", ErrInvalidRelPath
	}
	if v.IsPrivatePath(noteSlash) && !privateUnlocked {
		return "", ErrPrivateLocked
	}

	noteAbs, err := v.safeVaultAbsPath(noteSlash)
	if err != nil {
		return "", err
	}
	noteID := v.readNoteID(noteSlash, noteAbs)
	targetAbs, err := v.resolveAssetAbsForNote(noteSlash, noteAbs, noteID, normRef)
	if err != nil {
		return "", err
	}
	relToVault, err := filepath.Rel(v.rootPath, targetAbs)
	if err != nil || relToVault == "." || strings.HasPrefix(relToVault, "..") || filepath.IsAbs(relToVault) {
		return "", ErrInvalidRelPath
	}
	if err := checkSymlinkWithinRoot(v.rootPath, targetAbs); err != nil {
		return "", ErrInvalidRelPath
	}
	if v.IsPrivatePath(filepath.ToSlash(relToVault)) && !privateUnlocked {
		return "", ErrPrivateLocked
	}
	if _, err := os.Stat(targetAbs); os.IsNotExist(err) {
		return "", os.ErrNotExist
	}
	return targetAbs, nil
}

// resolveAssetAbsForNote 依「托管型（frontmatter noteId）→ 可攜式（相對於筆記目錄）」順序解析附件位置。
// 不檢查私密鎖與最終存在性（呼叫端負責）。
func (v *VaultService) resolveAssetAbsForNote(noteRel, noteAbs, noteID, normRef string) (string, error) {
	if noteID == "" {
		noteID = effectiveNoteID(noteRel, "")
	}
	if id, rest, ok := splitManagedAssetRef(normRef); ok {
		if noteID != "" && id == noteID {
			managed := filepath.Clean(filepath.Join(v.managedAssetDir(id), filepath.FromSlash(rest)))
			if isPathWithinRoot(v.rootPath, managed) {
				if _, err := os.Stat(managed); err == nil {
					return managed, nil
				}
			}
			// 托管目錄不存在時退回舊式相對位置（例如垃圾桶內、尚未遷移）
		}
	}
	target := filepath.Clean(filepath.Join(filepath.Dir(noteAbs), filepath.FromSlash(normRef)))
	if !isPathWithinRoot(v.rootPath, target) {
		return "", ErrInvalidRelPath
	}
	// 防止指向「別的筆記」托管目錄：根目錄筆記的相對路徑會直接落到共用的
	// attachments/<otherId>/，繞過 noteId 所有權與私密區檢查。
	if relTarget, relErr := filepath.Rel(v.rootPath, target); relErr == nil {
		if id, _, ok := splitManagedAssetRef(filepath.ToSlash(relTarget)); ok && id != noteID {
			return "", ErrInvalidRelPath
		}
	}
	return target, nil
}

func (v *VaultService) readNoteID(noteRel, noteAbs string) string {
	raw, err := os.ReadFile(noteAbs)
	if err != nil {
		return ""
	}
	dir := filepath.ToSlash(filepath.Dir(noteRel))
	if dir == "." {
		dir = ""
	}
	parsed, err := mdnote.ParseBytes(raw, "", dir, time.Time{})
	if err != nil || !validNoteAssetID(parsed.NoteID) {
		return ""
	}
	return parsed.NoteID
}

// effectiveNoteID：frontmatter 有合法 noteId 就用它；沒有的舊筆記沿用目前路徑雜湊，
// 讓尚未改寫 frontmatter 前上傳的托管附件也能立刻解析得到（之後儲存／搬移會固定進 frontmatter）。
func effectiveNoteID(noteRel, frontmatterID string) string {
	if validNoteAssetID(frontmatterID) {
		return frontmatterID
	}
	if rel := normalizeRelPath(noteRel); rel != "" {
		return noteAssetID(rel)
	}
	return ""
}

// SaveUploadedAsset 將貼上或拖曳的圖片/檔案存入該筆記的托管附件目錄 attachments/<noteId>/。
func (v *VaultService) SaveUploadedAsset(noteRelPath, originalFilename string, src io.Reader, privateUnlocked bool) (model.AttachmentInfo, error) {
	return v.writeNoteAsset(noteRelPath, originalFilename, src, privateUnlocked)
}

func (v *VaultService) writeNoteAsset(noteRelPath, originalFilename string, src io.Reader, privateUnlocked bool) (model.AttachmentInfo, error) {
	noteSlash := normalizeRelPath(noteRelPath)
	if noteSlash == "" {
		return model.AttachmentInfo{}, ErrInvalidRelPath
	}
	if v.IsPrivatePath(noteSlash) && !privateUnlocked {
		return model.AttachmentInfo{}, ErrPrivateLocked
	}

	noteAbs, err := v.safeVaultAbsPath(noteSlash)
	if err != nil {
		return model.AttachmentInfo{}, err
	}

	noteID := ""
	managed := true
	if _, statErr := os.Stat(noteAbs); statErr == nil {
		// 不在此改寫筆記檔（會讓編輯器手上的 ETag 過期）；僅用有效 noteId 決定托管目錄。
		noteID = effectiveNoteID(noteSlash, v.readNoteID(noteSlash, noteAbs))
		// 舊式 <筆記目錄>/attachments/<id>/ 趁機併入根目錄托管位置（同 id、同檔案系統 rename）。
		legacyDir := filepath.Join(filepath.Dir(noteAbs), "attachments", noteID)
		if info, legacyErr := os.Stat(legacyDir); legacyErr == nil && info.IsDir() {
			if mergeErr := v.mergeDirInto(legacyDir, v.managedAssetDir(noteID)); mergeErr != nil {
				slog.Warn("merge legacy asset dir failed", "note", noteSlash, "err", mergeErr)
			}
		}
	} else {
		// 筆記檔尚未存在（邊界情況）：沿用舊式相對目錄，維持可運作
		noteID = noteAssetID(noteSlash)
		managed = false
	}

	ext := filepath.Ext(originalFilename)
	base := strings.TrimSuffix(filepath.Base(originalFilename), ext)
	safeBase := sanitizeFilename(base)
	if safeBase == "" {
		safeBase = "asset"
	}
	finalName := fmt.Sprintf("%s_%s%s", time.Now().Format("20060102_150405"), safeBase, ext)

	relDir := "attachments/" + noteID
	var attDir string
	if managed {
		attDir = v.managedAssetDir(noteID)
	} else {
		attDir = filepath.Join(filepath.Dir(noteAbs), filepath.FromSlash(relDir))
	}
	if !isPathWithinRoot(v.rootPath, attDir) {
		return model.AttachmentInfo{}, ErrInvalidRelPath
	}
	if err := checkSymlinkWithinRoot(v.rootPath, attDir); err != nil {
		return model.AttachmentInfo{}, ErrInvalidRelPath
	}

	data, err := io.ReadAll(io.LimitReader(src, 100<<20)) // 上限 100MB
	if err != nil {
		return model.AttachmentInfo{}, err
	}
	if err := v.checkQuota(int64(len(data))); err != nil {
		return model.AttachmentInfo{}, err
	}

	if err := os.MkdirAll(attDir, 0o755); err != nil {
		return model.AttachmentInfo{}, err
	}

	dstAbs := filepath.Join(attDir, finalName)
	if _, err := mdnote.WriteFileAtomic(dstAbs, data); err != nil {
		return model.AttachmentInfo{}, err
	}

	info, err := os.Stat(dstAbs)
	if err != nil {
		return model.AttachmentInfo{}, err
	}

	return model.AttachmentInfo{
		Name:       finalName,
		RelPath:    relDir + "/" + finalName,
		Size:       info.Size(),
		Kind:       classifyAssetKind(finalName),
		ModifiedAt: info.ModTime().Format(time.RFC3339),
	}, nil
}

func (v *VaultService) IsPrivatePath(relSlash string) bool {
	if !v.privateZoneEnabled || v.privateFolderPrefix == "" {
		return false
	}
	cleaned := strings.Trim(filepath.ToSlash(relSlash), "/")
	if strings.HasPrefix(cleaned, ".trash/") {
		if orig, ok := v.trashOriginalPath(cleaned); ok {
			cleaned = orig
		}
	}
	prefix := strings.Trim(filepath.ToSlash(v.privateFolderPrefix), "/")
	return strings.EqualFold(cleaned, prefix) || strings.HasPrefix(strings.ToLower(cleaned), strings.ToLower(prefix)+"/")
}

func (v *VaultService) buildIndexedDoc(absPath, relSlash string) (*ftsindex.IndexedDocument, error) {
	parsed, info, err := mdnote.ParseFile(absPath, relSlash)
	if err != nil {
		return nil, err
	}
	return &ftsindex.IndexedDocument{
		Path:           relSlash,
		Title:          parsed.Title,
		Notebook:       parsed.Notebook,
		Tags:           parsed.Tags,
		Starred:        parsed.Starred,
		Created:        parsed.Created,
		Modified:       parsed.Modified,
		Excerpt:        parsed.Excerpt,
		PlainText:      parsed.PlainText,
		ThumbnailAsset: parsed.ThumbnailAsset,
		HasAttachments: len(parsed.ReferencedAssets) > 0,
		IsPrivate:      v.IsPrivatePath(relSlash),
		ETag:           parsed.ETag,
		MTimeUnix:      info.ModTime().Unix(),
	}, nil
}

func (v *VaultService) collectNoteAttachments(noteRel, noteAbs, noteID string, referenced []string) []model.AttachmentInfo {
	out := make([]model.AttachmentInfo, 0, len(referenced))
	seen := map[string]struct{}{}
	if !validNoteAssetID(noteID) {
		noteID = ""
	}

	for _, ref := range referenced {
		norm := normalizeAssetRef(ref)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		abs, err := v.resolveAssetAbsForNote(noteRel, noteAbs, noteID, norm)
		if err != nil {
			continue
		}
		if !isPathWithinRoot(v.rootPath, abs) {
			continue
		}
		if err := checkSymlinkWithinRoot(v.rootPath, abs); err != nil {
			continue
		}
		if info, err := os.Stat(abs); err == nil && !info.IsDir() {
			out = append(out, model.AttachmentInfo{
				Name:       filepath.Base(abs),
				RelPath:    norm,
				Size:       info.Size(),
				Kind:       classifyAssetKind(abs),
				ModifiedAt: info.ModTime().Format(time.RFC3339),
			})
		}
	}
	return out
}

func (v *VaultService) safeVaultAbsPath(relSlash string) (string, error) {
	if strings.ContainsRune(relSlash, '\x00') || strings.Contains(relSlash, ":") {
		return "", ErrInvalidRelPath
	}
	cleanedRel := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(relSlash, "/")))
	if cleanedRel == "." || strings.HasPrefix(cleanedRel, "..") || filepath.IsAbs(cleanedRel) {
		return "", ErrInvalidRelPath
	}
	abs := filepath.Join(v.rootPath, cleanedRel)
	if !isPathWithinRoot(v.rootPath, abs) {
		return "", ErrInvalidRelPath
	}
	if err := checkSymlinkWithinRoot(v.rootPath, abs); err != nil {
		return "", ErrInvalidRelPath
	}
	return abs, nil
}

func isPathWithinRoot(root, target string) bool {
	cRoot := filepath.Clean(root)
	cTarget := filepath.Clean(target)
	if filepath.IsAbs(cRoot) != filepath.IsAbs(cTarget) {
		if absR, err := filepath.Abs(cRoot); err == nil {
			cRoot = absR
		}
		if absT, err := filepath.Abs(cTarget); err == nil {
			cTarget = absT
		}
	}
	rel, err := filepath.Rel(cRoot, cTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func checkSymlinkWithinRoot(root, target string) error {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		resolvedRoot = filepath.Clean(root)
	}
	cur := filepath.Clean(target)
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolvedCur, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return ErrInvalidRelPath
			}
			if !isPathWithinRoot(resolvedRoot, resolvedCur) {
				return ErrInvalidRelPath
			}
			return nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil
		}
		cur = parent
	}
}

func (v *VaultService) markSelfWrite(relSlash, etag string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.recentWrites[relSlash] = etag
}

func normalizeRelPath(p string) string {
	s := strings.TrimSpace(filepath.ToSlash(p))
	s = strings.TrimPrefix(s, "/")
	if s == "" || strings.Contains(s, "..") || strings.Contains(s, ":") || strings.ContainsRune(s, '\x00') {
		return ""
	}
	return s
}

func sanitizeFilename(name string) string {
	replaced := unsafeFilenameChars.ReplaceAllString(strings.TrimSpace(name), "_")
	replaced = strings.ReplaceAll(replaced, " ", "_")
	replaced = strings.ReplaceAll(replaced, "　", "_")
	replaced = strings.TrimRight(replaced, ". ")
	return replaced
}

// noteAssetID 由筆記路徑算出固定目錄名。同一篇筆記的網頁抓圖都放在 attachments/<id>/。
func noteAssetID(relSlash string) string {
	sum := sha256.Sum256([]byte(normalizeRelPath(relSlash)))
	return "n" + hex.EncodeToString(sum[:5])
}

func validNoteAssetID(id string) bool {
	if len(id) != 11 || id[0] != 'n' {
		return false
	}
	for _, c := range id[1:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// newNoteID 產生隨機的永久 noteId（格式與舊式附件目錄名相同：n + 10 位十六進位）。
func newNoteID() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
		copy(b[:], sum[:5])
	}
	return "n" + hex.EncodeToString(b[:])
}

// managedAssetDir 是所有托管型附件的集中根目錄：<vault>/attachments/<noteId>。
func (v *VaultService) managedAssetDir(noteID string) string {
	return filepath.Join(v.rootPath, "attachments", noteID)
}

// normalizeAssetRef 正規化 Markdown 內的附件相對路徑（反斜線→斜線、去 ./、擋外部 URL 與路徑穿越）。
func normalizeAssetRef(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	for strings.HasPrefix(s, "./") {
		s = s[2:]
	}
	if s == "" || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "#") ||
		strings.ContainsRune(s, '\x00') || strings.Contains(s, ":") {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(lower, "data:") {
		return ""
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return ""
		}
	}
	return s
}

// splitManagedAssetRef 判斷引用是否為 attachments/<noteId>/<rest> 的托管形式。
func splitManagedAssetRef(norm string) (id, rest string, ok bool) {
	if !strings.HasPrefix(norm, "attachments/") {
		return "", "", false
	}
	remainder := strings.TrimPrefix(norm, "attachments/")
	idx := strings.Index(remainder, "/")
	if idx <= 0 || idx >= len(remainder)-1 {
		return "", "", false
	}
	id = remainder[:idx]
	if !validNoteAssetID(id) {
		return "", "", false
	}
	rest = remainder[idx+1:]
	if rest == "" || strings.HasPrefix(rest, "/") {
		return "", "", false
	}
	return id, rest, true
}

// resolveAssetVaultRel 把筆記內的附件引用換算成 vault 相對路徑（托管型優先，其餘相對於筆記目錄）。
func resolveAssetVaultRel(noteRel, noteID, ref string) (string, bool) {
	norm := normalizeAssetRef(ref)
	if norm == "" {
		return "", false
	}
	if id, rest, ok := splitManagedAssetRef(norm); ok && noteID != "" && id == noteID {
		return "attachments/" + id + "/" + rest, true
	}
	noteDir := ""
	if i := strings.LastIndex(noteRel, "/"); i >= 0 {
		noteDir = noteRel[:i]
	}
	joined := norm
	if noteDir != "" {
		joined = noteDir + "/" + norm
	}
	joined = filepath.ToSlash(filepath.Clean(filepath.FromSlash(joined)))
	if joined == "." || joined == ".." || strings.HasPrefix(joined, "../") {
		return "", false
	}
	// 托管形式但 noteId 不符時，不可換算成共用托管根目錄（例如根目錄筆記的相對路徑）。
	if id, _, ok := splitManagedAssetRef(joined); ok && id != noteID {
		return "", false
	}
	return joined, true
}

// uniqueNoteDestination 若目標位置已有同名筆記，於檔名後加上「(2)」「(3)」…避免覆蓋。
// 同一篇筆記原地改標題（srcRel == dstRel）不做改名；另外用目錄掃描做大小寫不敏感比對，
// 讓 macOS／Windows 等不區分大小寫的檔案系統行為一致。
func (v *VaultService) uniqueNoteDestination(dstRel, srcRel string) (string, error) {
	dstRel = normalizeRelPath(dstRel)
	srcRel = normalizeRelPath(srcRel)
	if dstRel == "" {
		return "", ErrInvalidRelPath
	}
	if dstRel == srcRel {
		return dstRel, nil
	}
	ext := filepath.Ext(dstRel)
	baseRel := strings.TrimSuffix(dstRel, ext)
	srcAbs, _ := v.safeVaultAbsPath(srcRel)
	var srcInfo os.FileInfo
	if srcAbs != "" {
		srcInfo, _ = os.Stat(srcAbs)
	}
	for i := 1; i < 1000; i++ {
		candRel := dstRel
		if i > 1 {
			candRel = fmt.Sprintf("%s (%d)%s", baseRel, i, ext)
		}
		candAbs, err := v.safeVaultAbsPath(candRel)
		if err != nil {
			return "", err
		}
		// 同一篇（含大小寫不同的自身）不算衝突
		if info, statErr := os.Stat(candAbs); statErr == nil {
			if srcInfo != nil && os.SameFile(info, srcInfo) {
				return candRel, nil
			}
			continue
		}
		if pathExistsFold(candAbs) {
			continue
		}
		return candRel, nil
	}
	return "", fmt.Errorf("目標位置已存在過多同名筆記：%s", dstRel)
}

// pathExistsFold 以大小寫不敏感方式檢查同目錄是否已有同名檔案（不分大小寫的檔案系統上
// os.Stat 對不同大小寫會直接命中，但 Linux 不會；用來避免跨平台行為不一致）。
func pathExistsFold(abs string) bool {
	entries, err := os.ReadDir(filepath.Dir(abs))
	if err != nil {
		return false
	}
	target := filepath.Base(abs)
	for _, e := range entries {
		if strings.EqualFold(e.Name(), target) {
			return true
		}
	}
	return false
}

// uniqueAssetDestination 若目標檔名已被占用，加上 _2、_3… 後綴避免覆蓋。
func uniqueAssetDestination(dstAbs, srcAbs string) string {
	if filepath.Clean(dstAbs) == filepath.Clean(srcAbs) {
		return dstAbs
	}
	if _, err := os.Stat(dstAbs); os.IsNotExist(err) {
		return dstAbs
	}
	ext := filepath.Ext(dstAbs)
	base := strings.TrimSuffix(filepath.Base(dstAbs), ext)
	dir := filepath.Dir(dstAbs)
	for i := 2; i < 1000; i++ {
		cand := filepath.Join(dir, fmt.Sprintf("%s_%d%s", base, i, ext))
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return dstAbs
}

// adoptPortableAssets 在筆記跨目錄搬移時，把仍為可攜式相對路徑的附件延遲納管到
// attachments/<noteId>/：獨占檔案直接搬、共用檔案複製一份，回傳 oldRef→newRef 的改寫表。
func (v *VaultService) adoptPortableAssets(srcRel, srcDir, noteID string, refs []string) map[string]string {
	rewrites := map[string]string{}
	if !validNoteAssetID(noteID) {
		return rewrites
	}
	var portable []string
	for _, ref := range refs {
		norm := normalizeAssetRef(ref)
		if norm == "" {
			continue
		}
		if id, _, ok := splitManagedAssetRef(norm); ok && id == noteID {
			continue
		}
		abs := filepath.Clean(filepath.Join(srcDir, filepath.FromSlash(norm)))
		if !isPathWithinRoot(v.rootPath, abs) {
			continue
		}
		if err := checkSymlinkWithinRoot(v.rootPath, abs); err != nil {
			continue
		}
		if info, err := os.Stat(abs); err != nil || info.IsDir() {
			continue
		}
		portable = append(portable, ref)
	}
	if len(portable) == 0 {
		return rewrites
	}

	refCounts := v.collectVaultAssetRefCounts(srcRel)
	adopted := map[string]string{} // srcAbs -> managedRel（空字串代表失敗）
	for _, ref := range portable {
		norm := normalizeAssetRef(ref)
		srcAtt := filepath.Clean(filepath.Join(srcDir, filepath.FromSlash(norm)))
		if newRel, done := adopted[srcAtt]; done {
			if newRel != "" {
				rewrites[ref] = newRel
			}
			continue
		}
		srcVaultRel, err := filepath.Rel(v.rootPath, srcAtt)
		if err != nil || strings.HasPrefix(srcVaultRel, "..") {
			adopted[srcAtt] = ""
			continue
		}
		srcVaultRel = filepath.ToSlash(srcVaultRel)
		exclusive := refCounts[srcVaultRel] == 0

		name := filepath.Base(srcAtt)
		dstRel := "attachments/" + noteID + "/" + name
		dstAbs, err := v.safeVaultAbsPath(dstRel)
		if err != nil {
			adopted[srcAtt] = ""
			continue
		}
		dstAbs = uniqueAssetDestination(dstAbs, srcAtt)
		dstRel = "attachments/" + noteID + "/" + filepath.Base(dstAbs)
		if err := os.MkdirAll(filepath.Dir(dstAbs), 0o755); err != nil {
			adopted[srcAtt] = ""
			continue
		}
		if exclusive {
			if err := os.Rename(srcAtt, dstAbs); err != nil {
				if copyErr := copyFileIfNotExists(srcAtt, dstAbs); copyErr != nil {
					adopted[srcAtt] = ""
					continue
				}
				_ = os.Remove(srcAtt)
			}
		} else {
			if err := copyFileIfNotExists(srcAtt, dstAbs); err != nil {
				adopted[srcAtt] = ""
				continue
			}
		}
		adopted[srcAtt] = dstRel
		rewrites[ref] = dstRel
	}
	return rewrites
}

// rewriteNoteAssetRefs 依改寫表替換 Markdown／HTML 內引用的附件路徑。
func rewriteNoteAssetRefs(body string, rewrites map[string]string) string {
	if len(rewrites) == 0 {
		return body
	}
	olds := make([]string, 0, len(rewrites))
	for old := range rewrites {
		olds = append(olds, old)
	}
	sort.Slice(olds, func(i, j int) bool { return len(olds[i]) > len(olds[j]) })
	for _, oldRef := range olds {
		newRef := rewrites[oldRef]
		if oldRef == "" || oldRef == newRef {
			continue
		}
		for _, pair := range [][2]string{
			{"](" + oldRef + ")", "](" + newRef + ")"},
			{"](" + oldRef + " ", "](" + newRef + " "},
			{"](" + oldRef + "\t", "](" + newRef + "\t"},
			{"](" + oldRef + "\n", "](" + newRef + "\n"},
			{"](<" + oldRef + ">)", "](<" + newRef + ">)"},
			{`="` + oldRef + `"`, `="` + newRef + `"`},
			{`='` + oldRef + `'`, `='` + newRef + `'`},
			{"]: " + oldRef, "]: " + newRef},
			{"]:\t" + oldRef, "]:\t" + newRef},
		} {
			body = strings.ReplaceAll(body, pair[0], pair[1])
		}
	}
	return body
}

// mergeDirInto 把 srcDir 的內容搬進 dstDir（同檔案系統 rename）；dstDir 已存在時逐項合併，同名衝突改名保留兩邊。
func (v *VaultService) mergeDirInto(srcDir, dstDir string) error {
	if _, err := os.Stat(srcDir); os.IsNotExist(err) {
		return nil
	}
	if _, err := os.Stat(dstDir); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(dstDir), 0o755); err != nil {
			return err
		}
		return os.Rename(srcDir, dstDir)
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		src := filepath.Join(srcDir, entry.Name())
		dst := filepath.Join(dstDir, entry.Name())
		if entry.IsDir() {
			if err := v.mergeDirInto(src, dst); err != nil {
				return err
			}
			continue
		}
		if _, statErr := os.Stat(dst); statErr == nil {
			dst = uniqueAssetDestination(dst, src)
		}
		if err := os.Rename(src, dst); err != nil {
			if copyErr := copyFileIfNotExists(src, dst); copyErr != nil {
				return err
			}
			_ = os.Remove(src)
		}
	}
	_ = os.Remove(srcDir)
	return nil
}

func validateNotebookSegment(name string) error {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") ||
		strings.ContainsAny(name, `/\:`) || strings.ContainsRune(name, '\x00') {
		return ErrInvalidRelPath
	}
	return nil
}

// RenameNotebook 重新命名筆記本資料夾（整棵子樹一次 rename）。
// 底下筆記的路徑前綴會跟著改、索引與 frontmatter 的 notebook 會更新；
// 托管型附件在 vault 根目錄 attachments/<noteId>/，靠 noteId 解析，不需要搬也不需要改連結；
// 可攜式相對附件跟著子樹一起移動，相對位置不變。
func (v *VaultService) RenameNotebook(nbPath, newName string, privateUnlocked bool) (*model.NotebookNode, error) {
	cleaned := strings.Trim(filepath.ToSlash(strings.TrimSpace(nbPath)), "/")
	if cleaned == "" || strings.Contains(cleaned, "..") || strings.Contains(cleaned, ":") {
		return nil, ErrInvalidRelPath
	}
	newName = strings.TrimSpace(newName)
	if err := validateNotebookSegment(newName); err != nil {
		return nil, err
	}
	prefix := strings.Trim(filepath.ToSlash(v.privateFolderPrefix), "/")
	if prefix != "" && strings.EqualFold(cleaned, prefix) {
		return nil, fmt.Errorf("%w: 不能重新命名私密區根目錄", ErrInvalidRelPath)
	}
	if v.IsPrivatePath(cleaned) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}

	parent := filepath.ToSlash(filepath.Dir(cleaned))
	if parent == "." {
		parent = ""
	}
	dstRel := newName
	if parent != "" {
		dstRel = parent + "/" + newName
	}
	return v.relocateNotebook(cleaned, dstRel, privateUnlocked)
}

// MoveNotebook 把筆記本資料夾（整棵子樹）搬到另一個筆記本底下；targetParent 為空字串＝搬到根目錄。
func (v *VaultService) MoveNotebook(nbPath, targetParent string, privateUnlocked bool) (*model.NotebookNode, error) {
	cleaned := strings.Trim(filepath.ToSlash(strings.TrimSpace(nbPath)), "/")
	if cleaned == "" || strings.Contains(cleaned, "..") || strings.Contains(cleaned, ":") {
		return nil, ErrInvalidRelPath
	}
	target := strings.Trim(filepath.ToSlash(strings.TrimSpace(targetParent)), "/")
	if strings.Contains(target, "..") || strings.Contains(target, ":") {
		return nil, ErrInvalidRelPath
	}
	prefix := strings.Trim(filepath.ToSlash(v.privateFolderPrefix), "/")
	if prefix != "" && strings.EqualFold(cleaned, prefix) {
		return nil, fmt.Errorf("%w: 不能移動私密區根目錄", ErrInvalidRelPath)
	}
	if target == cleaned || strings.HasPrefix(target+"/", cleaned+"/") {
		return nil, fmt.Errorf("%w: 不能把筆記本移到自己或自己的子資料夾底下", ErrInvalidRelPath)
	}
	if target != "" {
		targetAbs, err := v.safeVaultAbsPath(target)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(targetAbs)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, ErrNoteNotFound
			}
			return nil, err
		}
		if !info.IsDir() {
			return nil, ErrInvalidRelPath
		}
	}
	dstRel := filepath.Base(cleaned)
	if target != "" {
		dstRel = target + "/" + dstRel
	}
	return v.relocateNotebook(cleaned, dstRel, privateUnlocked)
}

// relocateNotebook 把 cleaned 整棵子樹 rename 到 dstRel，並同步索引與 frontmatter 的 notebook。
func (v *VaultService) relocateNotebook(cleaned, dstRel string, privateUnlocked bool) (*model.NotebookNode, error) {
	if v.IsPrivatePath(cleaned) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}
	if dstRel == cleaned {
		return &model.NotebookNode{
			Path:      cleaned,
			Name:      filepath.Base(cleaned),
			IsPrivate: v.IsPrivatePath(cleaned),
			Children:  []*model.NotebookNode{},
		}, nil
	}
	if v.IsPrivatePath(dstRel) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}

	srcAbs, err := v.safeVaultAbsPath(cleaned)
	if err != nil {
		return nil, err
	}
	srcInfo, err := os.Stat(srcAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoteNotFound
		}
		return nil, err
	}
	if !srcInfo.IsDir() {
		return nil, ErrInvalidRelPath
	}
	dstAbs, err := v.safeVaultAbsPath(dstRel)
	if err != nil {
		return nil, err
	}
	if _, statErr := os.Stat(dstAbs); statErr == nil {
		return nil, fmt.Errorf("目標位置已存在同名資料夾：%s", dstRel)
	}

	if v.dirWatcher != nil {
		v.dirWatcher.ReleaseDir(srcAbs)
	}
	if err := os.Rename(srcAbs, dstAbs); err != nil {
		if v.dirWatcher != nil {
			v.dirWatcher.WatchDir(srcAbs)
		}
		return nil, err
	}
	if v.dirWatcher != nil {
		v.dirWatcher.WatchDir(dstAbs)
	}

	type renamedNote struct {
		oldRel string
		newRel string
		abs    string
	}
	var notes []renamedNote
	_ = filepath.WalkDir(dstAbs, func(absPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if absPath == dstAbs {
				return nil
			}
			nameLower := strings.ToLower(d.Name())
			if strings.HasPrefix(nameLower, ".") {
				return filepath.SkipDir
			}
			if _, ignored := v.ignoreDirs[nameLower]; ignored {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".md") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel, relErr := filepath.Rel(v.rootPath, absPath)
		if relErr != nil {
			return nil
		}
		newRel := filepath.ToSlash(rel)
		suffix := strings.TrimPrefix(newRel, dstRel)
		notes = append(notes, renamedNote{oldRel: cleaned + suffix, newRel: newRel, abs: absPath})
		return nil
	})

	docs := make([]ftsindex.IndexedDocument, 0, len(notes))
	for _, n := range notes {
		raw, readErr := os.ReadFile(n.abs)
		newDir := filepath.ToSlash(filepath.Dir(n.newRel))
		if newDir == "." {
			newDir = ""
		}
		if readErr == nil {
			base := filepath.Base(n.newRel)
			parsed, parseErr := mdnote.ParseBytes(raw, strings.TrimSuffix(base, filepath.Ext(base)), newDir, time.Now())
			if parseErr == nil && parsed.Notebook != newDir {
				if updated, serErr := mdnote.Serialize(raw, parsed.Title, newDir, parsed.Created, parsed.Modified, parsed.Tags, parsed.Body, parsed.Starred); serErr == nil {
					if _, writeErr := mdnote.WriteFileAtomic(n.abs, updated); writeErr == nil {
						v.markSelfWrite(n.newRel, mdnote.ComputeETag(updated))
					}
				}
			}
		}
		if doc, docErr := v.buildIndexedDoc(n.abs, n.newRel); docErr == nil {
			docs = append(docs, *doc)
		}
		v.invalidateNoteThumb(n.oldRel)
	}

	if err := v.store.DeleteByPrefix(cleaned); err != nil {
		return nil, err
	}
	for i := range docs {
		if err := v.upsertIndexed(docs[i]); err != nil {
			return nil, err
		}
	}
	if v.onSSE != nil {
		v.onSSE("index_rebuilt", dstRel)
	}
	return &model.NotebookNode{
		Path:      dstRel,
		Name:      filepath.Base(dstRel),
		IsPrivate: v.IsPrivatePath(dstRel),
		Children:  []*model.NotebookNode{},
	}, nil
}

func classifyAssetKind(filename string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(filename)), ".")
	switch ext {
	case "png", "jpg", "jpeg", "gif", "webp", "svg", "bmp", "ico":
		return "image"
	case "pdf":
		return "pdf"
	case "docx", "doc", "xlsx", "xls", "pptx", "ppt":
		return "office"
	case "cs", "go", "ts", "js", "vue", "py", "sh", "bat", "ps1", "java", "xml", "json", "yaml", "yml", "sql", "c", "cpp", "h", "lua", "dts", "rul", "md", "txt", "ini", "conf":
		return "code"
	default:
		return "other"
	}
}

func toSummary(d ftsindex.IndexedDocument) model.NoteSummary {
	status := d.ThumbStatus
	if status == "" {
		if strings.TrimSpace(d.ThumbnailAsset) == "" {
			status = ftsindex.ThumbNone
		} else {
			status = ftsindex.ThumbPending
		}
	}
	return model.NoteSummary{
		Path:           d.Path,
		Title:          d.Title,
		Notebook:       d.Notebook,
		Tags:           d.Tags,
		Starred:        d.Starred,
		Created:        d.Created,
		Modified:       d.Modified,
		Excerpt:        d.Excerpt,
		ThumbnailAsset: d.ThumbnailAsset,
		ThumbStatus:    status,
		HasAttachments: d.HasAttachments,
		IsPrivate:      d.IsPrivate,
		ETag:           d.ETag,
	}
}

// upsertIndexed 寫入索引並將縮圖標成待處理（刪舊快取）。無來源圖則直接 none。
func (v *VaultService) upsertIndexed(doc ftsindex.IndexedDocument) error {
	v.invalidateNoteThumb(doc.Path)
	if strings.TrimSpace(doc.ThumbnailAsset) == "" {
		doc.ThumbStatus = ftsindex.ThumbNone
	} else {
		doc.ThumbStatus = ftsindex.ThumbPending
	}
	return v.store.Upsert(doc)
}

func (v *VaultService) invalidateNoteThumb(relSlash string) {
	if v.store == nil || strings.TrimSpace(relSlash) == "" {
		return
	}
	_ = os.Remove(notethumb.CachePath(v.store.ThumbsDir(), relSlash))
}

func (v *VaultService) clearThumbCacheDir() {
	if v.store == nil {
		return
	}
	dir := v.store.ThumbsDir()
	_ = os.RemoveAll(dir)
	_ = os.MkdirAll(dir, 0o755)
}

// EnsureNoteThumbnail 確保列表縮圖就緒：ready 直接回傳快取路徑；pending 時產圖；
// none／失敗回傳 ok=false（呼叫端應回 204）。privateUnlocked 控制私密附件讀取。
func (v *VaultService) EnsureNoteThumbnail(relPath string, privateUnlocked bool) (absThumb string, ok bool, err error) {
	relSlash := normalizeRelPath(relPath)
	if relSlash == "" {
		return "", false, ErrInvalidRelPath
	}
	if v.IsPrivatePath(relSlash) && !privateUnlocked {
		return "", false, ErrPrivateLocked
	}

	meta, found, err := v.store.GetMeta(relSlash)
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, ErrNoteNotFound
	}
	if meta.ThumbStatus == ftsindex.ThumbNone || strings.TrimSpace(meta.ThumbnailAsset) == "" {
		if meta.ThumbStatus != ftsindex.ThumbNone {
			_ = v.store.SetThumbStatus(relSlash, ftsindex.ThumbNone)
		}
		return "", false, nil
	}

	cacheAbs := notethumb.CachePath(v.store.ThumbsDir(), relSlash)
	if meta.ThumbStatus == ftsindex.ThumbReady {
		if st, stErr := os.Stat(cacheAbs); stErr == nil && !st.IsDir() && st.Size() > 0 {
			return cacheAbs, true, nil
		}
		// 狀態 ready 但檔案不見 → 當 pending 重產
	}

	return v.generateNoteThumbnail(relSlash, meta.ThumbnailAsset, cacheAbs, privateUnlocked)
}

func (v *VaultService) generateNoteThumbnail(relSlash, assetRel, cacheAbs string, privateUnlocked bool) (string, bool, error) {
	v.thumbMu.Lock()
	if w, exists := v.thumbInflight[relSlash]; exists {
		v.thumbMu.Unlock()
		<-w.done
		if w.err != nil {
			return "", false, w.err
		}
		if w.path == "" {
			return "", false, nil
		}
		return w.path, true, nil
	}
	w := &thumbWait{done: make(chan struct{})}
	v.thumbInflight[relSlash] = w
	v.thumbMu.Unlock()

	defer func() {
		v.thumbMu.Lock()
		delete(v.thumbInflight, relSlash)
		v.thumbMu.Unlock()
		close(w.done)
	}()

	v.thumbSem <- struct{}{}
	defer func() { <-v.thumbSem }()

	srcAbs, err := v.ResolveAssetAbsPath(relSlash, assetRel, privateUnlocked)
	if err != nil {
		_ = v.store.SetThumbStatus(relSlash, ftsindex.ThumbNone)
		w.path = ""
		return "", false, nil
	}
	if err := notethumb.Generate(srcAbs, cacheAbs, notethumb.DefaultSize); err != nil {
		slog.Warn("thumbnail generate failed", "path", relSlash, "err", err)
		_ = v.store.SetThumbStatus(relSlash, ftsindex.ThumbNone)
		w.path = ""
		return "", false, nil
	}
	if err := v.store.SetThumbStatus(relSlash, ftsindex.ThumbReady); err != nil {
		w.err = err
		return "", false, err
	}
	w.path = cacheAbs
	return cacheAbs, true, nil
}

func copyFileIfNotExists(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	_, err = mdnote.WriteFileAtomic(dst, data)
	return err
}
