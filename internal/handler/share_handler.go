package handler

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/internal/service"
	"github.com/houzin/webnote/pkg/ftsindex"
)

// OptionalSessionMiddleware 嘗試解析 session；無 token 時以匿名繼續（供公開分享讀取）。
func OptionalSessionMiddleware(authSvc *service.AuthService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !authSvc.IsAuthEnabled() {
			c.Set("userID", "local")
			c.Set("username", "local")
			c.Set("authMode", "local")
			c.Next()
			return
		}
		claims, hasToken, err := authenticateSession(c, authSvc, true)
		if hasToken && err == nil {
			c.Set("userID", claims.UserID)
			c.Set("username", claims.Subject)
			c.Set("authMode", claims.Mode)
		}
		c.Next()
	}
}

func (h *APIHandler) currentWorkspaceID(c *gin.Context) (string, bool) {
	userID := c.GetString("userID")
	if userID == "" || userID == "local" || !h.authSvc.IsAuthEnabled() {
		return "local", true
	}
	if h.appDB == nil {
		c.JSON(http.StatusConflict, gin.H{"error": "尚未選擇筆記庫", "code": "WORKSPACE_NOT_SELECTED"})
		return "", false
	}
	ws, err := h.appDB.GetWorkspaceByUserID(userID)
	if err != nil {
		h.writeDomainError(c, err)
		return "", false
	}
	return ws.ID, true
}

func (h *APIHandler) handleCreateShare(c *gin.Context) {
	if h.shareSvc == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "分享功能未啟用"})
		return
	}
	var req model.CreateShareRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供有效的分享參數"})
		return
	}
	wsID, ok := h.currentWorkspaceID(c)
	if !ok {
		return
	}
	// 確認目標存在且不在 _private（以擁有者 vault 驗證）
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()
	targetPath := strings.TrimSpace(req.TargetPath)
	switch req.TargetType {
	case "note":
		if _, err := vault.GetNote(targetPath, true); err != nil {
			h.writeDomainError(c, err)
			return
		}
	case "notebook":
		norm := filepath.ToSlash(strings.Trim(targetPath, "/"))
		if norm == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "不可分享整個 vault 根目錄"})
			return
		}
		if vault.IsPrivatePath(norm) {
			c.JSON(http.StatusForbidden, gin.H{"error": service.ErrSharePrivatePath.Error(), "code": "SHARE_PRIVATE_FORBIDDEN"})
			return
		}
		candidate := filepath.Join(vault.RootPath(), filepath.FromSlash(norm))
		st, err := os.Stat(candidate)
		if err != nil || !st.IsDir() {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到指定的筆記本目錄", "code": "NOT_FOUND"})
			return
		}
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "targetType 必須為 note 或 notebook"})
		return
	}

	info, token, err := h.shareSvc.CreateShare(c.GetString("userID"), wsID, req)
	if err != nil {
		h.writeShareError(c, err)
		return
	}
	if token != "" {
		info.Token = token
		info.PublicURL = "/s/" + token
	}
	c.JSON(http.StatusCreated, info)
}

func (h *APIHandler) handleListOwnedShares(c *gin.Context) {
	if h.shareSvc == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "分享功能未啟用"})
		return
	}
	items, err := h.shareSvc.ListOwnedShares(c.GetString("userID"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, model.ShareListResponse{
		Items:                   items,
		CrossUserSharingEnabled: h.shareSvc.CrossUserSharingEnabled(),
	})
}

func (h *APIHandler) handleListReceivedShares(c *gin.Context) {
	if h.shareSvc == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "分享功能未啟用"})
		return
	}
	items, err := h.shareSvc.ListReceivedShares(c.GetString("userID"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, model.ShareListResponse{
		Items:                   items,
		CrossUserSharingEnabled: h.shareSvc.CrossUserSharingEnabled(),
	})
}

// handleRegenerateShareToken 為既有公開分享換發新連結（明文僅回傳一次）。
func (h *APIHandler) handleRegenerateShareToken(c *gin.Context) {
	if h.shareSvc == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "分享功能未啟用"})
		return
	}
	token, info, err := h.shareSvc.RegeneratePublicToken(c.GetString("userID"), c.Param("id"))
	if err != nil {
		h.writeShareError(c, err)
		return
	}
	info.Token = token
	info.PublicURL = "/s/" + token
	c.JSON(http.StatusOK, info)
}

func (h *APIHandler) handleRevokeShare(c *gin.Context) {
	if h.shareSvc == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "分享功能未啟用"})
		return
	}
	if err := h.shareSvc.RevokeShare(c.GetString("userID"), c.Param("id")); err != nil {
		h.writeShareError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *APIHandler) handleGetOwnedShare(c *gin.Context) {
	if h.shareSvc == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "分享功能未啟用"})
		return
	}
	info, err := h.shareSvc.GetShareInfo(c.Param("id"), true)
	if err != nil {
		h.writeShareError(c, err)
		return
	}
	if info.OwnerUserID != c.GetString("userID") {
		c.JSON(http.StatusForbidden, gin.H{"error": "只能查看自己建立的分享", "code": "FORBIDDEN"})
		return
	}
	c.JSON(http.StatusOK, info)
}

// --- 公開 token 讀取 ---

func (h *APIHandler) resolvePublicShare(c *gin.Context) (appdb.ShareRecord, bool) {
	if h.shareSvc == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "分享功能未啟用"})
		return appdb.ShareRecord{}, false
	}
	rec, err := h.shareSvc.ResolvePublicShare(c.Param("token"))
	if err != nil {
		h.writeShareError(c, err)
		return appdb.ShareRecord{}, false
	}
	return rec, true
}

func (h *APIHandler) handlePublicShareMeta(c *gin.Context) {
	rec, ok := h.resolvePublicShare(c)
	if !ok {
		return
	}
	info, err := h.shareSvc.GetShareInfo(rec.ID, false)
	if err != nil {
		h.writeShareError(c, err)
		return
	}
	// 公開面不洩漏 owner 以外的 principals
	info.UserIDs = nil
	info.Logins = nil
	info.GroupIDs = nil
	c.JSON(http.StatusOK, info)
}

func (h *APIHandler) handlePublicShareNotes(c *gin.Context) {
	rec, ok := h.resolvePublicShare(c)
	if !ok {
		return
	}
	h.serveShareNotes(c, rec)
}

func (h *APIHandler) handlePublicShareNoteDetail(c *gin.Context) {
	rec, ok := h.resolvePublicShare(c)
	if !ok {
		return
	}
	h.serveShareNoteDetail(c, rec)
}

func (h *APIHandler) handlePublicShareAsset(c *gin.Context) {
	rec, ok := h.resolvePublicShare(c)
	if !ok {
		return
	}
	h.serveShareAsset(c, rec)
}

func (h *APIHandler) handlePublicShareThumbnail(c *gin.Context) {
	rec, ok := h.resolvePublicShare(c)
	if !ok {
		return
	}
	h.serveShareThumbnail(c, rec)
}

func (h *APIHandler) handlePublicShareNotebooks(c *gin.Context) {
	rec, ok := h.resolvePublicShare(c)
	if !ok {
		return
	}
	h.serveShareNotebooks(c, rec)
}

func (h *APIHandler) handlePublicShareTags(c *gin.Context) {
	rec, ok := h.resolvePublicShare(c)
	if !ok {
		return
	}
	h.serveShareTags(c, rec)
}

func (h *APIHandler) handlePublicShareSearch(c *gin.Context) {
	// 先限流再解析 token：避免大量無效 token 請求消耗資料庫查詢
	if !h.shareSearchLimit.allow(shareSearchLimiterKey(c.Param("token"))) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "搜尋過於頻繁，請稍後再試"})
		return
	}
	rec, ok := h.resolvePublicShare(c)
	if !ok {
		return
	}
	h.serveShareSearch(c, rec)
}

func (h *APIHandler) handlePublicShareOfficeConfig(c *gin.Context) {
	rec, ok := h.resolvePublicShare(c)
	if !ok {
		return
	}
	h.serveShareOfficeConfig(c, rec)
}

// --- 授權分享讀取（登入用戶／群組）---

func (h *APIHandler) resolveAuthorizedShare(c *gin.Context) (appdb.ShareRecord, bool) {
	if h.shareSvc == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "分享功能未啟用"})
		return appdb.ShareRecord{}, false
	}
	rec, err := h.shareSvc.AuthorizeShareAccess(c.Param("id"), c.GetString("userID"), "")
	if err != nil {
		h.writeShareError(c, err)
		return appdb.ShareRecord{}, false
	}
	return rec, true
}

func (h *APIHandler) handleSharedMeta(c *gin.Context) {
	rec, ok := h.resolveAuthorizedShare(c)
	if !ok {
		return
	}
	info, err := h.shareSvc.GetShareInfo(rec.ID, false)
	if err != nil {
		h.writeShareError(c, err)
		return
	}
	c.JSON(http.StatusOK, info)
}

func (h *APIHandler) handleSharedNotes(c *gin.Context) {
	rec, ok := h.resolveAuthorizedShare(c)
	if !ok {
		return
	}
	h.serveShareNotes(c, rec)
}

func (h *APIHandler) handleSharedNoteDetail(c *gin.Context) {
	rec, ok := h.resolveAuthorizedShare(c)
	if !ok {
		return
	}
	h.serveShareNoteDetail(c, rec)
}

func (h *APIHandler) handleSharedAsset(c *gin.Context) {
	rec, ok := h.resolveAuthorizedShare(c)
	if !ok {
		return
	}
	h.serveShareAsset(c, rec)
}

func (h *APIHandler) handleSharedThumbnail(c *gin.Context) {
	rec, ok := h.resolveAuthorizedShare(c)
	if !ok {
		return
	}
	h.serveShareThumbnail(c, rec)
}

func (h *APIHandler) handleSharedNotebooks(c *gin.Context) {
	rec, ok := h.resolveAuthorizedShare(c)
	if !ok {
		return
	}
	h.serveShareNotebooks(c, rec)
}

func (h *APIHandler) handleSharedTags(c *gin.Context) {
	rec, ok := h.resolveAuthorizedShare(c)
	if !ok {
		return
	}
	h.serveShareTags(c, rec)
}

func (h *APIHandler) handleSharedSearch(c *gin.Context) {
	rec, ok := h.resolveAuthorizedShare(c)
	if !ok {
		return
	}
	h.serveShareSearch(c, rec)
}

func (h *APIHandler) handleSharedOfficeConfig(c *gin.Context) {
	rec, ok := h.resolveAuthorizedShare(c)
	if !ok {
		return
	}
	h.serveShareOfficeConfig(c, rec)
}

func (h *APIHandler) acquireShareVault(c *gin.Context, rec appdb.ShareRecord) (*service.VaultService, func(), bool) {
	vault, _, release, err := h.wsMgr.AcquireVaultByWorkspaceID(c.Request.Context(), rec.WorkspaceID)
	if err != nil {
		h.writeDomainError(c, err)
		return nil, func() {}, false
	}
	return vault, release, true
}

func (h *APIHandler) serveShareNotes(c *gin.Context, rec appdb.ShareRecord) {
	vault, release, ok := h.acquireShareVault(c, rec)
	if !ok {
		return
	}
	defer release()

	nbFilter, exactNote := service.NotebookFilterForShare(rec)
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "300"))
	tag := strings.TrimSpace(c.Query("tag"))

	if exactNote != "" {
		note, err := vault.GetNote(exactNote, true)
		if err != nil {
			h.writeDomainError(c, err)
			return
		}
		h.shareSvc.AuditAccess(rec.ID, c.GetString("userID"), "list:"+exactNote)
		items := []model.NoteSummary{note.NoteSummary}
		if tag != "" && !summaryHasTag(note.NoteSummary, tag) {
			items = []model.NoteSummary{}
		}
		onlyStarred := c.Query("starred") == "true" || c.Query("starred") == "1"
		if onlyStarred && (len(items) == 0 || !items[0].Starred) {
			items = []model.NoteSummary{}
		}
		c.JSON(http.StatusOK, model.PaginatedNotes{
			Items:  items,
			Total:  len(items),
			Offset: 0,
			Limit:  1,
		})
		return
	}

	// 子目錄篩選必須仍在分享範圍內，否則拒絕（不回退成整棵分享樹以免誤判）
	if sub := strings.Trim(filepath.ToSlash(strings.TrimSpace(c.Query("notebook"))), "/"); sub != "" {
		if err := h.shareSvc.EnsurePathInScope(rec, sub); err != nil {
			h.writeShareError(c, err)
			return
		}
		nbFilter = sub
	}

	res, err := vault.ListNotes(ftsindex.ListFilter{
		Notebook:       nbFilter,
		Tag:            tag,
		OnlyStarred:    c.Query("starred") == "true" || c.Query("starred") == "1",
		Query:          strings.TrimSpace(c.Query("q")),
		SortBy:         c.DefaultQuery("sortBy", "modified"),
		SortDir:        c.DefaultQuery("sortDir", "desc"),
		IncludePrivate: false,
		Offset:         offset,
		Limit:          limit,
	}, false)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	// 雙重過濾：確保每筆都在範圍內
	filtered := make([]model.NoteSummary, 0, len(res.Items))
	for _, item := range res.Items {
		if service.PathInShareScope(rec.TargetType, rec.TargetPath, item.Path) {
			filtered = append(filtered, item)
		}
	}
	res.Items = filtered
	res.Total = len(filtered)
	h.shareSvc.AuditAccess(rec.ID, c.GetString("userID"), "list")
	c.JSON(http.StatusOK, res)
}

func (h *APIHandler) serveShareNoteDetail(c *gin.Context, rec appdb.ShareRecord) {
	path := strings.TrimSpace(c.Query("path"))
	if path == "" && rec.TargetType == "note" {
		path = rec.TargetPath
	}
	if err := h.shareSvc.EnsurePathInScope(rec, path); err != nil {
		h.writeShareError(c, err)
		return
	}
	vault, release, ok := h.acquireShareVault(c, rec)
	if !ok {
		return
	}
	defer release()
	note, err := vault.GetNote(path, true)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	h.shareSvc.AuditAccess(rec.ID, c.GetString("userID"), "note:"+path)
	c.JSON(http.StatusOK, note)
}

func (h *APIHandler) serveShareThumbnail(c *gin.Context, rec appdb.ShareRecord) {
	notePath := strings.TrimSpace(c.Query("path"))
	if notePath == "" {
		notePath = strings.TrimSpace(c.Query("note"))
	}
	if err := h.shareSvc.EnsurePathInScope(rec, notePath); err != nil {
		h.writeShareError(c, err)
		return
	}
	vault, release, ok := h.acquireShareVault(c, rec)
	if !ok {
		return
	}
	defer release()
	// 分享讀取一律視為已授權範圍內，私密鎖對被授權者開放內容
	h.serveNoteThumbnail(c, vault, true)
}

func (h *APIHandler) serveShareAsset(c *gin.Context, rec appdb.ShareRecord) {
	notePath := strings.TrimSpace(c.Query("note"))
	fileRel := strings.TrimSpace(c.Query("file"))
	if err := h.shareSvc.EnsurePathInScope(rec, notePath); err != nil {
		h.writeShareError(c, err)
		return
	}
	vault, release, ok := h.acquireShareVault(c, rec)
	if !ok {
		return
	}
	defer release()
	absPath, err := vault.ResolveAssetAbsPath(notePath, fileRel, true)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	if c.Query("download") == "1" {
		c.FileAttachment(absPath, filepath.Base(absPath))
		return
	}
	if c.Query("rawText") == "1" {
		raw, err := os.ReadFile(absPath)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.Data(http.StatusOK, "text/plain; charset=utf-8", raw)
		return
	}
	c.Header("Cache-Control", "private, max-age=3600")
	c.File(absPath)
}

func (h *APIHandler) serveShareNotebooks(c *gin.Context, rec appdb.ShareRecord) {
	vault, release, ok := h.acquireShareVault(c, rec)
	if !ok {
		return
	}
	defer release()

	if rec.TargetType == "note" {
		c.JSON(http.StatusOK, gin.H{"items": []*model.NotebookNode{}, "totalNotes": 1, "starredCount": 0})
		return
	}
	tree, _, _, err := vault.ListNotebookTree(false)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	filtered := filterNotebookTree(tree, rec.TargetPath)
	// totalNotes／starredCount 只計分享範圍內，避免洩漏擁有者整庫數字
	total := 0
	for _, n := range filtered {
		total += n.TotalCount
	}
	c.JSON(http.StatusOK, gin.H{"items": filtered, "totalNotes": total, "starredCount": 0})
}

// maxShareSearchQueryRunes 限制分享搜尋關鍵字長度，避免被當成掃描端點
const maxShareSearchQueryRunes = 100

// serveShareSearch 在「此分享允許的範圍內」做全文檢索。
//
// 關鍵安全性：範圍限制由索引層（ftsindex.SearchScoped）在 SQL 完成，
// 不是查完再過濾，因此範圍外筆記的標題與內文摘要不會離開伺服器。
func (h *APIHandler) serveShareSearch(c *gin.Context, rec appdb.ShareRecord) {
	scope, ok := service.SearchScopeForShare(rec)
	if !ok || scope.IsEmpty() {
		c.JSON(http.StatusForbidden, gin.H{"error": "無法判定此分享的搜尋範圍"})
		return
	}

	q := strings.TrimSpace(c.Query("q"))
	if q == "" {
		c.JSON(http.StatusOK, gin.H{"items": []ftsindex.SearchHit{}, "hiddenPrivateCount": 0})
		return
	}
	if utf8.RuneCountInString(q) > maxShareSearchQueryRunes {
		c.JSON(http.StatusBadRequest, gin.H{"error": "搜尋關鍵字過長"})
		return
	}

	vault, release, ok := h.acquireShareVault(c, rec)
	if !ok {
		return
	}
	defer release()

	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "30"))
	hits, err := vault.SearchScoped(q, scope, false, limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if hits == nil {
		hits = []ftsindex.SearchHit{}
	}
	// 稽核只記「發生了搜尋」，不記錄關鍵字本身，避免把使用者查詢寫進紀錄
	h.shareSvc.AuditAccess(rec.ID, c.GetString("userID"), "search")
	c.JSON(http.StatusOK, gin.H{"items": hits, "hiddenPrivateCount": 0})
}

// serveShareTags 只彙整分享範圍內筆記的標籤。
func (h *APIHandler) serveShareTags(c *gin.Context, rec appdb.ShareRecord) {
	vault, release, ok := h.acquireShareVault(c, rec)
	if !ok {
		return
	}
	defer release()

	var summaries []model.NoteSummary
	nbFilter, exactNote := service.NotebookFilterForShare(rec)
	if exactNote != "" {
		note, err := vault.GetNote(exactNote, true)
		if err != nil {
			h.writeDomainError(c, err)
			return
		}
		summaries = []model.NoteSummary{note.NoteSummary}
	} else {
		res, err := vault.ListNotes(ftsindex.ListFilter{
			Notebook:       nbFilter,
			IncludePrivate: false,
			Limit:          5000,
		}, false)
		if err != nil {
			h.writeDomainError(c, err)
			return
		}
		summaries = res.Items
	}

	counts := map[string]int{}
	order := []string{}
	for _, s := range summaries {
		if !service.PathInShareScope(rec.TargetType, rec.TargetPath, s.Path) {
			continue
		}
		for _, t := range s.Tags {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			if _, seen := counts[t]; !seen {
				order = append(order, t)
			}
			counts[t]++
		}
	}
	items := make([]ftsindex.TagCount, 0, len(order))
	for _, t := range order {
		items = append(items, ftsindex.TagCount{Name: t, Count: counts[t]})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Count != items[j].Count {
			return items[i].Count > items[j].Count
		}
		return items[i].Name < items[j].Name
	})
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func summaryHasTag(s model.NoteSummary, tag string) bool {
	for _, t := range s.Tags {
		if strings.EqualFold(strings.TrimSpace(t), tag) {
			return true
		}
	}
	return false
}

func filterNotebookTree(nodes []*model.NotebookNode, root string) []*model.NotebookNode {
	root = strings.Trim(filepath.ToSlash(root), "/")
	var out []*model.NotebookNode
	for _, n := range nodes {
		p := strings.Trim(n.Path, "/")
		if strings.EqualFold(p, root) {
			out = append(out, n)
			continue
		}
		if strings.HasPrefix(strings.ToLower(p), strings.ToLower(root)+"/") {
			out = append(out, n)
			continue
		}
		// 若 root 在更深層，往 children 找
		if strings.HasPrefix(strings.ToLower(root), strings.ToLower(p)+"/") {
			sub := filterNotebookTree(n.Children, root)
			out = append(out, sub...)
		}
	}
	return out
}

func (h *APIHandler) serveShareOfficeConfig(c *gin.Context, rec appdb.ShareRecord) {
	if h.officeSvc == nil || !h.officeSvc.Enabled() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "此分享未提供線上編輯，請下載檔案查看", "code": "OFFICE_DISABLED"})
		return
	}
	notePath := strings.TrimSpace(c.Query("note"))
	fileRel := strings.TrimSpace(c.Query("file"))
	if err := h.shareSvc.EnsurePathInScope(rec, notePath); err != nil {
		h.writeShareError(c, err)
		return
	}
	displayUser := c.GetString("username")
	if displayUser == "" {
		displayUser = "guest"
	}
	res, err := h.officeSvc.EditorConfigForShare(rec.OwnerUserID, rec.WorkspaceID, rec.ID, notePath, fileRel, displayUser)
	if err != nil {
		h.writeOfficeError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

func (h *APIHandler) writeShareError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrShareNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "SHARE_NOT_FOUND"})
	case errors.Is(err, service.ErrShareForbidden), errors.Is(err, service.ErrShareOutOfScope):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "SHARE_FORBIDDEN"})
	case errors.Is(err, service.ErrSharePrivatePath):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "SHARE_PRIVATE_FORBIDDEN"})
	case errors.Is(err, service.ErrShareLocalLimited), errors.Is(err, service.ErrShareInvalid):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "SHARE_INVALID"})
	case errors.Is(err, service.ErrShareWriteDenied), errors.Is(err, service.ErrOfficeShareRO):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "SHARE_READONLY"})
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	}
}

// --- Admin 群組 ---

func (h *APIHandler) handleAdminListGroups(c *gin.Context) {
	if h.appDB == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "資料庫未啟用"})
		return
	}
	groups, err := h.appDB.ListShareGroups()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	items := make([]model.ShareGroupInfo, 0, len(groups))
	for _, g := range groups {
		members, _ := h.appDB.ListShareGroupMembers(g.ID)
		items = append(items, model.ShareGroupInfo{
			ID: g.ID, Name: g.Name, Description: g.Description,
			CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt, MemberCount: len(members),
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h *APIHandler) handleAdminCreateGroup(c *gin.Context) {
	var req model.CreateShareGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供群組名稱"})
		return
	}
	g, err := h.appDB.CreateShareGroup(req.Name, req.Description)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, model.ShareGroupInfo{
		ID: g.ID, Name: g.Name, Description: g.Description,
		CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
	})
}

func (h *APIHandler) handleAdminUpdateGroup(c *gin.Context) {
	var req model.UpdateShareGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供群組名稱"})
		return
	}
	g, err := h.appDB.UpdateShareGroup(c.Param("id"), req.Name, req.Description)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到群組"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, model.ShareGroupInfo{
		ID: g.ID, Name: g.Name, Description: g.Description,
		CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
	})
}

func (h *APIHandler) handleAdminDeleteGroup(c *gin.Context) {
	if err := h.appDB.DeleteShareGroup(c.Param("id")); err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到群組"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *APIHandler) handleAdminListGroupMembers(c *gin.Context) {
	members, err := h.appDB.ListShareGroupMembers(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	items := make([]model.ShareGroupMemberInfo, 0, len(members))
	for _, m := range members {
		items = append(items, model.ShareGroupMemberInfo{
			UserID: m.UserID, Login: m.Login, DisplayName: m.DisplayName,
			ProviderID: m.ProviderID, CreatedAt: m.CreatedAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h *APIHandler) handleAdminAddGroupMember(c *gin.Context) {
	var req model.AddShareGroupMemberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供 userId 或 login"})
		return
	}
	userID := strings.TrimSpace(req.UserID)
	if userID == "" {
		uid, err := h.appDB.FindUserIDByLogin(req.Login)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到此登入帳號（須曾透過 OAuth 登入過）"})
			return
		}
		userID = uid
	}
	if err := h.appDB.AddShareGroupMember(c.Param("id"), userID); err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "群組或用戶不存在"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"ok": true, "userId": userID})
}

func (h *APIHandler) handleAdminRemoveGroupMember(c *gin.Context) {
	if err := h.appDB.RemoveShareGroupMember(c.Param("id"), c.Param("userId")); err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到成員"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *APIHandler) handleAdminListKnownUsers(c *gin.Context) {
	users, err := h.appDB.ListKnownUsers(c.Query("q"), 100)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	items := make([]model.KnownUserInfo, 0, len(users))
	for _, u := range users {
		items = append(items, model.KnownUserInfo{
			UserID: u.UserID, Login: u.Login, DisplayName: u.DisplayName,
			ProviderID: u.ProviderID, Avatar: u.Avatar,
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h *APIHandler) handleListShareGroupsForUser(c *gin.Context) {
	if h.appDB == nil {
		c.JSON(http.StatusOK, gin.H{"items": []model.ShareGroupInfo{}})
		return
	}
	groups, err := h.appDB.ListShareGroups()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	items := make([]model.ShareGroupInfo, 0, len(groups))
	for _, g := range groups {
		items = append(items, model.ShareGroupInfo{
			ID: g.ID, Name: g.Name, Description: g.Description,
			CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h *APIHandler) handleListKnownUsersForShare(c *gin.Context) {
	if h.appDB == nil {
		c.JSON(http.StatusOK, gin.H{"items": []model.KnownUserInfo{}})
		return
	}
	users, err := h.appDB.ListKnownUsers(c.Query("q"), 50)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	items := make([]model.KnownUserInfo, 0, len(users))
	for _, u := range users {
		if u.UserID == c.GetString("userID") {
			continue
		}
		items = append(items, model.KnownUserInfo{
			UserID: u.UserID, Login: u.Login, DisplayName: u.DisplayName,
			ProviderID: u.ProviderID, Avatar: u.Avatar,
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}
