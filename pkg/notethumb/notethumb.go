// Package notethumb 產生列表用正方形 JPEG 縮圖（純 Go，無 CGO）。
package notethumb

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"

	// 註冊常見解碼器
	_ "image/gif"
	_ "image/png"

	_ "golang.org/x/image/webp"
)

// DefaultSize 列表縮圖邊長（約 80px UI ×2）。
const DefaultSize = 160

// CacheFileName 依筆記路徑產生快取檔名（一筆記一檔，來源圖變更時覆寫）。
func CacheFileName(notePath string) string {
	sum := sha1.Sum([]byte(strings.TrimSpace(notePath)))
	return hex.EncodeToString(sum[:]) + ".jpg"
}

// CachePath 回傳 thumbsDir 下該筆記的快取絕對路徑。
func CachePath(thumbsDir, notePath string) string {
	return filepath.Join(thumbsDir, CacheFileName(notePath))
}

// Generate 讀取 srcAbs 圖片，裁成正方形並縮放到 size，寫入 dstAbs（JPEG）。
// size <= 0 時用 DefaultSize。
func Generate(srcAbs, dstAbs string, size int) error {
	if size <= 0 {
		size = DefaultSize
	}
	f, err := os.Open(srcAbs)
	if err != nil {
		return err
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil {
		return fmt.Errorf("decode image: %w", err)
	}

	cropped := centerCropSquare(src)
	out := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.CatmullRom.Scale(out, out.Bounds(), cropped, cropped.Bounds(), draw.Over, nil)

	if err := os.MkdirAll(filepath.Dir(dstAbs), 0o755); err != nil {
		return err
	}
	tmp := dstAbs + ".tmp"
	wf, err := os.Create(tmp)
	if err != nil {
		return err
	}
	encErr := jpeg.Encode(wf, out, &jpeg.Options{Quality: 82})
	closeErr := wf.Close()
	if encErr != nil {
		_ = os.Remove(tmp)
		return encErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	if err := os.Rename(tmp, dstAbs); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func centerCropSquare(src image.Image) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return src
	}
	side := w
	if h < w {
		side = h
	}
	x0 := b.Min.X + (w-side)/2
	y0 := b.Min.Y + (h-side)/2
	type subImager interface {
		SubImage(r image.Rectangle) image.Image
	}
	if si, ok := src.(subImager); ok {
		return si.SubImage(image.Rect(x0, y0, x0+side, y0+side))
	}
	dst := image.NewRGBA(image.Rect(0, 0, side, side))
	draw.Draw(dst, dst.Bounds(), src, image.Pt(x0, y0), draw.Src)
	return dst
}
