package nsx

import (
	"path/filepath"
	"strings"
	"unicode"
)

var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// sanitizeName makes a note / notebook / attachment name safe to use as a
// file or folder name on Windows, macOS and Linux while keeping CJK text.
func sanitizeName(name, fallback string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case strings.ContainsRune(`<>:"/\|?*`, r):
			b.WriteRune('-')
		case unicode.IsControl(r):
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	s = strings.Trim(s, " .")
	if s == "" {
		return fallback
	}
	// Limit length so deeply nested paths stay usable on Windows.
	if runes := []rune(s); len(runes) > 100 {
		s = strings.Trim(string(runes[:100]), " .")
	}
	stem := strings.ToUpper(strings.TrimSuffix(s, filepath.Ext(s)))
	if windowsReserved[stem] {
		s += "_"
	}
	return s
}

// extensionFor returns a file extension for an attachment, inferring one
// from the MIME type or the file content when the original name has none.
// Note Station stores attachment payloads without extensions in the
// archive, and some attachment names have no extension either.
func extensionFor(name, mimeType string, head []byte) string {
	if ext := filepath.Ext(name); ext != "" && len(ext) <= 10 {
		return ext
	}
	if ext, ok := mimeExtensions[strings.ToLower(strings.TrimSpace(mimeType))]; ok {
		return ext
	}
	return sniffExtension(head)
}

var mimeExtensions = map[string]string{
	"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif",
	"image/webp": ".webp", "image/bmp": ".bmp", "image/svg+xml": ".svg",
	"image/tiff": ".tiff", "image/heic": ".heic",
	"application/pdf": ".pdf", "text/plain": ".txt", "text/html": ".html",
	"application/zip": ".zip", "audio/mpeg": ".mp3", "audio/mp4": ".m4a",
	"video/mp4": ".mp4", "video/quicktime": ".mov",
	"application/msword": ".doc",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": ".docx",
	"application/vnd.ms-excel": ".xls",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         ".xlsx",
	"application/vnd.ms-powerpoint":                                             ".ppt",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": ".pptx",
}

func sniffExtension(head []byte) string {
	s := string(head)
	switch {
	case strings.HasPrefix(s, "\xff\xd8\xff"):
		return ".jpg"
	case strings.HasPrefix(s, "\x89PNG"):
		return ".png"
	case strings.HasPrefix(s, "GIF8"):
		return ".gif"
	case len(head) >= 12 && s[0:4] == "RIFF" && s[8:12] == "WEBP":
		return ".webp"
	case strings.HasPrefix(s, "%PDF"):
		return ".pdf"
	case strings.HasPrefix(s, "PK\x03\x04"):
		return ".zip"
	case strings.HasPrefix(s, "ID3") || strings.HasPrefix(s, "\xff\xfb"):
		return ".mp3"
	case len(head) >= 8 && s[4:8] == "ftyp":
		return ".mp4"
	case strings.Contains(s, "<svg"):
		return ".svg"
	}
	return ""
}

func isImageAttachment(att Attachment, ext string) bool {
	if strings.EqualFold(att.Type, "image") || strings.HasPrefix(strings.ToLower(att.Type), "image/") {
		return true
	}
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".svg", ".tiff", ".heic":
		return true
	}
	return false
}
