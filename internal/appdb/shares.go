package appdb

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Share / Group 資料模型（應用層 ACL，存於 app.db，不進用戶 git repo）。

type ShareGroup struct {
	ID          string
	Name        string
	Description string
	CreatedAt   string
	UpdatedAt   string
}

type ShareGroupMember struct {
	GroupID     string
	UserID      string
	Login       string
	DisplayName string
	ProviderID  string
	CreatedAt   string
}

type ShareRecord struct {
	ID          string
	OwnerUserID string
	WorkspaceID string
	TargetType  string // note | notebook
	TargetPath  string
	Access      string // public | users | groups
	TokenHash   string
	RevokedAt   string
	CreatedAt   string
	UpdatedAt   string
}

type SharePrincipal struct {
	ShareID       string
	PrincipalType string // user | group
	PrincipalID   string
}

type ShareAudit struct {
	ID          string
	ShareID     string
	Action      string
	ActorUserID string
	Detail      string
	CreatedAt   string
}

type KnownUser struct {
	UserID      string
	Login       string
	DisplayName string
	ProviderID  string
	Avatar      string
}

func (d *DB) migrateShareSchema() error {
	schema := `
CREATE TABLE IF NOT EXISTS share_groups (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_share_groups_name ON share_groups(name);

CREATE TABLE IF NOT EXISTS share_group_members (
	group_id TEXT NOT NULL REFERENCES share_groups(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at TEXT NOT NULL,
	PRIMARY KEY (group_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_share_group_members_user ON share_group_members(user_id);

CREATE TABLE IF NOT EXISTS shares (
	id TEXT PRIMARY KEY,
	owner_user_id TEXT NOT NULL,
	workspace_id TEXT NOT NULL,
	target_type TEXT NOT NULL,
	target_path TEXT NOT NULL,
	access TEXT NOT NULL,
	token_hash TEXT NOT NULL DEFAULT '',
	revoked_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_shares_owner ON shares(owner_user_id);
CREATE INDEX IF NOT EXISTS idx_shares_workspace ON shares(workspace_id);
CREATE INDEX IF NOT EXISTS idx_shares_token_hash ON shares(token_hash);

CREATE TABLE IF NOT EXISTS share_principals (
	share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
	principal_type TEXT NOT NULL,
	principal_id TEXT NOT NULL,
	PRIMARY KEY (share_id, principal_type, principal_id)
);
CREATE INDEX IF NOT EXISTS idx_share_principals_principal ON share_principals(principal_type, principal_id);

CREATE TABLE IF NOT EXISTS share_audit (
	id TEXT PRIMARY KEY,
	share_id TEXT NOT NULL,
	action TEXT NOT NULL,
	actor_user_id TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_share_audit_share ON share_audit(share_id, created_at);
`
	if _, err := d.sql.Exec(schema); err != nil {
		return fmt.Errorf("migrate share schema: %w", err)
	}
	return nil
}

// HashShareToken 對公開分享 token 做 SHA-256（僅存雜湊）。
func HashShareToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewShareToken 產生高熵公開分享 token（32 bytes → 64 hex）。
func NewShareToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (d *DB) CreateShareGroup(name, description string) (ShareGroup, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ShareGroup{}, fmt.Errorf("群組名稱不可為空")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	g := ShareGroup{
		ID:          newID("grp"),
		Name:        name,
		Description: strings.TrimSpace(description),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_, err := d.sql.Exec(`
INSERT INTO share_groups (id, name, description, created_at, updated_at)
VALUES (?, ?, ?, ?, ?)`, g.ID, g.Name, g.Description, g.CreatedAt, g.UpdatedAt)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return ShareGroup{}, fmt.Errorf("群組名稱已存在")
		}
		return ShareGroup{}, err
	}
	return g, nil
}

func (d *DB) UpdateShareGroup(id, name, description string) (ShareGroup, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ShareGroup{}, fmt.Errorf("群組名稱不可為空")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.sql.Exec(`
UPDATE share_groups SET name = ?, description = ?, updated_at = ? WHERE id = ?`,
		name, strings.TrimSpace(description), now, id)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return ShareGroup{}, fmt.Errorf("群組名稱已存在")
		}
		return ShareGroup{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ShareGroup{}, ErrNotFound
	}
	return d.GetShareGroup(id)
}

func (d *DB) DeleteShareGroup(id string) error {
	res, err := d.sql.Exec(`DELETE FROM share_groups WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) GetShareGroup(id string) (ShareGroup, error) {
	var g ShareGroup
	err := d.sql.QueryRow(`
SELECT id, name, description, created_at, updated_at FROM share_groups WHERE id = ?`, id).
		Scan(&g.ID, &g.Name, &g.Description, &g.CreatedAt, &g.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ShareGroup{}, ErrNotFound
	}
	return g, err
}

func (d *DB) ListShareGroups() ([]ShareGroup, error) {
	rows, err := d.sql.Query(`
SELECT id, name, description, created_at, updated_at
FROM share_groups ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShareGroup
	for rows.Next() {
		var g ShareGroup
		if err := rows.Scan(&g.ID, &g.Name, &g.Description, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (d *DB) AddShareGroupMember(groupID, userID string) error {
	if _, err := d.GetShareGroup(groupID); err != nil {
		return err
	}
	if _, err := d.GetUserByID(userID); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.sql.Exec(`
INSERT OR IGNORE INTO share_group_members (group_id, user_id, created_at) VALUES (?, ?, ?)`,
		groupID, userID, now)
	return err
}

func (d *DB) RemoveShareGroupMember(groupID, userID string) error {
	res, err := d.sql.Exec(`DELETE FROM share_group_members WHERE group_id = ? AND user_id = ?`, groupID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) ListShareGroupMembers(groupID string) ([]ShareGroupMember, error) {
	rows, err := d.sql.Query(`
SELECT m.group_id, m.user_id, COALESCE(c.login, ''), COALESCE(c.display_name, ''), COALESCE(c.provider_id, ''), m.created_at
FROM share_group_members m
LEFT JOIN connections c ON c.user_id = m.user_id
WHERE m.group_id = ?
ORDER BY c.login ASC, m.user_id ASC`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]struct{}{}
	var out []ShareGroupMember
	for rows.Next() {
		var m ShareGroupMember
		if err := rows.Scan(&m.GroupID, &m.UserID, &m.Login, &m.DisplayName, &m.ProviderID, &m.CreatedAt); err != nil {
			return nil, err
		}
		if _, ok := seen[m.UserID]; ok {
			continue
		}
		seen[m.UserID] = struct{}{}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (d *DB) UserInShareGroup(groupID, userID string) (bool, error) {
	var n int
	err := d.sql.QueryRow(`SELECT 1 FROM share_group_members WHERE group_id = ? AND user_id = ? LIMIT 1`, groupID, userID).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (d *DB) ListGroupIDsForUser(userID string) ([]string, error) {
	rows, err := d.sql.Query(`SELECT group_id FROM share_group_members WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ListKnownUsers 列出曾 OAuth 登入過的用戶（供 Admin 加群組成員／擁有者選帳號）。
func (d *DB) ListKnownUsers(query string, limit int) ([]KnownUser, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := strings.TrimSpace(query)
	var rows *sql.Rows
	var err error
	if q == "" {
		rows, err = d.sql.Query(`
SELECT u.id, c.login, c.display_name, c.provider_id, c.avatar
FROM users u
JOIN connections c ON c.user_id = u.id
ORDER BY c.login ASC
LIMIT ?`, limit)
	} else {
		like := "%" + q + "%"
		rows, err = d.sql.Query(`
SELECT u.id, c.login, c.display_name, c.provider_id, c.avatar
FROM users u
JOIN connections c ON c.user_id = u.id
WHERE c.login LIKE ? OR c.display_name LIKE ? OR c.email LIKE ? OR u.id LIKE ?
ORDER BY c.login ASC
LIMIT ?`, like, like, like, like, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]struct{}{}
	var out []KnownUser
	for rows.Next() {
		var u KnownUser
		if err := rows.Scan(&u.UserID, &u.Login, &u.DisplayName, &u.ProviderID, &u.Avatar); err != nil {
			return nil, err
		}
		if _, ok := seen[u.UserID]; ok {
			continue
		}
		seen[u.UserID] = struct{}{}
		out = append(out, u)
	}
	return out, rows.Err()
}

// FindUserIDByLogin 以 login（不分大小寫）查找用戶；若多筆取最近更新的連線。
func (d *DB) FindUserIDByLogin(login string) (string, error) {
	login = strings.TrimSpace(login)
	if login == "" {
		return "", ErrNotFound
	}
	var userID string
	err := d.sql.QueryRow(`
SELECT user_id FROM connections
WHERE LOWER(login) = LOWER(?)
ORDER BY updated_at DESC LIMIT 1`, login).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return userID, err
}

type CreateShareParams struct {
	OwnerUserID string
	WorkspaceID string
	TargetType  string
	TargetPath  string
	Access      string
	TokenHash   string
	Principals  []SharePrincipal
}

func (d *DB) CreateShare(p CreateShareParams) (ShareRecord, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	rec := ShareRecord{
		ID:          newID("shr"),
		OwnerUserID: p.OwnerUserID,
		WorkspaceID: p.WorkspaceID,
		TargetType:  p.TargetType,
		TargetPath:  p.TargetPath,
		Access:      p.Access,
		TokenHash:   p.TokenHash,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return ShareRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`
INSERT INTO shares (id, owner_user_id, workspace_id, target_type, target_path, access, token_hash, revoked_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
		rec.ID, rec.OwnerUserID, rec.WorkspaceID, rec.TargetType, rec.TargetPath, rec.Access, rec.TokenHash, rec.CreatedAt, rec.UpdatedAt,
	); err != nil {
		return ShareRecord{}, err
	}
	for _, pr := range p.Principals {
		if _, err := tx.Exec(`
INSERT INTO share_principals (share_id, principal_type, principal_id) VALUES (?, ?, ?)`,
			rec.ID, pr.PrincipalType, pr.PrincipalID); err != nil {
			return ShareRecord{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ShareRecord{}, err
	}
	return rec, nil
}

func (d *DB) GetShareByID(id string) (ShareRecord, error) {
	var r ShareRecord
	err := d.sql.QueryRow(`
SELECT id, owner_user_id, workspace_id, target_type, target_path, access, token_hash, revoked_at, created_at, updated_at
FROM shares WHERE id = ?`, id).Scan(
		&r.ID, &r.OwnerUserID, &r.WorkspaceID, &r.TargetType, &r.TargetPath, &r.Access, &r.TokenHash, &r.RevokedAt, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ShareRecord{}, ErrNotFound
	}
	return r, err
}

func (d *DB) GetShareByTokenHash(tokenHash string) (ShareRecord, error) {
	var r ShareRecord
	err := d.sql.QueryRow(`
SELECT id, owner_user_id, workspace_id, target_type, target_path, access, token_hash, revoked_at, created_at, updated_at
FROM shares WHERE token_hash = ? AND access = 'public' AND revoked_at = '' LIMIT 1`, tokenHash).Scan(
		&r.ID, &r.OwnerUserID, &r.WorkspaceID, &r.TargetType, &r.TargetPath, &r.Access, &r.TokenHash, &r.RevokedAt, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ShareRecord{}, ErrNotFound
	}
	return r, err
}

func (d *DB) ListSharePrincipals(shareID string) ([]SharePrincipal, error) {
	rows, err := d.sql.Query(`
SELECT share_id, principal_type, principal_id FROM share_principals WHERE share_id = ?`, shareID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SharePrincipal
	for rows.Next() {
		var p SharePrincipal
		if err := rows.Scan(&p.ShareID, &p.PrincipalType, &p.PrincipalID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *DB) ListSharesByOwner(ownerUserID string) ([]ShareRecord, error) {
	rows, err := d.sql.Query(`
SELECT id, owner_user_id, workspace_id, target_type, target_path, access, token_hash, revoked_at, created_at, updated_at
FROM shares WHERE owner_user_id = ?
ORDER BY created_at DESC`, ownerUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanShareRows(rows)
}

// ListSharesAccessibleByUser 回傳未撤銷、授權給此用戶或其所屬群組的分享（不含 public；public 走 token）。
func (d *DB) ListSharesAccessibleByUser(userID string) ([]ShareRecord, error) {
	rows, err := d.sql.Query(`
SELECT DISTINCT s.id, s.owner_user_id, s.workspace_id, s.target_type, s.target_path, s.access, s.token_hash, s.revoked_at, s.created_at, s.updated_at
FROM shares s
JOIN share_principals p ON p.share_id = s.id
WHERE s.revoked_at = ''
  AND s.owner_user_id != ?
  AND (
    (s.access = 'users' AND p.principal_type = 'user' AND p.principal_id = ?)
    OR (s.access = 'groups' AND p.principal_type = 'group' AND p.principal_id IN (
      SELECT group_id FROM share_group_members WHERE user_id = ?
    ))
  )
ORDER BY s.created_at DESC`, userID, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanShareRows(rows)
}

func scanShareRows(rows *sql.Rows) ([]ShareRecord, error) {
	var out []ShareRecord
	for rows.Next() {
		var r ShareRecord
		if err := rows.Scan(
			&r.ID, &r.OwnerUserID, &r.WorkspaceID, &r.TargetType, &r.TargetPath, &r.Access, &r.TokenHash, &r.RevokedAt, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpdateShareTokenHash 重新產生公開連結的 token 雜湊（僅限未撤銷的 public 分享）。
func (d *DB) UpdateShareTokenHash(id, ownerUserID, tokenHash string) (ShareRecord, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.sql.Exec(`
UPDATE shares SET token_hash = ?, updated_at = ?
WHERE id = ? AND owner_user_id = ? AND revoked_at = '' AND access = 'public'`,
		tokenHash, now, id, ownerUserID)
	if err != nil {
		return ShareRecord{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ShareRecord{}, ErrNotFound
	}
	return d.GetShareByID(id)
}

func (d *DB) RevokeShare(id, ownerUserID string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.sql.Exec(`
UPDATE shares SET revoked_at = ?, updated_at = ?, token_hash = ''
WHERE id = ? AND owner_user_id = ? AND revoked_at = ''`, now, now, id, ownerUserID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) InsertShareAudit(shareID, action, actorUserID, detail string) error {	_, err := d.sql.Exec(`
INSERT INTO share_audit (id, share_id, action, actor_user_id, detail, created_at)
VALUES (?, ?, ?, ?, ?, ?)`,
		newID("aud"), shareID, action, actorUserID, detail, time.Now().UTC().Format(time.RFC3339))
	return err
}
