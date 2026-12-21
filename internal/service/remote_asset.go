package service

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/houzin/webnote/internal/model"
)

const maxRemoteImageBytes = 20 << 20

// ImportRemoteImage 下載網頁上的圖片並存進該筆記的 attachments。
func (v *VaultService) ImportRemoteImage(noteRelPath, rawURL string, privateUnlocked bool) (model.AttachmentInfo, error) {
	target, err := parseRemoteImageURL(rawURL)
	if err != nil {
		return model.AttachmentInfo{}, err
	}
	if err := assertPublicImageHost(target); err != nil {
		return model.AttachmentInfo{}, err
	}

	client := &http.Client{
		Timeout: 25 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("%w: 重新導向次數過多", ErrRemoteFetch)
			}
			return assertPublicImageHost(req.URL)
		},
	}
	req, err := http.NewRequest(http.MethodGet, target.String(), nil)
	if err != nil {
		return model.AttachmentInfo{}, fmt.Errorf("%w", ErrRemoteFetch)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-TW,zh;q=0.9,en;q=0.8")

	resp, err := client.Do(req)
	if err != nil {
		return model.AttachmentInfo{}, fmt.Errorf("%w", ErrRemoteFetch)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return model.AttachmentInfo{}, fmt.Errorf("%w", ErrRemoteFetch)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteImageBytes+1))
	if err != nil {
		return model.AttachmentInfo{}, fmt.Errorf("%w", ErrRemoteFetch)
	}
	if len(data) == 0 || len(data) > maxRemoteImageBytes {
		return model.AttachmentInfo{}, fmt.Errorf("%w", ErrRemoteFetch)
	}
	ext, ok := sniffImageExt(data)
	if !ok {
		return model.AttachmentInfo{}, fmt.Errorf("%w: 網址不是圖片", ErrRemoteFetch)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "svg") || strings.Contains(ct, "html") {
		return model.AttachmentInfo{}, fmt.Errorf("%w: 網址不是圖片", ErrRemoteFetch)
	}

	return v.writeNoteAsset(noteRelPath, filenameFromImageURL(target, ext), bytes.NewReader(data), privateUnlocked)
}

func parseRemoteImageURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "//") {
		trimmed = "https:" + trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("%w: 只接受 http 或 https 圖片網址", ErrRemoteFetch)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w", ErrRemoteFetch)
	}
	return u, nil
}

func assertPublicImageHost(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w", ErrRemoteFetch)
	}
	host := u.Hostname()
	if host == "" || strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".local") {
		return fmt.Errorf("%w", ErrRemoteFetch)
	}
	if allowPrivateRemoteFetch {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return fmt.Errorf("%w", ErrRemoteFetch)
		}
		return nil
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("%w", ErrRemoteFetch)
	}
	for _, ip := range ips {
		if !isPublicIP(ip) {
			return fmt.Errorf("%w", ErrRemoteFetch)
		}
	}
	return nil
}

func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return !ip.IsLoopback() &&
		!ip.IsPrivate() &&
		!ip.IsLinkLocalUnicast() &&
		!ip.IsLinkLocalMulticast() &&
		!ip.IsUnspecified() &&
		!ip.IsMulticast()
}

func sniffImageExt(data []byte) (string, bool) {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return ".png", true
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return ".jpg", true
	case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
		return ".gif", true
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return ".webp", true
	case len(data) >= 2 && data[0] == 'B' && data[1] == 'M':
		return ".bmp", true
	default:
		return "", false
	}
}

func filenameFromImageURL(u *url.URL, ext string) string {
	base := path.Base(u.Path)
	if decoded, err := url.PathUnescape(base); err == nil && decoded != "" {
		base = decoded
	}
	stem := sanitizeFilename(strings.TrimSuffix(base, path.Ext(base)))
	if stem == "" || stem == "_" {
		stem = "image"
	}
	runes := []rune(stem)
	if len(runes) > 40 {
		stem = string(runes[:40])
	}
	return fmt.Sprintf("%s_%d%s", stem, time.Now().UnixNano()%100000, ext)
}
