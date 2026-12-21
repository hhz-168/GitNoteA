package service

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// 本檔案負責「用本機已安裝的程式開啟附件」，供桌面版使用。
//
// 設計原則：
//  1. 不安裝、不修改使用者的瀏覽器或系統設定；只「偵測」與「呼叫」。
//  2. 第一個選項永遠是「系統預設程式」——由作業系統的檔案關聯決定要開哪個 App，
//     因此使用者裝的是 Word、WPS、LibreOffice 或帶 QuickOffice 擴充的瀏覽器都能運作。
//  3. 其餘選項是偵測到的常見程式，讓同時裝了多套軟體的使用者能指定偏好。
//
// 之所以放在後端而不是桌面殼層：後端已經知道附件在磁碟上的真實位置（含 Git 副本），
// 前端不必把絕對路徑搬來搬去，也讓權限檢查留在同一處（ResolveAssetAbsPath）。

var (
	// ErrOpenerUnavailable 指定的處理程式不在本機，或該程式不支援此副檔名。
	ErrOpenerUnavailable = errors.New("找不到可用來開啟這個檔案的程式；請改用系統預設程式或其他程式")
	// ErrOpenTargetMissing 要開啟的檔案不存在。
	ErrOpenTargetMissing = errors.New("要開啟的檔案不存在")
)

// OfficeOpener 是一個可以開啟 Office 附件的本機處理程式。
type OfficeOpener struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Kind：default（系統預設關聯）| app（桌面軟體）| browser（瀏覽器）
	Kind string `json:"kind"`
	// Extensions 是支援的副檔名（不含點）。null／空表示不限制。
	Extensions []string `json:"extensions,omitempty"`
	// Hint 是給使用者看的補充說明（例如尚未設定預設程式）。
	Hint string `json:"hint,omitempty"`

	// 以下不輸出到 JSON：實際執行檔與啟動參數。
	exe  string
	args []string
}

func (o OfficeOpener) supports(ext string) bool {
	if len(o.Extensions) == 0 {
		return true
	}
	for _, e := range o.Extensions {
		if e == ext {
			return true
		}
	}
	return false
}

var (
	openersMu    sync.Mutex
	openersCache = map[string][]OfficeOpener{}
)

// AvailableOfficeOpeners 回傳本機可用於開啟 Office 檔案的處理程式。
// 第一個固定是「系統預設」；若平台支援，第二個是系統原生的「開啟方式」對話框；
// 其餘是偵測到的程式，依「桌面程式 → 瀏覽器」排序。
// `ext` 只用來決定預設程式的顯示名稱（例如「系統預設程式（Microsoft PowerPoint）」）
// 與過濾支援該格式的程式。
func AvailableOfficeOpeners(ext string) []OfficeOpener {
	ext = normalizeExt(ext)

	openersMu.Lock()
	cached, ok := openersCache[ext]
	openersMu.Unlock()
	if ok {
		return copyOpeners(cached)
	}

	out := detectOfficeOpeners(ext)

	openersMu.Lock()
	openersCache[ext] = out
	openersMu.Unlock()
	return copyOpeners(out)
}

// ResetOfficeOpenersCache 清掉偵測快取（使用者剛安裝新軟體、或測試用）。
func ResetOfficeOpenersCache() {
	openersMu.Lock()
	openersCache = map[string][]OfficeOpener{}
	openersMu.Unlock()
}

func copyOpeners(in []OfficeOpener) []OfficeOpener {
	out := make([]OfficeOpener, len(in))
	copy(out, in)
	return out
}

// OpenLocalFile 用指定程式開啟磁碟上的檔案。
// `openerID` 為空或 "default" 代表交給作業系統的預設關聯。
func OpenLocalFile(absPath, openerID string) error {
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return ErrOpenTargetMissing
	}
	abs, err := filepath.Abs(absPath)
	if err != nil {
		return fmt.Errorf("無法解析檔案路徑：%w", err)
	}

	id := strings.TrimSpace(openerID)
	if id == "" || id == OpenerKindDefault {
		return openWithSystemDefault(abs)
	}
	if id == systemChooserID {
		return openWithChooser(abs)
	}

	ext := normalizeExt(filepath.Ext(abs))
	for _, o := range AvailableOfficeOpeners(ext) {
		if o.ID != id {
			continue
		}
		if !o.supports(ext) {
			break
		}
		return launchOpener(o, abs)
	}
	return ErrOpenerUnavailable
}

func normalizeExt(ext string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
}

// extList 把 "doc,docx" 這種逗號字串拆成副檔名清單。
func extList(csv string) []string {
	parts := strings.Split(csv, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Office 檔案的副檔名分組，供各平台的程式偵測使用。
const (
	wordExtsCSV  = "doc,docx,docm,dot,dotx,dotm,rtf"
	pptExtsCSV   = "ppt,pptx,pptm,pot,potx,pps,ppsx"
	excelExtsCSV = "xls,xlsx,xlsm,xlsb,csv,ods"
	allExtsCSV   = wordExtsCSV + "," + pptExtsCSV + "," + excelExtsCSV
)

func wordExts() []string  { return extList(wordExtsCSV) }
func pptExts() []string   { return extList(pptExtsCSV) }
func excelExts() []string { return extList(excelExtsCSV) }
func allExts() []string   { return extList(allExtsCSV) }

// ---------------------------------------------------------------- 偵測

// 開啟器類型。Chooser 代表「把選擇權交回作業系統的原生對話框」，
// 這種選項沒有固定執行檔，也不需要我們自己枚舉有哪些程式。
const (
	OpenerKindDefault = "default"
	OpenerKindApp     = "app"
	OpenerKindBrowser = "browser"
	OpenerKindChooser = "chooser"
)

// systemChooserID 是原生「開啟方式」對話框選項的固定 ID。
const systemChooserID = "system-chooser"

func detectOfficeOpeners(ext string) []OfficeOpener {
	out := []OfficeOpener{defaultOpener(ext)}

	// 系統原生「開啟方式」清單：比自己掃註冊表更準（含 UWP／Store 應用），
	// 而且使用者可以在那裡勾「始終使用」直接把預設關聯設定好。
	if chooser, ok := systemChooser(); ok {
		out = append(out, chooser)
	}

	apps := detectInstalledApps()
	// 桌面程式排在瀏覽器前面：瀏覽器只有在裝了對應擴充時才真的能開，
	// 排前面當預設值容易讓使用者以為已經開好了（其實是下載）。
	sort.SliceStable(apps, func(i, j int) bool {
		ri, rj := kindRank(apps[i].Kind), kindRank(apps[j].Kind)
		if ri != rj {
			return ri < rj
		}
		return apps[i].Name < apps[j].Name
	})
	for _, app := range apps {
		if !app.supports(ext) {
			continue
		}
		out = append(out, app)
	}
	return out
}

// kindRank 決定清單排序：桌面程式 → 瀏覽器 → 系統預設。
func kindRank(kind string) int {
	switch kind {
	case OpenerKindApp:
		return 0
	case OpenerKindBrowser:
		return 1
	default:
		return 2
	}
}

// defaultOpener 建立「系統預設程式」選項。
// 若這台電腦其實沒有為該副檔名指定預設程式，會附上提示，讓使用者知道
// 選它可能會跳出 Windows 的「挑選應用程式」視窗。
func defaultOpener(ext string) OfficeOpener {
	name, resolved := defaultAssociation(ext)
	o := OfficeOpener{ID: OpenerKindDefault, Kind: OpenerKindDefault, Name: "系統預設程式"}
	if resolved && name != "" {
		o.Name = "系統預設程式（" + name + "）"
		return o
	}
	if !resolved {
		o.Hint = "這台電腦尚未指定這類檔案的預設程式，選它可能跳出 Windows 的「挑選應用程式」視窗"
	}
	return o
}

// ---------------------------------------------------------------- 啟動

func launchOpener(o OfficeOpener, abs string) error {
	if o.exe == "" {
		return ErrOpenerUnavailable
	}

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		if o.Kind == OpenerKindBrowser {
			cmd = exec.Command(o.exe, append(o.args, fileURL(abs))...)
		} else {
			cmd = exec.Command(o.exe, append(o.args, abs)...)
		}
	case "darwin":
		cmd = exec.Command(o.exe, append(o.args, abs)...)
	default:
		cmd = exec.Command(o.exe, append(o.args, abs)...)
	}
	return startDetached(cmd)
}

// startDetached 啟動程式但不等它結束（GUI 程式會一直執行）。
// 仍然要 Wait 一次，避免在 Linux 上留下 zombie。
func startDetached(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("無法啟動 %s：%w", filepath.Base(cmd.Path), err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// fileURL 把絕對路徑轉成 file:// 網址（瀏覽器只認網址，不認裸路徑）。
func fileURL(abs string) string {
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		// Windows：D:\a\b.pptx → /D:/a/b.pptx
		p = "/" + p
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return "file://" + strings.Join(segs, "/")
}

// ---------------------------------------------------------------- 平台工具

// 註冊表查詢：用 `reg.exe` 而非額外依賴，跨平台編譯也不會出問題（只在 Windows 呼叫）。
var regColumns = regexp.MustCompile(`^ {4}(\S+) {4}(REG_[A-Z_]+) {4}(.*)$`)

func regQuery(key, valueName string) string {
	args := []string{"query", key}
	if valueName == "" {
		args = append(args, "/ve")
	} else {
		args = append(args, "/v", valueName)
	}
	cmd := exec.Command("reg.exe", args...)
	cmd.SysProcAttr = consoleNoWindowAttr()
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return parseRegOutput(string(out), valueName)
}

func parseRegOutput(out, valueName string) string {
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		m := regColumns.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name := m[1]
		if name == "(Default)" {
			name = ""
		}
		if valueName != "" && !strings.EqualFold(name, valueName) {
			continue
		}
		value := strings.TrimSpace(m[3])
		// reg.exe 對「沒有設定」的預設值會印出提示字串，而且是「在地化」的
		//（英文是 (value not set)，繁中是 (數值未設定)）。
		// 真正的 ProgId 不會長成括號包起來的句子，所以一律視為空。
		if strings.HasPrefix(value, "(") && strings.HasSuffix(value, ")") {
			return ""
		}
		return value
	}
	return ""
}

// friendlyProgIDName 把 ProgId 轉成使用者看得懂的程式名稱。
// 只認得常見的幾種；其餘回空字串（UI 就只顯示「系統預設程式」）。
func friendlyProgIDName(progID string) string {
	p := strings.ToLower(strings.TrimSpace(progID))
	switch {
	case p == "":
		return ""
	case strings.Contains(p, "word"):
		return "Microsoft Word"
	case strings.Contains(p, "powerpoint"):
		return "Microsoft PowerPoint"
	case strings.Contains(p, "excel"):
		return "Microsoft Excel"
	case strings.Contains(p, "kwps"), strings.Contains(p, "kwpp"), strings.Contains(p, "kwet"),
		strings.Contains(p, "wps"), strings.Contains(p, "kingsoft"):
		return "WPS Office"
	case strings.Contains(p, "libreoffice"):
		return "LibreOffice"
	case strings.Contains(p, "onlyoffice"), strings.Contains(p, "asceditors"),
		strings.HasPrefix(p, "asc."):
		// ONLYOFFICE Desktop Editors 註冊的 ProgId 是
		// ASC.Show.12 / ASC.Document.12 / ASC.Sheet.12
		return "ONLYOFFICE"
	case strings.Contains(p, "chrome"):
		return "Google Chrome"
	case strings.Contains(p, "edge"):
		return "Microsoft Edge"
	case strings.Contains(p, "brave"):
		return "Brave"
	case strings.Contains(p, "firefox"):
		return "Firefox"
	}
	return ""
}

// firstExisting 回傳第一個存在的檔案路徑（可含萬用字元），找不到回空字串。
func firstExisting(candidates ...string) string {
	for _, c := range candidates {
		if strings.ContainsAny(c, "*?") {
			matches, err := filepath.Glob(c)
			if err != nil || len(matches) == 0 {
				continue
			}
			sort.Strings(matches)
			return matches[len(matches)-1] // 版本號最大的排最後
		}
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
