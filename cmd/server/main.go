package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/houzin/webnote/internal/app"
	"github.com/houzin/webnote/internal/config"
)

//go:embed all:webdist
var embeddedWebFS embed.FS

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	var (
		configFile = flag.String("config", "", "設定檔路徑（預設讀取 cwd 的 config.yaml／.env／環境變數）")
		headless   = flag.Bool("headless", false, "不提供說明訊息，僅印出 PORT=<n> 握手行（桌面 sidecar 用）")
		port       = flag.Int("port", 0, "覆寫監聽埠號；0 表示由作業系統配發（桌面 sidecar 用）")
		host       = flag.String("host", "", "覆寫監聽位址（預設沿用設定檔）")
		dataDir    = flag.String("data-dir", "", "覆寫 app.db／index.db／workspace 根目錄到單一資料夾（桌面版用）")
		vaultPath  = flag.String("vault", "", "覆寫 vault 目錄（桌面版由使用者選擇）")
		// 桌面殼層（Tauri）關閉時沒有可靠的跨平台訊號：Windows 無法對無 console 的子行程送
		// CTRL_BREAK，因此改由「stdin EOF」通知優雅關閉（殼層只要 drop 子行程的 stdin 即可）。
		// 預設關閉，避免 Docker 等 stdin 為 EOF 的環境一啟動就結束。
		shutdownOnStdin = flag.Bool("shutdown-on-stdin", false, "stdin 關閉（EOF）時優雅關閉（桌面 sidecar 用）")
		// 桌面版不需要 WebNote 帳號體系；明確開啟單機模式，避免落到 auth.enabled 的預設值。
		standalone = flag.Bool("standalone", false, "單機模式：關閉 WebNote 登入，身分固定為 local（桌面版用）")
	)
	flag.Parse()

	cfg, err := loadConfig(*configFile)
	if err != nil {
		slog.Error("failed to load config", "err", err)
		os.Exit(1)
	}

	opts := app.Options{
		Config:     cfg,
		DataDir:    *dataDir,
		VaultPath:  *vaultPath,
		Standalone: *standalone,
	}

	// 只有明確指定 --port 或 --host 才覆寫，避免影響既有 Docker／NAS 部署。
	// 注意要用 flag.Visit 判斷「使用者有沒有給這個旗標」：--port=0 代表由 OS 配發埠號，
	// 不能因為數值是 0 就當成沒指定（桌面 sidecar 的握手就靠這個）。
	portFlagSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "port" {
			portFlagSet = true
		}
	})
	explicitListen := portFlagSet || strings.TrimSpace(*host) != "" || *headless
	if explicitListen {
		hostPart := cfg.Server.Host
		if strings.TrimSpace(*host) != "" {
			hostPart = *host
		} else if *headless {
			// 桌面 sidecar 只給本機 WebView 用，預設不暴露到區網
			hostPart = "127.0.0.1"
		}
		opts.Listen = fmt.Sprintf("%s:%d", hostPart, *port)
	}

	webSub, subErr := fs.Sub(embeddedWebFS, "webdist")
	if subErr == nil {
		opts.WebFS = webSub
	}
	opts.Logger = logger
	// 桌面 sidecar 只認 stdout 的 PORT= 這一行；其餘日誌走 stderr 以外的既有輸出。
	opts.OnListening = func(p int, addr string) {
		if *headless || explicitListen {
			fmt.Printf("PORT=%d\n", p)
			_ = os.Stdout.Sync()
		}
		slog.Info("listener bound", "addr", addr, "port", p)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 桌面殼層以關閉 stdin 表示「請優雅結束」，確保 SQLite 正常關閉（WAL checkpoint）。
	if *shutdownOnStdin {
		go watchStdinEOF(stop)
	}

	instance, err := app.Run(ctx, opts)
	if err != nil {
		slog.Error("failed to start WebNote", "err", err)
		os.Exit(1)
	}

	<-ctx.Done()
	slog.Info("shutting down WebNote server...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := instance.Close(shutdownCtx); err != nil {
		slog.Error("shutdown failed", "err", err)
		os.Exit(1)
	}
}

// watchStdinEOF 在 stdin 被關閉（EOF）時觸發優雅關閉。
// 桌面殼層（Tauri）只需 drop 子行程的 stdin；這在 Windows／macOS／Linux 行為一致，
// 不需要 console 或額外的 IPC 端點。讀到的資料一律丟棄（不支援 stdin 指令）。
func watchStdinEOF(stop context.CancelFunc) {
	_, _ = io.Copy(io.Discard, os.Stdin)
	slog.Info("stdin closed; shutting down (desktop sidecar)")
	stop()
}

// loadConfig 支援 --config 指定 yaml；空字串代表沿用既有行為（cwd 的 config.yaml + 環境變數）。
func loadConfig(path string) (*config.Config, error) {
	if strings.TrimSpace(path) == "" {
		return config.Load()
	}
	return config.LoadFromFile(path)
}
