package handler

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/service"
)

// 一鍵 OAuth：本機端（桌面／行動單機模式）向自架的 git-note service 發起配對。
//
// 流程：
//  1. POST /local/pair/start → 本機產生一次性配對碼，回傳 service 授權頁網址；
//  2. 前端以系統瀏覽器開啟該網址，使用者在 service 登入／允許後，service 把其 Git Token
//     放進一次性配對槽；
//  3. GET /local/pair/{code} → 本機 sidecar 代為輪詢 service，取回 Token 並加密存成本機連線。
//
// 為什麼輪詢要經本機 sidecar 而不是前端直接 fetch service：
//   - 前端直接 fetch service 會撞 CORS（每個 service 網域都要放寬）；由 Go 端輪詢
//     不受 CSP/CORS 限制（CSP connect-src 放行 https 是為了複製外部圖片，不是給這裡用）；
//   - service 的 client_secret 只存在 service 的伺服器，App 端完全不需要。

// localPairTTL 為本機發起配對後等待 service 授權的時限（與 service 端配對槽 TTL 對齊）。
const localPairTTL = 3 * time.Minute

type localPairSession struct {
	code       string
	userID     string
	serviceURL string
	expiresAt  time.Time
}

type localPairStore struct {
	mu    sync.Mutex
	items map[string]localPairSession
}

func newLocalPairStore() *localPairStore {
	return &localPairStore{items: make(map[string]localPairSession)}
}

func (s *localPairStore) put(session localPairSession) {
	if s == nil || session.code == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.items {
		if now.After(v.expiresAt) {
			delete(s.items, k)
		}
	}
	s.items[session.code] = session
}

// get 取出仍有效且屬於該使用者的 session；過期即刪除並回 false。
func (s *localPairStore) get(userID, code string) (localPairSession, bool) {
	if s == nil || code == "" {
		return localPairSession{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.items[code]
	if !ok {
		return localPairSession{}, false
	}
	if time.Now().After(session.expiresAt) {
		delete(s.items, code)
		return localPairSession{}, false
	}
	if session.userID != userID {
		return localPairSession{}, false
	}
	return session, true
}

func (s *localPairStore) delete(code string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, code)
}

var localPairHTTPClient = &http.Client{Timeout: 10 * time.Second}

// localPairSessions 回傳配對 store；少數測試直接建構 APIHandler，延遲初始化避免 nil。
func (h *APIHandler) localPairSessions() *localPairStore {
	if h.localPair == nil {
		h.localPair = newLocalPairStore()
	}
	return h.localPair
}

// handleLocalPairStart 產生一次性配對碼與 service 授權頁網址。
func (h *APIHandler) handleLocalPairStart(c *gin.Context) {
	userID := c.GetString("userID")
	serviceURL := strings.TrimRight(strings.TrimSpace(h.authSvc.ServiceURL()), "/")
	if !h.authSvc.ServiceEnabled() || serviceURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "尚未設定 GitNoteA service 網址",
			"code":  "SERVICE_NOT_CONFIGURED",
		})
		return
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "無法產生配對碼", "code": "PAIR_CODE_FAILED"})
		return
	}
	code := base64.RawURLEncoding.EncodeToString(raw)
	h.localPairSessions().put(localPairSession{
		code:       code,
		userID:     userID,
		serviceURL: serviceURL,
		expiresAt:  time.Now().Add(localPairTTL),
	})
	slog.Info("local service pair started", "userID", userID, "service", serviceURL)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"code":             code,
		"pairUrl":          serviceURL + "/desktop/pair#code=" + code,
		"expiresInSeconds": int(localPairTTL.Seconds()),
	})
}

type localPairUpstreamResponse struct {
	Status      string `json:"status"`
	Token       string `json:"token"`
	DeviceToken string `json:"deviceToken"`
	ExpiresAt   int64  `json:"expiresAt"`
	Provider    struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		BaseURL string `json:"baseUrl"`
	} `json:"provider"`
	Account struct {
		Login        string `json:"login"`
		DisplayName  string `json:"displayName"`
		Email        string `json:"email"`
		Avatar       string `json:"avatar"`
		ProviderType string `json:"providerType"`
		BaseURL      string `json:"baseUrl"`
	} `json:"account"`
}

// handleLocalPairPoll 由本機 sidecar 代為向 service 輪詢配對結果；取回 Token 後立即存成本機連線。
func (h *APIHandler) handleLocalPairPoll(c *gin.Context) {
	userID := c.GetString("userID")
	code := strings.TrimSpace(c.Param("code"))
	sessions := h.localPairSessions()
	session, ok := sessions.get(userID, code)
	if !ok {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"status": "expired"})
		return
	}

	upstream := session.serviceURL + "/api/v1/desktop/pair/" + url.PathEscape(code)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream, nil)
	if err != nil {
		sessions.delete(code)
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"status": "error", "error": "service 網址不合法", "code": "INVALID_SERVICE_URL"})
		return
	}
	resp, err := localPairHTTPClient.Do(req)
	if err != nil {
		// 網路暫時失敗：保留配對碼，讓前端繼續輪詢直到逾時。
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"status": "pending"})
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode == http.StatusNotFound {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"status": "pending"})
		return
	}
	if resp.StatusCode != http.StatusOK {
		sessions.delete(code)
		slog.Warn("local service pair poll failed", "userID", userID, "status", resp.StatusCode)
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"status": "error", "error": "service 回傳授權失敗，請重新嘗試", "code": "PAIR_UPSTREAM_FAILED"})
		return
	}

	var payload localPairUpstreamResponse
	if err := json.Unmarshal(body, &payload); err != nil ||
		payload.Status != "ready" || strings.TrimSpace(payload.Token) == "" {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"status": "pending"})
		return
	}

	// 已取回 Token：配對碼只用一次，後續任何失敗都不可重放。
	sessions.delete(code)
	providerType := strings.TrimSpace(payload.Provider.Type)
	if providerType == "" {
		providerType = strings.TrimSpace(payload.Account.ProviderType)
	}
	baseURL := strings.TrimSpace(payload.Provider.BaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(payload.Account.BaseURL)
	}
	res, err := h.authSvc.ConnectLocalFromServiceToken(c.Request.Context(), userID, service.LocalServiceTokenRequest{
		ProviderType: providerType,
		BaseURL:      baseURL,
		Login:        payload.Account.Login,
		DisplayName:  payload.Account.DisplayName,
		Email:        payload.Account.Email,
		Avatar:       payload.Account.Avatar,
		Token:        payload.Token,
		ExpiresAt:    payload.ExpiresAt,
	})
	if err != nil {
		slog.Warn("local service pair connect failed", "userID", userID, "err", err)
		status, msg := "PAIR_CONNECT_FAILED", "無法保存 service 授權，請重新嘗試"
		switch {
		case errors.Is(err, service.ErrLocalConnectUnsupported):
			status, msg = "UNSUPPORTED_PROVIDER", service.ErrLocalConnectUnsupported.Error()
		case errors.Is(err, service.ErrLocalConnectInvalidURL):
			status, msg = "INVALID_BASE_URL", service.ErrLocalConnectInvalidURL.Error()
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"status": "error", "error": msg, "code": status})
		return
	}
	// 保存 service 簽發的裝置憑證：之後 Token 到期或 401 時由本機 sidecar 自動向 service 換新 Token。
	if payload.DeviceToken != "" {
		if err := h.authSvc.SaveServicePairDevice(res.Conn.ID, session.serviceURL, payload.DeviceToken, payload.Account.Login, providerType, baseURL); err != nil {
			slog.Warn("local service pair device save failed", "userID", userID, "err", err)
		}
	}

	slog.Info("local service pair completed", "userID", userID, "provider", res.Conn.ProviderType, "login", res.Conn.Login)
	if h.wsMgr != nil {
		h.wsMgr.ResetForConnectionSwitch(userID, res.Conn.ID)
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"status":  "ready",
		"account": localAccountFromConn(res.Conn, res.Provider),
	})
}
