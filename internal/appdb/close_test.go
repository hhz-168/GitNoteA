package appdb

import (
	"os"
	"path/filepath"
	"testing"
)

// 桌面版每次啟動／關閉都會開關資料庫；Close 必須把 WAL checkpoint 回主檔，
// 否則 -wal 會隨每次執行累積（sidecar 反覆啟動時特別明顯）。
func TestCloseCheckpointsWAL(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// 產生一些寫入，讓 WAL 有內容。
	if _, err := db.sql.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ('wal_test', 'x', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if fi, statErr := os.Stat(dbPath + "-wal"); statErr == nil && fi.Size() == 0 {
		t.Fatalf("expected non-empty WAL before close, got %d", fi.Size())
	}

	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if fi, statErr := os.Stat(dbPath + "-wal"); statErr == nil && fi.Size() > 0 {
		t.Fatalf("WAL should be truncated on close, got %d bytes", fi.Size())
	}
}
