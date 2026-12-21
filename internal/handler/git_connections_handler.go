package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/model"
)

// 遠端 Git 帳號管理（桌面多帳號）：
// 列出已登錄帳號、切換目前使用帳號、撤銷授權（清除 Token，保留本機工作副本）。

func (h *APIHandler) handleListGitConnections(c *gin.Context) {
	userID := c.GetString("userID")
	items, err := h.authSvc.ListGitConnections(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, model.GitConnectionsResponse{Items: items})
}

func (h *APIHandler) handleActivateGitConnection(c *gin.Context) {
	userID := c.GetString("userID")
	connID := strings.TrimSpace(c.Param("id"))
	conn, err := h.appDB.GetConnectionByID(userID, connID)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到此 Git 帳號", "code": "NOT_FOUND"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if strings.TrimSpace(conn.EncAccessToken) == "" {
		c.JSON(http.StatusConflict, gin.H{"error": "此帳號授權已失效，請重新連線", "code": "REAUTH_REQUIRED"})
		return
	}
	if err := h.appDB.SetActiveConnection(userID, conn.ID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// 只改「遠端清單／新 Clone 用哪個帳號」，不要動目前使用中的筆記庫。
	// 否則選庫頁切帳號會讓「目前使用中」被清掉或換成別庫（實測踩過）。
	// 開啟其他帳號的既有副本時，前端會再 activate + selectWorkspace。
	c.JSON(http.StatusOK, gin.H{"ok": true, "activeId": conn.ID})
}

// revokeGitConnection 清除指定連線的 Token；若撤銷的是目前帳號，會自動切換到下一個可用帳號，
// 沒有其他帳號時回到本機筆記庫（清空 active workspace）。
func (h *APIHandler) revokeGitConnection(userID, connID string) (string, error) {
	conn, err := h.appDB.GetConnectionByID(userID, connID)
	if err != nil {
		return "", err
	}
	if err := h.appDB.ClearConnectionTokensByID(userID, connID); err != nil {
		return "", err
	}
	// 該連線的 service 配對裝置憑證一併清除，避免日後被靜默換回授權。
	h.authSvc.ClearServicePairDeviceByConnection(connID)
	if !conn.IsActive {
		return "", nil
	}
	// 撤銷的是目前帳號：改選下一個仍有 Token 的帳號。
	nextID := ""
	if items, lerr := h.authSvc.ListGitConnections(userID); lerr == nil && len(items) > 0 {
		nextID = items[0].ID
		if err := h.appDB.SetActiveConnection(userID, nextID); err != nil {
			nextID = ""
		}
	}
	h.wsMgr.ResetForConnectionSwitch(userID, nextID)
	return nextID, nil
}

func (h *APIHandler) handleRevokeGitConnection(c *gin.Context) {
	userID := c.GetString("userID")
	connID := strings.TrimSpace(c.Param("id"))
	nextID, err := h.revokeGitConnection(userID, connID)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到此 Git 帳號", "code": "NOT_FOUND"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "activeId": nextID})
}
