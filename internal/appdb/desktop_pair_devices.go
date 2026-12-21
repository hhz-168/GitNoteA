package appdb

import (
	"database/sql"
	"errors"
	"time"
)

// UpsertDesktopPairDevice 保存（或更新）一組 service 配對裝置憑證。
// 只存裝置憑證的 SHA-256 雜湊，資料庫外洩也無法還原憑證本身。
func (d *DB) UpsertDesktopPairDevice(tokenHash, userID string) error {
	if d == nil || d.sql == nil {
		return errors.New("app database unavailable")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.sql.Exec(`
INSERT INTO desktop_pair_devices (token_hash, user_id, created_at, last_used_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(token_hash) DO UPDATE SET user_id = excluded.user_id, last_used_at = excluded.last_used_at`,
		tokenHash, userID, now, now)
	return err
}

// DesktopPairDeviceUserID 以裝置憑證雜湊查出對應使用者，並更新最後使用時間。
func (d *DB) DesktopPairDeviceUserID(tokenHash string) (string, error) {
	if d == nil || d.sql == nil {
		return "", errors.New("app database unavailable")
	}
	var userID string
	err := d.sql.QueryRow(`SELECT user_id FROM desktop_pair_devices WHERE token_hash = ?`, tokenHash).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	_, _ = d.sql.Exec(`UPDATE desktop_pair_devices SET last_used_at = ? WHERE token_hash = ?`,
		time.Now().UTC().Format(time.RFC3339), tokenHash)
	return userID, nil
}
