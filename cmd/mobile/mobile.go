// Package mobile 是行動端（Android／iOS）的 gomobile 綁定層。
//
// 對應 docs/plan-03-tauri-mobile.md §三 M0：行動端不能像桌面那樣 spawn 一個 sidecar
// 子行程（iOS 禁止 fork/exec、Android 沙箱也不允許），因此把 internal/app 直接編進
// App 內（in-process），由原生層啟動後取得實際埠號，WebView 再以 127.0.0.1:<port>
// 存取同一套 /api/v1。
//
// ★ 刻意只暴露三個函式：gomobile 的型別支援很窄（基本型別、string、error、[]byte），
// 且每多一個匯出符號就多一層 Kotlin/Swift 綁定程式碼。其餘細節全部留在 internal/app。
//
// 這個檔案不進 cmd/server，也不影響桌面版（桌面仍用 sidecar 子行程）。
package mobile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/houzin/webnote/internal/app"
)

// version 由建置腳本或呼叫端覆寫；預設值用於開發。
var version = "0.1.0"

// 全域單例。gomobile 綁定的 Kotlin/Swift 端是程序等級的單例，因此這裡也用 sync.Once
// 保護，避免原生層重複呼叫 Start（例如 Activity 重建）時開出第二個 server。
var (
	mu         sync.Mutex
	instance   *app.App
	cancel     context.CancelFunc
	closeLogFn func() error
)

// Version 回傳行動端核心版本（給「關於」頁與 bug 回報用）。
func Version() string {
	return version + " (" + runtime.Version() + ")"
}

// Start 啟動內嵌後端並回傳實際埠號。
//
// dataDir 是 App 的私有資料目錄（Android: getFilesDir()／iOS: Documents）；
// app.db、index.db、workspace 與日誌都放在這裡。vaultPath 是使用者選定的筆記庫
// 目錄，空字串表示用 <dataDir>/vault。
//
// 重複呼叫是安全的：已啟動時直接回傳既有埠號（原生層 Activity 重建很常見）。
func Start(dataDir, vaultPath string) (int, error) {
	if dataDir == "" {
		return 0, errors.New("dataDir 不可為空")
	}

	mu.Lock()
	defer mu.Unlock()

	if instance != nil {
		return instance.Port, nil
	}

	logger, closeLog, err := newLogger(dataDir)
	if err != nil {
		return 0, err
	}

	ctx, stop := context.WithCancel(context.Background())
	started, err := app.Run(ctx, app.Options{
		DataDir:    dataDir,
		VaultPath:  vaultPath,
		Standalone: true, // 行動端與桌面一致：不做 WebNote 帳號登入，身分固定 local
		Listen:     "127.0.0.1:0",
		Logger:     logger,
	})
	if err != nil {
		stop()
		_ = closeLog()
		return 0, fmt.Errorf("啟動內嵌後端失敗: %w", err)
	}

	instance = started
	cancel = stop
	closeLogFn = closeLog
	logger.Info("mobile backend started", "port", started.Port, "dataDir", dataDir, "version", version)
	return started.Port, nil
}

// Stop 優雅關閉內嵌後端（HTTP → WorkspaceManager → SQLite，確保 WAL checkpoint）。
//
// 可重入：未啟動時回傳 nil。行動端在 Activity.onDestroy／applicationWillTerminate
// 呼叫；進背景時**不要**呼叫（見 M3 的前景恢復設計）。
func Stop() error {
	mu.Lock()
	defer mu.Unlock()

	if instance == nil {
		return nil
	}

	// 先取消 ctx（app.Run 的背景 goroutine 會嘗試關閉），再明確 Close 取得錯誤。
	if cancel != nil {
		cancel()
	}
	// 上限刻意短：這個函式在 Android 的 onDestroy 由**主執行緒**呼叫，而
	// http.Server.Shutdown 會等既有連線結束（SSE／進行中的 clone）。逾時就放行，
	// 剩下的關閉工作交給 app.Run 的 goroutine 完成——卡住主執行緒會直接 ANR，
	// 而 SQLite 是 WAL，提早中斷不影響一致性。
	shutdownCtx, done := context.WithTimeout(context.Background(), 2*time.Second)
	defer done()

	err := instance.Close(shutdownCtx)

	instance = nil
	cancel = nil
	if closeLogFn != nil {
		_ = closeLogFn()
		closeLogFn = nil
	}
	return err
}

// newLogger 建立寫入 <dataDir>/logs/app.log 的 logger。
//
// 行動端看不到 stdout（release APK 沒有 console），所以日誌必須落檔；
// 檔案同時供「關於」頁匯出。累積過大時直接截斷，避免無界成長。
func newLogger(dataDir string) (*slog.Logger, func() error, error) {
	logDir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, nil, fmt.Errorf("建立日誌目錄失敗: %w", err)
	}
	path := filepath.Join(logDir, "app.log")
	if fi, err := os.Stat(path); err == nil && fi.Size() > 8<<20 {
		_ = os.Remove(path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("開啟日誌檔失敗: %w", err)
	}
	handler := slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelInfo})
	logger := slog.New(handler)
	slog.SetDefault(logger)
	return logger, func() error {
		return errors.Join(f.Sync(), f.Close())
	}, nil
}
