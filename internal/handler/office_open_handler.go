package handler

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/service"
)

// 桌面版「用本機程式開啟 Office 附件」的端點。
//
// 為什麼放在後端：附件在磁碟上的真實位置（含 Git 副本）由 VaultService 決定，
// 而且必須先通過 ResolveAssetAbsPath 的路徑穿越與私密區檢查。
// 這兩個端點都只開放給桌面單機模式（requireDesktop），web／NAS 部署一律 404。

// GET /api/v1/office/openers?file=attachments/簡報.pptx
// 回傳本機可用於開啟該副檔名的程式清單，第一個固定是「系統預設」。
func (h *APIHandler) handleOfficeOpeners(c *gin.Context) {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(c.Query("file"))), ".")
	openers := service.AvailableOfficeOpeners(ext)
	if openers == nil {
		openers = []service.OfficeOpener{}
	}
	c.JSON(http.StatusOK, gin.H{"openers": openers})
}

type openOfficeFileRequest struct {
	Note     string `json:"note"`
	File     string `json:"file"`
	OpenerID string `json:"openerId"`
}

// POST /api/v1/office/open
// 以指定程式開啟附件；openerId 省略或為 "default" 時交給系統檔案關聯。
func (h *APIHandler) handleOpenOfficeFile(c *gin.Context) {
	var req openOfficeFileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少開啟參數", "code": "INVALID_REQUEST"})
		return
	}

	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	absPath, err := vault.ResolveAssetAbsPath(req.Note, req.File, IsPrivateUnlocked(c, h.authSvc))
	if err != nil {
		// 附件不存在是使用者最常遇到的情況：給出可行動的中文訊息，而不是 NOT_FOUND。
		if errors.Is(err, os.ErrNotExist) {
			c.JSON(http.StatusNotFound, gin.H{
				"error": "找不到這個附件，可能已被移動或刪除",
				"code":  "FILE_MISSING",
			})
			return
		}
		h.writeDomainError(c, err)
		return
	}

	switch err := service.OpenLocalFile(absPath, req.OpenerID); {
	case err == nil:
		c.JSON(http.StatusOK, gin.H{"ok": true})
	case errors.Is(err, service.ErrOpenerUnavailable):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "OPENER_UNAVAILABLE"})
	case errors.Is(err, service.ErrOpenTargetMissing):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "FILE_MISSING"})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error(), "code": "OPEN_FAILED"})
	}
}
