//go:build darwin

package service

import (
	"os"
	"os/exec"
	"syscall"
)

// consoleNoWindowAttr：macOS 沒有主控台視窗問題。
func consoleNoWindowAttr() *syscall.SysProcAttr { return nil }

// openWithSystemDefault 交給 Launch Services 依副檔名的預設關聯開啟。
func openWithSystemDefault(abs string) error {
	return startDetached(exec.Command("open", abs))
}

// defaultAssociation：macOS 由 Launch Services 決定，無法便宜查詢。
func defaultAssociation(_ string) (string, bool) {
	// macOS 由 Launch Services 決定，無法便宜查詢；一律視為已設定。
	return "", true
}

// systemChooser：macOS 沒有等價的「開啟方式」CLI，改由前端列出偵測到的 App。
func systemChooser() (OfficeOpener, bool) { return OfficeOpener{}, false }

// openWithChooser：本平台不支援。
func openWithChooser(_ string) error { return ErrOpenerUnavailable }

// detectInstalledApps 掃描 /Applications 下的常見 Office 與瀏覽器。
// 一律透過 `open -a <app>` 啟動，因此不需要知道 .app 內部的執行檔路徑。
func detectInstalledApps() []OfficeOpener {
	candidates := []struct {
		id   string
		name string
		kind string
		app  string
		exts []string
	}{
		{"word", "Microsoft Word", "app", "/Applications/Microsoft Word.app", wordExts()},
		{"powerpoint", "Microsoft PowerPoint", "app", "/Applications/Microsoft PowerPoint.app", pptExts()},
		{"excel", "Microsoft Excel", "app", "/Applications/Microsoft Excel.app", excelExts()},
		{"libreoffice", "LibreOffice", "app", "/Applications/LibreOffice.app", allExts()},
		{"onlyoffice", "ONLYOFFICE", "app", "/Applications/ONLYOFFICE.app", allExts()},
		{"chrome", "Google Chrome", "browser", "/Applications/Google Chrome.app", allExts()},
		{"edge", "Microsoft Edge", "browser", "/Applications/Microsoft Edge.app", allExts()},
	}

	out := make([]OfficeOpener, 0, len(candidates))
	for _, c := range candidates {
		if info, err := os.Stat(c.app); err != nil || !info.IsDir() {
			continue
		}
		out = append(out, OfficeOpener{
			ID: c.id, Name: c.name, Kind: c.kind, Extensions: c.exts,
			exe: "/usr/bin/open", args: []string{"-a", c.app},
		})
	}
	return out
}
