package appdb

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// OAuthProviderSetting 為管理員設定的 OAuth Provider（client_secret 以 AES 加密存入）。
type OAuthProviderSetting struct {
	ID              string
	Type            string
	Name            string
	BaseURL         string
	InternalURL     string
	ClientID        string
	EncClientSecret string
	CAFile          string
	Scopes          string
	AllowAny        bool
	AllowUsers      []string
	Enabled         bool
	DeletedAt       string
	SortOrder       int
	CreatedAt       string
	UpdatedAt       string
}

func (d *DB) CountOAuthProviderSettings() (int, error) {
	if d == nil || d.sql == nil {
		return 0, fmt.Errorf("appdb unavailable")
	}
	var n int
	err := d.sql.QueryRow(`SELECT COUNT(1) FROM oauth_provider_settings WHERE deleted_at = ''`).Scan(&n)
	return n, err
}

func (d *DB) ListOAuthProviderSettings(includeDisabled bool) ([]OAuthProviderSetting, error) {
	if d == nil || d.sql == nil {
		return nil, fmt.Errorf("appdb unavailable")
	}
	query := `
SELECT id, type, name, base_url, internal_url, client_id, enc_client_secret, ca_file, scopes,
       allow_any, allow_users, enabled, deleted_at, sort_order, created_at, updated_at
FROM oauth_provider_settings
WHERE deleted_at = ''`
	if !includeDisabled {
		query += ` AND enabled = 1`
	}
	query += ` ORDER BY sort_order ASC, created_at ASC, id ASC`

	rows, err := d.sql.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []OAuthProviderSetting
	for rows.Next() {
		item, err := scanOAuthProviderSetting(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (d *DB) GetOAuthProviderSetting(id string) (OAuthProviderSetting, error) {
	if d == nil || d.sql == nil {
		return OAuthProviderSetting{}, fmt.Errorf("appdb unavailable")
	}
	row := d.sql.QueryRow(`
SELECT id, type, name, base_url, internal_url, client_id, enc_client_secret, ca_file, scopes,
       allow_any, allow_users, enabled, deleted_at, sort_order, created_at, updated_at
FROM oauth_provider_settings
WHERE id = ? AND deleted_at = ''`, strings.TrimSpace(id))
	item, err := scanOAuthProviderSetting(row)
	if err == sql.ErrNoRows {
		return OAuthProviderSetting{}, ErrNotFound
	}
	return item, err
}

func (d *DB) GetOAuthProviderSettingIncludingDeleted(id string) (OAuthProviderSetting, error) {
	if d == nil || d.sql == nil {
		return OAuthProviderSetting{}, fmt.Errorf("appdb unavailable")
	}
	row := d.sql.QueryRow(`
SELECT id, type, name, base_url, internal_url, client_id, enc_client_secret, ca_file, scopes,
       allow_any, allow_users, enabled, deleted_at, sort_order, created_at, updated_at
FROM oauth_provider_settings
WHERE id = ?`, strings.TrimSpace(id))
	item, err := scanOAuthProviderSetting(row)
	if err == sql.ErrNoRows {
		return OAuthProviderSetting{}, ErrNotFound
	}
	return item, err
}

func (d *DB) InsertOAuthProviderSetting(s OAuthProviderSetting) error {
	if d == nil || d.sql == nil {
		return fmt.Errorf("appdb unavailable")
	}
	usersJSON, err := marshalAllowUsers(s.AllowUsers)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if s.CreatedAt == "" {
		s.CreatedAt = now
	}
	if s.UpdatedAt == "" {
		s.UpdatedAt = now
	}
	_, err = d.sql.Exec(`
INSERT INTO oauth_provider_settings (
	id, type, name, base_url, internal_url, client_id, enc_client_secret, ca_file, scopes,
	allow_any, allow_users, enabled, deleted_at, sort_order, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?)`,
		s.ID, s.Type, s.Name, s.BaseURL, s.InternalURL, s.ClientID, s.EncClientSecret, s.CAFile, s.Scopes,
		boolToInt(s.AllowAny), usersJSON, boolToInt(s.Enabled), s.SortOrder, s.CreatedAt, s.UpdatedAt,
	)
	return err
}

func (d *DB) UpdateOAuthProviderSetting(s OAuthProviderSetting) error {
	if d == nil || d.sql == nil {
		return fmt.Errorf("appdb unavailable")
	}
	usersJSON, err := marshalAllowUsers(s.AllowUsers)
	if err != nil {
		return err
	}
	s.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	res, err := d.sql.Exec(`
UPDATE oauth_provider_settings SET
	type = ?, name = ?, base_url = ?, internal_url = ?, client_id = ?, enc_client_secret = ?,
	ca_file = ?, scopes = ?, allow_any = ?, allow_users = ?, enabled = ?, sort_order = ?, updated_at = ?,
	deleted_at = ''
WHERE id = ? AND deleted_at = ''`,
		s.Type, s.Name, s.BaseURL, s.InternalURL, s.ClientID, s.EncClientSecret,
		s.CAFile, s.Scopes, boolToInt(s.AllowAny), usersJSON, boolToInt(s.Enabled), s.SortOrder, s.UpdatedAt,
		s.ID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) UpsertOAuthProviderSetting(s OAuthProviderSetting) error {
	if d == nil || d.sql == nil {
		return fmt.Errorf("appdb unavailable")
	}
	usersJSON, err := marshalAllowUsers(s.AllowUsers)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if s.CreatedAt == "" {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	_, err = d.sql.Exec(`
INSERT INTO oauth_provider_settings (
	id, type, name, base_url, internal_url, client_id, enc_client_secret, ca_file, scopes,
	allow_any, allow_users, enabled, deleted_at, sort_order, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	type = excluded.type,
	name = excluded.name,
	base_url = excluded.base_url,
	internal_url = excluded.internal_url,
	client_id = excluded.client_id,
	enc_client_secret = excluded.enc_client_secret,
	ca_file = excluded.ca_file,
	scopes = excluded.scopes,
	allow_any = excluded.allow_any,
	allow_users = excluded.allow_users,
	enabled = excluded.enabled,
	deleted_at = '',
	sort_order = excluded.sort_order,
	updated_at = excluded.updated_at`,
		s.ID, s.Type, s.Name, s.BaseURL, s.InternalURL, s.ClientID, s.EncClientSecret, s.CAFile, s.Scopes,
		boolToInt(s.AllowAny), usersJSON, boolToInt(s.Enabled), s.SortOrder, s.CreatedAt, s.UpdatedAt,
	)
	return err
}

func (d *DB) SoftDeleteOAuthProviderSetting(id string) error {
	if d == nil || d.sql == nil {
		return fmt.Errorf("appdb unavailable")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.sql.Exec(`
UPDATE oauth_provider_settings
SET deleted_at = ?, enabled = 0, updated_at = ?
WHERE id = ? AND deleted_at = ''`, now, now, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) NextOAuthProviderSortOrder() (int, error) {
	if d == nil || d.sql == nil {
		return 0, fmt.Errorf("appdb unavailable")
	}
	var max sql.NullInt64
	if err := d.sql.QueryRow(`SELECT MAX(sort_order) FROM oauth_provider_settings WHERE deleted_at = ''`).Scan(&max); err != nil {
		return 0, err
	}
	if !max.Valid {
		return 0, nil
	}
	return int(max.Int64) + 1, nil
}

type scannable interface {
	Scan(dest ...any) error
}

func scanOAuthProviderSetting(row scannable) (OAuthProviderSetting, error) {
	var (
		s          OAuthProviderSetting
		allowAny   int
		allowUsers string
		enabled    int
	)
	err := row.Scan(
		&s.ID, &s.Type, &s.Name, &s.BaseURL, &s.InternalURL, &s.ClientID, &s.EncClientSecret, &s.CAFile, &s.Scopes,
		&allowAny, &allowUsers, &enabled, &s.DeletedAt, &s.SortOrder, &s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		return OAuthProviderSetting{}, err
	}
	s.AllowAny = allowAny != 0
	s.Enabled = enabled != 0
	s.AllowUsers, err = unmarshalAllowUsers(allowUsers)
	if err != nil {
		return OAuthProviderSetting{}, err
	}
	return s, nil
}

func marshalAllowUsers(users []string) (string, error) {
	if users == nil {
		users = []string{}
	}
	b, err := json.Marshal(users)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func unmarshalAllowUsers(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}, nil
	}
	var users []string
	if err := json.Unmarshal([]byte(raw), &users); err != nil {
		return nil, fmt.Errorf("parse allow_users: %w", err)
	}
	out := make([]string, 0, len(users))
	for _, u := range users {
		if t := strings.TrimSpace(u); t != "" {
			out = append(out, t)
		}
	}
	return out, nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
