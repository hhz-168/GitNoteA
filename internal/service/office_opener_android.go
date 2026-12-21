//go:build android

package service

import (
	"fmt"
	"syscall"
)

// Android：App 沙箱裡沒有「桌面程式」可以叫——沒有 xdg-open、沒有 gio、沒有檔案關聯，
// 也不能 spawn 子行程。所以這裡一律回「不支援」。
//
// 為什麼要獨立一個檔案：GOOS=android 同時滿足 `linux` build tag，若不特別排除，
// Android 會編到 linux 的實作，`OpenLocalFile` 就會去執行 xdg-open 並回一個
// 使用者看不懂的錯誤（實測：`無法啟動 xdg-open：executable file not found`）。
//
// 真正的行動端開檔要走系統 Intent（交給 WPS／Office App），屬於
// docs/plan-03-tauri-mobile.md 的 M4；在那之前前端不應把使用者帶到這個流程。

// errOpenerMobile 是行動端專用的訊息：比通用的「找不到程式」更能說明原因。
var errOpenerMobile = fmt.Errorf("%w：行動端沒有可呼叫的桌面程式", ErrOpenerUnavailable)

// consoleNoWindowAttr：Android 不會真的啟動程式，這裡只是共用程式的型別需求。
func consoleNoWindowAttr() *syscall.SysProcAttr { return nil }

// openWithSystemDefault：本平台不支援。
func openWithSystemDefault(_ string) error { return errOpenerMobile }

// defaultAssociation：行動端沒有「檔案關聯」概念（回 resolved 讓 UI 不必顯示 Windows 專用提示）。
func defaultAssociation(_ string) (string, bool) { return "", true }

// systemChooser：本平台不支援。
func systemChooser() (OfficeOpener, bool) { return OfficeOpener{}, false }

// openWithChooser：本平台不支援。
func openWithChooser(_ string) error { return errOpenerMobile }

// detectInstalledApps：行動端不偵測程式（系統 App 的清單拿不到，也不該拿）。
func detectInstalledApps() []OfficeOpener { return nil }
