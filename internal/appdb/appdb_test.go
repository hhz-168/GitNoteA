package appdb

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestAppDBLifecycle(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 1. 首次 OAuth 登入建立 user 與 connection
	u1, c1, err := db.UpsertOAuthUserAndConnection(UpsertOAuthParams{
		ProviderID:      "github",
		ProviderType:    "github",
		Host:            "github.com",
		RemoteUserID:    "10001",
		Login:           "alice",
		DisplayName:     "Alice",
		Email:           "alice@example.com",
		Avatar:          "https://example.com/a.png",
		EncAccessToken:  "v1:acc1",
		EncRefreshToken: "v1:ref1",
		TokenExpiresAt:  1700000000,
	})
	if err != nil {
		t.Fatalf("UpsertOAuthUserAndConnection create failed: %v", err)
	}
	if u1.ID == "" || c1.UserID != u1.ID {
		t.Fatalf("unexpected ids: user=%+v conn=%+v", u1, c1)
	}

	// 2. 用戶名稱改名但 (provider_id, remote_user_id) 相同 -> 應沿用同一 user_id
	u2, c2, err := db.UpsertOAuthUserAndConnection(UpsertOAuthParams{
		ProviderID:     "github",
		ProviderType:   "github",
		Host:           "github.com",
		RemoteUserID:   "10001",
		Login:          "alice-renamed",
		EncAccessToken: "v1:acc2",
	})
	if err != nil {
		t.Fatalf("UpsertOAuthUserAndConnection update failed: %v", err)
	}
	if u2.ID != u1.ID || c2.ID != c1.ID || c2.Login != "alice-renamed" || c2.EncRefreshToken != "v1:ref1" {
		t.Fatalf("expected same user and preserved refresh token, got user=%+v conn=%+v", u2, c2)
	}

	// 3. 設定私密區 PIN 雜湊
	if err := db.SetUserPrivatePINHash(u1.ID, "$2a$10$hash"); err != nil {
		t.Fatal(err)
	}
	gotU, err := db.GetUserByID(u1.ID)
	if err != nil || gotU.PrivatePINHash != "$2a$10$hash" {
		t.Fatalf("GetUserByID failed: %+v, err=%v", gotU, err)
	}

	// 4. 綁定 workspace
	ws, err := db.UpsertWorkspace(Workspace{
		UserID:       u1.ID,
		ConnectionID: c1.ID,
		RepoFullName: "alice/notes",
		CloneURL:     "https://github.com/alice/notes.git",
		Branch:       "main",
		IsPrivate:    true,
		LocalPath:    "/data/users/" + u1.ID + "/repo",
	})
	if err != nil || ws.RepoFullName != "alice/notes" || !ws.IsPrivate {
		t.Fatalf("UpsertWorkspace failed: %+v, err=%v", ws, err)
	}

	// 5. 斷開連接僅清除 Token，保留用戶與工作區
	if err := db.ClearConnectionTokens(u1.ID); err != nil {
		t.Fatal(err)
	}
	gotConn, err := db.GetConnectionByUserID(u1.ID)
	if err != nil || gotConn.EncAccessToken != "" || gotConn.EncRefreshToken != "" {
		t.Fatalf("expected cleared tokens, got %+v, err=%v", gotConn, err)
	}
	if _, err := db.GetWorkspaceByUserID(u1.ID); err != nil {
		t.Fatalf("workspace record should remain after disconnect: %v", err)
	}
	if _, err := db.GetUserByID("nonexistent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestAppDBMultiWorkspaceAndV1MigrationPreservesData(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "app.db")

	// 手動建立舊版 v1 schema（workspaces.user_id UNIQUE 且無 updated_at、users 無 active_workspace_id）
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	v1SQL := `
CREATE TABLE users (
	id TEXT PRIMARY KEY,
	created_at TEXT NOT NULL,
	private_pin_hash TEXT NOT NULL DEFAULT ''
);
CREATE TABLE connections (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	provider_id TEXT NOT NULL,
	provider_type TEXT NOT NULL,
	host TEXT NOT NULL,
	remote_user_id TEXT NOT NULL,
	login TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	email TEXT NOT NULL DEFAULT '',
	avatar TEXT NOT NULL DEFAULT '',
	enc_access_token TEXT NOT NULL DEFAULT '',
	enc_refresh_token TEXT NOT NULL DEFAULT '',
	token_expires_at INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(provider_id, remote_user_id)
);
CREATE TABLE workspaces (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
	connection_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
	repo_full_name TEXT NOT NULL,
	clone_url TEXT NOT NULL,
	branch TEXT NOT NULL,
	is_private INTEGER NOT NULL DEFAULT 1,
	local_path TEXT NOT NULL,
	created_at TEXT NOT NULL
);
INSERT INTO users (id, created_at, private_pin_hash) VALUES ('usr_1', '2026-12-04T10:00:00Z', 'hash1');
INSERT INTO connections (id, user_id, provider_id, provider_type, host, remote_user_id, login, enc_access_token, created_at, updated_at)
VALUES ('conn_1', 'usr_1', 'company-gitea', 'gitea', '192.168.8.8:30009', '1', 'houzin', 'v1:tok', '2026-12-04T10:00:00Z', '2026-12-04T10:00:00Z');
INSERT INTO workspaces (id, user_id, connection_id, repo_full_name, clone_url, branch, is_private, local_path, created_at)
VALUES ('ws_old', 'usr_1', 'conn_1', 'alice/repo-a', 'http://192.168.8.8:30009/alice/repo-a.git', 'main', 1, 'data/users/usr_1/repo', '2026-12-04T10:05:00Z');
`
	if _, err := rawDB.Exec(v1SQL); err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	// 1. 以新版 appdb.Open 開啟，應自動向後相容遷移並保留所有舊資料
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open migrated db failed: %v", err)
	}
	defer db.Close()

	u, err := db.GetUserByID("usr_1")
	if err != nil || u.PrivatePINHash != "hash1" || u.ActiveWorkspaceID != "ws_old" {
		t.Fatalf("user data or active_workspace_id lost on migration: %+v err=%v", u, err)
	}
	wsA, err := db.GetWorkspaceByUserID("usr_1")
	if err != nil || wsA.ID != "ws_old" || wsA.RepoFullName != "alice/repo-a" {
		t.Fatalf("workspace row lost on migration: %+v err=%v", wsA, err)
	}

	// 2. 同用戶可新增第二個 workspace 而不覆蓋舊紀錄
	wsB, err := db.UpsertWorkspace(Workspace{
		UserID:       "usr_1",
		ConnectionID: "conn_1",
		RepoFullName: "alice/repo-b",
		CloneURL:     "http://192.168.8.8:30009/alice/repo-b.git",
		Branch:       "main",
		IsPrivate:    true,
		LocalPath:    "data/users/usr_1/repos/conn_1/alice__repo-b--12345678",
	})
	if err != nil {
		t.Fatalf("insert second workspace failed: %v", err)
	}
	if wsB.ID == wsA.ID {
		t.Fatalf("expected distinct workspace ID for repo-b, got same %s", wsB.ID)
	}
	list, err := db.ListWorkspacesByUserID("usr_1")
	if err != nil || len(list) != 2 {
		t.Fatalf("expected 2 workspaces for usr_1, got %d err=%v", len(list), err)
	}
	if list[0].ID != wsB.ID {
		t.Fatalf("expected active workspace %s first, got %+v", wsB.ID, list)
	}

	// 3. 切回 ws_old，GetWorkspaceByUserID 應改回 ws_old
	if err := db.SetActiveWorkspace("usr_1", "ws_old"); err != nil {
		t.Fatalf("SetActiveWorkspace failed: %v", err)
	}
	cur, err := db.GetWorkspaceByUserID("usr_1")
	if err != nil || cur.ID != "ws_old" {
		t.Fatalf("expected ws_old active, got %+v err=%v", cur, err)
	}

	// 4. 冪等測試：再次 Open 不得報錯或遺失資料
	_ = db.Close()
	db2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("second Open failed: %v", err)
	}
	defer db2.Close()
	list2, err := db2.ListWorkspacesByUserID("usr_1")
	if err != nil || len(list2) != 2 {
		t.Fatalf("expected 2 workspaces after reopen, got %d err=%v", len(list2), err)
	}
}
