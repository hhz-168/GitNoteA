package service

import (
	"testing"
)

// 真實的 `gio mime` 輸出（GNOME 桌面，安裝了 LibreOffice 與 ONLYOFFICE）。
const gioMimeSample = "Default application for “application/vnd.openxmlformats-officedocument.presentationml.presentation”:\n" +
	"\tlibreoffice-impress.desktop\n" +
	"Registered applications:\n" +
	"\tlibreoffice-impress.desktop\n" +
	"\tonlyoffice-desktopeditors.desktop\n" +
	"Recommended applications:\n" +
	"\tlibreoffice-impress.desktop\n"

func TestParseGioMime(t *testing.T) {
	info := parseGioMime(gioMimeSample)

	if info.Default != "libreoffice-impress.desktop" {
		t.Fatalf("default = %q", info.Default)
	}
	if len(info.Registered) != 2 {
		t.Fatalf("registered = %v", info.Registered)
	}
	// Registered 與 Recommended 重複的項目只能出現一次。
	if info.Registered[0] != "libreoffice-impress.desktop" ||
		info.Registered[1] != "onlyoffice-desktopeditors.desktop" {
		t.Fatalf("registered = %v", info.Registered)
	}
}

// 只有預設、沒有 Registered 區段時也要拿得到預設。
func TestParseGioMimeDefaultOnly(t *testing.T) {
	out := "Default application for \"text/csv\":\n\tlibreoffice-calc.desktop\n"
	info := parseGioMime(out)
	if info.Default != "libreoffice-calc.desktop" {
		t.Fatalf("default = %q", info.Default)
	}
}

// 完全沒有關聯（gio 回空輸出）時必須是空結果，呼叫端才知道要退回 PATH 探測。
func TestParseGioMimeEmpty(t *testing.T) {
	for _, out := range []string{
		"",
		"Default application for \"application/pdf\":\n\t(none)\n",
		"No applications registered for this mime type.\n",
	} {
		if info := parseGioMime(out); !info.empty() {
			t.Fatalf("input %q should parse to empty, got %+v", out, info)
		}
	}
}

func TestParseDesktopEntryName(t *testing.T) {
	content := `[Desktop Entry]
Type=Application
Name=LibreOffice Impress
Name[zh_TW]=LibreOffice 簡報
Exec=/usr/bin/libreoffice --impress %U
X-GNOME-FullName=LibreOffice Impress

[Desktop Action new-window]
Name=New Window
Exec=/usr/bin/libreoffice --impress --new-window
`
	entry := parseDesktopEntry(content)
	if entry.Name != "LibreOffice Impress" {
		t.Fatalf("name = %q (本地化鍵 Name[zh_TW] 不該被採用)", entry.Name)
	}
	if entry.Exec != "/usr/bin/libreoffice --impress %U" {
		t.Fatalf("exec = %q", entry.Exec)
	}
}

// [Desktop Action …] 區段不能覆蓋主程式的 Exec（否則會用錯指令）。
func TestParseDesktopEntryIgnoresActionSections(t *testing.T) {
	content := `[Desktop Entry]
Name=App
Exec=/usr/bin/app %U
[Desktop Action other]
Name=Other
Exec=/usr/bin/other %U
`
	if got := parseDesktopEntry(content).Exec; got != "/usr/bin/app %U" {
		t.Fatalf("exec = %q", got)
	}
}

func TestParseExecCommand(t *testing.T) {
	cases := map[string]string{
		"/usr/bin/libreoffice --impress %U":                       "/usr/bin/libreoffice",
		"/opt/onlyoffice/DesktopEditors %f":                       "/opt/onlyoffice/DesktopEditors",
		"env BAMF_DESKTOP_FILE_HINT=/x.desktop /usr/bin/gedit %U": "/usr/bin/gedit",
		`"/opt/My App/bin/app" %F`:                                "/opt/My App/bin/app",
		"":                                                        "",
		"%U":                                                      "",
	}
	for input, want := range cases {
		if got := parseExecCommand(input); got != want {
			t.Fatalf("parseExecCommand(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestMimeForExt(t *testing.T) {
	cases := map[string]string{
		"pptx": ".PPTX",
		"docx": "docx",
		"xlsx": "XLSX",
		"csv":  "csv",
		"txt":  "txt",
		"":     "",
	}
	for ext := range cases {
		if got := mimeForExt(ext); got == "" && ext != "txt" && ext != "" {
			t.Fatalf("mimeForExt(%q) 不該是空的", ext)
		}
	}
	if mimeForExt("pptx") != "application/vnd.openxmlformats-officedocument.presentationml.presentation" {
		t.Fatalf("pptx mime = %q", mimeForExt("pptx"))
	}
	if mimeForExt("txt") != "" {
		t.Fatalf("未支援的副檔名應回空字串，got %q", mimeForExt("txt"))
	}
}

func TestDesktopAppName(t *testing.T) {
	cases := map[string]string{
		"libreoffice-impress.desktop":       "libreoffice-impress",
		"onlyoffice-desktopeditors.desktop": "onlyoffice-desktopeditors",
		"/usr/share/applications/x.desktop": "x",
	}
	for input, want := range cases {
		if got := desktopAppName(input); got != want {
			t.Fatalf("desktopAppName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestDesktopAppKind(t *testing.T) {
	for _, id := range []string{"google-chrome.desktop", "chromium-browser.desktop", "firefox.desktop", "microsoft-edge.desktop"} {
		if got := desktopAppKind(id); got != OpenerKindBrowser {
			t.Fatalf("%s 應判定為瀏覽器，got %q", id, got)
		}
	}
	for _, id := range []string{"libreoffice-impress.desktop", "onlyoffice-desktopeditors.desktop", "wps-office-wpp.desktop"} {
		if got := desktopAppKind(id); got != OpenerKindApp {
			t.Fatalf("%s 應判定為桌面程式，got %q", id, got)
		}
	}
}
