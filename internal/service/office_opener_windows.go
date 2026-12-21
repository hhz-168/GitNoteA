//go:build windows

package service

import (
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// consoleNoWindowAttr 讓「主控台」輔助程序（reg.exe）不要閃出黑色視窗。
// 不能用 HideWindow：那會傳遞 SW_HIDE 給 GUI 程式，某些 App 會因此開在工具列外。
// CREATE_NO_WINDOW 只影響主控台程式，對 GUI 程式無作用。
func consoleNoWindowAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: 0x0800_0000}
}

// openWithSystemDefault 交給 ShellExecute 的 "open" 動詞，
// 由 Windows 依 HKCU\...\FileExts\\.xlsx\UserChoice（或 Classes 的 ProgId）決定用哪個程式。
//
// 用 rundll32 的 FileProtocolHandler 而非 `cmd /c start`：不必處理引號，
// 路徑含空白、中文或 & 都不會出錯。rundll32 本身是 GUI 子系統，
// 所以這裡也刻意不設建立旗標，避免波及它帶起來的目標程式。
func openWithSystemDefault(abs string) error {
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", abs)
	return startDetached(cmd)
}

// defaultAssociation 回報使用者層級的預設關聯程式名稱，以及是否真的存在關聯。
//
// 只看「使用者實際會生效」的位置：UserChoice 與 HKCU\Software\Classes。
// 不能只看 HKLM\Software\Classes 的 ProgId——那只是安裝程式註冊的「可用」關聯，
// Windows 11 沒有 UserChoice 時會直接跳「挑選應用程式」視窗，等於沒有預設程式。
func defaultAssociation(ext string) (string, bool) {
	if ext == "" {
		return "", false
	}
	if progID := regQuery(userChoiceKey(ext), "ProgId"); progID != "" {
		return friendlyProgIDName(progID), true
	}
	if progID := regQuery(`HKCU\SOFTWARE\Classes\.`+ext, ""); progID != "" {
		return friendlyProgIDName(progID), true
	}
	return "", false
}

// userChoiceKey 是 Windows 儲存「使用者自訂預設程式」的位置。
func userChoiceKey(ext string) string {
	return `HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\.` +
		ext + `\UserChoice`
}

// systemChooser 回傳 Windows 原生的「開啟方式」對話框選項。
//
// 這是「借系統的力」：Shell 會列出所有註冊為可開啟此副檔名的處理程式
// （含 Store／UWP 應用，這是掃註冊表看不到的），而且對話框上有
// 「始終使用此應用程式」——使用者勾一次就把 UserChoice 設好，
// 之後連雙擊檔案都能用同一個程式開啟。
func systemChooser() (OfficeOpener, bool) {
	return OfficeOpener{
		ID:   systemChooserID,
		Name: "Windows 開啟方式…",
		Kind: OpenerKindChooser,
		Hint: "由 Windows 列出所有可開啟這個檔案的程式；勾選「始終使用此應用程式」可一併設定預設關聯",
	}, true
}

// openWithChooser 叫出 Shell 的「開啟方式」對話框（OpenAs_RunDLL）。
// 它不會自己開檔，只負責讓使用者選；選完由 Shell 啟動該程式。
func openWithChooser(abs string) error {
	cmd := exec.Command("rundll32.exe", "shell32.dll,OpenAs_RunDLL", abs)
	return startDetached(cmd)
}

// detectInstalledApps 偵測本機已安裝、且可用來開 Office 檔案的程式。
// 依序用「登錄檔 App Paths」與「常見安裝路徑」尋找，兩者都找不到就不列入。
func detectInstalledApps() []OfficeOpener {
	var out []OfficeOpener

	// Microsoft Office：Office 2016+ 多半安裝在非預設路徑，優先用 App Paths。
	if exe := firstExisting(
		appPathExe("WINWORD.EXE"),
		`C:\Program Files\Microsoft Office\root\Office16\WINWORD.EXE`,
		`C:\Program Files (x86)\Microsoft Office\root\Office16\WINWORD.EXE`,
	); exe != "" {
		out = append(out, OfficeOpener{
			ID: "word", Name: "Microsoft Word", Kind: "app", Extensions: wordExts(), exe: exe,
		})
	}
	if exe := firstExisting(
		appPathExe("POWERPNT.EXE"),
		`C:\Program Files\Microsoft Office\root\Office16\POWERPNT.EXE`,
		`C:\Program Files (x86)\Microsoft Office\root\Office16\POWERPNT.EXE`,
	); exe != "" {
		out = append(out, OfficeOpener{
			ID: "powerpoint", Name: "Microsoft PowerPoint", Kind: "app", Extensions: pptExts(), exe: exe,
		})
	}
	if exe := firstExisting(
		appPathExe("EXCEL.EXE"),
		`C:\Program Files\Microsoft Office\root\Office16\EXCEL.EXE`,
		`C:\Program Files (x86)\Microsoft Office\root\Office16\EXCEL.EXE`,
	); exe != "" {
		out = append(out, OfficeOpener{
			ID: "excel", Name: "Microsoft Excel", Kind: "app", Extensions: excelExts(), exe: exe,
		})
	}

	// WPS Office（免費、中文環境常見）：三個模組各自負責一類檔案。
	localAppData := envOr("LOCALAPPDATA", "")
	programFiles := envOr("ProgramFiles", `C:\Program Files`)
	programFilesX86 := envOr("ProgramFiles(x86)", `C:\Program Files (x86)`)
	wpsRoots := []string{
		filepath.Join(localAppData, "Kingsoft", "WPS Office", "*", "office6"),
		filepath.Join(programFiles, "Kingsoft", "WPS Office", "*", "office6"),
		filepath.Join(programFilesX86, "Kingsoft", "WPS Office", "*", "office6"),
		filepath.Join(programFilesX86, "Kingsoft", "WPS Office", "office6"),
		filepath.Join(localAppData, "Kingsoft", "WPS Office", "office6"),
	}
	if exe := firstExisting(joinEach(wpsRoots, "wps.exe")...); exe != "" {
		out = append(out, OfficeOpener{
			ID: "wps-writer", Name: "WPS 文字", Kind: "app", Extensions: wordExts(), exe: exe,
		})
	}
	if exe := firstExisting(joinEach(wpsRoots, "wpp.exe")...); exe != "" {
		out = append(out, OfficeOpener{
			ID: "wps-presentation", Name: "WPS 簡報", Kind: "app", Extensions: pptExts(), exe: exe,
		})
	}
	if exe := firstExisting(joinEach(wpsRoots, "et.exe")...); exe != "" {
		out = append(out, OfficeOpener{
			ID: "wps-spreadsheets", Name: "WPS 試算表", Kind: "app", Extensions: excelExts(), exe: exe,
		})
	}

	// LibreOffice：一個 soffice 通吃所有格式。
	if exe := firstExisting(
		`C:\Program Files\LibreOffice\program\soffice.exe`,
		`C:\Program Files (x86)\LibreOffice\program\soffice.exe`,
	); exe != "" {
		out = append(out, OfficeOpener{
			ID: "libreoffice", Name: "LibreOffice", Kind: "app", Extensions: allExts(), exe: exe,
		})
	}

	// ONLYOFFICE Desktop Editors（免費桌面版，可完整編輯 docx／xlsx／pptx）。
	// 它與 ONLYOFFICE Document Server 無關：單機程式、不需 Docker、不需 JWT。
	if exe := firstExisting(
		`C:\Program Files\ONLYOFFICE\DesktopEditors\DesktopEditors.exe`,
		`C:\Program Files (x86)\ONLYOFFICE\DesktopEditors\DesktopEditors.exe`,
		filepath.Join(localAppData, `Programs\ONLYOFFICE\DesktopEditors\DesktopEditors.exe`),
		filepath.Join(localAppData, `ONLYOFFICE\DesktopEditors\DesktopEditors.exe`),
	); exe != "" {
		out = append(out, OfficeOpener{
			ID: "onlyoffice-desktop", Name: "ONLYOFFICE", Kind: "app", Extensions: allExts(), exe: exe,
		})
	}

	// 瀏覽器：若使用者裝了 Google 的「Office 編輯功能」擴充，開檔就能直接編輯。
	if exe := firstExisting(
		appPathExe("chrome.exe"),
		filepath.Join(localAppData, `Google\Chrome\Application\chrome.exe`),
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
	); exe != "" {
		out = append(out, OfficeOpener{
			ID: "chrome", Name: "Google Chrome", Kind: "browser", Extensions: allExts(), exe: exe,
		})
	}
	if exe := firstExisting(
		appPathExe("msedge.exe"),
		filepath.Join(programFilesX86, `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(programFiles, `Microsoft\Edge\Application\msedge.exe`),
	); exe != "" {
		out = append(out, OfficeOpener{
			ID: "edge", Name: "Microsoft Edge", Kind: "browser", Extensions: allExts(), exe: exe,
		})
	}

	return out
}

// appPathExe 從登錄檔 App Paths 取得執行檔的完整路徑（HKLM 優先，其次 HKCU）。
func appPathExe(name string) string {
	const suffix = `\Microsoft\Windows\CurrentVersion\App Paths\`
	for _, root := range []string{`HKLM\SOFTWARE`, `HKCU\SOFTWARE`, `HKLM\SOFTWARE\WOW6432Node`} {
		if v := regQuery(root+suffix+name, ""); v != "" {
			// 登錄檔偶爾會有多餘引號。
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// joinEach 把 roots 裡的每個目錄與 name 併成候選路徑。
func joinEach(roots []string, name string) []string {
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		out = append(out, filepath.Join(r, name))
	}
	return out
}
