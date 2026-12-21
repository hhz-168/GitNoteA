//go:build linux && !android

package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// consoleNoWindowAttr：Linux 沒有主控台視窗問題。
func consoleNoWindowAttr() *syscall.SysProcAttr { return nil }

// openWithSystemDefault 交給 xdg-open 依 MIME 關聯開啟。
func openWithSystemDefault(abs string) error {
	return startDetached(exec.Command("xdg-open", abs))
}

// defaultAssociation 用 `gio mime` 問出這個格式目前的預設程式。
//
// 這是桌面環境真正的答案（它讀的就是 GConf／dconf 裡的 association），
// 比在 PATH 裡猜我們的清單還準。gio 不在時退回「視為已設定」——
// 反正 xdg-open 自己會處理。
func defaultAssociation(ext string) (string, bool) {
	info := queryGioMime(mimeForExt(ext))
	if info.Default == "" {
		return "", true
	}
	return desktopDisplayName(info.Default), true
}

// systemChooser：Linux 沒有跨桌面環境的原生「開啟方式」對話框。
// （GNOME 有，但得靠 portal／D-Bus，且 KDE／XFCE 行為不同，做不出一致的體驗。）
func systemChooser() (OfficeOpener, bool) { return OfficeOpener{}, false }

// openWithChooser：本平台不支援。
func openWithChooser(_ string) error { return ErrOpenerUnavailable }

// detectInstalledApps 用 `gio mime` 列出桌面環境實際註冊的處理程式。
//
// 為什麼不掃 PATH：`/usr/bin/libreoffice` 存在不代表它註冊了 pptx，
// 而且 Flatpak／Snap 版根本不在 PATH 上（它們的 Exec 是 `flatpak run …`）。
// 問 gio 可以一次拿到「真的可以開這個格式」的清單，含 Flatpak／Snap。
func detectInstalledApps() []OfficeOpener {
	extsByApp := map[string][]string{}
	mimeCache := map[string]gioMimeInfo{}

	for ext, mime := range officeMimeTypes {
		info, ok := mimeCache[mime]
		if !ok {
			info = queryGioMime(mime)
			mimeCache[mime] = info
		}
		if info.empty() {
			continue
		}
		// 預設程式也會出現在 Registered 裡，但某些版本只列在其中一邊，兩邊都收。
		for _, id := range append(append([]string{}, info.Registered...), info.Default) {
			if id == "" {
				continue
			}
			extsByApp[id] = appendUnique(extsByApp[id], ext)
		}
	}

	out := make([]OfficeOpener, 0, len(extsByApp))
	for _, id := range sortedKeys(extsByApp) {
		name, exe, args := desktopLauncher(id)
		if exe == "" {
			continue
		}
		exts := extsByApp[id]
		sort.Strings(exts)
		out = append(out, OfficeOpener{
			ID:         desktopAppName(id),
			Name:       name,
			Kind:       desktopAppKind(id),
			Extensions: exts,
			exe:        exe,
			args:       args,
		})
	}

	// gio 不存在、或桌面環境完全沒有註冊任何 Office 格式時，
	// 退回「PATH 上有什麼就用什麼」，至少不會給出空清單。
	if len(out) == 0 {
		return pathOpeners()
	}
	return out
}

// queryGioMime 呼叫 `gio mime <mime>` 並解析；任何失敗都回空結果。
func queryGioMime(mime string) gioMimeInfo {
	if mime == "" {
		return gioMimeInfo{}
	}
	out, err := exec.Command("gio", "mime", mime).Output()
	if err != nil {
		return gioMimeInfo{}
	}
	return parseGioMime(string(out))
}

// desktopLauncher 決定「用什麼指令啟動某個 desktop 程式」。
//
// 優先用 `gio launch <desktop 檔路徑>`：它會自己處理 Exec 裡的
// %U／%F 欄位碼、`env VAR=…` 前綴、以及 Flatpak 的 `flatpak run …` 包裝。
// 自己解析 Exec 只在 gio 缺席時當退路——Flatpak 的情況下那個退路是錯的，
// 所以順序不能顛倒。
func desktopLauncher(desktopID string) (name, exe string, args []string) {
	path := desktopFileLookup(desktopID)

	var entry desktopEntry
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			entry = parseDesktopEntry(string(data))
		}
	}

	name = entry.Name
	if name == "" {
		name = desktopAppName(desktopID)
	}

	if gioPath, err := exec.LookPath("gio"); err == nil && path != "" {
		return name, gioPath, []string{"launch", path}
	}
	if cmd := parseExecCommand(entry.Exec); cmd != "" {
		return name, cmd, nil
	}
	return name, "", nil
}

// desktopDisplayName 取得 desktop id 的可讀名稱（讀不到就退回檔名）。
func desktopDisplayName(desktopID string) string {
	if path := desktopFileLookup(desktopID); path != "" {
		if data, err := os.ReadFile(path); err == nil {
			if name := parseDesktopEntry(string(data)).Name; name != "" {
				return name
			}
		}
	}
	return desktopAppName(desktopID)
}

// desktopFileLookup 依 XDG 規則找出 .desktop 檔的實際路徑。
func desktopFileLookup(desktopID string) string {
	if desktopID == "" {
		return ""
	}
	// gio 有些版本直接回絕對路徑。
	if strings.ContainsRune(desktopID, filepath.Separator) {
		if info, err := os.Stat(desktopID); err == nil && !info.IsDir() {
			return desktopID
		}
		return ""
	}
	for _, dir := range desktopSearchDirs() {
		p := filepath.Join(dir, desktopID)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// desktopSearchDirs 回傳 .desktop 檔的搜尋目錄（依 XDG Base Directory 規格，
// 再加上 Flatpak／Snap 匯出的目錄）。
func desktopSearchDirs() []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs,
			filepath.Join(home, ".local/share/applications"),
			filepath.Join(home, ".local/share/flatpak/exports/share/applications"),
		)
	}
	for _, root := range filepath.SplitList(os.Getenv("XDG_DATA_DIRS")) {
		if root == "" {
			continue
		}
		dirs = append(dirs, filepath.Join(root, "applications"))
	}
	return append(dirs,
		"/usr/local/share/applications",
		"/usr/share/applications",
		"/var/lib/flatpak/exports/share/applications",
		"/var/lib/snapd/desktop/applications",
	)
}

// pathOpeners 是 gio 不可用時的最後退路：PATH 上有什麼就用什麼。
func pathOpeners() []OfficeOpener {
	candidates := []struct {
		id   string
		name string
		kind string
		bins []string
	}{
		{"libreoffice", "LibreOffice", OpenerKindApp, []string{"soffice", "libreoffice"}},
		{"onlyoffice", "ONLYOFFICE", OpenerKindApp, []string{"onlyoffice-desktopeditors", "desktopeditors"}},
		{"wps", "WPS Office", OpenerKindApp, []string{"wps"}},
		{"chrome", "Google Chrome", OpenerKindBrowser, []string{"google-chrome", "google-chrome-stable"}},
		{"chromium", "Chromium", OpenerKindBrowser, []string{"chromium", "chromium-browser"}},
		{"edge", "Microsoft Edge", OpenerKindBrowser, []string{"microsoft-edge", "microsoft-edge-stable"}},
	}

	out := make([]OfficeOpener, 0, len(candidates))
	for _, c := range candidates {
		for _, name := range c.bins {
			if p, err := exec.LookPath(name); err == nil {
				out = append(out, OfficeOpener{
					ID: c.id, Name: c.name, Kind: c.kind, Extensions: allExts(), exe: p,
				})
				break
			}
		}
	}
	return out
}

// sortedKeys 回傳排序後的 map key，讓清單順序穩定（map 迭代順序是隨機的）。
func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
