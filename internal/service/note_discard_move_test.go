package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/houzin/webnote/internal/gitops"
)

func initRepoWithFile(t *testing.T, repo string, files map[string]string) *gitops.Client {
	t.Helper()
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := gogit.PlainInit(repo, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		abs := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(rel); err != nil {
			t.Fatal(err)
		}
	}
	_, err = wt.Commit("init", &gogit.CommitOptions{
		Author: &object.Signature{Name: "t", Email: "t@example.com", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	return gitops.NewClient("", 5*time.Second)
}

func TestDiscardMovedNoteRestoresOrigin(t *testing.T) {
	repo := t.TempDir()
	oldRel := "old/dir/note.md"
	newRel := "new/note.md"
	oldContent := "---\ntitle: Note\nnoteId: n1a2b3c4d5e\n---\n\nhello\n"
	client := initRepoWithFile(t, repo, map[string]string{oldRel: oldContent})

	// 模擬 MoveNote：寫入新路徑、刪除舊路徑（不改 index）
	newAbs := filepath.Join(repo, filepath.FromSlash(newRel))
	_ = os.MkdirAll(filepath.Dir(newAbs), 0o755)
	if err := os.WriteFile(newAbs, []byte(oldContent), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(repo, filepath.FromSlash(oldRel)))

	ctx := context.Background()
	st, err := client.Status(ctx, repo, "repo", false)
	if err != nil {
		t.Fatal(err)
	}
	paths, origin := collectNoteDiscardPlan(ctx, client, repo, newRel, st.ChangedFiles)
	if origin != oldRel {
		t.Fatalf("origin=%q want %q (changed=%#v, paths=%#v)", origin, oldRel, st.ChangedFiles, paths)
	}
	if err := client.DiscardPaths(ctx, repo, paths); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(oldRel))); err != nil {
		t.Fatalf("origin note not restored: %v", err)
	}
	if _, err := os.Stat(newAbs); !os.IsNotExist(err) {
		t.Fatalf("moved note should be removed, stat err=%v", err)
	}
}

func TestDiscardMovedNoteWithoutNoteIDRestoresOrigin(t *testing.T) {
	repo := t.TempDir()
	oldRel := "old/note.md"
	newRel := "new/note.md"
	// 沒有 noteId 的舊筆記，在檔案系統直接改名／搬移（不經 MoveNote）
	content := "---\ntitle: Legacy\n---\n\nlegacy body\n"
	client := initRepoWithFile(t, repo, map[string]string{oldRel: content})

	newAbs := filepath.Join(repo, filepath.FromSlash(newRel))
	_ = os.MkdirAll(filepath.Dir(newAbs), 0o755)
	if err := os.WriteFile(newAbs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(repo, filepath.FromSlash(oldRel)))

	ctx := context.Background()
	st, err := client.Status(ctx, repo, "repo", false)
	if err != nil {
		t.Fatal(err)
	}
	paths, origin := collectNoteDiscardPlan(ctx, client, repo, newRel, st.ChangedFiles)
	if origin != oldRel {
		t.Fatalf("origin=%q want %q (paths=%#v)", origin, oldRel, paths)
	}
	if err := client.DiscardPaths(ctx, repo, paths); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(oldRel))); err != nil {
		t.Fatalf("origin note not restored: %v", err)
	}
	if _, err := os.Stat(newAbs); !os.IsNotExist(err) {
		t.Fatalf("moved note should be removed, stat err=%v", err)
	}
}

func TestDiscardMovedNoteRestoresLegacyAttachmentDir(t *testing.T) {
	repo := t.TempDir()
	id := "n1a2b3c4d5e"
	oldRel := "old/dir/note.md"
	newRel := "new/note.md"
	oldAtt := "old/dir/attachments/" + id + "/pic.png"
	managedAtt := "attachments/" + id + "/pic.png"
	noteBody := "---\ntitle: Note\nnoteId: " + id + "\n---\n\n![x](attachments/" + id + "/pic.png)\n"
	client := initRepoWithFile(t, repo, map[string]string{
		oldRel: noteBody,
		oldAtt: "PNGDATA",
	})

	// 模擬 MoveNote 把舊式 <筆記目錄>/attachments/<id>/ 併入根目錄托管位置
	newAbs := filepath.Join(repo, filepath.FromSlash(newRel))
	_ = os.MkdirAll(filepath.Dir(newAbs), 0o755)
	if err := os.WriteFile(newAbs, []byte(noteBody), 0o644); err != nil {
		t.Fatal(err)
	}
	managedAbs := filepath.Join(repo, filepath.FromSlash(managedAtt))
	_ = os.MkdirAll(filepath.Dir(managedAbs), 0o755)
	if err := os.WriteFile(managedAbs, []byte("PNGDATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(repo, filepath.FromSlash(oldRel)))
	_ = os.RemoveAll(filepath.Join(repo, "old", "dir", "attachments"))

	ctx := context.Background()
	st, err := client.Status(ctx, repo, "repo", false)
	if err != nil {
		t.Fatal(err)
	}
	paths, origin := collectNoteDiscardPlan(ctx, client, repo, newRel, st.ChangedFiles)
	if origin != oldRel {
		t.Fatalf("origin=%q want %q (paths=%#v)", origin, oldRel, paths)
	}
	if err := client.DiscardPaths(ctx, repo, paths); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(oldRel))); err != nil {
		t.Fatalf("origin note not restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(oldAtt))); err != nil {
		t.Fatalf("legacy attachment not restored: %v", err)
	}
	if _, err := os.Stat(managedAbs); !os.IsNotExist(err) {
		t.Fatalf("managed copy should be removed, stat err=%v", err)
	}
	if _, err := os.Stat(newAbs); !os.IsNotExist(err) {
		t.Fatalf("moved note should be removed, stat err=%v", err)
	}
}

func TestDiscardMovedNoteRestoresPortableAttachment(t *testing.T) {
	repo := t.TempDir()
	oldRel := "old/dir/note.md"
	newRel := "new/note.md"
	oldAtt := "old/dir/attachments/pic.png"
	id := "n1a2b3c4d5e"
	managedAtt := "attachments/" + id + "/pic.png"
	oldNote := "---\ntitle: Note\nnoteId: " + id + "\n---\n\n![x](attachments/pic.png)\n"
	client := initRepoWithFile(t, repo, map[string]string{
		oldRel: oldNote,
		oldAtt: "PNGDATA",
	})

	// 模擬跨目錄 MoveNote：可攜附件被納管搬到 attachments/<noteId>/、正文改寫、舊筆記/舊附件刪除
	newNote := "---\ntitle: Note\nnoteId: " + id + "\n---\n\n![x](attachments/" + id + "/pic.png)\n"
	newAbs := filepath.Join(repo, filepath.FromSlash(newRel))
	_ = os.MkdirAll(filepath.Dir(newAbs), 0o755)
	if err := os.WriteFile(newAbs, []byte(newNote), 0o644); err != nil {
		t.Fatal(err)
	}
	managedAbs := filepath.Join(repo, filepath.FromSlash(managedAtt))
	_ = os.MkdirAll(filepath.Dir(managedAbs), 0o755)
	if err := os.WriteFile(managedAbs, []byte("PNGDATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(repo, filepath.FromSlash(oldRel)))
	_ = os.Remove(filepath.Join(repo, filepath.FromSlash(oldAtt)))

	ctx := context.Background()
	st, err := client.Status(ctx, repo, "repo", false)
	if err != nil {
		t.Fatal(err)
	}
	paths, origin := collectNoteDiscardPlan(ctx, client, repo, newRel, st.ChangedFiles)
	if origin != oldRel {
		t.Fatalf("origin=%q want %q (paths=%#v)", origin, oldRel, paths)
	}
	if err := client.DiscardPaths(ctx, repo, paths); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(oldRel))); err != nil {
		t.Fatalf("origin note not restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(oldAtt))); err != nil {
		t.Fatalf("old portable attachment not restored: %v", err)
	}
	if _, err := os.Stat(managedAbs); !os.IsNotExist(err) {
		t.Fatalf("managed copy should be removed, stat err=%v", err)
	}
	if _, err := os.Stat(newAbs); !os.IsNotExist(err) {
		t.Fatalf("moved note should be removed, stat err=%v", err)
	}
}
