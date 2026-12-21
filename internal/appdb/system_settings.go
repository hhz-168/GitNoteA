package appdb

import (
	"database/sql"
	"errors"
	"strings"
)

// 系統設定鍵（存於 system_settings；優先於 yaml，供 Docker 唯讀掛載時熱更新）。
const (
	SettingAdminUsername     = "admin_username"
	SettingAdminPasswordHash = "admin_password_hash"
	SettingPublicBaseURL     = "public_base_url"
	// SettingLocalVaultPath 記錄桌面單機模式使用者選定的本機筆記庫路徑。
	// 只在 `--data-dir`（桌面／嵌入模式）下生效，且 `--vault` 旗標優先。
	SettingLocalVaultPath = "local_vault_path"
	// SettingLocalNotebook 記錄使用者選擇先把筆記存在本機、尚未連結 Git（"1"）。
	SettingLocalNotebook = "local_notebook"
	// SettingServiceURL 記錄使用者指定的 git-note service（web 版）網址。
	// 只在桌面單機模式使用；設定後才啟用 service OAuth 與分享入口。
	SettingServiceURL = "service_url"
	// SettingServiceEnabled 記錄 git-note service 是否啟用（"1" / "0"）。
	SettingServiceEnabled = "service_enabled"
	// SettingDesktopServiceURL 記錄桌面／行動端目前選用的自建授權服務網址；
	// 未設定（或設回預設）時一律使用官方預設授權服務。舊版 SettingServiceURL 不再沿用。
	SettingDesktopServiceURL = "desktop_service_url"
	// SettingServicePairDevice 記錄一鍵 OAuth 配對時 service 簽發的裝置憑證（加密 JSON）。
	// 本機沒有 client secret，Token 到期時以此向 service 換取新的 Access Token。
	SettingServicePairDevice = "service_pair_device"
	// SettingImportMaxMB 記錄 web 部署匯入外部筆記（.nsx／.enex）單檔上限（MB）；桌面單機版不限制。
	SettingImportMaxMB = "import_max_mb"
	// SettingNoteServiceEnabled 記錄 web 部署是否開啟筆記服務（"1" / "0"）；
	// 關閉後此站僅提供授權服務，不開放非管理員登入，既有筆記資料保留。
	SettingNoteServiceEnabled = "note_service_enabled"
)

// GetSystemSetting 讀取單一系統設定；不存在時回傳 ErrNotFound。
func (d *DB) GetSystemSetting(key string) (string, error) {
	if d == nil || d.sql == nil {
		return "", errors.New("app database unavailable")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", ErrNotFound
	}
	var value string
	err := d.sql.QueryRow(`SELECT value FROM system_settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return value, nil
}

// SetSystemSetting 寫入／覆寫系統設定。
func (d *DB) SetSystemSetting(key, value string) error {
	if d == nil || d.sql == nil {
		return errors.New("app database unavailable")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("setting key required")
	}
	_, err := d.sql.Exec(`
INSERT INTO system_settings (key, value, updated_at)
VALUES (?, ?, datetime('now'))
ON CONFLICT(key) DO UPDATE SET
	value = excluded.value,
	updated_at = excluded.updated_at
`, key, value)
	return err
}

// DeleteSystemSetting 刪除設定鍵（若存在）。
func (d *DB) DeleteSystemSetting(key string) error {
	if d == nil || d.sql == nil {
		return errors.New("app database unavailable")
	}
	_, err := d.sql.Exec(`DELETE FROM system_settings WHERE key = ?`, strings.TrimSpace(key))
	return err
}
