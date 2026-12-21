package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/internal/service"
)

// AdminAuthMiddleware 要求已登入且為管理員。
func AdminAuthMiddleware(authSvc *service.AuthService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !authSvc.IsAuthEnabled() {
			c.Set("userID", "local")
			c.Set("username", "local")
			c.Set("authMode", "local")
			c.Set("isAdmin", true)
			c.Next()
			return
		}

		claims, hasToken, err := authenticateSession(c, authSvc, false)
		if !hasToken || err != nil {
			code := "UNAUTHORIZED"
			if errors.Is(err, service.ErrReauthRequired) {
				code = "REAUTH_REQUIRED"
			}
			msg := "請先登入系統"
			if err != nil {
				msg = err.Error()
			}
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": msg, "code": code})
			return
		}

		idents := authSvc.ResolveAdminIdentities(claims)
		if !authSvc.IsAdmin(claims, idents...) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "需要管理員權限",
				"code":  "FORBIDDEN_ADMIN",
			})
			return
		}

		c.Set("userID", claims.UserID)
		c.Set("username", claims.Subject)
		c.Set("authMode", claims.Mode)
		c.Set("isAdmin", true)

		// 仍用預設帳密（admin / admin）時，只開放讀取／更新系統設定（由 handler 再要求必須設新密碼），
		// 其餘管理功能一律擋下，避免以公開的預設密碼登入後直接改登入平台或群組。
		if authSvc.GetSystemSettings().UsingDefaultCredentials && c.FullPath() != adminSystemSettingsPath {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": service.ErrAdminPasswordChangeRequired.Error(),
				"code":  "ADMIN_PASSWORD_CHANGE_REQUIRED",
			})
			return
		}
		c.Next()
	}
}

const adminSystemSettingsPath = "/api/v1/admin/system-settings"

func systemSettingsResponse(info service.SystemAdminInfo) model.AdminSystemSettingsResponse {
	return model.AdminSystemSettingsResponse{
		AdminUsername:           info.Username,
		UsingDefaultCredentials: info.UsingDefaultCredentials,
		PublicBaseURL:           info.PublicBaseURL,
		ServiceURL:              info.ServiceURL,
		DefaultServiceURL:       info.DefaultServiceURL,
		ServiceEnabled:          info.ServiceEnabled,
		ImportMaxMB:             info.ImportMaxMB,
		NoteServiceEnabled:      info.NoteServiceEnabled,
	}
}

func (h *APIHandler) handleAdminGetSystemSettings(c *gin.Context) {
	c.JSON(http.StatusOK, systemSettingsResponse(h.authSvc.GetSystemSettings()))
}

func (h *APIHandler) handleAdminUpdateSystemSettings(c *gin.Context) {
	var req model.AdminSystemSettingsUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供有效的系統設置"})
		return
	}
	if req.AdminUsername == nil && req.AdminPassword == nil && req.PublicBaseURL == nil &&
		req.ServiceURL == nil && req.ServiceEnabled == nil && req.ImportMaxMB == nil && req.NoteServiceEnabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請至少提供一項要更新的欄位"})
		return
	}

	if h.authSvc.IsAuthEnabled() && h.authSvc.GetSystemSettings().UsingDefaultCredentials &&
		(req.AdminPassword == nil || strings.TrimSpace(*req.AdminPassword) == "") {
		c.JSON(http.StatusForbidden, gin.H{
			"error": service.ErrAdminPasswordChangeRequired.Error(),
			"code":  "ADMIN_PASSWORD_CHANGE_REQUIRED",
		})
		return
	}

	if req.AdminUsername != nil || req.AdminPassword != nil {
		cur := h.authSvc.GetSystemSettings()
		username := cur.Username
		if req.AdminUsername != nil {
			username = *req.AdminUsername
		}
		password := ""
		if req.AdminPassword != nil {
			password = *req.AdminPassword
		}
		if _, err := h.authSvc.UpdateSystemAdminCredentials(username, password); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "INVALID_ADMIN_CREDENTIALS"})
			return
		}
	}

	if req.PublicBaseURL != nil {
		if _, err := h.authSvc.UpdatePublicBaseURL(*req.PublicBaseURL); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}

	if req.ImportMaxMB != nil {
		if _, err := h.authSvc.UpdateImportMaxMB(*req.ImportMaxMB); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, service.ErrInvalidImportMaxMB) {
				status = http.StatusBadRequest
			}
			c.JSON(status, gin.H{"error": err.Error(), "code": "INVALID_IMPORT_MAX_MB"})
			return
		}
	}

	if req.NoteServiceEnabled != nil {
		if _, err := h.authSvc.UpdateNoteServiceEnabled(*req.NoteServiceEnabled); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}

	if req.ServiceURL != nil || req.ServiceEnabled != nil {
		cur := h.authSvc.GetSystemSettings()
		nextURL := cur.ServiceURL
		if req.ServiceURL != nil {
			nextURL = *req.ServiceURL
		}
		nextEnabled := cur.ServiceEnabled
		if req.ServiceEnabled != nil {
			nextEnabled = *req.ServiceEnabled
		}
		if _, err := h.authSvc.UpdateServiceConfig(nextURL, nextEnabled); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, service.ErrInvalidServiceURL) {
				status = http.StatusBadRequest
			}
			c.JSON(status, gin.H{"error": err.Error(), "code": "INVALID_SERVICE_URL"})
			return
		}
	}

	c.JSON(http.StatusOK, systemSettingsResponse(h.authSvc.GetSystemSettings()))
}

func (h *APIHandler) handleAdminListProviders(c *gin.Context) {
	if h.providerSettings == nil || !h.providerSettings.Available() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": service.ErrProviderSettingsUnavailable.Error(),
			"code":  "PROVIDER_SETTINGS_UNAVAILABLE",
		})
		return
	}
	items, err := h.providerSettings.ListAdmin(true)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if items == nil {
		items = []model.AdminOAuthProvider{}
	}
	c.JSON(http.StatusOK, gin.H{
		"items":         items,
		"publicBaseUrl": strings.TrimRight(strings.TrimSpace(h.authSvc.PublicBaseURL()), "/"),
	})
}

func (h *APIHandler) handleAdminGetProvider(c *gin.Context) {
	if h.providerSettings == nil || !h.providerSettings.Available() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": service.ErrProviderSettingsUnavailable.Error(),
			"code":  "PROVIDER_SETTINGS_UNAVAILABLE",
		})
		return
	}
	item, err := h.providerSettings.GetAdmin(c.Param("id"))
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到指定的 provider", "code": "NOT_FOUND"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, item)
}

func (h *APIHandler) handleAdminCreateProvider(c *gin.Context) {
	if h.providerSettings == nil || !h.providerSettings.Available() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": service.ErrProviderSettingsUnavailable.Error(),
			"code":  "PROVIDER_SETTINGS_UNAVAILABLE",
		})
		return
	}
	var req model.AdminOAuthProviderUpsertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供完整的 provider 設定"})
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "provider id 為必填"})
		return
	}
	item, err := h.providerSettings.Create(req)
	if err != nil {
		status := http.StatusBadRequest
		code := "INVALID_PROVIDER"
		if errors.Is(err, service.ErrProviderSecretRequired) {
			code = "SECRET_REQUIRED"
		}
		c.JSON(status, gin.H{"error": err.Error(), "code": code})
		return
	}
	c.JSON(http.StatusCreated, item)
}

func (h *APIHandler) handleAdminUpdateProvider(c *gin.Context) {
	if h.providerSettings == nil || !h.providerSettings.Available() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": service.ErrProviderSettingsUnavailable.Error(),
			"code":  "PROVIDER_SETTINGS_UNAVAILABLE",
		})
		return
	}
	var req model.AdminOAuthProviderUpsertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供完整的 provider 設定"})
		return
	}
	item, err := h.providerSettings.Update(c.Param("id"), req)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到指定的 provider", "code": "NOT_FOUND"})
			return
		}
		if errors.Is(err, service.ErrProviderIDImmutable) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "ID_IMMUTABLE"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "INVALID_PROVIDER"})
		return
	}
	c.JSON(http.StatusOK, item)
}

func (h *APIHandler) handleAdminPatchProvider(c *gin.Context) {
	if h.providerSettings == nil || !h.providerSettings.Available() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": service.ErrProviderSettingsUnavailable.Error(),
			"code":  "PROVIDER_SETTINGS_UNAVAILABLE",
		})
		return
	}
	var req model.AdminOAuthProviderPatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供 enabled 或 allow 欄位"})
		return
	}
	if req.Enabled == nil && req.Allow == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供 enabled 或 allow 欄位"})
		return
	}
	item, err := h.providerSettings.Patch(c.Param("id"), req)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到指定的 provider", "code": "NOT_FOUND"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "INVALID_PROVIDER"})
		return
	}
	c.JSON(http.StatusOK, item)
}

func (h *APIHandler) handleAdminDeleteProvider(c *gin.Context) {
	if h.providerSettings == nil || !h.providerSettings.Available() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": service.ErrProviderSettingsUnavailable.Error(),
			"code":  "PROVIDER_SETTINGS_UNAVAILABLE",
		})
		return
	}
	if err := h.providerSettings.Delete(c.Param("id")); err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到指定的 provider", "code": "NOT_FOUND"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
