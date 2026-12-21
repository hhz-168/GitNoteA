package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/internal/service"
	"github.com/houzin/webnote/pkg/ftsindex"
)

type APIHandler struct {
	authSvc          *service.AuthService
	wsMgr            *service.WorkspaceManager
	appDB            *appdb.DB
	officeSvc        *service.OfficeService
	shareSvc         *service.ShareService
	sseHub           *SSEHub
	providerSettings *service.ProviderSettingsService
	shareSearchLimit *shareSearchLimiter
	loginLimit       *loginLimiter
	// localOAuthBase 為單機模式固定 OAuth 回呼服務位址；未啟動時為空。
	localOAuthBase string
	// pairStore 保存桌面端向 service 換取憑證的一次性配對碼（短 TTL、單次取用）。
	pairStore *desktopPairStore
	// localPair 保存本機端（桌面／行動）向 service 發起的配對 session（短 TTL）。
	localPair *localPairStore
	// importUploads 保存匯入外部筆記的分段上傳暫存檔。
	importUploads *importUploadStore
}

func NewAPIHandler(
	authSvc *service.AuthService,
	wsMgr *service.WorkspaceManager,
	appDB *appdb.DB,
	officeSvc *service.OfficeService,
	sseHub *SSEHub,
) *APIHandler {
	return &APIHandler{
		authSvc:   authSvc,
		wsMgr:     wsMgr,
		appDB:     appDB,
		officeSvc: officeSvc,
		sseHub:    sseHub,
		// 公開分享搜尋限流：每分鐘 30 次，足夠正常瀏覽，也能擋住腳本掃描
		shareSearchLimit: newShareSearchLimiter(30, time.Minute),
		loginLimit:       newLoginLimiter(),
		pairStore:        newDesktopPairStore(3 * time.Minute),
		localPair:        newLocalPairStore(),
		importUploads:    newImportUploadStore(),
	}
}

// SetProviderSettings 注入管理員 OAuth Provider 設定服務（可選）。
func (h *APIHandler) SetProviderSettings(svc *service.ProviderSettingsService) {
	h.providerSettings = svc
}

// SetLocalOAuthBase 注入單機模式的固定 OAuth 回呼服務位址（例如 http://127.0.0.1:53682）。
func (h *APIHandler) SetLocalOAuthBase(base string) {
	h.localOAuthBase = base
}

// SetShareService 注入分享服務。
func (h *APIHandler) SetShareService(svc *service.ShareService) {
	h.shareSvc = svc
}

func (h *APIHandler) RegisterRoutes(r *gin.Engine) {
	v1 := r.Group("/api/v1")

	// 公開認證與 OAuth 端點
	v1.GET("/auth/providers", h.handleAuthProviders)
	v1.GET("/auth/oauth/:provider/login", h.handleOAuthLogin)
	v1.GET("/auth/oauth/:provider/callback", h.handleOAuthCallback)
	v1.POST("/auth/login", h.handleLogin)
	v1.POST("/auth/logout", h.handleLogout)
	v1.GET("/auth/check", h.handleAuthCheck)

	// ONLYOFFICE Document Server 回呼端點：不走 session，改以簽章 ref / JWT 驗證
	v1.GET("/office/download", h.handleOfficeDownload)
	v1.POST("/office/callback", h.handleOfficeCallback)

	// 公開分享讀取（未登入可用；以高熵 token 驗證）
	pub := v1.Group("/public/shares/:token")
	{
		pub.GET("", h.handlePublicShareMeta)
		pub.GET("/notes", h.handlePublicShareNotes)
		pub.GET("/notes/detail", h.handlePublicShareNoteDetail)
		pub.GET("/notes/thumbnail", h.handlePublicShareThumbnail)
		pub.GET("/assets", h.handlePublicShareAsset)
		pub.GET("/notebooks", h.handlePublicShareNotebooks)
		pub.GET("/tags", h.handlePublicShareTags)
		pub.GET("/search", h.handlePublicShareSearch)
		pub.GET("/office/config", h.handlePublicShareOfficeConfig)
	}

	// 桌面端配對輪詢（公開；以高熵一次性配對碼驗證，短 TTL、取用即失效）。
	v1.GET("/desktop/pair/:code", h.handleDesktopPairPoll)
	// 已配對裝置以持久裝置憑證換取新的 Git Access Token（公開；驗證裝置憑證雜湊）。
	v1.POST("/desktop/pair/refresh", h.handleDesktopPairRefresh)

	// 受保護端點
	protected := v1.Group("")
	protected.Use(SessionAuthMiddleware(h.authSvc))
	{
		protected.POST("/auth/private/setup", h.handlePrivateSetup)
		protected.POST("/auth/private/unlock", h.handlePrivateUnlock)

		// 桌面端在 service 授權頁完成確認後，把使用者已連結的 Git 憑證放進一次性配對碼。
		protected.POST("/desktop/pair/authorize", h.handleDesktopPairAuthorize)

		// 本機 PAT 直連（桌面單機模式：直接對遠端 Git 平台認證）
		protected.POST("/local/connect", h.requireDesktop, h.handleLocalConnect)
		protected.GET("/local/connection", h.requireDesktop, h.handleLocalConnectionStatus)
		protected.DELETE("/local/connection", h.requireDesktop, h.handleLocalDisconnect)
		// 一鍵 OAuth：本機向自架的 git-note service 發起配對（由 service 代理 OAuth，client secret 不進 App）
		protected.POST("/local/pair/start", h.requireDesktop, h.handleLocalPairStart)
		protected.GET("/local/pair/:code", h.requireDesktop, h.handleLocalPairPoll)

		// 已登錄的遠端 Git 帳號：列表／切換／撤銷授權（桌面多帳號）
		protected.GET("/git/connections", h.requireDesktop, h.handleListGitConnections)
		protected.POST("/git/connections/:id/activate", h.requireDesktop, h.handleActivateGitConnection)
		protected.DELETE("/git/connections/:id", h.requireDesktop, h.handleRevokeGitConnection)

		// 多用戶 Git Workspace & 手動同步端點
		protected.GET("/workspace/repos", h.handleWorkspaceListRepos)
		protected.POST("/workspace/repos", h.handleWorkspaceCreateRepo)
		protected.GET("/workspace/branches", h.handleWorkspaceBranches)
		protected.POST("/workspace/select", h.handleWorkspaceSelect)
		protected.GET("/workspace/clone-jobs/active", h.handleCloneJobsActive)
		protected.GET("/workspace/clone-jobs/:id", h.handleCloneJobGet)
		protected.GET("/workspace/status", h.handleWorkspaceStatus)
		protected.GET("/workspace/diff", h.handleWorkspaceDiff)
		protected.POST("/workspace/discard", h.handleWorkspaceDiscard)
		protected.POST("/workspace/fetch", h.handleWorkspaceFetch)
		protected.POST("/workspace/pull", h.handleWorkspacePull)
		protected.POST("/workspace/commit", h.handleWorkspaceCommit)
		protected.POST("/workspace/push", h.handleWorkspacePush)
		protected.POST("/workspace/disconnect", h.handleWorkspaceDisconnect)
		protected.POST("/workspace/remove-local", h.handleWorkspaceRemoveLocal)
		protected.POST("/workspace/local", h.handleWorkspaceUseLocal)
		protected.POST("/workspace/local-notebook", h.requireDesktop, h.handleEnableLocalNotebook)
		protected.POST("/workspace/local-copy", h.requireDesktop, h.handleCreateLocalCopy)
		protected.POST("/workspace/local-copy/select", h.requireDesktop, h.handleSelectLocalCopy)
		protected.POST("/workspace/local-notebook/publish", h.requireDesktop, h.handlePublishLocalNotebook)

		// 本機筆記庫資料夾（桌面單機模式可切換；web／NAS 模式唯讀查詢）
		protected.GET("/vault/path", h.handleGetVaultPath)
		protected.POST("/vault/path", h.handleSetVaultPath)
		protected.POST("/vault/switch", h.handleStartVaultSwitch)
		protected.GET("/vault/switch", h.handleVaultSwitchStatus)

		protected.GET("/system/status", h.handleSystemStatus)
		protected.GET("/events", h.sseHub.ServeGin)
		protected.POST("/index/rebuild", h.handleRebuildIndex)
		protected.GET("/import/limits", h.handleImportLimits)
		protected.POST("/import/uploads", h.handleImportUploadCreate)
		protected.PUT("/import/uploads/:id", h.handleImportUploadChunk)
		protected.DELETE("/import/uploads/:id", h.handleImportUploadCancel)
		protected.POST("/import/notes", h.handleImportNotes)

		protected.GET("/notebooks", h.handleListNotebooks)
		protected.POST("/notebooks", h.handleCreateNotebook)
		protected.POST("/notebooks/rename", h.handleRenameNotebook)
		protected.POST("/notebooks/move", h.handleMoveNotebook)
		protected.DELETE("/notebooks", h.handleDeleteNotebook)
		protected.GET("/trash", h.handleListTrash)
		protected.POST("/trash/restore", h.handleRestoreTrash)
		protected.POST("/trash/empty", h.handleEmptyTrash)
		protected.GET("/tags", h.handleListTags)

		protected.GET("/notes", h.handleListNotes)
		protected.GET("/notes/detail", h.handleGetNote)
		protected.GET("/notes/thumbnail", h.handleNoteThumbnail)
		protected.POST("/notes", h.handleCreateNote)
		protected.PUT("/notes", h.handleUpdateNote)
		protected.POST("/notes/move", h.handleMoveNote)
		protected.DELETE("/notes", h.handleDeleteNote)

		protected.GET("/search", h.handleSearch)

		protected.GET("/assets", h.handleServeAsset)
		protected.POST("/assets/upload", h.handleUploadAsset)
		protected.POST("/assets/import-remote", h.handleImportRemoteAsset)

		protected.GET("/office/config", h.handleOfficeConfig)
		// 桌面版：用本機已安裝的程式開啟 Office 附件（web／NAS 部署為 404）
		protected.GET("/office/openers", h.requireDesktop, h.handleOfficeOpeners)
		protected.POST("/office/open", h.requireDesktop, h.handleOpenOfficeFile)

		// 擁有者分享管理
		protected.POST("/shares", h.handleCreateShare)
		protected.GET("/shares", h.handleListOwnedShares)
		protected.GET("/shares/received", h.handleListReceivedShares)
		protected.GET("/shares/:id", h.handleGetOwnedShare)
		protected.DELETE("/shares/:id", h.handleRevokeShare)
		protected.POST("/shares/:id/regenerate-token", h.handleRegenerateShareToken)
		protected.GET("/share-groups", h.handleListShareGroupsForUser)
		protected.GET("/share-users", h.handleListKnownUsersForShare)

		// 被授權者唯讀讀取
		protected.GET("/shared/:id", h.handleSharedMeta)
		protected.GET("/shared/:id/notes", h.handleSharedNotes)
		protected.GET("/shared/:id/notes/detail", h.handleSharedNoteDetail)
		protected.GET("/shared/:id/notes/thumbnail", h.handleSharedThumbnail)
		protected.GET("/shared/:id/assets", h.handleSharedAsset)
		protected.GET("/shared/:id/notebooks", h.handleSharedNotebooks)
		protected.GET("/shared/:id/tags", h.handleSharedTags)
		protected.GET("/shared/:id/search", h.handleSharedSearch)
		protected.GET("/shared/:id/office/config", h.handleSharedOfficeConfig)
	}

	admin := v1.Group("/admin")
	admin.Use(AdminAuthMiddleware(h.authSvc))
	{
		admin.GET("/system-settings", h.handleAdminGetSystemSettings)
		admin.PUT("/system-settings", h.handleAdminUpdateSystemSettings)
		admin.GET("/providers", h.handleAdminListProviders)
		admin.GET("/providers/:id", h.handleAdminGetProvider)
		admin.POST("/providers", h.handleAdminCreateProvider)
		admin.PUT("/providers/:id", h.handleAdminUpdateProvider)
		admin.PATCH("/providers/:id", h.handleAdminPatchProvider)
		admin.DELETE("/providers/:id", h.handleAdminDeleteProvider)

		admin.GET("/groups", h.handleAdminListGroups)
		admin.POST("/groups", h.handleAdminCreateGroup)
		admin.PUT("/groups/:id", h.handleAdminUpdateGroup)
		admin.DELETE("/groups/:id", h.handleAdminDeleteGroup)
		admin.GET("/groups/:id/members", h.handleAdminListGroupMembers)
		admin.POST("/groups/:id/members", h.handleAdminAddGroupMember)
		admin.DELETE("/groups/:id/members/:userId", h.handleAdminRemoveGroupMember)
		admin.GET("/users", h.handleAdminListKnownUsers)
	}
}

func (h *APIHandler) requestBaseURL(c *gin.Context) string {
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + c.Request.Host
}

func (h *APIHandler) isSecureCookie(c *gin.Context) bool {
	if strings.HasPrefix(strings.ToLower(h.authSvc.PublicBaseURL()), "https://") {
		return true
	}
	return c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
}

func (h *APIHandler) setSessionCookie(c *gin.Context, tok string, maxAge int) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(sessionTokenCookie, tok, maxAge, "/", "", h.isSecureCookie(c), true)
}

func (h *APIHandler) handleAuthProviders(c *gin.Context) {
	c.JSON(http.StatusOK, model.AuthProvidersResponse{
		AuthEnabled:          h.authSvc.IsAuthEnabled(),
		PasswordLoginEnabled: h.authSvc.IsPasswordLoginEnabled(),
		GitAvailable:         h.wsMgr.GitAvailable(),
		NoteServiceEnabled:   h.authSvc.NoteServiceEnabled(),
		Providers:            h.authSvc.ProvidersInfo(),
	})
}

func (h *APIHandler) handleOAuthLogin(c *gin.Context) {
	providerID := strings.TrimSpace(c.Param("provider"))
	// 關閉筆記服務時，僅允許從桌面配對頁（?pair=1）發起的授權登入，其餘一律拒絕。
	pairFlow := strings.TrimSpace(c.Query("pair")) == "1"
	if h.authSvc.IsAuthEnabled() && !h.authSvc.NoteServiceEnabled() && !pairFlow {
		c.Redirect(http.StatusFound, "/login?error="+url.QueryEscape(service.ErrNotesServiceDisabled.Error()))
		return
	}
	authURL, stateCookieVal, err := h.authSvc.BeginOAuth(providerID, h.requestBaseURL(c))
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, service.ErrOAuthProviderNotFound) {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(oauthStateCookie, stateCookieVal, 600, "/", "", h.isSecureCookie(c), true)
	if pairFlow {
		c.SetCookie(oauthPairCookie, "1", 600, "/", "", h.isSecureCookie(c), true)
	} else {
		c.SetCookie(oauthPairCookie, "", -1, "/", "", h.isSecureCookie(c), true)
	}
	c.Redirect(http.StatusFound, authURL)
}

func (h *APIHandler) handleOAuthCallback(c *gin.Context) {
	providerID := strings.TrimSpace(c.Param("provider"))
	stateCookieVal, _ := c.Cookie(oauthStateCookie)
	pairCookieVal, _ := c.Cookie(oauthPairCookie)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(oauthStateCookie, "", -1, "/", "", h.isSecureCookie(c), true)
	if pairCookieVal != "" {
		c.SetCookie(oauthPairCookie, "", -1, "/", "", h.isSecureCookie(c), true)
	}
	if h.authSvc.IsAuthEnabled() && !h.authSvc.NoteServiceEnabled() && pairCookieVal != "1" {
		c.Redirect(http.StatusFound, "/login?error="+url.QueryEscape(service.ErrNotesServiceDisabled.Error()))
		return
	}

	if oauthErr := strings.TrimSpace(c.Query("error")); oauthErr != "" {
		desc := strings.TrimSpace(c.Query("error_description"))
		if desc == "" {
			desc = oauthErr
		}
		slog.Warn("oauth callback returned provider error", "provider", providerID, "error", oauthErr)
		c.Redirect(http.StatusFound, "/login?error="+url.QueryEscape("授權已取消或失敗："+desc))
		return
	}

	code := strings.TrimSpace(c.Query("code"))
	queryState := strings.TrimSpace(c.Query("state"))
	user, conn, sessionTok, exp, err := h.authSvc.CompleteOAuthCallback(
		c.Request.Context(),
		providerID,
		code,
		queryState,
		stateCookieVal,
		h.requestBaseURL(c),
	)
	if err != nil {
		slog.Warn("oauth callback failed", "provider", providerID, "err", err)
		c.Redirect(http.StatusFound, "/login?error="+url.QueryEscape(err.Error()))
		return
	}

	maxAge := int(time.Until(exp).Seconds())
	if maxAge < 60 {
		maxAge = 3600
	}
	h.setSessionCookie(c, sessionTok, maxAge)
	slog.Info("oauth login succeeded", "provider", providerID, "userID", user.ID, "login", conn.Login)
	c.Redirect(http.StatusFound, "/")
}

func (h *APIHandler) handleLogin(c *gin.Context) {
	var req model.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請輸入帳號與密碼"})
		return
	}

	// 單機模式沒有帳號體系，Login 不驗密碼，不需要限流。
	limited := h.authSvc.IsAuthEnabled()
	ip := c.ClientIP()
	if limited {
		if wait := h.loginLimit.retryAfter(ip, req.Username); wait > 0 {
			writeLoginThrottled(c, wait)
			return
		}
	}

	tok, exp, err := h.authSvc.Login(req.Username, req.Password)
	if err != nil {
		if limited {
			if blocked := h.loginLimit.recordFailure(ip, req.Username); blocked > 0 {
				slog.Warn("password login throttled", "username", req.Username, "ip", ip, "blockFor", blocked)
			}
		}
		if errors.Is(err, service.ErrNotesServiceDisabled) {
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "NOTES_SERVICE_DISABLED"})
			return
		}
		if errors.Is(err, service.ErrPasswordLoginDisabled) {
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "PASSWORD_LOGIN_DISABLED"})
			return
		}
		// 帳密正確但不是管理員時，回應與密碼錯誤完全相同，避免洩漏「這組密碼是對的」。
		if errors.Is(err, service.ErrAdminLoginOnly) {
			slog.Warn("password login rejected: not an admin identity", "username", req.Username, "ip", ip)
		} else {
			slog.Warn("password login failed", "username", req.Username, "ip", ip)
		}
		c.JSON(http.StatusUnauthorized, gin.H{"error": service.ErrInvalidCredentials.Error(), "code": "INVALID_CREDENTIALS"})
		return
	}
	if limited {
		h.loginLimit.recordSuccess(ip, req.Username)
	}

	maxAge := int(time.Until(exp).Seconds())
	h.setSessionCookie(c, tok, maxAge)

	c.JSON(http.StatusOK, model.LoginResponse{
		Token:       tok,
		Username:    req.Username,
		ExpiresAt:   exp.Format(time.RFC3339),
		AuthEnabled: h.authSvc.IsAuthEnabled(),
		Mode:        "local",
	})
}

func (h *APIHandler) handleLogout(c *gin.Context) {
	h.setSessionCookie(c, "", -1)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// vaultSetupRequired 判斷桌面版是否需要引導使用者選資料夾：
// 只有單機模式、尚未切到 Git 筆記庫、沒存過選擇、且預設資料夾是空的才提示。
func (h *APIHandler) vaultSetupRequired() bool {
	if !h.wsMgr.Standalone() || h.wsMgr.HasActiveGitWorkspace("local") {
		return false
	}
	if h.appDB != nil {
		if _, err := h.appDB.GetSystemSetting(appdb.SettingLocalVaultPath); err == nil {
			return false
		}
	}
	entries, err := os.ReadDir(h.wsMgr.LocalVaultPath())
	if err != nil {
		return false
	}
	return len(entries) == 0
}

func (h *APIHandler) handleAuthCheck(c *gin.Context) {
	if !h.authSvc.IsAuthEnabled() {
		resp := model.AuthCheckResponse{
			Authenticated:        true,
			AuthEnabled:          false,
			Mode:                 "local",
			UserID:               "local",
			Username:             "local",
			HasWorkspace:         true,
			PrivateZoneEnabled:   h.authSvc.IsPrivateZoneEnabled(),
			PrivatePinConfigured: true,
			PrivateUnlocked:      true,
			GitAvailable:         h.wsMgr.GitAvailable(),
			IsAdmin:              true,
			VaultSetupRequired:   h.vaultSetupRequired(),
			LocalOAuthBase:       h.localOAuthBase,
			LocalConnected:       false,
			LocalNotebook:        h.wsMgr.LocalNotebookEnabled(),
			ServiceURL:           h.authSvc.ServiceURL(),
			DefaultServiceURL:    h.authSvc.DefaultServiceURL(),
			ServiceEnabled:       h.authSvc.ServiceEnabled(),
			AllowPublicRepos:     h.wsMgr.AllowPublicRepos(),
			NoteServiceEnabled:   h.authSvc.NoteServiceEnabled(),
		}
		if _, _, connected := h.authSvc.LocalConnectionStatus("local"); connected {
			resp.LocalConnected = true
		}
		// 單機模式：若已用 PAT 連線，把遠端身分帶給前端（頭像／帳號／平台），
		// 讓「Git 連線」與工作台顯示一致。未連線則保持 local。
		if conn, remoteUser, ok := h.authSvc.LocalConnectionStatus("local"); ok && remoteUser != nil {
			resp.Login = remoteUser.Login
			resp.RemoteBaseURL = conn.BaseURL
			if remoteUser.DisplayName != "" {
				resp.Username = remoteUser.DisplayName
			} else {
				resp.Username = remoteUser.Login
			}
			resp.Avatar = remoteUser.Avatar
			if prov, provOK := h.authSvc.ProviderForConnection(*conn); provOK {
				resp.Provider = &model.OAuthProviderInfo{ID: prov.ID(), Type: prov.Type(), Name: prov.Name()}
			} else {
				resp.Provider = &model.OAuthProviderInfo{ID: conn.ProviderID, Type: conn.ProviderType, Name: conn.ProviderType}
			}
		}
		// 工作區是否掛載取決於磁碟狀態而非 Token：登出或 Token 失效後工作副本仍在，
		// 前端仍需顯示目前儲存庫與同步 UI（與 web 版一致），重新連線即可恢復推送。
		if resp.Workspace == nil && h.wsMgr.HasActiveGitWorkspace("local") {
			if ws, wsErr := h.wsMgr.WorkspaceSummary("local"); wsErr == nil {
				resp.Workspace = ws
			}
		}
		if resp.Workspace == nil && h.wsMgr.LocalNotebookActive() {
			resp.Workspace = h.wsMgr.LocalNotebookSummary()
		}
		c.JSON(http.StatusOK, resp)
		return
	}

	claims, _, err := authenticateSession(c, h.authSvc, false)
	if err != nil {
		c.JSON(http.StatusOK, model.AuthCheckResponse{
			Authenticated:      false,
			AuthEnabled:        true,
			PrivateZoneEnabled: h.authSvc.IsPrivateZoneEnabled(),
			// 私密區停用時視為已解鎖（不需 PIN）；啟用時未登入一律為鎖定
			PrivateUnlocked:    !h.authSvc.IsPrivateZoneEnabled(),
			GitAvailable:       h.wsMgr.GitAvailable(),
			AllowPublicRepos:   h.wsMgr.AllowPublicRepos(),
			NoteServiceEnabled: h.authSvc.NoteServiceEnabled(),
		})
		return
	}

	c.Set("userID", claims.UserID)
	pinConfigured, _ := h.authSvc.IsPrivatePINConfigured(claims.UserID, claims.Mode)

	resp := model.AuthCheckResponse{
		Authenticated:        true,
		AuthEnabled:          true,
		Mode:                 claims.Mode,
		UserID:               claims.UserID,
		Username:             claims.Subject,
		PrivateZoneEnabled:   h.authSvc.IsPrivateZoneEnabled(),
		PrivatePinConfigured: pinConfigured,
		PrivateUnlocked:      IsPrivateUnlocked(c, h.authSvc),
		GitAvailable:         h.wsMgr.GitAvailable(),
		AllowPublicRepos:     h.wsMgr.AllowPublicRepos(),
		NoteServiceEnabled:   h.authSvc.NoteServiceEnabled(),
	}

	adminIdents := []string{claims.Subject}
	if isGitSessionMode(claims.Mode) && h.appDB != nil {
		if conn, err := h.appDB.GetConnectionByUserID(claims.UserID); err == nil {
			resp.Login = conn.Login
			resp.RemoteBaseURL = conn.BaseURL
			resp.Username = conn.Login
			if conn.DisplayName != "" {
				resp.Username = conn.DisplayName
			}
			resp.Avatar = conn.Avatar
			adminIdents = append(adminIdents, conn.Login, conn.RemoteUserID)
			if prov, ok := h.authSvc.ProviderForConnection(conn); ok {
				resp.Provider = &model.OAuthProviderInfo{
					ID:   prov.ID(),
					Type: prov.Type(),
					Name: prov.Name(),
				}
			}
		}
		if ws, err := h.wsMgr.WorkspaceSummary(claims.UserID); err == nil {
			resp.HasWorkspace = true
			resp.Workspace = ws
		}
	} else {
		resp.HasWorkspace = true
		if ws, err := h.wsMgr.WorkspaceSummary("local"); err == nil {
			resp.Workspace = ws
		}
	}
	resp.IsAdmin = h.authSvc.IsAdmin(claims, adminIdents...)

	c.JSON(http.StatusOK, resp)
}

// SessionModePAT 為「本機 PAT 直連」的 session 模式（桌面單機模式）。
const SessionModePAT = "pat"

// isGitSessionMode 判斷此 session 是否綁定了遠端 Git 身分（OAuth 或本機 PAT 直連）。
func isGitSessionMode(mode string) bool {
	return mode == "oauth" || mode == SessionModePAT
}

// respondPrivateZoneDisabled 在私密區停用時回覆明確錯誤碼；handler 本身保留，設定 private_zone.enabled=true 即可恢復
func (h *APIHandler) respondPrivateZoneDisabled(c *gin.Context) bool {
	if h.authSvc.IsPrivateZoneEnabled() {
		return false
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": "私密區功能已停用", "code": "PRIVATE_ZONE_DISABLED"})
	return true
}

func (h *APIHandler) handlePrivateSetup(c *gin.Context) {
	if h.respondPrivateZoneDisabled(c) {
		return
	}
	var req model.PrivateSetupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請輸入私密筆記區 PIN"})
		return
	}
	userID := c.GetString("userID")
	mode := c.GetString("authMode")
	pt, exp, ttlMin, err := h.authSvc.SetupPrivatePIN(userID, mode, req.PIN, req.CurrentPIN)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidPrivatePIN):
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "INVALID_PRIVATE_PIN"})
		case errors.Is(err, service.ErrWeakPrivatePIN), errors.Is(err, service.ErrPrivatePINAlreadySet):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "INVALID_PRIVATE_PIN_SETUP"})
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		}
		return
	}
	c.JSON(http.StatusOK, model.PrivateUnlockResponse{
		PrivateToken: pt,
		ExpiresAt:    exp.Format(time.RFC3339),
		TTLMinutes:   ttlMin,
	})
}

func (h *APIHandler) handlePrivateUnlock(c *gin.Context) {
	if h.respondPrivateZoneDisabled(c) {
		return
	}
	var req model.PrivateUnlockRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請輸入私密筆記區解鎖密碼"})
		return
	}

	userID := c.GetString("userID")
	mode := c.GetString("authMode")
	pt, exp, ttlMin, err := h.authSvc.UnlockPrivateZoneForUser(userID, mode, req.PIN)
	if err != nil {
		if errors.Is(err, service.ErrPrivatePINNotSet) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "PRIVATE_PIN_NOT_SET"})
			return
		}
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "INVALID_PRIVATE_PIN"})
		return
	}

	c.JSON(http.StatusOK, model.PrivateUnlockResponse{
		PrivateToken: pt,
		ExpiresAt:    exp.Format(time.RFC3339),
		TTLMinutes:   ttlMin,
	})
}

// --- Workspace & Git Sync Handlers ---

// requireOAuthUser 回傳「可操作 Git 筆記庫」的內部 user id。
//
// 允許三種情形：
//  1. OAuth session（多用戶伺服器）；
//  2. PAT session（mode=pat）；
//  3. 未啟用 WebNote 登入的單機模式：身分固定為 "local"，等同本機唯一使用者，
//     其遠端憑證由 POST /api/v1/local/connect 保存（未連線時後續 Git 操作會回 REAUTH_REQUIRED）。
func (h *APIHandler) requireOAuthUser(c *gin.Context) (string, bool) {
	userID := c.GetString("userID")
	mode := c.GetString("authMode")
	if userID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少使用者身分"})
		return "", false
	}
	if mode == "oauth" || mode == SessionModePAT {
		return userID, true
	}
	if !h.authSvc.IsAuthEnabled() && userID == "local" {
		return userID, true
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": "此操作僅適用於 Git 筆記庫模式"})
	return "", false
}

func (h *APIHandler) handleWorkspaceListRepos(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	// localOnly=1：僅本機 DB／磁碟清單，不打遠端（前端首屏漸進載入）
	localOnly := c.Query("localOnly") == "1" || strings.EqualFold(c.Query("localOnly"), "true")
	// metaOnly=1：本機清單只回 DB 元資料，不對每個庫跑 git status（Switcher 瞬間出列表）
	metaOnly := c.Query("metaOnly") == "1" || strings.EqualFold(c.Query("metaOnly"), "true")
	var resp model.WorkspaceReposResponse
	var err error
	if localOnly {
		resp, err = h.wsMgr.ListReposLocalOnly(c.Request.Context(), userID, metaOnly)
	} else {
		resp, err = h.wsMgr.ListReposWithStatus(c.Request.Context(), userID)
	}
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	resp.ActiveCloneJob = h.wsMgr.ActiveCloneJob(userID)
	c.JSON(http.StatusOK, resp)
}

/*
createRepoConflictPayload 回「遠端已有同名儲存庫」。

同樣把平台原文放在 `detail`：GitLab 會說 `has already been taken`、
GitHub 說 `name already exists on this account`，比我們自己猜的準。
*/
func createRepoConflictPayload(err error) gin.H {
	detail := gitprovider.ProviderMessage(err)
	msg := gitprovider.ErrRepoExists.Error()
	if detail != "" {
		msg += "：" + detail
	}
	return gin.H{
		"error":  msg,
		"code":   "CONFLICT",
		"detail": detail,
	}
}

func (h *APIHandler) handleWorkspaceCreateRepo(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	var req model.CreateRepoRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請輸入儲存庫名稱"})
		return
	}
	repo, err := h.wsMgr.CreateRepo(c.Request.Context(), userID, req)
	if err != nil {
		if errors.Is(err, gitprovider.ErrForbidden) || errors.Is(err, gitprovider.ErrUnauthorized) {
			c.JSON(http.StatusForbidden, createRepoDeniedPayload(err))
			return
		}
		if errors.Is(err, gitprovider.ErrRepoExists) {
			c.JSON(http.StatusConflict, createRepoConflictPayload(err))
			return
		}
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusCreated, repo)
}

/*
createRepoDeniedPayload 回「Token 沒有建立儲存庫的權限」。

`detail` 是遠端平台原始訊息，前端直接顯示；`error` 也把它接在後面，
這樣用 curl／其他客戶端打 API 時同樣看得到真正的原因（而不是只有一句中文）。
不要在訊息裡寫死「GitLab 需 api」——用 Gitea／GitHub 的人會以為搞錯平台。
*/
func createRepoDeniedPayload(err error) gin.H {
	detail := gitprovider.ProviderMessage(err)
	msg := "Token 沒有建立儲存庫的權限"
	if detail != "" {
		msg += "：" + detail
	}
	return gin.H{
		"error":  msg,
		"code":   "FORBIDDEN",
		"detail": detail,
	}
}

// POST /api/v1/workspace/local
// 切回本機筆記庫（清掉目前啟用的 Git 工作區，保留所有連線與副本）。
func (h *APIHandler) handleWorkspaceUseLocal(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	if err := h.wsMgr.SwitchToLocal(userID); err != nil {
		h.writeDomainError(c, err)
		return
	}
	resp := gin.H{"ok": true}
	if h.wsMgr.LocalNotebookEnabled() {
		resp["workspace"] = h.wsMgr.LocalNotebookSummary()
	}
	c.JSON(http.StatusOK, resp)
}

// POST /api/v1/workspace/local-notebook
// 首次啟動選擇先存在本機：建立未連結 Git 的本機筆記庫並切換過去。
func (h *APIHandler) handleEnableLocalNotebook(c *gin.Context) {
	if _, ok := h.requireOAuthUser(c); !ok {
		return
	}
	ws, err := h.wsMgr.EnableLocalNotebook()
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "workspace": ws})
}

// POST /api/v1/workspace/local-copy
// 在 <筆記庫根>/locals/ 下建立一條新的未連結本機副本並切換過去。
func (h *APIHandler) handleCreateLocalCopy(c *gin.Context) {
	if _, ok := h.requireOAuthUser(c); !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		h.writeDomainError(c, service.ErrLocalCopyNameInvalid)
		return
	}
	ws, err := h.wsMgr.CreateLocalCopy(c.Request.Context(), req.Name)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "workspace": ws})
}

// POST /api/v1/workspace/local-copy/select
// 切換到指定的本機副本；workspaceId 為空時切到預設本機筆記。
func (h *APIHandler) handleSelectLocalCopy(c *gin.Context) {
	if _, ok := h.requireOAuthUser(c); !ok {
		return
	}
	var req struct {
		WorkspaceID string `json:"workspaceId"`
	}
	_ = c.ShouldBindJSON(&req)
	ws, err := h.wsMgr.SelectLocalCopy(c.Request.Context(), req.WorkspaceID)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "workspace": ws})
}

// POST /api/v1/workspace/local-notebook/publish
// 本機副本連結遠端：建立遠端私人筆記庫 → 把本機副本搬進去 → commit、push；
// 成功後移除該本機副本（原檔在 push 成功後才刪，其他本機副本不受影響）。
func (h *APIHandler) handlePublishLocalNotebook(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	var req struct {
		Name        string `json:"name" binding:"required"`
		Description string `json:"description"`
		WorkspaceID string `json:"workspaceId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請輸入儲存庫名稱"})
		return
	}
	ws, err := h.wsMgr.PublishLocalCopy(c.Request.Context(), userID, req.WorkspaceID, model.CreateRepoRequest{
		Name:        req.Name,
		Description: req.Description,
	})
	if err != nil {
		if errors.Is(err, gitprovider.ErrForbidden) || errors.Is(err, gitprovider.ErrUnauthorized) {
			c.JSON(http.StatusForbidden, createRepoDeniedPayload(err))
			return
		}
		if errors.Is(err, gitprovider.ErrRepoExists) {
			c.JSON(http.StatusConflict, createRepoConflictPayload(err))
			return
		}
		if errors.Is(err, gitops.ErrLargeFileWarn) {
			c.JSON(http.StatusConflict, gin.H{
				"error": err.Error(),
				"code":  "LARGE_FILE_WARNING",
			})
			return
		}
		if errors.Is(err, service.ErrLocalNotebookRequired) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "LOCAL_NOTEBOOK_REQUIRED"})
			return
		}
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, ws)
}

func (h *APIHandler) handleWorkspaceSelect(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	var req model.SelectWorkspaceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請指定儲存庫名稱"})
		return
	}

	writeCloneBusy := func(busy *service.CloneBusyError) {
		c.JSON(http.StatusConflict, gin.H{
			"error":     busy.Error(),
			"code":      "CLONE_IN_PROGRESS",
			"jobId":     busy.Job.ID,
			"repo":      busy.Job.RepoFullName,
			"activeJob": busy.Job,
		})
	}

	// 本機已有可重用副本：同步切換後直接 200，前端可立刻進工作台（無需等 clone job）
	if ws, reused, err := h.wsMgr.TrySelectReusableLocal(c.Request.Context(), userID, req.RepoFullName); err != nil {
		var busy *service.CloneBusyError
		if errors.As(err, &busy) {
			writeCloneBusy(busy)
			return
		}
		h.writeDomainError(c, err)
		return
	} else if reused && ws != nil {
		c.JSON(http.StatusOK, ws)
		return
	}

	// 首次 Clone：立即回 202 與任務 ID；clone 在背景 goroutine 執行，不綁定本次 request 的 context
	job, existing, err := h.wsMgr.StartCloneJob(userID, req.RepoFullName, req.Branch)
	if err != nil {
		var busy *service.CloneBusyError
		if errors.As(err, &busy) {
			writeCloneBusy(busy)
			return
		}
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, model.StartCloneJobResponse{JobID: job.ID, Existing: existing, Job: job})
}

// GET /api/v1/workspace/branches?repoFullName=owner/repo
// 回傳遠端儲存庫可選分支（預設分支排最前），供首次 clone 前選擇。
func (h *APIHandler) handleWorkspaceBranches(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	resp, err := h.wsMgr.ListRepoBranches(c.Request.Context(), userID, c.Query("repoFullName"))
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (h *APIHandler) handleCloneJobsActive(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, h.wsMgr.CloneJobsState(userID))
}

func (h *APIHandler) handleCloneJobGet(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	job, found := h.wsMgr.GetCloneJob(userID, c.Param("id"))
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "找不到該 clone 任務", "code": "NOT_FOUND"})
		return
	}
	c.JSON(http.StatusOK, job)
}

func (h *APIHandler) handleWorkspaceStatus(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	st, err := h.wsMgr.GitStatus(c.Request.Context(), userID)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, st)
}

func (h *APIHandler) handleWorkspaceDiff(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	path := strings.TrimSpace(c.Query("path"))
	if path == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 path", "code": "BAD_REQUEST"})
		return
	}
	diff, err := h.wsMgr.GitFileDiff(c.Request.Context(), userID, path)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, diff)
}

func (h *APIHandler) handleWorkspaceDiscard(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	var req model.GitDiscardRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 path", "code": "BAD_REQUEST"})
		return
	}
	st, err := h.wsMgr.GitDiscardNote(c.Request.Context(), userID, req.Path)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, st)
}

func (h *APIHandler) handleWorkspaceFetch(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	st, err := h.wsMgr.GitFetch(c.Request.Context(), userID)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, st)
}

func (h *APIHandler) handleWorkspacePull(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	var req model.GitPullRequest
	_ = c.ShouldBindJSON(&req)
	res, err := h.wsMgr.GitPull(c.Request.Context(), userID, req.Autostash)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

func (h *APIHandler) handleWorkspaceCommit(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	var req model.GitCommitRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請輸入 Commit 訊息"})
		return
	}
	res, err := h.wsMgr.GitCommit(c.Request.Context(), userID, req.Message, req.ConfirmLargeFiles)
	if err != nil {
		if errors.Is(err, gitops.ErrLargeFileWarn) {
			c.JSON(http.StatusConflict, gin.H{
				"error":    err.Error(),
				"code":     "LARGE_FILE_WARNING",
				"warnings": res.Warnings,
			})
			return
		}
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

func (h *APIHandler) handleWorkspacePush(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	res, err := h.wsMgr.GitPush(c.Request.Context(), userID)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

func (h *APIHandler) handleWorkspaceDisconnect(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	if err := h.wsMgr.Disconnect(userID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.setSessionCookie(c, "", -1)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// handleWorkspaceRemoveLocal 刪除本機已 Clone 的工作副本（資料夾、索引、DB 紀錄）。
// force=false 時若仍有未同步變更，回 409 WORKSPACE_DIRTY 並附上 changedFiles，前端列出檔案後再帶 force=true 重送。
func (h *APIHandler) handleWorkspaceRemoveLocal(c *gin.Context) {
	userID, ok := h.requireOAuthUser(c)
	if !ok {
		return
	}
	var req struct {
		RepoFullName string `json:"repoFullName"`
		Force        bool   `json:"force"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.RepoFullName) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供要刪除的儲存庫名稱", "code": "INVALID_PATH"})
		return
	}
	res, err := h.wsMgr.RemoveLocalCopy(c.Request.Context(), userID, req.RepoFullName, req.Force)
	if err != nil {
		var dirty *service.WorkspaceDirtyError
		if errors.As(err, &dirty) {
			c.JSON(http.StatusConflict, gin.H{
				"error":        err.Error(),
				"code":         "WORKSPACE_DIRTY",
				"changedFiles": dirty.ChangedFiles,
				"ahead":        dirty.Ahead,
			})
			return
		}
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":           true,
		"repoFullName": res.RepoFullName,
		"freedBytes":   res.FreedBytes,
		"wasActive":    res.ActiveRemoved,
	})
}

// --- Vault Handlers (Per-User Workspace Isolated) ---

func (h *APIHandler) acquireVault(c *gin.Context) (*service.VaultService, func(), bool) {
	userID := c.GetString("userID")
	if userID == "" {
		userID = "local"
	}
	vault, _, release, err := h.wsMgr.AcquireVault(c.Request.Context(), userID)
	if err != nil {
		h.writeDomainError(c, err)
		return nil, func() {}, false
	}
	return vault, release, true
}

func (h *APIHandler) handleSystemStatus(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	priv := IsPrivateUnlocked(c, h.authSvc)
	st, err := vault.Status(priv)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, st)
}

func (h *APIHandler) notifyUserChange(c *gin.Context, eventType, relPath string) {
	if h.sseHub == nil {
		return
	}
	if c.GetString("authMode") == "oauth" {
		h.sseHub.BroadcastForUser(c.GetString("userID"), eventType, relPath)
	}
}

func (h *APIHandler) handleRebuildIndex(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	cnt, err := vault.RebuildIndex()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.notifyUserChange(c, "index_rebuilt", "")
	c.JSON(http.StatusOK, gin.H{"indexed": cnt})
}

func (h *APIHandler) handleListNotebooks(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	priv := IsPrivateUnlocked(c, h.authSvc)
	tree, total, starredCount, err := vault.ListNotebookTree(priv)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"items":           tree,
		"totalNotes":      total,
		"starredCount":    starredCount,
		"privateUnlocked": priv,
	})
}

func (h *APIHandler) handleCreateNotebook(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	var req model.CreateNotebookRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請輸入筆記本名稱"})
		return
	}
	priv := IsPrivateUnlocked(c, h.authSvc)
	node, err := vault.CreateNotebook(req.Path, priv)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusCreated, node)
}

func (h *APIHandler) handleRenameNotebook(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	var req model.RenameNotebookRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請輸入新的筆記本名稱"})
		return
	}
	node, err := vault.RenameNotebook(req.Path, req.NewName, IsPrivateUnlocked(c, h.authSvc))
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	h.notifyUserChange(c, "index_rebuilt", node.Path)
	c.JSON(http.StatusOK, node)
}

func (h *APIHandler) handleMoveNotebook(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	var req model.MoveNotebookRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請指定要移動的筆記本"})
		return
	}
	node, err := vault.MoveNotebook(req.Path, req.TargetParent, IsPrivateUnlocked(c, h.authSvc))
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	h.notifyUserChange(c, "index_rebuilt", node.Path)
	c.JSON(http.StatusOK, node)
}

func (h *APIHandler) handleDeleteNotebook(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	path := strings.TrimSpace(c.Query("path"))
	if path == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請指定要刪除的筆記本"})
		return
	}
	if err := vault.DeleteNotebook(path, IsPrivateUnlocked(c, h.authSvc)); err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": true, "path": path})
}

func (h *APIHandler) handleListTrash(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	items, err := vault.ListTrash(c.Query("path"), IsPrivateUnlocked(c, h.authSvc))
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h *APIHandler) handleEmptyTrash(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	deleted, kept, err := vault.EmptyTrash(IsPrivateUnlocked(c, h.authSvc))
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": deleted, "kept": kept})
}

func (h *APIHandler) handleRestoreTrash(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	var req model.RestoreTrashRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請指定要還原的項目"})
		return
	}
	res, err := vault.RestoreTrash(req.ID, IsPrivateUnlocked(c, h.authSvc))
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

func (h *APIHandler) handleListTags(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	priv := IsPrivateUnlocked(c, h.authSvc)
	tags, err := vault.ListTags(priv)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": tags})
}

func (h *APIHandler) handleListNotes(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	priv := IsPrivateUnlocked(c, h.authSvc)
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "300"))
	includePriv := priv && c.Query("includePrivate") == "true"

	nb := strings.TrimSpace(c.Query("notebook"))
	if nb != "" && vault.IsPrivatePath(nb) && priv {
		includePriv = true
	}

	started := time.Now()
	res, err := vault.ListNotes(ftsindex.ListFilter{
		Notebook:       nb,
		Tag:            strings.TrimSpace(c.Query("tag")),
		OnlyStarred:    c.Query("starred") == "true" || c.Query("starred") == "1",
		Query:          strings.TrimSpace(c.Query("q")),
		SortBy:         c.DefaultQuery("sortBy", "modified"),
		SortDir:        c.DefaultQuery("sortDir", "desc"),
		IncludePrivate: includePriv,
		Offset:         offset,
		Limit:          limit,
	}, priv)
	elapsed := time.Since(started)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	if elapsed > 100*time.Millisecond {
		slog.Warn("slow ListNotes",
			"notebook", nb,
			"q", strings.TrimSpace(c.Query("q")),
			"items", len(res.Items),
			"total", res.Total,
			"ms", elapsed.Milliseconds(),
		)
	}
	c.JSON(http.StatusOK, res)
}

func (h *APIHandler) handleGetNote(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	path := c.Query("path")
	priv := IsPrivateUnlocked(c, h.authSvc)
	started := time.Now()
	note, err := vault.GetNote(path, priv)
	elapsed := time.Since(started)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	if elapsed > 100*time.Millisecond {
		slog.Warn("slow GetNote", "path", path, "ms", elapsed.Milliseconds())
	}
	c.JSON(http.StatusOK, note)
}

func (h *APIHandler) handleCreateNote(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	var req model.SaveNoteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "筆記標題為必填欄位"})
		return
	}
	priv := IsPrivateUnlocked(c, h.authSvc)
	note, err := vault.CreateNote(req, priv)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	h.notifyUserChange(c, "note_updated", note.Path)
	c.JSON(http.StatusCreated, note)
}

func (h *APIHandler) handleUpdateNote(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	path := c.Query("path")
	var req model.SaveNoteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請求資料格式不正確"})
		return
	}
	priv := IsPrivateUnlocked(c, h.authSvc)
	note, err := vault.UpdateNote(path, req, priv)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	h.notifyUserChange(c, "note_updated", note.Path)
	c.JSON(http.StatusOK, note)
}

func (h *APIHandler) handleMoveNote(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	path := c.Query("path")
	var req model.MoveNoteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請求資料格式不正確"})
		return
	}
	priv := IsPrivateUnlocked(c, h.authSvc)
	note, err := vault.MoveNote(path, req, priv)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	h.notifyUserChange(c, "note_deleted", path)
	h.notifyUserChange(c, "note_updated", note.Path)
	c.JSON(http.StatusOK, note)
}

func (h *APIHandler) handleDeleteNote(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	path := c.Query("path")
	priv := IsPrivateUnlocked(c, h.authSvc)
	if err := vault.DeleteNote(path, priv); err != nil {
		h.writeDomainError(c, err)
		return
	}
	h.notifyUserChange(c, "note_deleted", path)
	c.JSON(http.StatusOK, gin.H{"deleted": true, "path": path})
}

func (h *APIHandler) handleSearch(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	q := c.Query("q")
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "40"))
	priv := IsPrivateUnlocked(c, h.authSvc) && c.DefaultQuery("includePrivate", "true") == "true"
	scope := ftsindex.SearchScope{
		Notebook:    strings.TrimSpace(c.Query("notebook")),
		Tag:         strings.TrimSpace(c.Query("tag")),
		OnlyStarred: c.Query("starred") == "true",
	}
	hits, err := vault.SearchScoped(q, scope, priv, limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	hiddenPrivate := 0
	if !priv {
		hiddenPrivate, _ = vault.CountPrivateMatches(q)
	}
	c.JSON(http.StatusOK, gin.H{"items": hits, "hiddenPrivateCount": hiddenPrivate})
}

func (h *APIHandler) handleNoteThumbnail(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()
	h.serveNoteThumbnail(c, vault, IsPrivateUnlocked(c, h.authSvc))
}

func (h *APIHandler) serveNoteThumbnail(c *gin.Context, vault *service.VaultService, privateUnlocked bool) {
	notePath := strings.TrimSpace(c.Query("path"))
	if notePath == "" {
		notePath = strings.TrimSpace(c.Query("note"))
	}
	absThumb, ok, err := vault.EnsureNoteThumbnail(notePath, privateUnlocked)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	if !ok || absThumb == "" {
		c.Status(http.StatusNoContent)
		return
	}
	c.Header("Cache-Control", "private, max-age=3600")
	c.Header("Content-Type", "image/jpeg")
	c.File(absThumb)
}

func (h *APIHandler) handleServeAsset(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	notePath := c.Query("note")
	fileRel := c.Query("file")
	priv := IsPrivateUnlocked(c, h.authSvc)

	absPath, err := vault.ResolveAssetAbsPath(notePath, fileRel, priv)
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

func (h *APIHandler) handleUploadAsset(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	notePath := c.Query("note")
	priv := IsPrivateUnlocked(c, h.authSvc)

	fh, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未收到上傳檔案 (form field: file)"})
		return
	}
	src, err := fh.Open()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer src.Close()

	att, err := vault.SaveUploadedAsset(notePath, fh.Filename, src, priv)
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusCreated, att)
}

func (h *APIHandler) handleImportRemoteAsset(c *gin.Context) {
	vault, release, ok := h.acquireVault(c)
	if !ok {
		return
	}
	defer release()

	var req struct {
		URL string `json:"url"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.URL) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供圖片網址", "code": "INVALID_PATH"})
		return
	}
	att, err := vault.ImportRemoteImage(c.Query("note"), req.URL, IsPrivateUnlocked(c, h.authSvc))
	if err != nil {
		h.writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusCreated, att)
}

func (h *APIHandler) writeDomainError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrReauthRequired):
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error(), "code": "REAUTH_REQUIRED"})
	case errors.Is(err, service.ErrWorkspaceNotSelected):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "WORKSPACE_NOT_SELECTED"})
	case errors.Is(err, service.ErrWorkspaceMissing):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "WORKSPACE_MISSING"})
	case errors.Is(err, service.ErrWorkspaceNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "NOT_FOUND"})
	case errors.Is(err, service.ErrWorkspaceBusy):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "WORKSPACE_BUSY"})
	case errors.Is(err, service.ErrWorkspaceAccountMismatch):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "WORKSPACE_ACCOUNT_MISMATCH"})
	case errors.Is(err, service.ErrWorkspaceDirty):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "WORKSPACE_DIRTY"})
	case errors.Is(err, service.ErrPrivateLocked):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "PRIVATE_LOCKED"})
	case errors.Is(err, service.ErrShareNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "SHARE_NOT_FOUND"})
	case errors.Is(err, service.ErrShareForbidden), errors.Is(err, service.ErrShareOutOfScope), errors.Is(err, service.ErrShareWriteDenied), errors.Is(err, service.ErrOfficeShareRO):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "SHARE_FORBIDDEN"})
	case errors.Is(err, service.ErrPublicRepoForbidden):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "PUBLIC_REPO_FORBIDDEN"})
	case errors.Is(err, service.ErrRepoNoPushPerm), errors.Is(err, gitprovider.ErrForbidden):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "FORBIDDEN"})
	case errors.Is(err, service.ErrRepoTooLarge), errors.Is(err, gitops.ErrDiskQuotaExceed):
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": err.Error(), "code": "QUOTA_EXCEEDED"})
	case errors.Is(err, service.ErrNoteNotFound), errors.Is(err, gitprovider.ErrRepoNotFound), errors.Is(err, os.ErrNotExist):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "NOT_FOUND"})
	case errors.Is(err, service.ErrETagConflict), errors.Is(err, gitprovider.ErrRepoExists), errors.Is(err, service.ErrWorkspaceDirConflict):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "CONFLICT"})
	case errors.Is(err, gitops.ErrDirtyWorktree):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "DIRTY_WORKTREE"})
	case errors.Is(err, gitops.ErrPushRejected):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "PUSH_REJECTED"})
	case errors.Is(err, gitops.ErrNothingToCommit):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "NOTHING_TO_COMMIT"})
	case errors.Is(err, gitops.ErrGitUnavailable):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error(), "code": "GIT_UNAVAILABLE"})
	case errors.Is(err, gitops.ErrUnsupportedRepoFormat):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error(), "code": "UNSUPPORTED_REPO"})
	case errors.Is(err, service.ErrInvalidRelPath), errors.Is(err, service.ErrRemoteFetch), errors.Is(err, gitprovider.ErrInvalidRepoName), errors.Is(err, gitops.ErrInvalidGitParam):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "INVALID_PATH"})
	case errors.Is(err, service.ErrLocalVaultPathInvalid):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "INVALID_VAULT_PATH"})
	case errors.Is(err, service.ErrLocalVaultSwitchBlocked):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "LOCAL_VAULT_SWITCH_BLOCKED"})
	case errors.Is(err, service.ErrLocalVaultSwitchBusy):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "LOCAL_VAULT_BUSY"})
	case errors.Is(err, service.ErrLocalVaultNotStandalone):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error(), "code": "LOCAL_VAULT_NOT_STANDALONE"})
	case errors.Is(err, service.ErrLocalCopyWithNameExists):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "LOCAL_COPY_EXISTS"})
	case errors.Is(err, service.ErrLocalCopyNameInvalid):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "INVALID_LOCAL_COPY_NAME"})
	case errors.Is(err, service.ErrDefaultLocalCopyProtected):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "DEFAULT_LOCAL_COPY_PROTECTED"})
	case errors.Is(err, service.ErrBranchNotFound):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "BRANCH_NOT_FOUND"})
	case errors.Is(err, service.ErrVaultSwitchBusy):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "VAULT_SWITCH_BUSY"})
	case errors.Is(err, service.ErrVaultSwitchSamePath):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "VAULT_SAME_PATH"})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
	}
}
