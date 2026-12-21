package handler

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/service"
)

// 桌面端配對（借 git-note service 完成 OAuth 後取得憑證）。
//
// 流程：
//  1. 桌面端產生高熵配對碼，開瀏覽器到 {service}/desktop/pair#code=...；
//  2. 使用者在 service 登入並確認授權，service 把該使用者已連結的 Git Token
//     放入記憶體中的一次性配對槽（短 TTL）；
//  3. 桌面端輪詢 GET /api/v1/desktop/pair/{code} 取回憑證，取用後即銷毀。
//
// 配對碼只存 hash；回應不快取；配對槽由單一行程持有，重啟即失效。

type desktopPairEntry struct {
	UserID         string
	Token          string
	TokenExpiresAt int64
	ProviderID     string
	ProviderType   string
	BaseURL        string
	Login          string
	DisplayName    string
	Email          string
	Avatar         string
	ExpiresAt      time.Time
}

type desktopPairStore struct {
	mu    sync.Mutex
	ttl   time.Duration
	items map[string]desktopPairEntry
}

func newDesktopPairStore(ttl time.Duration) *desktopPairStore {
	return &desktopPairStore{ttl: ttl, items: make(map[string]desktopPairEntry)}
}

func desktopPairKey(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// validPairCode 只接受 32~128 個 base64url 字元（桌面端以 32 bytes 隨機產生）。
func validPairCode(code string) bool {
	if len(code) < 32 || len(code) > 128 {
		return false
	}
	for _, ch := range code {
		switch {
		case ch >= 'a' && ch <= 'z':
		case ch >= 'A' && ch <= 'Z':
		case ch >= '0' && ch <= '9':
		case ch == '-' || ch == '_':
		default:
			return false
		}
	}
	return true
}

func (s *desktopPairStore) put(code string, e desktopPairEntry) {
	if s == nil || code == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.items {
		if now.After(v.ExpiresAt) {
			delete(s.items, k)
		}
	}
	e.ExpiresAt = now.Add(s.ttl)
	s.items[desktopPairKey(code)] = e
}

func (s *desktopPairStore) take(code string) (desktopPairEntry, bool) {
	if s == nil || code == "" {
		return desktopPairEntry{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := desktopPairKey(code)
	e, ok := s.items[key]
	if !ok {
		return desktopPairEntry{}, false
	}
	delete(s.items, key)
	if time.Now().After(e.ExpiresAt) {
		return desktopPairEntry{}, false
	}
	return e, true
}

// requireDesktop 限定桌面單機模式（sidecar）；web 部署一律 404。
func (h *APIHandler) requireDesktop(c *gin.Context) {
	if h.wsMgr == nil || !h.wsMgr.Standalone() {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"error": "此功能僅桌面版提供",
			"code":  "DESKTOP_ONLY",
		})
		return
	}
	c.Next()
}

type desktopPairAuthorizeRequest struct {
	Code string `json:"code" binding:"required"`
}

// handleDesktopPairAuthorize 在 service 授權頁按下「允許」後呼叫：
// 需要登入 session，取出該使用者目前的 Git 憑證放入配對槽。
func (h *APIHandler) handleDesktopPairAuthorize(c *gin.Context) {
	var req desktopPairAuthorizeRequest
	if err := c.ShouldBindJSON(&req); err != nil || !validPairCode(req.Code) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "配對碼不合法", "code": "INVALID_PAIR_CODE"})
		return
	}
	userID := c.GetString("userID")
	if userID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "請先登入", "code": "UNAUTHORIZED"})
		return
	}

	var entry desktopPairEntry
	err := h.authSvc.WithAccessToken(c.Request.Context(), userID, func(token string, conn appdb.Connection, prov gitprovider.Provider) error {
		// OAuth 登入建立的 connection 可能沒有 base_url（舊資料），退回 provider 設定的網址；
		// 否則裝置端拿到空的平台網址會在建構 PAT provider 時報「Git 平台網址不合法」。
		baseURL := strings.TrimRight(strings.TrimSpace(conn.BaseURL), "/")
		if baseURL == "" {
			baseURL = prov.BaseURL()
		}
		providerType := strings.TrimSpace(conn.ProviderType)
		if providerType == "" {
			providerType = prov.Type()
		}
		entry = desktopPairEntry{
			UserID:         userID,
			Token:          token,
			TokenExpiresAt: conn.TokenExpiresAt,
			ProviderID:     prov.ID(),
			ProviderType:   providerType,
			BaseURL:        baseURL,
			Login:          conn.Login,
			DisplayName:    conn.DisplayName,
			Email:          conn.Email,
			Avatar:         conn.Avatar,
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, service.ErrReauthRequired) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "REAUTH_REQUIRED"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "此帳號尚未連結 Git 平台，請先登入並完成授權",
			"code":  "NOT_CONNECTED",
		})
		return
	}
	if entry.Token == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "此帳號尚未連結 Git 平台，請先登入並完成授權",
			"code":  "NOT_CONNECTED",
		})
		return
	}

	h.pairStore.put(req.Code, entry)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"ok": true,
		"account": gin.H{
			"login":        entry.Login,
			"displayName":  entry.DisplayName,
			"avatar":       entry.Avatar,
			"providerType": entry.ProviderType,
			"baseUrl":      entry.BaseURL,
		},
	})
}

// handleDesktopPairPoll 供桌面端輪詢；取回後配對碼立即失效。
func (h *APIHandler) handleDesktopPairPoll(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	code := c.Param("code")
	if !validPairCode(code) {
		c.JSON(http.StatusBadRequest, gin.H{"status": "invalid", "code": "INVALID_PAIR_CODE"})
		return
	}
	entry, ok := h.pairStore.take(code)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"status": "pending", "code": "PAIR_NOT_READY"})
		return
	}
	// 簽發持久裝置憑證（service 端只存 SHA-256）：日後 Access Token 到期或 401 時，
	// 裝置可憑此向 /desktop/pair/refresh 換新 Token，不必把 client secret 放進 App。
	deviceToken := ""
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err == nil && h.appDB != nil && entry.UserID != "" {
		candidate := base64.RawURLEncoding.EncodeToString(raw)
		sum := sha256.Sum256([]byte(candidate))
		if err := h.appDB.UpsertDesktopPairDevice(hex.EncodeToString(sum[:]), entry.UserID); err != nil {
			slog.Warn("create desktop pair device failed", "userID", entry.UserID, "err", err)
		} else {
			deviceToken = candidate
		}
	}
	resp := gin.H{
		"status":    "ready",
		"token":     entry.Token,
		"expiresAt": entry.TokenExpiresAt,
		"provider": gin.H{
			"id":      entry.ProviderID,
			"type":    entry.ProviderType,
			"baseUrl": entry.BaseURL,
		},
		"account": gin.H{
			"login":        entry.Login,
			"displayName":  entry.DisplayName,
			"email":        entry.Email,
			"avatar":       entry.Avatar,
			"providerType": entry.ProviderType,
			"baseUrl":      entry.BaseURL,
		},
	}
	if deviceToken != "" {
		resp["deviceToken"] = deviceToken
	}
	c.JSON(http.StatusOK, resp)
}

type desktopPairRefreshRequest struct {
	DeviceToken string `json:"deviceToken"`
}

// handleDesktopPairRefresh 以配對時簽發的裝置憑證換取目前有效的 Git Access Token。
// 裝置憑證為 256-bit 隨機值、service 只存雜湊；無效或未配對一律 401。
func (h *APIHandler) handleDesktopPairRefresh(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	token := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(token) > 7 && strings.EqualFold(token[:7], "Bearer ") {
		token = strings.TrimSpace(token[7:])
	} else {
		token = ""
		var req desktopPairRefreshRequest
		if err := c.ShouldBindJSON(&req); err == nil {
			token = strings.TrimSpace(req.DeviceToken)
		}
	}
	if token == "" || h.appDB == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "裝置憑證無效", "code": "INVALID_DEVICE_TOKEN"})
		return
	}
	sum := sha256.Sum256([]byte(token))
	userID, err := h.appDB.DesktopPairDeviceUserID(hex.EncodeToString(sum[:]))
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "裝置憑證無效", "code": "INVALID_DEVICE_TOKEN"})
		return
	}
	accessToken, expiresAt, err := h.authSvc.AccessTokenForUser(c.Request.Context(), userID)
	if err != nil {
		if errors.Is(err, service.ErrReauthRequired) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "REAUTH_REQUIRED"})
			return
		}
		c.JSON(http.StatusBadGateway, gin.H{"error": "無法取得 Git 授權"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"token": accessToken, "expiresAt": expiresAt})
}
