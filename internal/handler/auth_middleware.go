package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/service"
)

const (
	sessionTokenCookie = "webnote_token"
	oauthStateCookie   = "webnote_oauth_state"
	// oauthPairCookie 標記此次 OAuth 登入是從桌面配對頁發起：即使站台關閉筆記服務，
	// 仍允許完成登入以授權配對，但該 session 無法存取任何筆記 API。
	oauthPairCookie = "webnote_oauth_pair"
)

// desktopPairAuthorizePath 是關閉筆記服務後，非管理員 session 唯一仍可呼叫的受保護端點。
const desktopPairAuthorizePath = "/api/v1/desktop/pair/authorize"

// SessionAuthMiddleware 驗證第一層系統登入 JWT（支援 Cookie、Authorization Header 或 ?token= 查詢參數供圖片/PDF/SSE 使用）
func SessionAuthMiddleware(authSvc *service.AuthService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !authSvc.IsAuthEnabled() {
			c.Set("userID", "local")
			c.Set("username", "local")
			c.Set("authMode", "local")
			c.Next()
			return
		}

		claims, hasToken, err := authenticateSession(c, authSvc, true)
		if !hasToken {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "請先登入系統",
				"code":  "UNAUTHORIZED",
			})
			return
		}

		if err != nil {
			code := "UNAUTHORIZED"
			if errors.Is(err, service.ErrReauthRequired) {
				code = "REAUTH_REQUIRED"
			}
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": err.Error(),
				"code":  code,
			})
			return
		}

		// 僅提供授權服務時：非管理員一律禁止存取筆記 API，只保留桌面配對授權端點。
		if !authSvc.NoteServiceEnabled() {
			idents := authSvc.ResolveAdminIdentities(claims)
			if !authSvc.IsAdmin(claims, idents...) && c.Request.URL.Path != desktopPairAuthorizePath {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"error": service.ErrNotesServiceDisabled.Error(),
					"code":  "NOTES_SERVICE_DISABLED",
				})
				return
			}
		}

		c.Set("userID", claims.UserID)
		c.Set("username", claims.Subject)
		c.Set("authMode", claims.Mode)
		c.Next()
	}
}

// authenticateSession 依序嘗試驗證 HttpOnly Cookie、Authorization Bearer（與可選的 ?token=）。
// Cookie 優先於 Bearer，確保 OAuth callback 新簽發的 HttpOnly Session Cookie 不會被瀏覽器 localStorage 殘留的舊/無效 JWT 覆蓋。
func authenticateSession(c *gin.Context, authSvc *service.AuthService, allowQuery bool) (*service.Claims, bool, error) {
	candidates := make([]string, 0, 3)
	appendCandidate := func(raw string) {
		tok := strings.TrimSpace(raw)
		if tok == "" || strings.EqualFold(tok, "null") || strings.EqualFold(tok, "undefined") {
			return
		}
		for _, existing := range candidates {
			if existing == tok {
				return
			}
		}
		candidates = append(candidates, tok)
	}

	if cookieTok, err := c.Cookie(sessionTokenCookie); err == nil {
		appendCandidate(cookieTok)
	}
	appendCandidate(extractBearerToken(c))
	if allowQuery {
		appendCandidate(c.Query("token"))
	}

	if len(candidates) == 0 {
		return nil, false, service.ErrTokenInvalid
	}

	var firstErr error
	var reauthErr error
	for _, tok := range candidates {
		claims, err := authSvc.VerifyActiveSession(tok)
		if err == nil {
			return claims, true, nil
		}
		if errors.Is(err, service.ErrReauthRequired) && reauthErr == nil {
			reauthErr = err
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if reauthErr != nil {
		return nil, true, reauthErr
	}
	return nil, true, firstErr
}

// IsPrivateUnlocked 檢查請求是否附帶有效的第二層 _private 私密區解鎖憑證（且綁定當前用戶）
func IsPrivateUnlocked(c *gin.Context, authSvc *service.AuthService) bool {
	if !authSvc.IsPrivateZoneEnabled() {
		return true
	}
	pt := strings.TrimSpace(c.GetHeader("X-Private-Token"))
	if pt == "" {
		pt = strings.TrimSpace(c.Query("pt"))
	}
	userID := c.GetString("userID")
	return authSvc.VerifyPrivateTokenForUser(pt, userID)
}

func extractBearerToken(c *gin.Context) string {
	hdr := strings.TrimSpace(c.GetHeader("Authorization"))
	if strings.HasPrefix(strings.ToLower(hdr), "bearer ") {
		return strings.TrimSpace(hdr[7:])
	}
	return ""
}
