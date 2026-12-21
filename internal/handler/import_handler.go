package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/enex"
	"github.com/houzin/webnote/internal/nsx"
)

type importWarningDTO struct {
	Kind    string `json:"kind"`
	Note    string `json:"note,omitempty"`
	Message string `json:"message"`
}

type importNotesResponse struct {
	Format                  string             `json:"format"`
	Notebooks               int                `json:"notebooks"`
	NotesFound              int                `json:"notesFound"`
	NotesConverted          int                `json:"notesConverted"`
	NotesMissing            int                `json:"notesMissing"`
	NotesOrphaned           int                `json:"notesOrphaned"`
	NotesInTrash            int                `json:"notesInTrash"`
	NotesEncrypted          int                `json:"notesEncrypted"`
	Todos                   int                `json:"todos"`
	AttachmentsReferenced   int                `json:"attachmentsReferenced"`
	AttachmentsCopied       int                `json:"attachmentsCopied"`
	AttachmentsMissing      int                `json:"attachmentsMissing"`
	AttachmentsOrphaned     int                `json:"attachmentsOrphaned"`
	AttachmentBytes         int64              `json:"attachmentBytes"`
	UnresolvedInternalLinks int                `json:"unresolvedInternalLinks"`
	Warnings                []importWarningDTO `json:"warnings,omitempty"`
	Indexed                 int                `json:"indexed"`
}

type importUploadCreateRequest struct {
	FileName string `json:"fileName"`
	Size     int64  `json:"size"`
}

type importNotesRequest struct {
	UploadID     string `json:"uploadId"`
	TargetFolder string `json:"targetFolder"`
	SkipTrash    *bool  `json:"skipTrash"`
}

const (
	// .nsx 是 zip：上傳上限只限制壓縮後大小，這裡再限制解壓後的總量，避免 zip bomb。
	importMinUncompressedBudget = 512 << 20 // 512 MB
	importMaxUncompressedBudget = 32 << 30  // 32 GB（桌面版與管理員設定極大值時的天花板）
	importUncompressedFactor    = 6         // web 部署依單檔上限放大的倍率
)

func importUncompressedBudget(maxBytes int64) int64 {
	if maxBytes <= 0 {
		return importMaxUncompressedBudget
	}
	budget := maxBytes * importUncompressedFactor
	if budget < importMinUncompressedBudget {
		budget = importMinUncompressedBudget
	}
	if budget > importMaxUncompressedBudget {
		budget = importMaxUncompressedBudget
	}
	return budget
}

func importUserID(c *gin.Context) string {
	if id := c.GetString("userID"); id != "" {
		return id
	}
	return "local"
}

func importFormatOf(fileName string) string {
	switch strings.ToLower(filepath.Ext(fileName)) {
	case ".nsx":
		return "nsx"
	case ".enex":
		return "enex"
	}
	return ""
}

// importShellHeader 由桌面／行動 App 殼層的前端帶上，瀏覽器不會送。
const importShellHeader = "X-WebNote-Shell"

// importShellOriginAllowed 限制豁免只給本機／Tauri 殼層來源；遠端網頁即使偽造標頭也不採信。
func importShellOriginAllowed(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		// 同源請求（正式版由內建後端直接提供前端）或非瀏覽器呼叫。
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "tauri":
		return strings.EqualFold(u.Hostname(), "localhost")
	case "http", "https":
		host := strings.ToLower(u.Hostname())
		return host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "tauri.localhost"
	}
	return false
}

// importMaxBytes 回傳這個請求適用的單檔上限；0＝不限制。
// 只有「單機後端＋App 殼層」才豁免：瀏覽器連到同一個單機後端時仍照管理員設定，
// web 伺服器（啟用帳號）則完全忽略這個標頭，偽造也無法繞過。
func (h *APIHandler) importMaxBytes(c *gin.Context) int64 {
	if h.wsMgr != nil && h.wsMgr.Standalone() &&
		c.GetHeader(importShellHeader) == "native" &&
		importShellOriginAllowed(c.GetHeader("Origin")) {
		return 0
	}
	return h.authSvc.ImportMaxBytes()
}

// handleImportLimits 讓前端在選檔時就能顯示上限（0＝不限制）。
func (h *APIHandler) handleImportLimits(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"maxBytes":  h.importMaxBytes(c),
		"chunkSize": importChunkSize,
	})
}

// handleImportUploadCreate 建立分段上傳工作：檢查格式與大小上限後回傳 uploadId。
func (h *APIHandler) handleImportUploadCreate(c *gin.Context) {
	var req importUploadCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供檔名與檔案大小"})
		return
	}
	format := importFormatOf(req.FileName)
	if format == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "不支援的匯入格式，請選擇 .nsx 或 .enex 檔案", "code": "IMPORT_BAD_FORMAT"})
		return
	}
	if req.Size <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "檔案是空的", "code": "IMPORT_EMPTY"})
		return
	}
	maxBytes := h.importMaxBytes(c)
	if maxBytes > 0 && req.Size > maxBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{
			"error":    fmt.Sprintf("檔案超過上限 %d MB", maxBytes>>20),
			"code":     "IMPORT_TOO_LARGE",
			"maxBytes": maxBytes,
		})
		return
	}

	u, err := h.importUploads.create(importUserID(c), format, filepath.Base(req.FileName), req.Size)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errImportUploadBusy) {
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"uploadId":  u.id,
		"format":    u.format,
		"chunkSize": importChunkSize,
		"maxBytes":  maxBytes,
	})
}

// handleImportUploadChunk 接收單一分段（原始位元組，?offset= 為該段起點），每次最多 importChunkSize。
func (h *APIHandler) handleImportUploadChunk(c *gin.Context) {
	u, err := h.importUploads.get(c.Param("id"), importUserID(c))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "IMPORT_UPLOAD_NOT_FOUND"})
		return
	}
	offset, err := strconv.ParseInt(c.Query("offset"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "offset 參數無效"})
		return
	}
	body := http.MaxBytesReader(c.Writer, c.Request.Body, importChunkSize)
	received, err := u.writeChunk(offset, body)
	if err != nil {
		var maxErr *http.MaxBytesError
		switch {
		case errors.Is(err, errImportUploadNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "IMPORT_UPLOAD_NOT_FOUND"})
		case errors.Is(err, errImportOffsetMismatch):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "IMPORT_OFFSET_MISMATCH", "received": received})
		case errors.As(err, &maxErr):
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "單段資料超過上限", "code": "IMPORT_CHUNK_TOO_LARGE", "received": received})
		case errors.Is(err, errImportUploadOverflow):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "IMPORT_OVERFLOW", "received": received})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "寫入上傳資料失敗：" + err.Error(), "received": received})
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"received": received, "size": u.size})
}

func (h *APIHandler) handleImportUploadCancel(c *gin.Context) {
	h.importUploads.cancel(c.Param("id"), importUserID(c))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

var windowsReservedTargets = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// validateImportTargetSegment 擋掉跨平台不合法或會被 Windows 吃掉的目錄名稱片段。
func validateImportTargetSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") ||
		strings.HasPrefix(seg, " ") || strings.HasSuffix(seg, " ") || strings.HasSuffix(seg, ".") {
		return errors.New("無效的目標資料夾名稱")
	}
	base := strings.ToUpper(strings.TrimSuffix(seg, filepath.Ext(seg)))
	if windowsReservedTargets[base] {
		return errors.New("無效的目標資料夾名稱")
	}
	return nil
}

// resolveImportTarget 把 targetFolder 限制在筆記庫內且必須是新資料夾（匯入一律寫進全新的位置）。
func resolveImportTarget(vaultRoot, targetFolder string) (string, string, error) {
	targetFolder = strings.TrimSpace(strings.ReplaceAll(targetFolder, "\\", "/"))
	if targetFolder == "" {
		return vaultRoot, "", nil
	}
	// 筆記庫會跨 Windows／Linux／macOS 同步，任何一邊不合法的字元都不收。
	if strings.ContainsAny(targetFolder, `:*?"<>|`) || strings.ContainsRune(targetFolder, 0) {
		return "", "", errors.New("無效的目標資料夾名稱")
	}
	clean := filepath.Clean(filepath.FromSlash(targetFolder))
	if clean == "." || filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" || strings.HasPrefix(clean, string(filepath.Separator)) {
		return "", "", errors.New("無效的目標資料夾名稱")
	}
	out := filepath.Join(vaultRoot, clean)
	rel, err := filepath.Rel(vaultRoot, out)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", errors.New("無效的目標資料夾名稱")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, seg := range parts {
		if err := validateImportTargetSegment(seg); err != nil {
			return "", "", err
		}
	}
	if strings.EqualFold(parts[0], "attachments") {
		return "", "", errors.New("此資料夾名稱為系統保留，請換一個名稱")
	}
	// 必須不存在，或是空的真目錄；symlink／檔案都不收，避免寫到筆記庫外。
	info, statErr := os.Lstat(out)
	if statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", errors.New("目標資料夾不可為捷徑或符號連結")
		}
		if !info.IsDir() {
			return "", "", errImportTargetExists
		}
		entries, readErr := os.ReadDir(out)
		if readErr != nil {
			return "", "", fmt.Errorf("無法讀取目標資料夾：%w", readErr)
		}
		if len(entries) > 0 {
			return "", "", errImportTargetExists
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", "", fmt.Errorf("無法檢查目標資料夾：%w", statErr)
	}
	return out, strings.Join(parts, "/"), nil
}

var errImportTargetExists = errors.New("目標資料夾已存在且不是空的，請換一個名稱")

// createImportStaging 在 vault 根目錄建立隱藏暫存區：`.webnote-import-` 開頭的目錄會被 vault 掃描忽略。
// 轉換全部寫在這裡，成功才搬到正式位置；失敗時整個刪掉，不會留下半成品。
func createImportStaging(vaultRoot string) (string, error) {
	return os.MkdirTemp(vaultRoot, ".webnote-import-")
}

// commitImportStaging 把暫存區的輸出搬到正式位置：
//   - staging/attachments/<noteId>/ → vaultRoot/attachments/<noteId>/
//   - staging/out/* → outDir（outDir 為 vaultRoot 時搬入其子項）
func commitImportStaging(stagingDir, outDir, vaultRoot string) error {
	stagingAtt := filepath.Join(stagingDir, "attachments")
	if entries, err := os.ReadDir(stagingAtt); err == nil {
		if err := os.MkdirAll(filepath.Join(vaultRoot, "attachments"), 0o755); err != nil {
			return err
		}
		for _, e := range entries {
			dst := filepath.Join(vaultRoot, "attachments", e.Name())
			if _, statErr := os.Lstat(dst); statErr == nil {
				return errImportTargetExists
			}
			if err := os.Rename(filepath.Join(stagingAtt, e.Name()), dst); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	stagingOut := filepath.Join(stagingDir, "out")
	if _, err := os.Stat(stagingOut); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if outDir == vaultRoot {
		return moveImportEntries(stagingOut, vaultRoot)
	}
	if err := os.MkdirAll(filepath.Dir(outDir), 0o755); err != nil {
		return err
	}
	// resolveImportTarget 保證 outDir 不存在或為空目錄。
	if err := os.Remove(outDir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(stagingOut, outDir)
}

func moveImportEntries(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		dst := filepath.Join(dstDir, e.Name())
		if _, statErr := os.Lstat(dst); statErr == nil {
			return errImportTargetExists
		}
		if err := os.Rename(filepath.Join(srcDir, e.Name()), dst); err != nil {
			return err
		}
	}
	return nil
}

// handleImportNotes 轉換已上傳完成的 .nsx／.enex，以 git-note 托管附件格式（attachments/<noteId>/）
// 寫入目前作用中的筆記庫並重建索引。
func (h *APIHandler) handleImportNotes(c *gin.Context) {
	var req importNotesRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.UploadID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 uploadId"})
		return
	}

	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	vaultRoot := vault.RootPath()
	outDir, folderRel, err := resolveImportTarget(vaultRoot, req.TargetFolder)
	if err != nil {
		code := "IMPORT_BAD_TARGET"
		status := http.StatusBadRequest
		if errors.Is(err, errImportTargetExists) {
			code = "IMPORT_TARGET_EXISTS"
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"error": err.Error(), "code": code})
		return
	}

	// 目標檢查放在取出上傳之前：名稱衝突時使用者改名即可重試，不必重新上傳。
	u, err := h.importUploads.take(req.UploadID, importUserID(c))
	if err != nil {
		status := http.StatusNotFound
		code := "IMPORT_UPLOAD_NOT_FOUND"
		if errors.Is(err, errImportUploadPartial) {
			status = http.StatusConflict
			code = "IMPORT_UPLOAD_INCOMPLETE"
		}
		c.JSON(status, gin.H{"error": err.Error(), "code": code})
		return
	}
	defer os.Remove(u.path)

	stagingDir, err := createImportStaging(vaultRoot)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "建立匯入暫存區失敗：" + err.Error()})
		return
	}
	defer os.RemoveAll(stagingDir)
	stagingOut := filepath.Join(stagingDir, "out")
	if err := os.MkdirAll(stagingOut, 0o755); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "建立匯入暫存區失敗：" + err.Error()})
		return
	}

	// web 部署依管理員上限限制解壓量；桌面單機版用固定上限。
	maxBytes := h.importMaxBytes(c)
	uncompressedBudget := importUncompressedBudget(maxBytes)

	resp := importNotesResponse{Format: u.format}
	switch u.format {
	case "nsx":
		skipTrash := req.SkipTrash == nil || *req.SkipTrash
		rep, convErr := nsx.Convert([]string{u.path}, nsx.Options{
			OutputDir:             stagingOut,
			VaultRoot:             stagingDir,
			IncludeTrash:          !skipTrash,
			Frontmatter:           true,
			SkipReportFile:        true,
			SkipOrphanAttachments: true,
			MaxUncompressedBytes:  uncompressedBudget,
		})
		if convErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "轉換 .nsx 失敗：" + convErr.Error(), "code": "IMPORT_CONVERT_FAILED"})
			return
		}
		resp.Notebooks = rep.Notebooks
		resp.NotesFound = rep.NotesFound
		resp.NotesConverted = rep.NotesConverted
		resp.NotesMissing = rep.NotesMissing
		resp.NotesOrphaned = rep.NotesOrphaned
		resp.NotesInTrash = rep.NotesInTrash
		resp.NotesEncrypted = rep.NotesEncrypted
		resp.Todos = rep.Todos
		resp.AttachmentsReferenced = rep.AttachmentsReferenced
		resp.AttachmentsCopied = rep.AttachmentsCopied
		resp.AttachmentsMissing = rep.AttachmentsMissing
		resp.AttachmentsOrphaned = rep.AttachmentsOrphaned
		resp.AttachmentBytes = rep.AttachmentBytes
		resp.UnresolvedInternalLinks = rep.UnresolvedInternalLinks
		for _, w := range rep.Warnings {
			resp.Warnings = append(resp.Warnings, importWarningDTO{Kind: w.Kind, Note: w.Note, Message: w.Message})
		}

	case "enex":
		notebookName := folderRel
		if notebookName == "" {
			notebookName = strings.TrimSuffix(u.fileName, filepath.Ext(u.fileName))
			// 寫入本機副本根目錄時，frontmatter 的 notebook 沿用副本名稱以和畫面上的清單一致。
			if ws, wsErr := h.wsMgr.WorkspaceSummary(importUserID(c)); wsErr == nil && ws != nil && ws.LocalOnly {
				if name := strings.TrimSpace(ws.RepoFullName); name != "" {
					notebookName = name
				}
			}
		}
		rep, convErr := enex.ConvertFile(u.path, enex.Options{
			OutputDir:    stagingOut,
			VaultRoot:    stagingDir,
			NotebookName: notebookName,
		})
		if convErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "轉換 .enex 失敗：" + convErr.Error(), "code": "IMPORT_CONVERT_FAILED"})
			return
		}
		resp.Notebooks = rep.Notebooks
		resp.NotesFound = rep.NotesFound
		resp.NotesConverted = rep.NotesConverted
		resp.AttachmentsReferenced = rep.AttachmentsReferenced
		resp.AttachmentsCopied = rep.AttachmentsCopied
		resp.AttachmentsMissing = rep.AttachmentsMissing
		resp.AttachmentBytes = rep.AttachmentBytes
		for _, w := range rep.Warnings {
			resp.Warnings = append(resp.Warnings, importWarningDTO{Kind: w.Kind, Note: w.Note, Message: w.Message})
		}
	}

	if commitErr := commitImportStaging(stagingDir, outDir, vaultRoot); commitErr != nil {
		status := http.StatusInternalServerError
		if errors.Is(commitErr, errImportTargetExists) {
			status = http.StatusConflict
		}
		// 此時上傳已被 take 取走，維持另一個 code 讓前端知道重試要重新上傳。
		c.JSON(status, gin.H{"error": "寫入筆記庫失敗：" + commitErr.Error(), "code": "IMPORT_COMMIT_FAILED"})
		return
	}

	if cnt, idxErr := vault.RebuildIndex(); idxErr == nil {
		resp.Indexed = cnt
	}
	h.notifyUserChange(c, "index_rebuilt", "")
	c.JSON(http.StatusOK, resp)
}
