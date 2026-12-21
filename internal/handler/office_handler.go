package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/service"
)

// handleOfficeConfig 回傳 ONLYOFFICE 編輯器設定（需登入；_private 需已解鎖）。
func (h *APIHandler) handleOfficeConfig(c *gin.Context) {
	priv := IsPrivateUnlocked(c, h.authSvc)
	userID := c.GetString("userID")
	displayUser := c.GetString("username")
	if h.appDB != nil && userID != "" && userID != "local" {
		if conn, err := h.appDB.GetConnectionByUserID(userID); err == nil && conn.Login != "" {
			displayUser = conn.Login
		}
	}
	res, err := h.officeSvc.EditorConfigForUser(
		userID,
		c.Query("note"),
		c.Query("file"),
		priv,
		c.DefaultQuery("mode", "edit"),
		displayUser,
	)
	if err != nil {
		h.writeOfficeError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// handleOfficeDownload 供 Document Server 抓取文件（不走 session，以簽章 ref 驗證並綁定用戶與工作區）。
func (h *APIHandler) handleOfficeDownload(c *gin.Context) {
	abs, err := h.officeSvc.DownloadPath(c.Query("ref"))
	if err != nil {
		h.writeOfficeError(c, err)
		return
	}
	c.File(abs)
}

// handleOfficeCallback 接收 Document Server 的狀態通知。
func (h *APIHandler) handleOfficeCallback(c *gin.Context) {
	var body struct {
		Token string `json:"token"`
	}
	_ = c.ShouldBindJSON(&body)

	err := h.officeSvc.HandleCallback(c.Query("ref"), body.Token, c.GetHeader("Authorization"))
	if err != nil {
		slog.Warn("onlyoffice callback 失敗", "err", err)
		if errors.Is(err, service.ErrOfficeToken) {
			c.JSON(http.StatusForbidden, gin.H{"error": 1})
			return
		}
		c.JSON(http.StatusOK, gin.H{"error": 1})
		return
	}
	c.JSON(http.StatusOK, gin.H{"error": 0})
}

func (h *APIHandler) writeOfficeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrOfficeDisabled):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error(), "code": "OFFICE_DISABLED"})
	case errors.Is(err, service.ErrOfficeUnsupported):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "OFFICE_UNSUPPORTED"})
	case errors.Is(err, service.ErrOfficeToken):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "OFFICE_TOKEN_INVALID"})
	case errors.Is(err, service.ErrOfficeShareRO), errors.Is(err, service.ErrShareWriteDenied):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "SHARE_READONLY"})
	case errors.Is(err, service.ErrShareNotFound), errors.Is(err, service.ErrShareForbidden), errors.Is(err, service.ErrShareOutOfScope):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "SHARE_FORBIDDEN"})
	default:
		h.writeDomainError(c, err)
	}
}
