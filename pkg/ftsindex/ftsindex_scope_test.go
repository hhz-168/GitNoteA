package ftsindex

import (
	"testing"
)

// TestSearchScopedIsolatesSharedNotebook 是分享搜尋的防洩漏回歸測試。
//
// 情境：同一個 workspace 裡有兩本筆記本，只有 A 被分享出去，兩本都含有相同的
// 關鍵字。scoped 搜尋必須只回傳 A 的命中，B 的標題與內文摘要絕不可外流。
func TestSearchScopedIsolatesSharedNotebook(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory sqlite failed: %v", err)
	}
	defer store.Close()

	docs := []IndexedDocument{
		{
			Path:      "A財務/薪資結構.md",
			Title:     "薪資結構",
			Notebook:  "A財務",
			Created:   "2024-01-01 10:00",
			Modified:  "2024-02-01 10:00",
			Excerpt:   "分享出去的薪資說明",
			PlainText: "這份筆記說明薪資結構與級距",
			ETag:      "a1",
		},
		{
			Path:      "A財務/子目錄/年終獎金.md",
			Title:     "年終獎金",
			Notebook:  "A財務/子目錄",
			Created:   "2024-01-01 10:00",
			Modified:  "2024-03-01 10:00",
			Excerpt:   "子目錄也要被包含",
			PlainText: "年終獎金與薪資調整說明",
			ETag:      "a2",
		},
		{
			Path:      "B人資/薪資級距表.md",
			Title:     "薪資級距表",
			Notebook:  "B人資",
			Created:   "2024-01-01 10:00",
			Modified:  "2024-04-01 10:00",
			Excerpt:   "不應該被看到",
			PlainText: "這份薪資級距表沒有分享",
			ETag:      "b1",
		},
		{
			// 名稱以 A財務 為前綴但不是它的子目錄，絕不可被前綴比對誤收
			Path:      "A財務機密/薪資.md",
			Title:     "薪資",
			Notebook:  "A財務機密",
			Created:   "2024-01-01 10:00",
			Modified:  "2024-05-01 10:00",
			Excerpt:   "前綴相近但不在分享範圍",
			PlainText: "薪資相關但不能被搜到",
			ETag:      "c1",
		},
	}
	if err := store.ReplaceAll(docs); err != nil {
		t.Fatalf("ReplaceAll failed: %v", err)
	}

	scope := SearchScope{PathPrefix: "A財務"}

	// 1. 3 字元以上走 FTS5 trigram 分支
	hits, err := store.SearchScoped("薪資結構", scope, false, 20)
	if err != nil {
		t.Fatalf("SearchScoped (fts) failed: %v", err)
	}
	assertOnlyPaths(t, hits, map[string]bool{"A財務/薪資結構.md": true})

	// 2. 短中文詞（2 字）走 LIKE fallback 分支，必須同樣套上範圍
	shortHits, err := store.SearchScoped("薪資", scope, false, 20)
	if err != nil {
		t.Fatalf("SearchScoped (like) failed: %v", err)
	}
	if len(shortHits) != 2 {
		t.Fatalf("expected 2 hits inside share, got %d: %+v", len(shortHits), shortHits)
	}
	for _, h := range shortHits {
		if h.Path != "A財務/薪資結構.md" && h.Path != "A財務/子目錄/年終獎金.md" {
			t.Fatalf("leaked path outside share scope: %q", h.Path)
		}
	}

	// 3. 單篇筆記分享：只命中那一篇
	exactHits, err := store.SearchScoped("薪資", SearchScope{ExactPath: "B人資/薪資級距表.md"}, false, 20)
	if err != nil {
		t.Fatalf("SearchScoped (exact) failed: %v", err)
	}
	assertOnlyPaths(t, exactHits, map[string]bool{"B人資/薪資級距表.md": true})

	// 4. 對照組：不設範圍時應看得到兩本筆記本的命中（證明範圍才是隔離來源）
	allHits, err := store.SearchScoped("薪資", SearchScope{}, false, 20)
	if err != nil {
		t.Fatalf("SearchScoped (unscoped) failed: %v", err)
	}
	if len(allHits) < 4 {
		t.Fatalf("expected unscoped search to see all notes, got %d: %+v", len(allHits), allHits)
	}
}

func assertOnlyPaths(t *testing.T, hits []SearchHit, want map[string]bool) {
	t.Helper()
	if len(hits) != len(want) {
		t.Fatalf("expected %d hits, got %d: %+v", len(want), len(hits), hits)
	}
	for _, h := range hits {
		if !want[h.Path] {
			t.Fatalf("unexpected path in scoped result: %q", h.Path)
		}
	}
}
