// Package importutil 放匯入外部筆記（.nsx／.enex）共用的 git-note 托管附件規則。
package importutil

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// CopyBufferSize 是匯入時任何串流複製（上傳分段、封存內附件）的固定緩衝大小。
const CopyBufferSize = 512 << 10

// linkBreakingChars 涵蓋檔名不合法字元，以及 Markdown 連結目的地裡會截斷或改變解析的字元。
// git-note 的附件解析（goldmark Destination）不做百分比解碼，所以只能在檔名階段消掉它們。
var linkBreakingChars = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f()\[\]#%\s　]+`)

// safeAssetExt 只收純英數的短副檔名，避免副檔名夾帶跨平台不合法字元（如 .<x>、.:b）。
var safeAssetExt = regexp.MustCompile(`^\.[A-Za-z0-9]{1,9}$`)

// ManagedAssetName 把附件檔名轉成可直接寫進 Markdown 連結的安全名稱（與編輯器上傳附件同一規則：空白→底線）。
func ManagedAssetName(name, fallback string) string {
	ext := filepath.Ext(name)
	if !safeAssetExt.MatchString(ext) {
		ext = ""
	}
	base := strings.TrimSuffix(name, ext)
	base = linkBreakingChars.ReplaceAllString(strings.TrimSpace(base), "_")
	base = strings.Trim(base, "._ ")
	if base == "" {
		base = fallback
	}
	if r := []rune(base); len(r) > 100 {
		base = string(r[:100])
	}
	return base + strings.ToLower(ext)
}

// UniqueAssetName 在同一個托管目錄內避免重名（name_2.ext、name_3.ext…）。
func UniqueAssetName(used map[string]bool, name string) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	candidate := name
	for i := 2; used[strings.ToLower(candidate)]; i++ {
		candidate = fmt.Sprintf("%s_%d%s", base, i, ext)
	}
	used[strings.ToLower(candidate)] = true
	return candidate
}

// NewNoteID 產生永久 noteId，格式與 service.newNoteID 相同（n + 10 位十六進位）。
func NewNoteID() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
		copy(b[:], sum[:5])
	}
	return "n" + hex.EncodeToString(b[:])
}
