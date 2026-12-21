package notethumb

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateSquareJPEG(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.png")
	dst := filepath.Join(dir, "thumbs", "out.jpg")

	img := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 90, A: 255})
		}
	}
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	if err := Generate(src, dst, 64); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() < 50 {
		t.Fatalf("thumb too small: %d", info.Size())
	}

	rf, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	decoded, _, err := image.Decode(rf)
	if err != nil {
		t.Fatalf("decode thumb: %v", err)
	}
	b := decoded.Bounds()
	if b.Dx() != 64 || b.Dy() != 64 {
		t.Fatalf("expected 64x64, got %dx%d", b.Dx(), b.Dy())
	}
}

func TestCacheFileNameStable(t *testing.T) {
	a := CacheFileName("保險/筆記.md")
	b := CacheFileName("保險/筆記.md")
	if a != b || a == "" {
		t.Fatalf("unstable name %q %q", a, b)
	}
	if filepath.Ext(a) != ".jpg" {
		t.Fatalf("ext: %q", a)
	}
}
