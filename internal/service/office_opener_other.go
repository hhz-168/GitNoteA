//go:build !windows && !darwin && !linux

package service

import "syscall"

// consoleNoWindowAttr：其他平台不特別處理。
func consoleNoWindowAttr() *syscall.SysProcAttr { return nil }

// openWithSystemDefault：本平台不支援。
func openWithSystemDefault(_ string) error { return ErrOpenerUnavailable }

// defaultAssociation：本平台不支援。
func defaultAssociation(_ string) (string, bool) { return "", false }

// systemChooser：本平台不支援。
func systemChooser() (OfficeOpener, bool) { return OfficeOpener{}, false }

// openWithChooser：本平台不支援。
func openWithChooser(_ string) error { return ErrOpenerUnavailable }

// detectInstalledApps：本平台沒有實作程式偵測。
func detectInstalledApps() []OfficeOpener { return nil }
