package ftsindex

import "testing"

func TestCountTermOccurrences(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		tokens []string
		want   int
	}{
		{"empty body", "", []string{"abc"}, 0},
		{"no tokens", "abc", nil, 0},
		{"case insensitive", "Go go GO", []string{"go"}, 3},
		{"non overlapping", "aaaa", []string{"aa"}, 2},
		{"duplicate terms counted once", "foo foo", []string{"foo", "FOO", " foo "}, 2},
		{"multiple terms summed", "alpha beta alpha", []string{"alpha", "beta"}, 3},
		{"cjk", "薪資結構與薪資級距", []string{"薪資"}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := countTermOccurrences(tc.body, tc.tokens); got != tc.want {
				t.Fatalf("countTermOccurrences(%q, %v) = %d, want %d", tc.body, tc.tokens, got, tc.want)
			}
		})
	}
}

// TestSearchScopedReturnsMatchCount 同時驗證 FTS（≥3 字元）與 LIKE 回退（<3 字元）兩條路徑都會填 MatchCount。
func TestSearchScopedReturnsMatchCount(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory sqlite failed: %v", err)
	}
	defer store.Close()

	docs := []IndexedDocument{
		{
			Path:      "work/薪資.md",
			Title:     "薪資",
			Notebook:  "work",
			Created:   "2024-01-01 10:00",
			Modified:  "2024-02-01 10:00",
			Excerpt:   "薪資說明",
			PlainText: "薪資結構說明。薪資級距表與薪資調整，另見薪資結構。",
			ETag:      "w1",
		},
		{
			Path:      "work/其他.md",
			Title:     "其他",
			Notebook:  "work",
			Created:   "2024-01-01 10:00",
			Modified:  "2024-03-01 10:00",
			Excerpt:   "無關",
			PlainText: "這裡沒有要找的字。",
			ETag:      "w2",
		},
	}
	if err := store.ReplaceAll(docs); err != nil {
		t.Fatalf("ReplaceAll failed: %v", err)
	}

	scope := SearchScope{}

	// FTS 路徑：「薪資結構」在內文出現 2 次
	hits, err := store.SearchScoped("薪資結構", scope, false, 20)
	if err != nil {
		t.Fatalf("SearchScoped (fts) failed: %v", err)
	}
	if len(hits) != 1 || hits[0].Path != "work/薪資.md" {
		t.Fatalf("fts hits = %+v, want only work/薪資.md", hits)
	}
	if hits[0].MatchCount != 2 {
		t.Fatalf("fts MatchCount = %d, want 2", hits[0].MatchCount)
	}

	// LIKE 回退路徑：「薪資」（2 字元）在內文出現 4 次（標題不計入）
	hits, err = store.SearchScoped("薪資", scope, false, 20)
	if err != nil {
		t.Fatalf("SearchScoped (like) failed: %v", err)
	}
	found := false
	for _, h := range hits {
		if h.Path == "work/薪資.md" {
			found = true
			if h.MatchCount != 4 {
				t.Fatalf("like MatchCount = %d, want 4", h.MatchCount)
			}
		}
	}
	if !found {
		t.Fatalf("like hits = %+v, want work/薪資.md present", hits)
	}
}
