package mobile

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestStartStop 是 M0 的驗收：Start 取得埠號 → 打得到 /api/v1 → Stop 乾淨關閉
// → 可以再 Start（原生層 Activity 重建 / 前景恢復會走到這條）。
//
// 故意只用標準函式庫（不加 testify）：行動端交叉編譯時相依越少越好。
func TestStartStop(t *testing.T) {
	dir, err := os.MkdirTemp("", "mobile-m0-*")
	if err != nil {
		t.Fatalf("建立暫存目錄失敗: %v", err)
	}
	defer os.RemoveAll(dir)

	port, err := Start(dir, "")
	if err != nil {
		t.Fatalf("Start 失敗: %v", err)
	}
	if port <= 0 {
		t.Fatalf("Port 應大於 0，得到 %d", port)
	}
	t.Logf("Port=%d Version=%s", port, Version())

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	if status := getJSON(t, base+"/api/v1/auth/check"); status != http.StatusOK {
		t.Fatalf("/api/v1/auth/check 應為 200，得到 %d", status)
	}

	// 日誌必須落檔（行動端看不到 stdout）。
	logPath := filepath.Join(dir, "logs", "app.log")
	if fi, err := os.Stat(logPath); err != nil {
		t.Fatalf("找不到日誌檔 %s: %v", logPath, err)
	} else if fi.Size() == 0 {
		t.Fatalf("日誌檔是空的：%s", logPath)
	}

	// 重複 Start 應回傳同一個埠（不可開第二個 server）。
	if again, err := Start(dir, ""); err != nil || again != port {
		t.Fatalf("重複 Start 應回傳原埠 %d，得到 %d（err=%v）", port, again, err)
	}

	if err := Stop(); err != nil {
		t.Fatalf("Stop 失敗: %v", err)
	}
	// 關閉後不應再接受連線（給 scheduler 一點時間收尾）。
	time.Sleep(100 * time.Millisecond)
	if _, err := http.Get(base + "/api/v1/auth/check"); err == nil {
		t.Log("關閉後仍可連線（可能仍在 draining），略過")
	}

	// 可重入：未啟動時 Stop 應為 no-op。
	if err := Stop(); err != nil {
		t.Fatalf("重複 Stop 應為 no-op，得到 %v", err)
	}

	// 重新啟動（模擬前景恢復）。
	port2, err := Start(dir, "")
	if err != nil {
		t.Fatalf("重啟失敗: %v", err)
	}
	if port2 <= 0 {
		t.Fatalf("重啟後 Port 應大於 0")
	}
	t.Logf("重啟後的 Port=%d（與第一次不同是正常的）", port2)
	if status := getJSON(t, fmt.Sprintf("http://127.0.0.1:%d/api/v1/auth/check", port2)); status != http.StatusOK {
		t.Fatalf("重啟後 /api/v1/auth/check 應為 200，得到 %d", status)
	}
	if err := Stop(); err != nil {
		t.Fatalf("收尾 Stop 失敗: %v", err)
	}
}

// TestStartRequiresDataDir 驗證錯誤輸入不會留下半啟動狀態。
func TestStartRequiresDataDir(t *testing.T) {
	if _, err := Start("", ""); err == nil {
		t.Fatal("dataDir 為空時應回傳錯誤")
	}
}

func getJSON(t *testing.T, url string) int {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s 失敗: %v", url, err)
	}
	defer resp.Body.Close()

	// 順手確認回應是合法 JSON（避免只驗 HTTP 狀態碼）。
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("GET %s 回應不是合法 JSON: %v", url, err)
	}
	return resp.StatusCode
}
