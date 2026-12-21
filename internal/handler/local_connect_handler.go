package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/internal/service"
)

// 本機 PAT 直連端點（桌面單機模式）。
//
// 安全性：
//   - Token 只在請求記憶體中存在，落盤前即以 AES-256-GCM 加密；
//   - 任何回應與日誌都不含 Token 原文；
//   - 失敗一律回固定訊息「Token 無效或權限不足」，避免洩漏平台細節。

type localConnectRequest struct {
	Provider string `json:"provider"` // github | gitlab | gitea
	BaseURL  string `json:"baseUrl"`
	Token    string `json:"token"`
}

func (h *APIHandler) handleLocalConnect(c *gin.Context) {
	userID := c.GetString("userID")
	var req localConnectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "請提供平台、網址與 Token", "code": "INVALID_REQUEST"})
		return
	}
	if strings.TrimSpace(req.Token) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": service.ErrLocalConnectAuthFailed.Error(), "code": "GIT_AUTH_FAILED"})
		return
	}

	res, err := h.authSvc.ConnectLocalPAT(c.Request.Context(), userID, service.LocalConnectRequest{
		ProviderType: req.Provider,
		BaseURL:      req.BaseURL,
		Token:        req.Token,
	})
	if err != nil {
		switch {
		case errors.Is(err, service.ErrLocalConnectAuthFailed):
			c.JSON(http.StatusUnauthorized, gin.H{"error": service.ErrLocalConnectAuthFailed.Error(), "code": "GIT_AUTH_FAILED"})
		case errors.Is(err, service.ErrLocalConnectInvalidURL):
			c.JSON(http.StatusBadRequest, gin.H{"error": service.ErrLocalConnectInvalidURL.Error(), "code": "INVALID_BASE_URL"})
		case errors.Is(err, service.ErrLocalConnectUnsupported):
			c.JSON(http.StatusBadRequest, gin.H{"error": service.ErrLocalConnectUnsupported.Error(), "code": "UNSUPPORTED_PROVIDER"})
		default:
			// 不把 provider 的原始錯誤直接回給前端（可能含網址或平台訊息），僅記錄在日誌。
			slog.Warn("local connect failed", "userID", userID, "provider", req.Provider, "err", err)
			c.JSON(http.StatusBadGateway, gin.H{"error": "無法連線到 Git 平台，請確認網址與網路狀態", "code": "CONNECT_FAILED"})
		}
		return
	}

	slog.Info("local git connected", "userID", res.User.ID, "provider", res.Conn.ProviderType, "login", res.Conn.Login)

	// 新連線即為目前帳號：工作區改掛到此帳號最近使用的庫（沒有就回到本機筆記庫）。
	h.wsMgr.ResetForConnectionSwitch(userID, res.Conn.ID)

	resp := model.LocalConnectionResponse{
		Connected: true,
		Account:   localAccountFromConn(res.Conn, res.Provider),
	}
	if len(res.Repos) > 0 {
		resp.Repos = localReposToInfo(res.Repos)
	}
	c.JSON(http.StatusOK, resp)
}

func (h *APIHandler) handleLocalConnectionStatus(c *gin.Context) {
	userID := c.GetString("userID")
	conn, remoteUser, ok := h.authSvc.LocalConnectionStatus(userID)
	if !ok || conn == nil {
		c.JSON(http.StatusOK, model.LocalConnectionResponse{Connected: false})
		return
	}
	prov, _ := h.authSvc.ProviderForConnection(*conn)
	resp := model.LocalConnectionResponse{
		Connected: true,
		Account:   localAccountFromConn(*conn, prov),
	}
	_ = remoteUser
	c.JSON(http.StatusOK, resp)
}

func (h *APIHandler) handleLocalDisconnect(c *gin.Context) {
	userID := c.GetString("userID")
	conn, err := h.appDB.GetConnectionByUserID(userID)
	if err != nil {
		if errors.Is(err, appdb.ErrNotFound) {
			c.JSON(http.StatusOK, gin.H{"ok": true})
			return
		}
		slog.Warn("local disconnect lookup failed", "userID", userID, "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "無法中斷連線"})
		return
	}
	if _, err := h.revokeGitConnection(userID, conn.ID); err != nil {
		slog.Warn("local disconnect failed", "userID", userID, "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "無法中斷連線"})
		return
	}
	// revokeGitConnection 已一併清除此連線的 service 配對裝置憑證。
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func localAccountFromConn(conn appdb.Connection, prov gitprovider.Provider) *model.LocalConnectAccount {
	acct := &model.LocalConnectAccount{
		Login:        conn.Login,
		DisplayName:  conn.DisplayName,
		Email:        conn.Email,
		Avatar:       conn.Avatar,
		BaseURL:      conn.BaseURL,
		ProviderType: conn.ProviderType,
	}
	if prov != nil {
		acct.Provider = model.OAuthProviderInfo{ID: prov.ID(), Type: prov.Type(), Name: prov.Name()}
	}
	return acct
}

func localReposToInfo(repos []gitprovider.RemoteRepo) []model.RemoteRepoInfo {
	out := make([]model.RemoteRepoInfo, 0, len(repos))
	for _, r := range repos {
		out = append(out, model.RemoteRepoInfo{
			ID:            r.ID,
			FullName:      r.FullName,
			Name:          r.Name,
			Private:       r.Private,
			Visibility:    r.EffectiveVisibility(),
			DefaultBranch: r.DefaultBranch,
			SizeKB:        r.SizeKB,
			UpdatedAt:     r.UpdatedAt,
			Description:   r.Description,
		})
	}
	return out
}
