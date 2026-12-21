package ftsindex

import (
	"strings"
	"testing"
)

func TestFTSIndexTrigramAndShortChineseSearch(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory sqlite failed: %v", err)
	}
	defer store.Close()

	docs := []IndexedDocument{
		{
			Path:      "保險/我的保險.md",
			Title:     "我的保險",
			Notebook:  "保險",
			Tags:      []string{"富邦", "醫療"},
			Created:   "2013-03-25 00:19",
			Modified:  "2014-10-30 23:08",
			Excerpt:   "初次罹患癌症保險金詳情 100萬",
			PlainText: "富邦 初次罹患癌症保險金詳情 100萬 泰安車險",
			IsPrivate: false,
			ETag:      "abc1",
		},
		{
			Path:      "SCT網路相關設定/sct.vpnplus.to 證書更新.md",
			Title:     "sct.vpnplus.to 證書更新",
			Notebook:  "SCT網路相關設定",
			Tags:      []string{"ssl", "docker"},
			Created:   "2024-07-19 10:16",
			Modified:  "2024-07-19 10:30",
			Excerpt:   "更新 Let's Encrypt 憑證與 Nginx 設定",
			PlainText: "更新 sct.vpnplus.to Let's Encrypt 證書更新步驟",
			IsPrivate: false,
			ETag:      "abc2",
		},
		{
			Path:      "_private/家 password/open AI.md",
			Title:     "open AI 密碼",
			Notebook:  "_private/家 password",
			Tags:      []string{"secret"},
			Created:   "2025-01-01 10:00",
			Modified:  "2025-01-01 10:00",
			Excerpt:   "sk-secret-key",
			PlainText: "open AI 帳號密碼與保險備份碼",
			IsPrivate: true,
			ETag:      "abc3",
		},
	}

	if err := store.ReplaceAll(docs); err != nil {
		t.Fatalf("ReplaceAll failed: %v", err)
	}

	// 1. 測試 3+ 字元走 FTS5 trigram + snippet
	hits, err := store.Search("證書更新", false, 10)
	if err != nil {
		t.Fatalf("Search trigram failed: %v", err)
	}
	if len(hits) != 1 || hits[0].Path != "SCT網路相關設定/sct.vpnplus.to 證書更新.md" {
		t.Fatalf("expected 1 hit for 證書更新, got %+v", hits)
	}
	if !strings.Contains(hits[0].Snippet, "<mark>") {
		t.Fatalf("expected <mark> in snippet, got %q", hits[0].Snippet)
	}

	// 2. 測試 2 字元短中文詞（「保險」）且驗證 _private 預設隔離
	shortHits, err := store.Search("保險", false, 10)
	if err != nil {
		t.Fatalf("Search short Chinese failed: %v", err)
	}
	if len(shortHits) != 1 || shortHits[0].Path != "保險/我的保險.md" {
		t.Fatalf("expected private note excluded, got %+v", shortHits)
	}

	// 3. 解鎖後搜尋「保險」應包含 _private 筆記
	unlockedHits, err := store.Search("保險", true, 10)
	if err != nil {
		t.Fatalf("Search unlocked failed: %v", err)
	}
	if len(unlockedHits) != 2 {
		t.Fatalf("expected 2 hits when private unlocked, got %+v", unlockedHits)
	}
}

func TestDeleteByPrefixEscapesLikeWildcards(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory sqlite failed: %v", err)
	}
	defer store.Close()

	for _, p := range []string{"a_b/one.md", "axb/two.md"} {
		doc := IndexedDocument{
			Path:      p,
			Title:     p,
			Notebook:  strings.Split(p, "/")[0],
			PlainText: "content " + p,
			ETag:      "e-" + p,
		}
		if err := store.Upsert(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DeleteByPrefix("a_b"); err != nil {
		t.Fatal(err)
	}
	docs, _, err := store.List(ListFilter{IncludePrivate: true, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].Path != "axb/two.md" {
		t.Fatalf("DeleteByPrefix should only remove exact prefix; kept=%v", docs)
	}
}
