package ftsindex

import (
	"path/filepath"
	"testing"
)

func TestThumbStatusOnUpsertAndMigration(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "index.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.Upsert(IndexedDocument{
		Path:           "a.md",
		Title:          "A",
		Notebook:       "",
		Tags:           []string{},
		Created:        "2026-01-01 00:00",
		Modified:       "2026-01-01 00:00",
		Excerpt:        "x",
		PlainText:      "x",
		ThumbnailAsset: "attachments/1.png",
		ETag:           "e1",
	}); err != nil {
		t.Fatal(err)
	}
	meta, ok, err := store.GetMeta("a.md")
	if err != nil || !ok {
		t.Fatalf("GetMeta: ok=%v err=%v", ok, err)
	}
	if meta.ThumbStatus != ThumbPending {
		t.Fatalf("want pending, got %q", meta.ThumbStatus)
	}

	if err := store.SetThumbStatus("a.md", ThumbReady); err != nil {
		t.Fatal(err)
	}
	meta, _, _ = store.GetMeta("a.md")
	if meta.ThumbStatus != ThumbReady {
		t.Fatalf("want ready, got %q", meta.ThumbStatus)
	}

	if err := store.Upsert(IndexedDocument{
		Path:      "b.md",
		Title:     "B",
		Tags:      []string{},
		Created:   "2026-01-01 00:00",
		Modified:  "2026-01-01 00:00",
		Excerpt:   "y",
		PlainText: "y",
		ETag:      "e2",
	}); err != nil {
		t.Fatal(err)
	}
	meta, ok, err = store.GetMeta("b.md")
	if err != nil || !ok {
		t.Fatal(err)
	}
	if meta.ThumbStatus != ThumbNone {
		t.Fatalf("want none, got %q", meta.ThumbStatus)
	}

	list, total, err := store.List(ListFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(list) != 2 {
		t.Fatalf("list: total=%d len=%d", total, len(list))
	}
	for _, d := range list {
		if d.ThumbStatus == "" {
			t.Fatalf("list missing thumbStatus for %s", d.Path)
		}
	}

	if store.ThumbsDir() != filepath.Join(dir, "thumbs") {
		t.Fatalf("ThumbsDir=%q", store.ThumbsDir())
	}
}
