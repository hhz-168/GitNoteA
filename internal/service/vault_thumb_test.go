package service

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/houzin/webnote/pkg/ftsindex"
	"github.com/houzin/webnote/pkg/mdnote"
)

func TestEnsureNoteThumbnailGenerateAndInvalidate(t *testing.T) {
	root := t.TempDir()
	idxDir := t.TempDir()
	store, err := ftsindex.Open(filepath.Join(idxDir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	noteRel := "recipes/pasta.md"
	noteAbs := filepath.Join(root, filepath.FromSlash(noteRel))
	if err := os.MkdirAll(filepath.Dir(noteAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	attDir := filepath.Join(filepath.Dir(noteAbs), "attachments")
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(attDir, "cover.png")
	img := image.NewRGBA(image.Rect(0, 0, 100, 60))
	for y := 0; y < 60; y++ {
		for x := 0; x < 100; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 80, B: 40, A: 255})
		}
	}
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	body := "---\ntitle: Pasta\n---\n\n# Pasta\n\n![cover](attachments/cover.png)\n"
	if _, err := mdnote.WriteFileAtomic(noteAbs, []byte(body)); err != nil {
		t.Fatal(err)
	}

	v := NewVaultServiceWithOptions(VaultOptions{RootPath: root, VaultName: "t"}, store, nil)
	doc, err := v.buildIndexedDoc(noteAbs, noteRel)
	if err != nil {
		t.Fatal(err)
	}
	if doc.ThumbnailAsset == "" {
		t.Fatal("expected thumbnail asset")
	}
	if err := v.upsertIndexed(*doc); err != nil {
		t.Fatal(err)
	}
	meta, ok, _ := store.GetMeta(noteRel)
	if !ok || meta.ThumbStatus != ftsindex.ThumbPending {
		t.Fatalf("status=%q ok=%v", meta.ThumbStatus, ok)
	}

	abs, ok, err := v.EnsureNoteThumbnail(noteRel, true)
	if err != nil || !ok {
		t.Fatalf("Ensure: ok=%v err=%v", ok, err)
	}
	if st, err := os.Stat(abs); err != nil || st.Size() < 50 {
		t.Fatalf("thumb file missing/small: %v", err)
	}
	meta, _, _ = store.GetMeta(noteRel)
	if meta.ThumbStatus != ftsindex.ThumbReady {
		t.Fatalf("want ready, got %q", meta.ThumbStatus)
	}

	// 再次 Ensure 應直接命中快取
	abs2, ok, err := v.EnsureNoteThumbnail(noteRel, true)
	if err != nil || !ok || abs2 != abs {
		t.Fatalf("second Ensure: ok=%v err=%v path=%q", ok, err, abs2)
	}

	// 無圖筆記
	plainRel := "plain.md"
	plainAbs := filepath.Join(root, plainRel)
	if _, err := mdnote.WriteFileAtomic(plainAbs, []byte("---\ntitle: Plain\n---\n\nno image\n")); err != nil {
		t.Fatal(err)
	}
	plainDoc, err := v.buildIndexedDoc(plainAbs, plainRel)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.upsertIndexed(*plainDoc); err != nil {
		t.Fatal(err)
	}
	_, ok, err = v.EnsureNoteThumbnail(plainRel, true)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("plain note should have no thumb")
	}
	meta, _, _ = store.GetMeta(plainRel)
	if meta.ThumbStatus != ftsindex.ThumbNone {
		t.Fatalf("want none, got %q", meta.ThumbStatus)
	}

	// 編輯失效 → pending 且快取刪除
	if err := v.upsertIndexed(*doc); err != nil {
		t.Fatal(err)
	}
	meta, _, _ = store.GetMeta(noteRel)
	if meta.ThumbStatus != ftsindex.ThumbPending {
		t.Fatalf("after invalidate want pending, got %q", meta.ThumbStatus)
	}
	if _, err := os.Stat(abs); !os.IsNotExist(err) {
		t.Fatalf("cache should be removed, err=%v", err)
	}
}
