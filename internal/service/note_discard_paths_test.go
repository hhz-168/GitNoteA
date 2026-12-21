package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/model"
)

func TestResolveNoteAssetVaultRel(t *testing.T) {
	cases := []struct {
		note, ref, want string
	}{
		{"food/pasta.md", "attachments/a.png", "food/attachments/a.png"},
		{"pasta.md", "attachments/a.png", "attachments/a.png"},
		{"food/pasta.md", "./attachments/x.jpg", "food/attachments/x.jpg"},
		{"food/pasta.md", "https://x/y.png", ""},
		{"food/pasta.md", "../escape.png", ""},
	}
	for _, c := range cases {
		got := resolveNoteAssetVaultRel(c.note, c.ref)
		if got != c.want {
			t.Fatalf("resolve(%q, %q)=%q want %q", c.note, c.ref, got, c.want)
		}
	}
}

type stubGitEngine struct {
	gitops.Engine
	head map[string][]byte
}

func (s *stubGitEngine) ReadHeadFile(_ context.Context, _ string, path string) ([]byte, bool, error) {
	data, ok := s.head[path]
	if !ok {
		return nil, false, nil
	}
	return data, true, nil
}

func TestCollectNoteDiscardPathsIncludesReferencedAttachments(t *testing.T) {
	repo := t.TempDir()
	noteRel := "food/pasta.md"
	attRel := "food/attachments/sauce.png"
	newAtt := "food/attachments/new.png"
	_ = os.MkdirAll(filepath.Join(repo, "food", "attachments"), 0o755)

	headNote := []byte("---\ntitle: Pasta\n---\n\n![x](attachments/sauce.png)\n")
	workNote := []byte("---\ntitle: Pasta\n---\n\n![x](attachments/sauce.png)\n![y](attachments/new.png)\n")
	_ = os.WriteFile(filepath.Join(repo, filepath.FromSlash(noteRel)), workNote, 0o644)
	_ = os.WriteFile(filepath.Join(repo, filepath.FromSlash(attRel)), []byte("png"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, filepath.FromSlash(newAtt)), []byte("new"), 0o644)

	stub := &stubGitEngine{head: map[string][]byte{noteRel: headNote}}
	changed := []model.GitChangedFile{
		{Path: noteRel, Status: "modified"},
		{Path: attRel, Status: "modified"},
		{Path: newAtt, Status: "untracked"},
		{Path: "other/note.md", Status: "modified"},
	}

	paths := collectNoteDiscardPaths(context.Background(), stub, repo, noteRel, changed)
	got := map[string]bool{}
	for _, p := range paths {
		got[p] = true
	}
	for _, want := range []string{noteRel, attRel, newAtt} {
		if !got[want] {
			t.Fatalf("missing %q in %#v", want, paths)
		}
	}
	if got["other/note.md"] {
		t.Fatalf("must not include unrelated dirty note: %#v", paths)
	}

	// 專屬 attachments/<id>/ 前綴也要收進來
	prefix := noteAssetDirPrefix(noteRel)
	idAtt := prefix + "capture.webp"
	changed = append(changed, model.GitChangedFile{Path: idAtt, Status: "untracked"})
	paths = collectNoteDiscardPaths(context.Background(), stub, repo, noteRel, changed)
	got = map[string]bool{}
	for _, p := range paths {
		got[p] = true
	}
	if !got[idAtt] {
		t.Fatalf("missing note-asset-dir file %q in %#v", idAtt, paths)
	}
}
