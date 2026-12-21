package handler

import (
	"net/http"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/internal/service"
)

// GET /api/v1/vault/path
// 回傳桌面單機模式目前使用的本機筆記庫資料夾（web／NAS 模式仍可用，editable=false）。
// Git 工作區啟用時 gitWorkspaceActive=true；前端據此不顯示本機資料夾卡片。
func (h *APIHandler) handleGetVaultPath(c *gin.Context) {
	path := h.wsMgr.LocalVaultPath()
	info := model.LocalVaultInfo{
		Path:               path,
		Name:               filepath.Base(path),
		Editable:           h.wsMgr.Standalone(),
		GitWorkspaceActive: h.wsMgr.HasActiveGitWorkspace("local"),
		ReposPath:          h.wsMgr.ReposRoot(),
	}
	c.JSON(http.StatusOK, info)
}

type setVaultPathRequest struct {
	Path string `json:"path"`
}

// POST /api/v1/vault/path
// 切換本機筆記庫資料夾（僅桌面單機模式）。切換後會重建索引並記住設定。
func (h *APIHandler) handleSetVaultPath(c *gin.Context) {
	if !h.wsMgr.Standalone() {
		h.writeDomainError(c, service.ErrLocalVaultNotStandalone)
		return
	}
	var req setVaultPathRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供資料夾路徑", "code": "INVALID_VAULT_PATH"})
		return
	}
	path := strings.TrimSpace(req.Path)
	if path == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "資料夾路徑不可為空", "code": "INVALID_VAULT_PATH"})
		return
	}

	effective, err := h.wsMgr.SwitchLocalVault(c.Request.Context(), path)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}

	persisted := true
	if h.appDB != nil {
		if err := h.appDB.SetSystemSetting(appdb.SettingLocalVaultPath, effective); err != nil {
			persisted = false
			// 切換本身已成功，僅「記住設定」失敗；回報成功但不假裝已持久化。
		}
	} else {
		persisted = false
	}

	c.JSON(http.StatusOK, model.LocalVaultInfo{
		Path:               effective,
		Name:               filepath.Base(effective),
		Editable:           true,
		GitWorkspaceActive: false,
		Persisted:          persisted,
		ReposPath:          h.wsMgr.ReposRoot(),
	})
}

type vaultSwitchRequest struct {
	Path string `json:"path"`
}

// POST /api/v1/vault/switch
// 啟動背景切換本機筆記庫（含搬移 Git 副本、重建索引）；立即回 202 與任務快照。
// 進度透過 SSE vault_switch_progress 推送。
func (h *APIHandler) handleStartVaultSwitch(c *gin.Context) {
	if !h.wsMgr.Standalone() {
		h.writeDomainError(c, service.ErrLocalVaultNotStandalone)
		return
	}
	var req vaultSwitchRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供資料夾路徑", "code": "INVALID_VAULT_PATH"})
		return
	}
	job, err := h.wsMgr.StartVaultSwitch(strings.TrimSpace(req.Path))
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, job)
}

// GET /api/v1/vault/switch
// 回傳目前（或最後一次）切換任務狀態；重載後可據此接續顯示。
func (h *APIHandler) handleVaultSwitchStatus(c *gin.Context) {
	job, ok := h.wsMgr.VaultSwitchStatus()
	if !ok {
		c.JSON(http.StatusOK, gin.H{"active": false})
		return
	}
	active := job.Status != service.VaultSwitchDone && job.Status != service.VaultSwitchFailed
	c.JSON(http.StatusOK, gin.H{"active": active, "job": job})
}


