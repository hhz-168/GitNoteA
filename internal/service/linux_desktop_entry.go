package service

import (
	"bufio"
	"path/filepath"
	"strings"
)

// 這個檔案只做「純字串解析」——不含任何 OS 相依的呼叫，
// 因此在 Windows／macOS 上也能被單元測試覆蓋（Linux 的偵測邏輯最容易寫錯，
// 但它偏偏最難在開發機上驗證）。

// officeMimeTypes 把 Office 副檔名對到 MIME type。
// 用處是問 `gio mime <mime>`「這個格式有哪些已註冊的程式」，
// 這比硬編一份程式清單準得多：使用者的桌面環境實際註冊了什麼，就列出什麼。
var officeMimeTypes = map[string]string{
	"doc":  "application/msword",
	"dot":  "application/msword",
	"docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"docm": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"dotx": "application/vnd.openxmlformats-officedocument.wordprocessingml.template",
	"dotm": "application/vnd.openxmlformats-officedocument.wordprocessingml.template",
	"rtf":  "application/rtf",

	"ppt":  "application/vnd.ms-powerpoint",
	"pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"pptm": "application/vnd.ms-powerpoint.presentation.macroEnabled.12",
	"pot":  "application/vnd.ms-powerpoint",
	"potx": "application/vnd.openxmlformats-officedocument.presentationml.template",
	"pps":  "application/vnd.ms-powerpoint",
	"ppsx": "application/vnd.openxmlformats-officedocument.presentationml.slideshow",

	"xls":  "application/vnd.ms-excel",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"xlsm": "application/vnd.ms-excel.sheet.macroEnabled.12",
	"xlsb": "application/vnd.ms-excel.sheet.binary.macroEnabled.12",
	"csv":  "text/csv",
	"ods":  "application/vnd.oasis.opendocument.spreadsheet",
}

// mimeForExt 回傳副檔名對應的 MIME type，不認識就回空字串。
func mimeForExt(ext string) string {
	return officeMimeTypes[normalizeExt(ext)]
}

// gioMimeInfo 是 `gio mime <mime>` 的解析結果。
type gioMimeInfo struct {
	Default    string   // 預設處理程式的 desktop id（例如 libreoffice-impress.desktop）
	Registered []string // 所有已註冊可開啟此格式的 desktop id
}

// empty 表示完全沒有解析到任何資訊（呼叫端應退回 PATH 探測）。
func (g gioMimeInfo) empty() bool {
	return g.Default == "" && len(g.Registered) == 0
}

// parseGioMime 解析 `gio mime <mime>` 的輸出。
//
// 輸出格式（不同版本只差在引號字元與縮排）：
//
//	Default application for “application/…presentation”:
//		libreoffice-impress.desktop
//	Registered applications:
//		libreoffice-impress.desktop
//		onlyoffice-desktopeditors.desktop
//	Recommended applications:
//		libreoffice-impress.desktop
func parseGioMime(out string) gioMimeInfo {
	var info gioMimeInfo
	section := ""

	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasSuffix(line, ":") {
			lower := strings.ToLower(line)
			switch {
			case strings.Contains(lower, "default application"):
				section = "default"
			case strings.Contains(lower, "registered applications"):
				section = "registered"
			case strings.Contains(lower, "recommended applications"):
				section = "recommended"
			default:
				section = ""
			}
			continue
		}
		if !strings.HasSuffix(line, ".desktop") {
			continue
		}
		switch section {
		case "default":
			info.Default = line
		case "registered", "recommended":
			info.Registered = appendUnique(info.Registered, line)
		}
	}
	return info
}

// desktopEntry 是 .desktop 檔裡我們需要的欄位。
type desktopEntry struct {
	Name string
	Exec string
}

// parseDesktopEntry 取 Name 與 Exec。
//
// 只認 `Name=` 與 `Exec=` 的英文鍵，刻意忽略 `Name[zh_TW]=` 這類本地化鍵：
// 清單是給後端排序／顯示用，取一個穩定的名字比取最道地的翻譯重要。
// `[Desktop Action …]` 之後的區段是右鍵選單動作，不是主程式，必須跳過。
func parseDesktopEntry(content string) desktopEntry {
	var entry desktopEntry
	inMainSection := true

	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			// 只有 [Desktop Entry] 是本體，其餘（例如 [Desktop Action new-window]）跳過。
			inMainSection = line == "[Desktop Entry]"
			continue
		}
		if !inMainSection {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "Name":
			if entry.Name == "" {
				entry.Name = strings.TrimSpace(value)
			}
		case "Exec":
			if entry.Exec == "" {
				entry.Exec = strings.TrimSpace(value)
			}
		}
	}
	return entry
}

// parseExecCommand 從 Exec 值取出真正的執行檔路徑。
//
// 常見形式：
//
//	/usr/bin/libreoffice --impress %U
//	env BAMF_DESKTOP_FILE_HINT=/x.desktop /usr/bin/gedit %U
//	/opt/app/bin/app %F
//
// 回傳第一個「看起來是程式」的 token（略過 env 與 VAR=value 前綴、略過 %U 這類欄位碼）。
func parseExecCommand(exec string) string {
	for _, tok := range splitExecTokens(exec) {
		if strings.HasPrefix(tok, "%") || strings.Contains(tok, "=") {
			continue
		}
		if tok == "env" {
			continue
		}
		return tok
	}
	return ""
}

// splitExecTokens 依空白切開 Exec，但保留引號內的空白。
func splitExecTokens(exec string) []string {
	var tokens []string
	var cur strings.Builder
	quote := rune(0)

	for _, r := range exec {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
				continue
			}
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			quote = r
		case r == ' ' || r == '\t':
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// desktopAppKind 判斷是瀏覽器還是桌面程式（只影響 UI 標籤與排序）。
func desktopAppKind(desktopID string) string {
	id := strings.ToLower(desktopID)
	for _, kw := range []string{"chrome", "chromium", "firefox", "edge", "brave", "opera", "vivaldi"} {
		if strings.Contains(id, kw) {
			return OpenerKindBrowser
		}
	}
	return OpenerKindApp
}

// desktopAppName 把 desktop id 轉成可讀名稱的退路：
// `libreoffice-impress.desktop` → `libreoffice-impress`。
// 只有在讀不到 .desktop 檔時才會用到。
func desktopAppName(desktopID string) string {
	return strings.TrimSuffix(filepath.Base(desktopID), ".desktop")
}

// appendUnique 只在不存在時附加，保留原本順序。
func appendUnique(list []string, v string) []string {
	for _, existing := range list {
		if existing == v {
			return list
		}
	}
	return append(list, v)
}
