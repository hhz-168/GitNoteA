package service

import (
	"errors"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/model"
)

func TestPathInShareScope(t *testing.T) {
	cases := []struct {
		typ, target, req string
		want             bool
	}{
		{"note", "a/b.md", "a/b.md", true},
		{"note", "a/b.md", "a/c.md", false},
		{"notebook", "保險", "保險/我的保險.md", true},
		{"notebook", "保險", "保險/子夾/x.md", true},
		{"notebook", "保險", "其他/x.md", false},
		{"notebook", "保險", "保險", true},
		{"notebook", "保險", "../保險/x.md", false},
	}
	for _, c := range cases {
		got := PathInShareScope(c.typ, c.target, c.req)
		if got != c.want {
			t.Fatalf("PathInShareScope(%q,%q,%q)=%v want %v", c.typ, c.target, c.req, got, c.want)
		}
	}
}

func TestShareCreatePublicAndRevoke(t *testing.T) {
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	u, conn, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID: "gitea", ProviderType: "gitea", Host: "git.example",
		RemoteUserID: "1", Login: "alice", EncAccessToken: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := db.UpsertWorkspace(appdb.Workspace{
		UserID: u.ID, ConnectionID: conn.ID, RepoFullName: "alice/notes",
		CloneURL: "https://git.example/alice/notes.git", Branch: "main", LocalPath: "/tmp/x",
	})
	if err != nil {
		t.Fatal(err)
	}

	svc := NewShareService(db, true, true, "_private")
	info, token, err := svc.CreateShare(u.ID, ws.ID, model.CreateShareRequest{
		TargetType: "notebook",
		TargetPath: "保險",
		Access:     "public",
	})
	if err != nil || token == "" || info.ID == "" {
		t.Fatalf("CreateShare public failed: info=%+v token=%q err=%v", info, token, err)
	}
	rec, err := svc.ResolvePublicShare(token)
	if err != nil || rec.ID != info.ID {
		t.Fatalf("ResolvePublicShare failed: %+v err=%v", rec, err)
	}
	_, _, err = svc.CreateShare(u.ID, ws.ID, model.CreateShareRequest{
		TargetType: "note", TargetPath: "_private/secret.md", Access: "public",
	})
	if !errors.Is(err, ErrSharePrivatePath) {
		t.Fatalf("expected ErrSharePrivatePath, got %v", err)
	}
	if err := svc.RevokeShare(u.ID, info.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResolvePublicShare(token); !errors.Is(err, ErrShareNotFound) {
		t.Fatalf("expected revoked token invalid, got %v", err)
	}
}

func TestOfficeShareCallbackRejectsWrite(t *testing.T) {
	svc, _ := newOfficeTestEnv(t, "http://localhost:8081", true)
	ref, err := svc.signRef(officeAudCallback, "local", "local", testNote, testFile, "shr_test", true, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	body := signDSBody(t, map[string]any{"status": float64(2), "key": "k", "url": "http://x/doc"})
	err = svc.HandleCallback(ref, body, "")
	if !errors.Is(err, ErrOfficeShareRO) {
		t.Fatalf("expected ErrOfficeShareRO, got %v", err)
	}
}
