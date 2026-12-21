package handler

// 單機模式的 OAuth 授權回呼伺服器。
//
// 背景：桌面版 sidecar 監聽隨機埠（--port=0），但 Git 平台（Gitea/GitHub/GitLab）
// 的 OAuth App 只能登記固定回呼網址。因此單機模式另外在固定埠開啟一個只處理
// 「開始授權」與「回呼」兩個路由的小伺服器：
//
//	GET /api/v1/local/oauth/{provider}/login    → 設 state cookie 後 302 到 Git 平台
//	GET /api/v1/local/oauth/{provider}/callback → 驗 state、換 Token、存成 local 連線
//
// 授權在系統瀏覽器完成（由前端以 open_external 開啟 login 網址）；完成後 App
// 以輪詢 /api/v1/local/connection 得知結果。此伺服器僅綁定 127.0.0.1。

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/houzin/webnote/internal/service"
)

// LocalOAuthPort 為桌面版固定 OAuth 回呼埠；Git 平台 OAuth App 需登記此回呼網址。
const LocalOAuthPort = 53682

const localOAuthUserID = "local"

// LocalOAuthBaseURL 回傳固定回呼服務的 Base URL（http://127.0.0.1:53682）。
func LocalOAuthBaseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", LocalOAuthPort)
}

// LocalOAuthServer 為固定埠回呼伺服器的生命週期持有者。
type LocalOAuthServer struct {
	srv *http.Server
	ln  net.Listener
}

// StartLocalOAuthServer 在固定埠啟動回呼伺服器；埠被占用時回傳錯誤（由呼叫端決定是否降級）。
func StartLocalOAuthServer(authSvc *service.AuthService, logger *slog.Logger) (*LocalOAuthServer, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", LocalOAuthPort))
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", LocalOAuthBaseURL(), err)
	}

	h := &localOAuthHandler{authSvc: authSvc}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/local/oauth/", h.handle)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && serveErr != http.ErrServerClosed {
			logger.Warn("local oauth server stopped", "err", serveErr)
		}
	}()
	logger.Info("local oauth server listening", "base", LocalOAuthBaseURL())
	return &LocalOAuthServer{srv: srv, ln: ln}, nil
}

// Close 停止回呼伺服器。
func (s *LocalOAuthServer) Close() error {
	if s == nil || s.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.srv.Shutdown(ctx)
}

type localOAuthHandler struct {
	authSvc *service.AuthService
}

func (h *localOAuthHandler) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// 路徑形如 /api/v1/local/oauth/{provider}/{action}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/local/oauth/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	providerID, action := parts[0], parts[1]
	switch action {
	case "login":
		h.handleLogin(w, r, providerID)
	case "callback":
		h.handleCallback(w, r, providerID)
	default:
		http.NotFound(w, r)
	}
}

func (h *localOAuthHandler) handleLogin(w http.ResponseWriter, r *http.Request, providerID string) {
	authURL, stateCookieVal, err := h.authSvc.BeginLocalOAuth(providerID, LocalOAuthBaseURL())
	if err != nil {
		renderLocalOAuthPage(w, http.StatusBadRequest, false, "無法開始授權", err.Error())
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookie,
		Value:    stateCookieVal,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (h *localOAuthHandler) handleCallback(w http.ResponseWriter, r *http.Request, providerID string) {
	stateCookieVal, _ := r.Cookie(oauthStateCookie)
	cookieVal := ""
	if stateCookieVal != nil {
		cookieVal = stateCookieVal.Value
	}
	http.SetCookie(w, &http.Cookie{Name: oauthStateCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})

	if oauthErr := strings.TrimSpace(r.URL.Query().Get("error")); oauthErr != "" {
		desc := strings.TrimSpace(r.URL.Query().Get("error_description"))
		if desc == "" {
			desc = oauthErr
		}
		renderLocalOAuthPage(w, http.StatusBadRequest, false, "授權已取消或失敗", desc)
		return
	}

	res, err := h.authSvc.CompleteLocalOAuth(
		r.Context(),
		localOAuthUserID,
		providerID,
		r.URL.Query().Get("code"),
		r.URL.Query().Get("state"),
		cookieVal,
		LocalOAuthBaseURL(),
	)
	if err != nil {
		renderLocalOAuthPage(w, http.StatusBadRequest, false, "授權未完成", err.Error())
		return
	}
	renderLocalOAuthPage(w, http.StatusOK, true, "已完成授權", "已連接 "+res.RemoteUser.Login+"，可以關閉此頁並回到 GitNoteA。")
}

// renderLocalOAuthPage 輸出給使用者看的結果頁（純靜態、全部內容經 HTML 跳脫）。
func renderLocalOAuthPage(w http.ResponseWriter, status int, ok bool, title, detail string) {
	accent, icon := "#e11d48", "✕"
	if ok {
		accent, icon = "#059669", "✓"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	page := `<!doctype html>
<html lang="zh-Hant"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>` + html.EscapeString(title) + `</title>
<style>
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#f8fafc;font-family:system-ui,"Microsoft JhengHei",sans-serif;color:#0f172a}
.card{max-width:420px;margin:24px;padding:32px;background:#fff;border:1px solid #e2e8f0;border-radius:16px;box-shadow:0 10px 30px rgba(15,23,42,.08);text-align:center}
.badge{width:48px;height:48px;border-radius:999px;display:flex;align-items:center;justify-content:center;margin:0 auto 16px;font-size:24px;color:#fff;background:` + accent + `}
h1{font-size:18px;margin:0 0 8px}
p{font-size:13px;line-height:1.7;color:#475569;margin:0;word-break:break-word}
</style></head><body><div class="card">
<div class="badge">` + icon + `</div>
<h1>` + html.EscapeString(title) + `</h1>
<p>` + html.EscapeString(detail) + `</p>
</div>
<script>setTimeout(function(){try{window.close()}catch(e){}},1500)</script>
</body></html>`
	_, _ = w.Write([]byte(page))
}
