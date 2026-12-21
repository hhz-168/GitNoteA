// Package app 把 WebNote 後端的組裝流程抽成可重複呼叫的嵌入單元。
//
// 目的：
//   - 同一個後端可以當「獨立 HTTP 服務」（cmd/server）或「桌面版 sidecar」執行；
//   - 由作業系統配發埠號（Listen = "127.0.0.1:0"），啟動後回報實際埠號；
//   - 不在程式庫內呼叫 os.Exit，錯誤一律回傳，關閉流程由呼叫端決定。
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/handler"
	"github.com/houzin/webnote/internal/keystore"
	"github.com/houzin/webnote/internal/service"
)

// Options 描述一次啟動所需的全部外部輸入。
//
// 零值即為「沿用 config.Load() 的設定、只監聽設定檔指定的位址」。
type Options struct {
	// Config 為已載入的設定；nil 時由 Run 呼叫 config.Load()。
	Config *config.Config

	// DataDir 若非空，會覆寫 app.db、index.db 與 workspace.root_dir
	// 到這一個目錄之下（桌面／行動端用 OS 的 AppData 目錄）。
	//
	// 同時，若 Config.Auth.TokenEncryptionKey 為空，會在此目錄產生／讀取
	// 一把受平台安全儲存保護的主金鑰（DPAPI / Keychain / 0600 檔案）。
	DataDir string
	// VaultPath 若非空，會覆寫 vault.path（桌面版由使用者選擇）。
	VaultPath string

	// Standalone 表示「桌面單機模式」：關閉 WebNote 帳號體系（auth.enabled=false），
	// 身分固定為 local，遠端 Git 認證走本機 PAT 直連。
	Standalone bool

	// Listen 為監聽位址，例如 "127.0.0.1:0"。空字串則用設定的 host:port。
	Listen string

	// WebFS 為前端靜態檔（embedded dist）。nil 表示不提供 SPA 路由。
	WebFS fs.FS

	// Logger 預設使用 slog 預設 logger。
	Logger *slog.Logger

	// OnListening 於監聽成功後被呼叫（在服務開始接受請求之前），
	// 供呼叫端印出PORT= 之類的握手訊息或記錄實際埠號。
	OnListening func(port int, addr string)
}

// App 代表一個已啟動的後端實例。
type App struct {
	// Port 為實際使用的埠號（Listen 帶 :0 時由作業系統配發）。
	Port int
	// Addr 為實際監聽位址。
	Addr string

	cfg        *config.Config
	logger     *slog.Logger
	srv        *http.Server
	listener   net.Listener
	appDB      *appdb.DB
	wsMgr      *service.WorkspaceManager
	sseHub     *handler.SSEHub
	localOAuth *handler.LocalOAuthServer

	// Close 只執行一次，且其他呼叫者會等到關閉真的完成才返回。
	// 這在桌面 sidecar 尤其重要：main 若比背景關閉 goroutine 先返回，行程會直接結束，
	// SQLite 的 WAL 就沒有機會 checkpoint。
	closeOnce sync.Once
	closeDone chan struct{}
	closeErr  error
}

// Run 完成組裝並開始監聽；成功後立即回傳（非阻塞），背景 goroutine 服務請求。
func Run(ctx context.Context, opts Options) (*App, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	cfg := opts.Config
	if cfg == nil {
		loaded, err := config.Load()
		if err != nil {
			return nil, fmt.Errorf("load config: %w", err)
		}
		cfg = loaded
	}
	cfg = applyOverrides(cfg, opts)

	// 桌面／嵌入模式的「零設定啟動」：沒有 WEBNOTE_TOKEN_KEY 時自動產生主金鑰，
	// 並以平台安全儲存（DPAPI / Keychain）或 0600 檔案保管。
	if strings.TrimSpace(cfg.Auth.TokenEncryptionKey) == "" && strings.TrimSpace(opts.DataDir) != "" {
		key, err := keystore.LoadOrCreate(opts.DataDir, "com.houzin.webnote")
		if err != nil {
			return nil, fmt.Errorf("prepare token encryption key: %w", err)
		}
		cfg.Auth.TokenEncryptionKey = key.Key
		logger.Info("generated/loaded token encryption key", "source", key.Source)
		if key.Warning != "" {
			logger.Warn("token encryption key protection degraded", "warning", key.Warning)
		}
	}

	if err := ensureDirs(cfg); err != nil {
		return nil, err
	}

	emptyHooksDir := filepath.Join(cfg.Workspace.RootDir, ".git-empty-hooks")
	gitClient := gitops.NewClient(emptyHooksDir, time.Duration(cfg.Workspace.GitTimeoutSeconds)*time.Second)
	logger.Info("pure-Go git engine ready", "version", gitClient.Version())

	// 先綁定埠號：桌面 sidecar 最常見的啟動失敗是「埠被佔用」，
	// 早一步失敗就不必先開 DB、跑索引再退回。
	listenAddr := opts.Listen
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", listenAddr, err)
	}
	actualAddr := ln.Addr().String()
	port := 0
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		port = tcpAddr.Port
	}

	appDB, err := appdb.Open(cfg.App.DBPath)
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("open app database (%s): %w", cfg.App.DBPath, err)
	}
	// 之後任何錯誤都要關閉 DB 與 listener。
	fail := func(step string, err error) (*App, error) {
		_ = appDB.Close()
		_ = ln.Close()
		return nil, fmt.Errorf("%s: %w", step, err)
	}

	// 桌面／嵌入模式：使用者在 UI 選過的本機筆記庫優先於預設值，
	// 但明確的 --vault 旗標仍最高（讓使用者能從命令列救援）。
	if strings.TrimSpace(opts.DataDir) != "" && strings.TrimSpace(opts.VaultPath) == "" {
		if saved, savedErr := appDB.GetSystemSetting(appdb.SettingLocalVaultPath); savedErr == nil {
			if p := strings.TrimSpace(saved); p != "" {
				cfg.Vault.Path = p
				if mkErr := os.MkdirAll(p, 0o755); mkErr != nil {
					logger.Warn("saved vault path not writable; falling back", "path", p, "err", mkErr)
					cfg.Vault.Path = filepath.Join(opts.DataDir, "vault")
				} else {
					logger.Info("using saved local vault path", "path", p)
				}
			}
		} else if !errors.Is(savedErr, appdb.ErrNotFound) {
			logger.Warn("read saved local vault path failed", "err", savedErr)
		}
	}

	var tokenCipher *crypto.TokenCipher
	if strings.TrimSpace(cfg.Auth.TokenEncryptionKey) != "" {
		tokenCipher, err = crypto.NewTokenCipher(cfg.Auth.TokenEncryptionKey)
		if err != nil {
			return fail("invalid token encryption key", err)
		}
	} else if cfg.HasOAuthProviders() {
		return fail("config", errors.New("auth.token_encryption_key (WEBNOTE_TOKEN_KEY) is required when oauth providers are configured"))
	}

	registry, err := gitprovider.NewRegistry(nil)
	if err != nil {
		return fail("initialize OAuth provider registry", err)
	}
	authSvc := service.NewMultiAuthService(*cfg, appDB, tokenCipher, registry)
	if err := authSvc.LoadRuntimeSettingsFromDB(); err != nil {
		return fail("load system settings from database", err)
	}

	var providerSettings *service.ProviderSettingsService
	if tokenCipher != nil {
		providerSettings = service.NewProviderSettingsService(*cfg, appDB, tokenCipher, registry)
		providerSettings.SetPublicBaseURLFunc(authSvc.PublicBaseURL)
		imported, bootErr := providerSettings.BootstrapFromYAMLIfEmpty(cfg.Auth.Providers)
		if bootErr != nil {
			return fail("bootstrap oauth providers from config.yaml", bootErr)
		}
		if imported > 0 {
			logger.Info("imported oauth providers from config.yaml into database", "count", imported)
		}
		if err := providerSettings.ReloadRegistry(); err != nil {
			return fail("load oauth providers from database", err)
		}
		logger.Info("OAuth providers ready", "enabled", len(registry.List()))
	} else {
		logger.Info("WEBNOTE_TOKEN_KEY not set; admin OAuth provider settings disabled")
	}

	sseHub := handler.NewSSEHub()
	wsMgr := service.NewWorkspaceManager(*cfg, appDB, authSvc, gitClient, sseHub.BroadcastForUser)
	wsMgr.SetSSEPublisher(sseHub.PublishForUser)
	if err := wsMgr.Start(ctx); err != nil {
		return fail("initialize workspace manager", err)
	}
	fail = func(step string, err error) (*App, error) {
		wsMgr.Close()
		_ = appDB.Close()
		_ = ln.Close()
		return nil, fmt.Errorf("%s: %w", step, err)
	}

	officeSvc := service.NewMultiTenantOfficeService(cfg.OnlyOffice, func(userID string) (*service.VaultService, string, func(), error) {
		return wsMgr.AcquireVault(context.Background(), userID)
	})
	shareSvc := service.NewShareService(appDB, cfg.Auth.Enabled, cfg.PrivateZone.Enabled, cfg.PrivateZone.FolderPrefix)
	officeSvc.SetShareHooks(
		func(ownerUserID, workspaceID string) (*service.VaultService, func(), error) {
			vault, _, release, err := wsMgr.AcquireVaultByWorkspaceID(context.Background(), workspaceID)
			return vault, release, err
		},
		func(shareID, notePath, _ string) error {
			return shareSvc.EnsureShareAliveForPath(shareID, notePath)
		},
	)
	if officeSvc.Enabled() {
		logger.Info("ONLYOFFICE enabled", "publicURL", cfg.OnlyOffice.PublicURL, "backendURL", cfg.OnlyOffice.BackendURL)
	}

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(cors.New(cors.Config{
		AllowOriginFunc:  func(origin string) bool { return true },
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Origin", "Content-Type", "Authorization", "X-Private-Token", "X-WebNote-Shell"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}))

	apiHandler := handler.NewAPIHandler(authSvc, wsMgr, appDB, officeSvc, sseHub)
	apiHandler.SetShareService(shareSvc)
	if providerSettings != nil {
		apiHandler.SetProviderSettings(providerSettings)
	}
	apiHandler.RegisterRoutes(r)
	if opts.WebFS != nil {
		RegisterSPA(r, opts.WebFS)
	}

	// 單機模式：Git 平台的 OAuth App 只能登記固定回呼網址，因此在固定埠另開回呼服務；
	// 埠被占用時降級（auth/check 不帶 localOAuthBase，前端停用授權入口）。
	var localOAuth *handler.LocalOAuthServer
	if wsMgr.Standalone() {
		lo, loErr := handler.StartLocalOAuthServer(authSvc, logger)
		if loErr != nil {
			logger.Warn("local oauth callback server unavailable; oauth login disabled", "err", loErr)
		} else {
			localOAuth = lo
			apiHandler.SetLocalOAuthBase(handler.LocalOAuthBaseURL())
		}
	}

	// BaseContext 讓每個請求的 context 都衍生自 app 的 ctx：ctx 一取消，長連線
	// （SSE 的 /api/v1/events）才會跟著結束。少了這行，Shutdown 會一直等 SSE 自己斷，
	// 行動端在 onDestroy 呼叫 Stop() 就會卡住主執行緒（實測 10 秒 → ANR）。
	srv := &http.Server{
		Handler: r,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}
	a := &App{
		Port:       port,
		Addr:       actualAddr,
		cfg:        cfg,
		logger:     logger,
		srv:        srv,
		listener:   ln,
		appDB:      appDB,
		wsMgr:      wsMgr,
		sseHub:     sseHub,
		localOAuth: localOAuth,
		closeDone:  make(chan struct{}),
	}

	if opts.OnListening != nil {
		opts.OnListening(port, actualAddr)
	}

	go func() {
		logger.Info("Houzin WebNote server listening", "url", fmt.Sprintf("http://localhost:%d", port))
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logger.Error("http server error", "err", serveErr)
		}
	}()

	// 外部 ctx 結束時自動優雅關閉（cmd/server 仍可自己呼叫 Close 以取得錯誤）。
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Close(shutdownCtx)
	}()

	return a, nil
}

// Close 優雅關閉 HTTP → WorkspaceManager → SQLite。可重複呼叫；
// 非執行關閉的呼叫者會等到關閉完成（或 ctx 逾時）才返回。
func (a *App) Close(ctx context.Context) error {
	if a == nil {
		return nil
	}
	a.closeOnce.Do(func() {
		defer close(a.closeDone)
		a.closeErr = a.closeInner(ctx)
	})
	select {
	case <-a.closeDone:
	case <-ctx.Done():
	}
	return a.closeErr
}

func (a *App) closeInner(ctx context.Context) error {
	var errs []error
	if a.localOAuth != nil {
		if err := a.localOAuth.Close(); err != nil {
			errs = append(errs, fmt.Errorf("shutdown local oauth: %w", err))
		}
	}
	if a.srv != nil {
		if err := a.srv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			// 還有連線沒結束（例如 SSE）：直接關掉，不要讓呼叫端（行動端 onDestroy）
			// 一直等到逾時而卡住 UI。資料庫是 WAL 模式，強制中斷不影響一致性。
			_ = a.srv.Close()
			errs = append(errs, fmt.Errorf("shutdown http: %w", err))
		}
	}
	if a.wsMgr != nil {
		a.wsMgr.Close()
	}
	if a.appDB != nil {
		if err := a.appDB.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close database: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Config 回傳本次啟動實際使用的設定（已套用 Options 的覆寫）。
func (a *App) Config() *config.Config {
	if a == nil {
		return nil
	}
	return a.cfg
}

// URL 回傳可直接連線的 http 位址。
func (a *App) URL() string {
	if a == nil {
		return ""
	}
	host := a.Addr
	port := fmt.Sprint(a.Port)
	if h, p, err := net.SplitHostPort(a.Addr); err == nil {
		host, port = h, p
	}
	if host == "" || host == "::" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%s", host, port)
}

// applyOverrides 依 Options 覆寫設定（不明確指定的欄位維持原值）。
func applyOverrides(cfg *config.Config, opts Options) *config.Config {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if dir := strings.TrimSpace(opts.DataDir); dir != "" {
		out.App.DBPath = filepath.Join(dir, "app.db")
		out.Index.DBPath = filepath.Join(dir, "index.db")
		out.Workspace.RootDir = filepath.Join(dir, "users")
		// 桌面／嵌入模式若沒有指定 vault，就用資料目錄下的 vault；
		// 否則會沿用設定檔裡寫死的開發機路徑（config 預設值）。
		if strings.TrimSpace(opts.VaultPath) == "" {
			out.Vault.Path = filepath.Join(dir, "vault")
		}
	}
	if v := strings.TrimSpace(opts.VaultPath); v != "" {
		out.Vault.Path = v
	}
	// 單機（桌面）模式：沒有 WebNote 帳號體系，身分固定為 "local"，
	// 對遠端 Git 的認證走 D2 的 PAT 直連。
	if opts.Standalone {
		out.Auth.Enabled = false
	}
	return &out
}

// ensureDirs 建立啟動時就必須存在的目錄（桌面版首次啟動的空白環境）。
func ensureDirs(cfg *config.Config) error {
	dirs := []struct {
		name string
		path string
	}{
		{"vault", cfg.Vault.Path},
		{"workspace", cfg.Workspace.RootDir},
		{"app database", filepath.Dir(cfg.App.DBPath)},
		{"index database", filepath.Dir(cfg.Index.DBPath)},
	}
	for _, d := range dirs {
		p := strings.TrimSpace(d.path)
		if p == "" || p == "." {
			continue
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			return fmt.Errorf("create %s dir %s: %w", d.name, p, err)
		}
	}
	return nil
}

// RegisterSPA 掛上 embedded 前端的靜態檔路由（含 SPA fallback）。
func RegisterSPA(r *gin.Engine, webFS fs.FS) {
	if r == nil || webFS == nil {
		return
	}

	r.NoRoute(func(c *gin.Context) {
		reqPath := c.Request.URL.Path
		if strings.HasPrefix(reqPath, "/api/") {
			c.JSON(http.StatusNotFound, gin.H{"error": "API endpoint not found"})
			return
		}

		cleanPath := strings.TrimPrefix(path.Clean(reqPath), "/")
		if cleanPath == "" || cleanPath == "." {
			cleanPath = "index.html"
		}

		f, err := webFS.Open(cleanPath)
		if err != nil {
			cleanPath = "index.html"
			f, err = webFS.Open(cleanPath)
			if err != nil {
				c.String(http.StatusNotFound, "Frontend bundle not found")
				return
			}
		}
		defer f.Close()

		stat, err := f.Stat()
		if err != nil || stat.IsDir() {
			fIndex, errIdx := webFS.Open("index.html")
			if errIdx != nil {
				c.String(http.StatusNotFound, "Frontend index not found")
				return
			}
			defer fIndex.Close()
			c.DataFromReader(http.StatusOK, -1, "text/html; charset=utf-8", fIndex, nil)
			return
		}

		contentType := mime.TypeByExtension(path.Ext(cleanPath))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		if cleanPath != "index.html" {
			c.Header("Cache-Control", "public, max-age=31536000, immutable")
		}
		data, err := io.ReadAll(f)
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Data(http.StatusOK, contentType, data)
	})
}
