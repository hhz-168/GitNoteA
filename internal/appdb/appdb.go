package appdb

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound = errors.New("record not found")
)

type User struct {
	ID                string
	CreatedAt         string
	PrivatePINHash    string
	ActiveWorkspaceID string
}

type Connection struct {
	ID           string
	UserID       string
	ProviderID   string
	ProviderType string
	Host         string
	// BaseURL 為本機 PAT 直連時使用者輸入的 Git 平台網址（OAuth 連線為空，沿用 provider 設定）。
	BaseURL         string
	RemoteUserID    string
	Login           string
	DisplayName     string
	Email           string
	Avatar          string
	EncAccessToken  string
	EncRefreshToken string
	TokenExpiresAt  int64
	// IsActive 標記使用者目前選用的遠端 Git 連線（同一時間最多一筆為 true）。
	IsActive  bool
	CreatedAt string
	UpdatedAt string
}

type Workspace struct {
	ID           string
	UserID       string
	ConnectionID string
	RepoFullName string
	CloneURL     string
	Branch       string
	IsPrivate    bool
	LocalPath    string
	CreatedAt    string
	UpdatedAt    string
}

// DB 管理多用戶系統中繼資料（users, connections, workspaces），與單一用戶的筆記 FTS5 index.db 分離。
type DB struct {
	sql    *sql.DB
	dbPath string
}

func Open(dbPath string) (*DB, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("mkdir appdb dir: %w", err)
		}
	}
	dsn := dbPath
	if dbPath != ":memory:" {
		dsn = fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)", filepath.ToSlash(dbPath))
	} else {
		dsn = "file::memory:?_pragma=foreign_keys(ON)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open appdb: %w", err)
	}
	db.SetMaxOpenConns(1)

	inst := &DB{sql: db, dbPath: dbPath}
	if err := inst.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return inst, nil
}

func (d *DB) Path() string {
	if d == nil {
		return ""
	}
	return d.dbPath
}

func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	// WAL 模式：關閉前主動 checkpoint/TRUNCATE。桌面版每次啟動／關閉都會開關資料庫，
	// 若只依賴「最後一個連線關閉時自動 checkpoint」，在還有背景查詢時會留下肥大的 -wal。
	if d.dbPath != "" && d.dbPath != ":memory:" {
		var busy, logFrames, checkpointed int
		if err := d.sql.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
			slog.Warn("appdb wal checkpoint failed", "err", err)
		} else if busy != 0 {
			slog.Warn("appdb wal checkpoint busy", "busy", busy, "log_frames", logFrames, "checkpointed", checkpointed)
		}
	}
	err := d.sql.Close()
	if d.dbPath != "" && d.dbPath != ":memory:" {
		// 正常情況下 -wal 會在主檔 checkpoint 後刪除；殘留代表還有連線沒釋放。
		if fi, statErr := os.Stat(d.dbPath + "-wal"); statErr == nil && fi.Size() > 0 {
			slog.Warn("appdb closed with non-truncated wal", "wal_bytes", fi.Size())
		}
	}
	return err
}

// BackupTo 使用 SQLite VACUUM INTO 建立一致的單檔資料庫備份（僅實體檔案資料庫支援）。
func (d *DB) BackupTo(dstPath string) error {
	if d == nil || d.sql == nil || d.dbPath == "" || d.dbPath == ":memory:" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	escaped := strings.ReplaceAll(filepath.ToSlash(dstPath), "'", "''")
	_, err := d.sql.Exec(fmt.Sprintf("VACUUM INTO '%s'", escaped))
	return err
}

func (d *DB) migrate() error {
	baseSchema := `
CREATE TABLE IF NOT EXISTS users (
	id TEXT PRIMARY KEY,
	created_at TEXT NOT NULL,
	private_pin_hash TEXT NOT NULL DEFAULT '',
	active_workspace_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS connections (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	provider_id TEXT NOT NULL,
	provider_type TEXT NOT NULL,
	host TEXT NOT NULL,
	base_url TEXT NOT NULL DEFAULT '',
	remote_user_id TEXT NOT NULL,
	login TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	email TEXT NOT NULL DEFAULT '',
	avatar TEXT NOT NULL DEFAULT '',
	enc_access_token TEXT NOT NULL DEFAULT '',
	enc_refresh_token TEXT NOT NULL DEFAULT '',
	token_expires_at INTEGER NOT NULL DEFAULT 0,
	is_active INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(provider_id, remote_user_id)
);

CREATE INDEX IF NOT EXISTS idx_connections_user_id ON connections(user_id);

CREATE TABLE IF NOT EXISTS workspaces (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	connection_id TEXT REFERENCES connections(id) ON DELETE CASCADE,
	repo_full_name TEXT NOT NULL,
	clone_url TEXT NOT NULL,
	branch TEXT NOT NULL,
	is_private INTEGER NOT NULL DEFAULT 1,
	local_path TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL DEFAULT '',
	UNIQUE(user_id, connection_id, repo_full_name)
);
`
	if _, err := d.sql.Exec(baseSchema); err != nil {
		return fmt.Errorf("migrate appdb base schema: %w", err)
	}

	// 向後相容：舊版 users 表補上 active_workspace_id 欄位
	hasActiveCol, err := d.hasColumn("users", "active_workspace_id")
	if err != nil {
		return err
	}
	if !hasActiveCol {
		if _, err := d.sql.Exec(`ALTER TABLE users ADD COLUMN active_workspace_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add users.active_workspace_id: %w", err)
		}
	}

	// 向後相容：舊版 connections 表補上 base_url 欄位（本機 PAT 直連需要記住使用者輸入的平台網址）
	hasBaseURLCol, err := d.hasColumn("connections", "base_url")
	if err != nil {
		return err
	}
	if !hasBaseURLCol {
		if _, err := d.sql.Exec(`ALTER TABLE connections ADD COLUMN base_url TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add connections.base_url: %w", err)
		}
	}

	// 多遠端登入：connections.is_active 標記目前選用的帳號；舊資料先為每個使用者補上最新一筆。
	hasActiveConnCol, err := d.hasColumn("connections", "is_active")
	if err != nil {
		return err
	}
	if !hasActiveConnCol {
		if _, err := d.sql.Exec(`ALTER TABLE connections ADD COLUMN is_active INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add connections.is_active: %w", err)
		}
	}
	if _, err := d.sql.Exec(`
UPDATE connections SET is_active = 1
WHERE id IN (
	SELECT c.id FROM connections c
	WHERE NOT EXISTS (
		SELECT 1 FROM connections a WHERE a.user_id = c.user_id AND a.is_active = 1
	)
	AND c.updated_at = (
		SELECT MAX(c2.updated_at) FROM connections c2 WHERE c2.user_id = c.user_id
	)
)`); err != nil {
		return fmt.Errorf("backfill connections.is_active: %w", err)
	}

	// 向後相容：舊版 workspaces 表有 user_id UNIQUE 與缺少 updated_at，需重建表以允許多個 workspace 並保留既有資料
	needsWSRebuild, err := d.needsWorkspacesMultiRepoMigration()
	if err != nil {
		return err
	}
	if needsWSRebuild {
		if err := d.migrateWorkspacesToMultiRepo(); err != nil {
			return err
		}
	}

	// 向後相容：舊版 workspaces.connection_id 是 NOT NULL；本機副本（未連結 Git）的
	// connection_id 必須可為空，重建表讓它變成可為 NULL。
	connNotNull, err := d.columnNotNull("workspaces", "connection_id")
	if err != nil {
		return err
	}
	if connNotNull {
		if err := d.migrateWorkspacesNullableConnection(); err != nil {
			return err
		}
	}

	if _, err := d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_workspaces_user_id ON workspaces(user_id)`); err != nil {
		return fmt.Errorf("create idx_workspaces_user_id: %w", err)
	}
	// 本機副本（connection_id IS NULL）的名稱在同一使用者下必須唯一。SQLite 的複合 UNIQUE
	// 會把每個 NULL 視為不同值，因此改用部分唯一索引補上 DB 層保證。
	if _, err := d.sql.Exec(`
CREATE UNIQUE INDEX IF NOT EXISTS idx_workspaces_local_name
ON workspaces(user_id, repo_full_name COLLATE NOCASE)
WHERE connection_id IS NULL`); err != nil {
		return fmt.Errorf("create idx_workspaces_local_name: %w", err)
	}

	oauthProviderSchema := `
CREATE TABLE IF NOT EXISTS oauth_provider_settings (
	id TEXT PRIMARY KEY,
	type TEXT NOT NULL,
	name TEXT NOT NULL DEFAULT '',
	base_url TEXT NOT NULL DEFAULT '',
	internal_url TEXT NOT NULL DEFAULT '',
	client_id TEXT NOT NULL DEFAULT '',
	enc_client_secret TEXT NOT NULL DEFAULT '',
	ca_file TEXT NOT NULL DEFAULT '',
	scopes TEXT NOT NULL DEFAULT '',
	allow_any INTEGER NOT NULL DEFAULT 1,
	allow_users TEXT NOT NULL DEFAULT '[]',
	enabled INTEGER NOT NULL DEFAULT 1,
	deleted_at TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_oauth_provider_settings_enabled ON oauth_provider_settings(enabled);
`
	if _, err := d.sql.Exec(oauthProviderSchema); err != nil {
		return fmt.Errorf("migrate oauth_provider_settings: %w", err)
	}

	systemSettingsSchema := `
CREATE TABLE IF NOT EXISTS system_settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);
`
	if _, err := d.sql.Exec(systemSettingsSchema); err != nil {
		return fmt.Errorf("migrate system_settings: %w", err)
	}

	// 一鍵 OAuth 配對裝置憑證：service 端只存裝置憑證的 SHA-256，供裝置日後換取新的 Git Token。
	if _, err := d.sql.Exec(`
CREATE TABLE IF NOT EXISTS desktop_pair_devices (
	token_hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	created_at TEXT NOT NULL,
	last_used_at TEXT NOT NULL
)`); err != nil {
		return fmt.Errorf("migrate desktop_pair_devices: %w", err)
	}

	if err := d.migrateShareSchema(); err != nil {
		return err
	}
	return nil
}

func (d *DB) hasColumn(tableName, colName string) (bool, error) {
	rows, err := d.sql.Query(fmt.Sprintf("PRAGMA table_info(%s)", tableName))
	if err != nil {
		return false, err
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, colName) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// columnNotNull 回報資料表欄位是否有 NOT NULL 約束（欄位不存在時回傳 false）。
func (d *DB) columnNotNull(tableName, colName string) (bool, error) {
	rows, err := d.sql.Query(fmt.Sprintf("PRAGMA table_info(%s)", tableName))
	if err != nil {
		return false, err
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, colName) {
			return notnull != 0, nil
		}
	}
	return false, rows.Err()
}

func (d *DB) needsWorkspacesMultiRepoMigration() (bool, error) {
	hasUpdatedAt, err := d.hasColumn("workspaces", "updated_at")
	if err != nil {
		return false, err
	}
	if !hasUpdatedAt {
		return true, nil
	}

	// 檢查是否仍存在單獨針對 user_id 的 UNIQUE 索引（v1 schema）
	idxRows, err := d.sql.Query(`PRAGMA index_list(workspaces)`)
	if err != nil {
		return false, err
	}
	var uniqueIndexes []string
	for idxRows.Next() {
		var seq int
		var name string
		var unique int
		var origin string
		var partial int
		if err := idxRows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			_ = idxRows.Close()
			return false, err
		}
		if unique == 1 {
			uniqueIndexes = append(uniqueIndexes, name)
		}
	}
	_ = idxRows.Close()

	for _, idxName := range uniqueIndexes {
		escaped := strings.ReplaceAll(idxName, "'", "''")
		colRows, err := d.sql.Query(fmt.Sprintf("PRAGMA index_info('%s')", escaped))
		if err != nil {
			return false, err
		}
		var cols []string
		for colRows.Next() {
			var seqno, cid int
			var cname string
			if err := colRows.Scan(&seqno, &cid, &cname); err != nil {
				_ = colRows.Close()
				return false, err
			}
			cols = append(cols, strings.ToLower(cname))
		}
		_ = colRows.Close()
		if len(cols) == 1 && cols[0] == "user_id" {
			return true, nil
		}
	}
	return false, nil
}

func (d *DB) migrateWorkspacesToMultiRepo() error {
	if _, err := d.sql.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() {
		_, _ = d.sql.Exec(`PRAGMA foreign_keys = ON`)
	}()

	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DROP TABLE IF EXISTS workspaces_new`); err != nil {
		return err
	}
	if _, err := tx.Exec(`
CREATE TABLE workspaces_new (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	connection_id TEXT REFERENCES connections(id) ON DELETE CASCADE,
	repo_full_name TEXT NOT NULL,
	clone_url TEXT NOT NULL,
	branch TEXT NOT NULL,
	is_private INTEGER NOT NULL DEFAULT 1,
	local_path TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL DEFAULT '',
	UNIQUE(user_id, connection_id, repo_full_name)
)`); err != nil {
		return fmt.Errorf("create workspaces_new: %w", err)
	}

	hasUpdatedAt, err := hasColumnTx(tx, "workspaces", "updated_at")
	if err != nil {
		return err
	}
	copySQL := `
INSERT INTO workspaces_new (id, user_id, connection_id, repo_full_name, clone_url, branch, is_private, local_path, created_at, updated_at)
SELECT id, user_id, connection_id, repo_full_name, clone_url, branch, is_private, local_path, created_at, created_at
FROM workspaces`
	if hasUpdatedAt {
		copySQL = `
INSERT INTO workspaces_new (id, user_id, connection_id, repo_full_name, clone_url, branch, is_private, local_path, created_at, updated_at)
SELECT id, user_id, connection_id, repo_full_name, clone_url, branch, is_private, local_path, created_at,
       CASE WHEN updated_at = '' THEN created_at ELSE updated_at END
FROM workspaces`
	}
	if _, err := tx.Exec(copySQL); err != nil {
		return fmt.Errorf("copy workspaces rows: %w", err)
	}

	if _, err := tx.Exec(`DROP TABLE workspaces`); err != nil {
		return fmt.Errorf("drop old workspaces: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE workspaces_new RENAME TO workspaces`); err != nil {
		return fmt.Errorf("rename workspaces_new: %w", err)
	}

	// 將既有單一 workspace 紀錄設為該使用者的 active_workspace_id
	if _, err := tx.Exec(`
UPDATE users
SET active_workspace_id = COALESCE(
	(SELECT w.id FROM workspaces w WHERE w.user_id = users.id ORDER BY w.updated_at DESC, w.created_at DESC LIMIT 1),
	''
)
WHERE active_workspace_id = ''
`); err != nil {
		return fmt.Errorf("backfill active_workspace_id: %w", err)
	}

	return tx.Commit()
}

// migrateWorkspacesNullableConnection 把 workspaces.connection_id 從 NOT NULL 改成可為 NULL，
// 讓「未連結 Git 的本機副本」也能存成一般工作區紀錄（connection_id 為 NULL）。
func (d *DB) migrateWorkspacesNullableConnection() error {
	if _, err := d.sql.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() {
		_, _ = d.sql.Exec(`PRAGMA foreign_keys = ON`)
	}()

	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DROP TABLE IF EXISTS workspaces_nullable`); err != nil {
		return err
	}
	if _, err := tx.Exec(`
CREATE TABLE workspaces_nullable (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	connection_id TEXT REFERENCES connections(id) ON DELETE CASCADE,
	repo_full_name TEXT NOT NULL,
	clone_url TEXT NOT NULL,
	branch TEXT NOT NULL,
	is_private INTEGER NOT NULL DEFAULT 1,
	local_path TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL DEFAULT '',
	UNIQUE(user_id, connection_id, repo_full_name)
)`); err != nil {
		return fmt.Errorf("create workspaces_nullable: %w", err)
	}
	if _, err := tx.Exec(`
INSERT INTO workspaces_nullable (id, user_id, connection_id, repo_full_name, clone_url, branch, is_private, local_path, created_at, updated_at)
SELECT id, user_id, NULLIF(connection_id, ''), repo_full_name, clone_url, branch, is_private, local_path, created_at, updated_at
FROM workspaces`); err != nil {
		return fmt.Errorf("copy workspaces to nullable: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE workspaces`); err != nil {
		return fmt.Errorf("drop old workspaces: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE workspaces_nullable RENAME TO workspaces`); err != nil {
		return fmt.Errorf("rename workspaces_nullable: %w", err)
	}
	return tx.Commit()
}

func hasColumnTx(tx *sql.Tx, tableName, colName string) (bool, error) {
	rows, err := tx.Query(fmt.Sprintf("PRAGMA table_info(%s)", tableName))
	if err != nil {
		return false, err
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, colName) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// nullIfEmpty 把空字串轉為 SQL NULL（workspaces.connection_id 可為 NULL 代表本機副本）。
func nullIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func newID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

type UpsertOAuthParams struct {
	ProviderID      string
	ProviderType    string
	Host            string
	BaseURL         string
	RemoteUserID    string
	Login           string
	DisplayName     string
	Email           string
	Avatar          string
	EncAccessToken  string
	EncRefreshToken string
	TokenExpiresAt  int64
}

// UpsertOAuthUserAndConnection 以 (provider_id, remote_user_id) 查找並建立或更新用戶與加密 Token。
func (d *DB) UpsertOAuthUserAndConnection(p UpsertOAuthParams) (User, Connection, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return User{}, Connection{}, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC().Format(time.RFC3339)

	var conn Connection
	var user User
	err = tx.QueryRow(`
SELECT c.id, c.user_id, c.provider_id, c.provider_type, c.host, c.base_url, c.remote_user_id,
       c.login, c.display_name, c.email, c.avatar, c.enc_access_token, c.enc_refresh_token,
       c.token_expires_at, c.created_at, c.updated_at,
       u.created_at, u.private_pin_hash, u.active_workspace_id
FROM connections c
JOIN users u ON u.id = c.user_id
WHERE c.provider_id = ? AND c.remote_user_id = ?
`, p.ProviderID, p.RemoteUserID).Scan(
		&conn.ID, &conn.UserID, &conn.ProviderID, &conn.ProviderType, &conn.Host, &conn.BaseURL, &conn.RemoteUserID,
		&conn.Login, &conn.DisplayName, &conn.Email, &conn.Avatar, &conn.EncAccessToken, &conn.EncRefreshToken,
		&conn.TokenExpiresAt, &conn.CreatedAt, &conn.UpdatedAt,
		&user.CreatedAt, &user.PrivatePINHash, &user.ActiveWorkspaceID,
	)

	if errors.Is(err, sql.ErrNoRows) {
		user = User{
			ID:        newID("usr"),
			CreatedAt: now,
		}
		if _, err := tx.Exec(`INSERT INTO users (id, created_at, private_pin_hash, active_workspace_id) VALUES (?, ?, '', '')`, user.ID, user.CreatedAt); err != nil {
			return User{}, Connection{}, err
		}

		conn = Connection{
			ID:              newID("conn"),
			UserID:          user.ID,
			ProviderID:      p.ProviderID,
			ProviderType:    p.ProviderType,
			Host:            p.Host,
			BaseURL:         p.BaseURL,
			RemoteUserID:    p.RemoteUserID,
			Login:           p.Login,
			DisplayName:     p.DisplayName,
			Email:           p.Email,
			Avatar:          p.Avatar,
			EncAccessToken:  p.EncAccessToken,
			EncRefreshToken: p.EncRefreshToken,
			TokenExpiresAt:  p.TokenExpiresAt,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		_, err := tx.Exec(`
INSERT INTO connections (
	id, user_id, provider_id, provider_type, host, base_url, remote_user_id,
	login, display_name, email, avatar, enc_access_token, enc_refresh_token,
	token_expires_at, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			conn.ID, conn.UserID, conn.ProviderID, conn.ProviderType, conn.Host, conn.BaseURL, conn.RemoteUserID,
			conn.Login, conn.DisplayName, conn.Email, conn.Avatar, conn.EncAccessToken, conn.EncRefreshToken,
			conn.TokenExpiresAt, conn.CreatedAt, conn.UpdatedAt,
		)
		if err != nil {
			return User{}, Connection{}, err
		}
	} else if err != nil {
		return User{}, Connection{}, err
	} else {
		user.ID = conn.UserID
		conn.ProviderType = p.ProviderType
		conn.Host = p.Host
		conn.BaseURL = p.BaseURL
		conn.Login = p.Login
		conn.DisplayName = p.DisplayName
		conn.Email = p.Email
		conn.Avatar = p.Avatar
		conn.EncAccessToken = p.EncAccessToken
		if p.EncRefreshToken != "" {
			conn.EncRefreshToken = p.EncRefreshToken
		}
		conn.TokenExpiresAt = p.TokenExpiresAt
		conn.UpdatedAt = now

		_, err := tx.Exec(`
UPDATE connections SET
	provider_type = ?, host = ?, base_url = ?, login = ?, display_name = ?, email = ?, avatar = ?,
	enc_access_token = ?, enc_refresh_token = ?, token_expires_at = ?, updated_at = ?
WHERE id = ?`,
			conn.ProviderType, conn.Host, conn.BaseURL, conn.Login, conn.DisplayName, conn.Email, conn.Avatar,
			conn.EncAccessToken, conn.EncRefreshToken, conn.TokenExpiresAt, conn.UpdatedAt,
			conn.ID,
		)
		if err != nil {
			return User{}, Connection{}, err
		}
	}

	// 登入的遠端帳號即為目前選用連線。
	if _, err := tx.Exec(
		`UPDATE connections SET is_active = CASE WHEN id = ? THEN 1 ELSE 0 END WHERE user_id = ?`,
		conn.ID, conn.UserID,
	); err != nil {
		return User{}, Connection{}, err
	}
	conn.IsActive = true

	if err := tx.Commit(); err != nil {
		return User{}, Connection{}, err
	}
	return user, conn, nil
}

// LocalConnectionParams 描述「本機直連」（PAT 或單機 OAuth）要保存的連線。
// 同一使用者可保存多筆（不同平台／遠端帳號）；以 (user_id, provider_id, remote_user_id) 去重，
// 重新輸入同一帳號的 Token 時就地更新，並成為目前選用連線。
type LocalConnectionParams struct {
	UserID          string
	ProviderID      string
	ProviderType    string
	Host            string
	BaseURL         string
	RemoteUserID    string
	Login           string
	DisplayName     string
	Email           string
	Avatar          string
	EncAccessToken  string
	EncRefreshToken string
	TokenExpiresAt  int64
}

// UpsertLocalConnection 為指定使用者保存（或更新）本機 PAT 連線。
// 與 OAuth 不同，這裡以 user_id 為鍵：桌面單機模式的使用者身分固定（例如 "local"），
// 換了遠端帳號或平台時應該是「改設定」而不是「多一個使用者」。
func (d *DB) UpsertLocalConnection(p LocalConnectionParams) (User, Connection, error) {
	userID := strings.TrimSpace(p.UserID)
	if userID == "" {
		return User{}, Connection{}, ErrNotFound
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return User{}, Connection{}, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC().Format(time.RFC3339)
	// 單機模式可能還沒有 users 資料列（auth 關閉時 userID 固定為 "local"）。
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO users (id, created_at, private_pin_hash, active_workspace_id) VALUES (?, ?, '', '')`,
		userID, now,
	); err != nil {
		return User{}, Connection{}, err
	}

	var user User
	if err := tx.QueryRow(
		`SELECT id, created_at, private_pin_hash, active_workspace_id FROM users WHERE id = ?`, userID,
	).Scan(&user.ID, &user.CreatedAt, &user.PrivatePINHash, &user.ActiveWorkspaceID); err != nil {
		return User{}, Connection{}, err
	}

	var existingID string
	err = tx.QueryRow(
		`SELECT id FROM connections WHERE user_id = ? AND provider_id = ? AND remote_user_id = ? LIMIT 1`,
		userID, p.ProviderID, p.RemoteUserID,
	).Scan(&existingID)

	conn := Connection{
		UserID:          userID,
		ProviderID:      p.ProviderID,
		ProviderType:    p.ProviderType,
		Host:            p.Host,
		BaseURL:         p.BaseURL,
		RemoteUserID:    p.RemoteUserID,
		Login:           p.Login,
		DisplayName:     p.DisplayName,
		Email:           p.Email,
		Avatar:          p.Avatar,
		EncAccessToken:  p.EncAccessToken,
		EncRefreshToken: p.EncRefreshToken,
		TokenExpiresAt:  p.TokenExpiresAt,
		UpdatedAt:       now,
	}

	switch {
	case errors.Is(err, sql.ErrNoRows):
		conn.ID = newID("conn")
		conn.CreatedAt = now
		if _, err := tx.Exec(`
INSERT INTO connections (
	id, user_id, provider_id, provider_type, host, base_url, remote_user_id,
	login, display_name, email, avatar, enc_access_token, enc_refresh_token,
	token_expires_at, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			conn.ID, conn.UserID, conn.ProviderID, conn.ProviderType, conn.Host, conn.BaseURL, conn.RemoteUserID,
			conn.Login, conn.DisplayName, conn.Email, conn.Avatar, conn.EncAccessToken, conn.EncRefreshToken,
			conn.TokenExpiresAt, conn.CreatedAt, conn.UpdatedAt,
		); err != nil {
			return User{}, Connection{}, err
		}
	case err != nil:
		return User{}, Connection{}, err
	default:
		conn.ID = existingID
		if _, err := tx.Exec(`
UPDATE connections SET
	provider_id = ?, provider_type = ?, host = ?, base_url = ?, remote_user_id = ?,
	login = ?, display_name = ?, email = ?, avatar = ?,
	enc_access_token = ?, enc_refresh_token = ?, token_expires_at = ?, updated_at = ?
WHERE id = ?`,
			conn.ProviderID, conn.ProviderType, conn.Host, conn.BaseURL, conn.RemoteUserID,
			conn.Login, conn.DisplayName, conn.Email, conn.Avatar,
			conn.EncAccessToken, conn.EncRefreshToken, conn.TokenExpiresAt, conn.UpdatedAt, conn.ID,
		); err != nil {
			return User{}, Connection{}, err
		}
		if err := tx.QueryRow(`SELECT created_at FROM connections WHERE id = ?`, conn.ID).Scan(&conn.CreatedAt); err != nil {
			return User{}, Connection{}, err
		}
	}

	// 新連線即為目前選用；其他連線取消 active。
	if _, err := tx.Exec(
		`UPDATE connections SET is_active = CASE WHEN id = ? THEN 1 ELSE 0 END WHERE user_id = ?`,
		conn.ID, userID,
	); err != nil {
		return User{}, Connection{}, err
	}
	conn.IsActive = true

	if err := tx.Commit(); err != nil {
		return User{}, Connection{}, err
	}
	return user, conn, nil
}

func (d *DB) GetUserByID(userID string) (User, error) {
	var u User
	err := d.sql.QueryRow(`SELECT id, created_at, private_pin_hash, active_workspace_id FROM users WHERE id = ?`, userID).
		Scan(&u.ID, &u.CreatedAt, &u.PrivatePINHash, &u.ActiveWorkspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (d *DB) SetUserPrivatePINHash(userID, pinHash string) error {
	res, err := d.sql.Exec(`UPDATE users SET private_pin_hash = ? WHERE id = ?`, pinHash, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) GetConnectionByUserID(userID string) (Connection, error) {
	var c Connection
	var isActive int
	err := d.sql.QueryRow(`
SELECT id, user_id, provider_id, provider_type, host, base_url, remote_user_id,
       login, display_name, email, avatar, enc_access_token, enc_refresh_token,
       token_expires_at, is_active, created_at, updated_at
FROM connections WHERE user_id = ? ORDER BY is_active DESC, updated_at DESC LIMIT 1
`, userID).Scan(
		&c.ID, &c.UserID, &c.ProviderID, &c.ProviderType, &c.Host, &c.BaseURL, &c.RemoteUserID,
		&c.Login, &c.DisplayName, &c.Email, &c.Avatar, &c.EncAccessToken, &c.EncRefreshToken,
		&c.TokenExpiresAt, &isActive, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, ErrNotFound
	}
	c.IsActive = isActive != 0
	return c, err
}

// ListConnectionsByUserID 回傳使用者的全部連線（含已斷線、Token 已清除的列），
// 供 UI 判斷工作區是否仍與遠端 Git 服務連結。
func (d *DB) ListConnectionsByUserID(userID string) ([]Connection, error) {
	rows, err := d.sql.Query(`
SELECT id, user_id, provider_id, provider_type, host, base_url, remote_user_id,
       login, display_name, email, avatar, enc_access_token, enc_refresh_token,
       token_expires_at, is_active, created_at, updated_at
FROM connections WHERE user_id = ? ORDER BY is_active DESC, updated_at DESC
`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		var c Connection
		var isActive int
		if err := rows.Scan(
			&c.ID, &c.UserID, &c.ProviderID, &c.ProviderType, &c.Host, &c.BaseURL, &c.RemoteUserID,
			&c.Login, &c.DisplayName, &c.Email, &c.Avatar, &c.EncAccessToken, &c.EncRefreshToken,
			&c.TokenExpiresAt, &isActive, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, err
		}
		c.IsActive = isActive != 0
		out = append(out, c)
	}
	return out, rows.Err()
}

func (d *DB) UpdateConnectionTokens(connID, encAccess, encRefresh string, expiresAt int64) error {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.sql.Exec(`
UPDATE connections SET enc_access_token = ?, enc_refresh_token = ?, token_expires_at = ?, updated_at = ?
WHERE id = ?`, encAccess, encRefresh, expiresAt, now, connID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetConnectionByID 取得指定使用者的單一連線（用於帳號切換／撤銷授權）。
func (d *DB) GetConnectionByID(userID, connID string) (Connection, error) {
	var c Connection
	var isActive int
	err := d.sql.QueryRow(`
SELECT id, user_id, provider_id, provider_type, host, base_url, remote_user_id,
       login, display_name, email, avatar, enc_access_token, enc_refresh_token,
       token_expires_at, is_active, created_at, updated_at
FROM connections WHERE user_id = ? AND id = ?
`, userID, connID).Scan(
		&c.ID, &c.UserID, &c.ProviderID, &c.ProviderType, &c.Host, &c.BaseURL, &c.RemoteUserID,
		&c.Login, &c.DisplayName, &c.Email, &c.Avatar, &c.EncAccessToken, &c.EncRefreshToken,
		&c.TokenExpiresAt, &isActive, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, ErrNotFound
	}
	c.IsActive = isActive != 0
	return c, err
}

// SetActiveConnection 將指定連線設為目前選用（同一使用者其他連線取消 active）。
func (d *DB) SetActiveConnection(userID, connID string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var ownerID string
	if err := tx.QueryRow(`SELECT user_id FROM connections WHERE id = ?`, connID).Scan(&ownerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if ownerID != userID {
		return ErrNotFound
	}
	if _, err := tx.Exec(
		`UPDATE connections SET is_active = CASE WHEN id = ? THEN 1 ELSE 0 END WHERE user_id = ?`,
		connID, userID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// ClearConnectionTokensByID 清除單一連線的加密 Token（撤銷授權；保留工作區與工作副本）。
func (d *DB) ClearConnectionTokensByID(userID, connID string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.sql.Exec(`
UPDATE connections SET enc_access_token = '', enc_refresh_token = '', token_expires_at = 0, updated_at = ?
WHERE id = ? AND user_id = ?`, now, connID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetLatestWorkspaceByConnection 取得某連線下最近使用的工作區 id（沒有則 ErrNotFound）。
func (d *DB) GetLatestWorkspaceByConnection(userID, connID string) (string, error) {
	var id string
	err := d.sql.QueryRow(`
SELECT id FROM workspaces WHERE user_id = ? AND connection_id = ?
ORDER BY updated_at DESC, created_at DESC LIMIT 1
`, userID, connID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// ClearActiveWorkspace 清空使用者目前啟用的工作區（切換／撤銷遠端帳號時使用）。
func (d *DB) ClearActiveWorkspace(userID string) error {
	_, err := d.sql.Exec(`UPDATE users SET active_workspace_id = '' WHERE id = ?`, userID)
	return err
}

// ClearConnectionTokens 刪除該用戶所有連線的加密 Token（用於斷開連接，保留本地工作區對應與工作副本）。
func (d *DB) ClearConnectionTokens(userID string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.sql.Exec(`
UPDATE connections SET enc_access_token = '', enc_refresh_token = '', token_expires_at = 0, updated_at = ?
WHERE user_id = ?`, now, userID)
	return err
}

// GetWorkspaceByUserID 取得使用者目前啟用的工作區（依 users.active_workspace_id）。
func (d *DB) GetWorkspaceByUserID(userID string) (Workspace, error) {
	var ws Workspace
	var isPriv int
	err := d.sql.QueryRow(`
SELECT w.id, w.user_id, COALESCE(w.connection_id, ''), w.repo_full_name, w.clone_url, w.branch, w.is_private, w.local_path, w.created_at, w.updated_at
FROM users u
JOIN workspaces w ON w.id = u.active_workspace_id
WHERE u.id = ? AND w.user_id = u.id
`, userID).Scan(
		&ws.ID, &ws.UserID, &ws.ConnectionID, &ws.RepoFullName,
		&ws.CloneURL, &ws.Branch, &isPriv, &ws.LocalPath, &ws.CreatedAt, &ws.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	ws.IsPrivate = isPriv == 1
	return ws, err
}

func (d *DB) GetWorkspaceByID(workspaceID string) (Workspace, error) {
	var ws Workspace
	var isPriv int
	err := d.sql.QueryRow(`
SELECT id, user_id, COALESCE(connection_id, ''), repo_full_name, clone_url, branch, is_private, local_path, created_at, updated_at
FROM workspaces WHERE id = ?
`, workspaceID).Scan(
		&ws.ID, &ws.UserID, &ws.ConnectionID, &ws.RepoFullName,
		&ws.CloneURL, &ws.Branch, &isPriv, &ws.LocalPath, &ws.CreatedAt, &ws.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	ws.IsPrivate = isPriv == 1
	return ws, err
}

func (d *DB) GetWorkspaceByRepo(userID, connectionID, repoFullName string) (Workspace, error) {
	var ws Workspace
	var isPriv int
	err := d.sql.QueryRow(`
SELECT id, user_id, COALESCE(connection_id, ''), repo_full_name, clone_url, branch, is_private, local_path, created_at, updated_at
FROM workspaces
WHERE user_id = ? AND (connection_id = ? OR (? = '' AND connection_id IS NULL)) AND LOWER(repo_full_name) = LOWER(?)
LIMIT 1
`, userID, connectionID, connectionID, repoFullName).Scan(
		&ws.ID, &ws.UserID, &ws.ConnectionID, &ws.RepoFullName,
		&ws.CloneURL, &ws.Branch, &isPriv, &ws.LocalPath, &ws.CreatedAt, &ws.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	ws.IsPrivate = isPriv == 1
	return ws, err
}

func (d *DB) ListWorkspacesByUserID(userID string) ([]Workspace, error) {
	rows, err := d.sql.Query(`
SELECT w.id, w.user_id, COALESCE(w.connection_id, ''), w.repo_full_name, w.clone_url, w.branch, w.is_private, w.local_path, w.created_at, w.updated_at
FROM workspaces w
JOIN users u ON u.id = w.user_id
WHERE w.user_id = ?
ORDER BY (w.id = u.active_workspace_id) DESC, w.updated_at DESC, w.created_at DESC
`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Workspace
	for rows.Next() {
		var ws Workspace
		var isPriv int
		if err := rows.Scan(
			&ws.ID, &ws.UserID, &ws.ConnectionID, &ws.RepoFullName,
			&ws.CloneURL, &ws.Branch, &isPriv, &ws.LocalPath, &ws.CreatedAt, &ws.UpdatedAt,
		); err != nil {
			return nil, err
		}
		ws.IsPrivate = isPriv == 1
		out = append(out, ws)
	}
	return out, rows.Err()
}

func (d *DB) ListAllWorkspaces() ([]Workspace, error) {
	rows, err := d.sql.Query(`
SELECT id, user_id, COALESCE(connection_id, ''), repo_full_name, clone_url, branch, is_private, local_path, created_at, updated_at
FROM workspaces
ORDER BY created_at ASC
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Workspace
	for rows.Next() {
		var ws Workspace
		var isPriv int
		if err := rows.Scan(
			&ws.ID, &ws.UserID, &ws.ConnectionID, &ws.RepoFullName,
			&ws.CloneURL, &ws.Branch, &isPriv, &ws.LocalPath, &ws.CreatedAt, &ws.UpdatedAt,
		); err != nil {
			return nil, err
		}
		ws.IsPrivate = isPriv == 1
		out = append(out, ws)
	}
	return out, rows.Err()
}

// UpsertWorkspace 依 (user_id, connection_id, repo_full_name) 建立或更新工作區紀錄，並將其設為使用者目前啟用之工作區。
func (d *DB) UpsertWorkspace(w Workspace) (Workspace, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	if w.ID == "" {
		w.ID = newID("ws")
	}
	if w.CreatedAt == "" {
		w.CreatedAt = now
	}
	if w.UpdatedAt == "" {
		w.UpdatedAt = now
	}
	isPriv := 0
	if w.IsPrivate {
		isPriv = 1
	}

	tx, err := d.sql.Begin()
	if err != nil {
		return Workspace{}, err
	}
	defer func() { _ = tx.Rollback() }()

	// 先查既有大小寫相符紀錄，確保大小寫不重複並沿用原 id
	var existingID string
	err = tx.QueryRow(`
SELECT id FROM workspaces
WHERE user_id = ? AND (connection_id = ? OR (? = '' AND connection_id IS NULL)) AND LOWER(repo_full_name) = LOWER(?)
LIMIT 1
`, w.UserID, w.ConnectionID, w.ConnectionID, w.RepoFullName).Scan(&existingID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, err
	}

	targetID := w.ID
	if existingID != "" {
		targetID = existingID
		if _, err := tx.Exec(`
UPDATE workspaces SET
	repo_full_name = ?,
	clone_url = ?,
	branch = ?,
	is_private = ?,
	local_path = ?,
	updated_at = ?
WHERE id = ?
`, w.RepoFullName, w.CloneURL, w.Branch, isPriv, w.LocalPath, w.UpdatedAt, targetID); err != nil {
			return Workspace{}, err
		}
	} else {
		if _, err := tx.Exec(`
INSERT INTO workspaces (id, user_id, connection_id, repo_full_name, clone_url, branch, is_private, local_path, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, targetID, w.UserID, nullIfEmpty(w.ConnectionID), w.RepoFullName, w.CloneURL, w.Branch, isPriv, w.LocalPath, w.CreatedAt, w.UpdatedAt); err != nil {
			return Workspace{}, err
		}
	}

	if _, err := tx.Exec(`UPDATE users SET active_workspace_id = ? WHERE id = ?`, targetID, w.UserID); err != nil {
		return Workspace{}, err
	}

	if err := tx.Commit(); err != nil {
		return Workspace{}, err
	}
	return d.GetWorkspaceByID(targetID)
}

// InsertWorkspace 新增一筆工作區紀錄（不改變目前啟用中的工作區）。
// 用於建立本機副本；ID 由呼叫端指定或自動產生。
func (d *DB) InsertWorkspace(w Workspace) (Workspace, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	if w.ID == "" {
		w.ID = newID("ws")
	}
	if w.CreatedAt == "" {
		w.CreatedAt = now
	}
	if w.UpdatedAt == "" {
		w.UpdatedAt = now
	}
	isPriv := 0
	if w.IsPrivate {
		isPriv = 1
	}
	// 單機模式（auth 關閉）可能還沒有 users 資料列，先補齊才能通過 workspaces.user_id 外鍵。
	if _, err := d.sql.Exec(
		`INSERT OR IGNORE INTO users (id, created_at, private_pin_hash, active_workspace_id) VALUES (?, ?, '', '')`,
		w.UserID, now,
	); err != nil {
		return Workspace{}, err
	}
	if _, err := d.sql.Exec(`
INSERT INTO workspaces (id, user_id, connection_id, repo_full_name, clone_url, branch, is_private, local_path, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, w.ID, w.UserID, nullIfEmpty(w.ConnectionID), w.RepoFullName, w.CloneURL, w.Branch, isPriv, w.LocalPath, w.CreatedAt, w.UpdatedAt); err != nil {
		return Workspace{}, err
	}
	return d.GetWorkspaceByID(w.ID)
}

func (d *DB) SetActiveWorkspace(userID, workspaceID string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var ownerID string
	if err := tx.QueryRow(`SELECT user_id FROM workspaces WHERE id = ?`, workspaceID).Scan(&ownerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if ownerID != userID {
		return ErrNotFound
	}
	if _, err := tx.Exec(`UPDATE workspaces SET updated_at = ? WHERE id = ?`, now, workspaceID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE users SET active_workspace_id = ? WHERE id = ?`, workspaceID, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) UpdateWorkspaceLocalPath(workspaceID, localPath string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.sql.Exec(`UPDATE workspaces SET local_path = ?, updated_at = ? WHERE id = ?`, localPath, now, workspaceID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteWorkspace 刪除單一工作區紀錄；若它是該使用者目前啟用的工作區，同時清空 active_workspace_id。
func (d *DB) DeleteWorkspace(userID, workspaceID string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE users SET active_workspace_id = '' WHERE id = ? AND active_workspace_id = ?`, userID, workspaceID); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM workspaces WHERE id = ? AND user_id = ?`, workspaceID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (d *DB) DeleteWorkspaceByUserID(userID string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE users SET active_workspace_id = '' WHERE id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM workspaces WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}
