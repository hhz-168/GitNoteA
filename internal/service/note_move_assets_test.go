package service

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/pkg/ftsindex"
	"github.com/houzin/webnote/pkg/mdnote"
)

func newAssetTestVault(t *testing.T) (*VaultService, string, *ftsindex.Store) {
	t.Helper()
	vaultDir := t.TempDir()
	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := config.Config{
		Vault: config.VaultConfig{
			Path:       vaultDir,
			IgnoreDirs: []string{".obsidian", ".trash", "attachments"},
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      true,
			FolderPrefix: "_private",
		},
	}
	svc := NewVaultService(cfg, store, nil)
	return svc, vaultDir, store
}

func mustParseNote(t *testing.T, abs string) *mdnote.ParsedNote {
	t.Helper()
	raw, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mdnote.ParseBytes(raw, "", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestCreateNoteAndUploadUseCentralManagedDir(t *testing.T) {
	svc, vaultDir, store := newAssetTestVault(t)
	created, err := svc.CreateNote(model.SaveNoteRequest{
		Notebook: "旅遊",
		Title:    "東京",
		Content:  "行程",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	noteID := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(created.Path))).NoteID
	if !validNoteAssetID(noteID) {
		t.Fatalf("created note should have valid noteId, got %q", noteID)
	}

	att, err := svc.SaveUploadedAsset(created.Path, "pic.png", bytes.NewReader([]byte("png-data")), false)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := "attachments/" + noteID + "/"
	if !strings.HasPrefix(att.RelPath, wantPrefix) {
		t.Fatalf("upload should use central dir %q, got %q", wantPrefix, att.RelPath)
	}
	managedAbs := filepath.Join(vaultDir, "attachments", noteID, att.Name)
	if _, err := os.Stat(managedAbs); err != nil {
		t.Fatalf("managed file missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "旅遊", "attachments", noteID)); !os.IsNotExist(err) {
		t.Fatalf("should not create note-local managed dir, err=%v", err)
	}

	updated, err := svc.UpdateNote(created.Path, model.SaveNoteRequest{
		Title:        "東京",
		Content:      "![pic](" + att.RelPath + ")",
		ExpectedETag: created.ETag,
	}, false)
	if err != nil {
		t.Fatalf("UpdateNote after upload should keep noteId: %v", err)
	}
	if len(updated.Attachments) != 1 || updated.Attachments[0].RelPath != att.RelPath {
		t.Fatalf("attachments = %+v", updated.Attachments)
	}
	resolved, err := svc.ResolveAssetAbsPath(updated.Path, att.RelPath, false)
	if err != nil || resolved != managedAbs {
		t.Fatalf("resolved = %q err=%v want %q", resolved, err, managedAbs)
	}
	if got := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(updated.Path))).NoteID; got != noteID {
		t.Fatalf("noteId changed after update: %q != %q", got, noteID)
	}

	// 索引也要能看到附件
	_ = store
}

func TestUploadOnLegacyNoteDoesNotTouchNoteFileETag(t *testing.T) {
	svc, vaultDir, _ := newAssetTestVault(t)
	noteRel := "匯入/舊筆記.md"
	abs := filepath.Join(vaultDir, filepath.FromSlash(noteRel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	original := "---\ntitle: 舊筆記\n---\n\n匯入內容\n"
	if err := os.WriteFile(abs, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	etagBefore := mdnote.ComputeETag([]byte(original))

	att, err := svc.SaveUploadedAsset(noteRel, "photo.jpg", bytes.NewReader([]byte("jpg")), false)
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, _ := os.ReadFile(abs)
	if string(afterRaw) != original || mdnote.ComputeETag(afterRaw) != etagBefore {
		t.Fatalf("upload must not modify note file or ETag:\n%s", afterRaw)
	}
	legacyHash := noteAssetID(noteRel)
	if att.RelPath != "attachments/"+legacyHash+"/"+att.Name {
		t.Fatalf("legacy note upload path = %q", att.RelPath)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "attachments", legacyHash, att.Name)); err != nil {
		t.Fatalf("managed file missing: %v", err)
	}

	// 用上傳前的 ETag 儲存仍應成功，並把 noteId 固定成舊路徑雜湊
	updated, err := svc.UpdateNote(noteRel, model.SaveNoteRequest{
		Title:        "舊筆記",
		Content:      "![p](" + att.RelPath + ")",
		ExpectedETag: etagBefore,
	}, false)
	if err != nil {
		t.Fatalf("save with pre-upload etag failed: %v", err)
	}
	if got := mustParseNote(t, abs).NoteID; got != legacyHash {
		t.Fatalf("saved legacy note noteId = %q, want %q", got, legacyHash)
	}
	if len(updated.Attachments) != 1 {
		t.Fatalf("updated attachments = %+v", updated.Attachments)
	}
}

func TestMoveNoteKeepsManagedAttachmentsAndDeleteRestoresCleanly(t *testing.T) {
	svc, vaultDir, _ := newAssetTestVault(t)
	created, err := svc.CreateNote(model.SaveNoteRequest{
		Notebook: "甲",
		Title:    "筆記",
		Content:  "",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	noteID := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(created.Path))).NoteID
	att, err := svc.SaveUploadedAsset(created.Path, "pic.png", bytes.NewReader([]byte("png")), false)
	if err != nil {
		t.Fatal(err)
	}
	link := "![p](" + att.RelPath + ")"
	if _, err := svc.UpdateNote(created.Path, model.SaveNoteRequest{
		Title:        "筆記",
		Content:      link,
		ExpectedETag: created.ETag,
	}, false); err != nil {
		t.Fatal(err)
	}
	managedAbs := filepath.Join(vaultDir, "attachments", noteID, att.Name)

	moved, err := svc.MoveNote(created.Path, model.MoveNoteRequest{TargetNotebook: "乙"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if moved.Path != "乙/筆記.md" {
		t.Fatalf("moved path = %q", moved.Path)
	}
	raw, _ := os.ReadFile(filepath.Join(vaultDir, filepath.FromSlash(moved.Path)))
	if !strings.Contains(string(raw), link) {
		t.Fatalf("managed link should not be rewritten:\n%s", raw)
	}
	if mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(moved.Path))).NoteID != noteID {
		t.Fatal("noteId should stay the same after move")
	}
	if _, err := os.Stat(managedAbs); err != nil {
		t.Fatalf("managed file should stay at vault root: %v", err)
	}
	if len(moved.Attachments) != 1 {
		t.Fatalf("moved attachments = %+v", moved.Attachments)
	}

	// 搬到新目錄後再改名也要正常
	renamed, err := svc.MoveNote(moved.Path, model.MoveNoteRequest{TargetNotebook: "乙", NewTitle: "新名字"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Path != "乙/新名字.md" || len(renamed.Attachments) != 1 {
		t.Fatalf("renamed = %+v", renamed)
	}
	resolved, err := svc.ResolveAssetAbsPath(renamed.Path, att.RelPath, false)
	if err != nil || resolved != managedAbs {
		t.Fatalf("resolved after move = %q err=%v", resolved, err)
	}

	// 刪除時托管附件要進垃圾桶，還原後回來且連結不用改
	if err := svc.DeleteNote(renamed.Path, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(managedAbs); !os.IsNotExist(err) {
		t.Fatalf("managed dir should be removed from root on delete, err=%v", err)
	}
	items, err := svc.ListTrash(".trash", false)
	if err != nil || len(items) != 1 {
		t.Fatalf("trash = %+v err=%v", items, err)
	}
	if _, err := svc.GetNote(items[0].Path, false); err != nil {
		t.Fatalf("trash item note should still be readable: %v", err)
	}
	res, err := svc.RestoreTrash(items[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != renamed.Path {
		t.Fatalf("restore path = %q", res.Path)
	}
	if _, err := os.Stat(managedAbs); err != nil {
		t.Fatalf("managed file should be restored to root: %v", err)
	}
	restored, err := svc.GetNote(res.Path, false)
	if err != nil || len(restored.Attachments) != 1 {
		t.Fatalf("restored = %+v err=%v", restored, err)
	}
}

func TestMoveNoteAdoptsPortableAttachmentsWithSharedPreserved(t *testing.T) {
	svc, vaultDir, _ := newAssetTestVault(t)
	srcDir := filepath.Join(vaultDir, "匯入")
	attDir := filepath.Join(srcDir, "attachments")
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "only.png"), []byte("only"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "shared.png"), []byte("shared"), 0o644); err != nil {
		t.Fatal(err)
	}
	noteBody := "---\ntitle: 匯入筆記\n---\n\n![a](attachments/only.png)\n\n![b](attachments/shared.png)\n"
	if err := os.WriteFile(filepath.Join(srcDir, "匯入筆記.md"), []byte(noteBody), 0o644); err != nil {
		t.Fatal(err)
	}
	otherBody := "---\ntitle: 其他\n---\n\n![s](attachments/shared.png)\n"
	if err := os.WriteFile(filepath.Join(srcDir, "其他.md"), []byte(otherBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RebuildIndex(); err != nil {
		t.Fatal(err)
	}

	moved, err := svc.MoveNote("匯入/匯入筆記.md", model.MoveNoteRequest{TargetNotebook: "目標"}, false)
	if err != nil {
		t.Fatal(err)
	}
	noteID := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(moved.Path))).NoteID
	if !validNoteAssetID(noteID) {
		t.Fatalf("adopted noteId = %q", noteID)
	}
	raw, _ := os.ReadFile(filepath.Join(vaultDir, filepath.FromSlash(moved.Path)))
	text := string(raw)
	if !strings.Contains(text, "attachments/"+noteID+"/only.png") || !strings.Contains(text, "attachments/"+noteID+"/shared.png") {
		t.Fatalf("links should be rewritten to managed paths:\n%s", text)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "attachments", noteID, "only.png")); err != nil {
		t.Fatalf("exclusive asset should be moved into managed dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "attachments", noteID, "shared.png")); err != nil {
		t.Fatalf("shared asset should be copied into managed dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(attDir, "only.png")); !os.IsNotExist(err) {
		t.Fatalf("exclusive source should be moved away, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(attDir, "shared.png")); err != nil {
		t.Fatalf("shared source must remain: %v", err)
	}
	if len(moved.Attachments) != 2 {
		t.Fatalf("moved attachments = %+v", moved.Attachments)
	}
	other, err := svc.GetNote("匯入/其他.md", false)
	if err != nil || len(other.Attachments) != 1 {
		t.Fatalf("other note should still resolve shared asset: %+v err=%v", other, err)
	}
}

func TestMoveLegacyHashNoteAdoptsDirWithoutLinkRewrite(t *testing.T) {
	svc, vaultDir, _ := newAssetTestVault(t)
	noteRel := "舊/甲.md"
	abs := filepath.Join(vaultDir, filepath.FromSlash(noteRel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyID := noteAssetID(noteRel)
	localAssetDir := filepath.Join(vaultDir, "舊", "attachments", legacyID)
	if err := os.MkdirAll(localAssetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localAssetDir, "web.jpg"), []byte("web"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultDir, "舊", "attachments", "portable.png"), []byte("port"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "---\ntitle: 甲\n---\n\n![w](attachments/" + legacyID + "/web.jpg)\n\n![p](attachments/portable.png)\n"
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	moved, err := svc.MoveNote(noteRel, model.MoveNoteRequest{TargetNotebook: "新"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if moved.Path != "新/甲.md" {
		t.Fatalf("moved path = %q", moved.Path)
	}
	raw, _ := os.ReadFile(filepath.Join(vaultDir, filepath.FromSlash(moved.Path)))
	text := string(raw)
	if !strings.Contains(text, "attachments/"+legacyID+"/web.jpg") {
		t.Fatalf("legacy hash link must stay intact:\n%s", text)
	}
	if !strings.Contains(text, "attachments/"+legacyID+"/portable.png") {
		t.Fatalf("portable link should be rewritten into same managed noteId dir:\n%s", text)
	}
	if mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(moved.Path))).NoteID != legacyID {
		t.Fatal("noteId should adopt legacy path hash")
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "attachments", legacyID, "web.jpg")); err != nil {
		t.Fatalf("legacy dir should move to root managed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "attachments", legacyID, "portable.png")); err != nil {
		t.Fatalf("portable asset should be adopted into managed dir: %v", err)
	}
	if len(moved.Attachments) != 2 {
		t.Fatalf("attachments = %+v", moved.Attachments)
	}
}

func TestRenameNotebookKeepsAttachmentsAndUpdatesPaths(t *testing.T) {
	svc, vaultDir, store := newAssetTestVault(t)
	// 托管型筆記
	created, err := svc.CreateNote(model.SaveNoteRequest{
		Notebook: "專案",
		Title:    "主筆記",
		Content:  "",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	noteID := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(created.Path))).NoteID
	att, err := svc.SaveUploadedAsset(created.Path, "cover.png", bytes.NewReader([]byte("cover")), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateNote(created.Path, model.SaveNoteRequest{
		Title:        "主筆記",
		Content:      "![c](" + att.RelPath + ")",
		ExpectedETag: created.ETag,
	}, false); err != nil {
		t.Fatal(err)
	}

	// 匯入可攜式筆記（放在子資料夾）
	importDir := filepath.Join(vaultDir, "專案", "子目錄", "attachments")
	if err := os.MkdirAll(importDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(importDir, "pic.png"), []byte("pic"), 0o644); err != nil {
		t.Fatal(err)
	}
	importRel := "專案/子目錄/匯入.md"
	if err := os.WriteFile(filepath.Join(vaultDir, filepath.FromSlash(importRel)), []byte("---\ntitle: 匯入\n---\n\n![p](attachments/pic.png)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RebuildIndex(); err != nil {
		t.Fatal(err)
	}

	node, err := svc.RenameNotebook("專案", "計畫", false)
	if err != nil {
		t.Fatal(err)
	}
	if node.Path != "計畫" || node.Name != "計畫" {
		t.Fatalf("renamed node = %+v", node)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "專案")); !os.IsNotExist(err) {
		t.Fatalf("old folder should be gone, err=%v", err)
	}
	// 托管附件完全不動
	if _, err := os.Stat(filepath.Join(vaultDir, "attachments", noteID, att.Name)); err != nil {
		t.Fatalf("managed asset should not move: %v", err)
	}
	mainAbs := filepath.Join(vaultDir, "計畫", "主筆記.md")
	mainRaw, _ := os.ReadFile(mainAbs)
	if !strings.Contains(string(mainRaw), att.RelPath) || !strings.Contains(string(mainRaw), "notebook: 計畫") {
		t.Fatalf("main note content/frontmatter unexpected:\n%s", mainRaw)
	}
	mainDetail, err := svc.GetNote("計畫/主筆記.md", false)
	if err != nil || len(mainDetail.Attachments) != 1 {
		t.Fatalf("main detail = %+v err=%v", mainDetail, err)
	}
	// 可攜式附件跟著子樹移動，相對位置不變
	newImportRel := "計畫/子目錄/匯入.md"
	if _, err := os.Stat(filepath.Join(vaultDir, "計畫", "子目錄", "attachments", "pic.png")); err != nil {
		t.Fatalf("portable asset should move with subtree: %v", err)
	}
	importDetail, err := svc.GetNote(newImportRel, false)
	if err != nil || len(importDetail.Attachments) != 1 {
		t.Fatalf("import detail = %+v err=%v", importDetail, err)
	}
	if got := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(newImportRel))).NoteID; got != "" {
		t.Fatalf("imported note without noteId should not be modified: %q", got)
	}

	// FTS 索引路徑更新
	docs, _, err := store.List(ftsindex.ListFilter{IncludePrivate: true, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	gotPaths := map[string]bool{}
	for _, d := range docs {
		gotPaths[d.Path] = true
	}
	for _, want := range []string{"計畫/主筆記.md", newImportRel} {
		if !gotPaths[want] {
			t.Fatalf("index missing %q in %#v", want, gotPaths)
		}
	}
	for _, old := range []string{created.Path, importRel} {
		if gotPaths[old] {
			t.Fatalf("index still has old path %q", old)
		}
	}

	// 驗證錯誤情況
	if _, err := svc.RenameNotebook("計畫", "a/b", false); !errors.Is(err, ErrInvalidRelPath) {
		t.Fatalf("slash should be rejected, got %v", err)
	}
	if _, err := svc.RenameNotebook("計畫", "計畫", false); err != nil {
		t.Fatalf("same name should be no-op, got %v", err)
	}
	if err := os.MkdirAll(filepath.Join(vaultDir, "其他"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RenameNotebook("計畫", "其他", false); err == nil {
		t.Fatal("rename onto existing folder should fail")
	}
	if _, err := svc.RenameNotebook("不存在", "新", false); !errors.Is(err, ErrNoteNotFound) {
		t.Fatalf("missing source should be ErrNoteNotFound, got %v", err)
	}
}

func TestMoveNotebookRelocatesSubtree(t *testing.T) {
	svc, vaultDir, store := newAssetTestVault(t)
	created, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "專案/子目錄", Title: "主筆記", Content: ""}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(vaultDir, "封存"), 0o755); err != nil {
		t.Fatal(err)
	}

	node, err := svc.MoveNotebook("專案", "封存", false)
	if err != nil {
		t.Fatal(err)
	}
	if node.Path != "封存/專案" || node.Name != "專案" {
		t.Fatalf("moved node = %+v", node)
	}
	newRel := "封存/專案/子目錄/主筆記.md"
	raw, err := os.ReadFile(filepath.Join(vaultDir, filepath.FromSlash(newRel)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "notebook: 封存/專案/子目錄") {
		t.Fatalf("frontmatter notebook not updated:\n%s", raw)
	}
	docs, _, err := store.List(ftsindex.ListFilter{IncludePrivate: true, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].Path != newRel {
		t.Fatalf("index paths = %+v (old %q)", docs, created.Path)
	}

	// 搬回根目錄
	back, err := svc.MoveNotebook("封存/專案", "", false)
	if err != nil || back.Path != "專案" {
		t.Fatalf("move to root = %+v err=%v", back, err)
	}

	if _, err := svc.MoveNotebook("專案", "專案/子目錄", false); !errors.Is(err, ErrInvalidRelPath) {
		t.Fatalf("move into own subtree should be rejected, got %v", err)
	}
	if _, err := svc.MoveNotebook("專案", "專案", false); !errors.Is(err, ErrInvalidRelPath) {
		t.Fatalf("move into itself should be rejected, got %v", err)
	}
	if _, err := svc.MoveNotebook("專案", "不存在", false); !errors.Is(err, ErrNoteNotFound) {
		t.Fatalf("missing target should be ErrNoteNotFound, got %v", err)
	}
	if err := os.MkdirAll(filepath.Join(vaultDir, "封存", "專案"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.MoveNotebook("專案", "封存", false); err == nil {
		t.Fatal("move onto existing same-name folder should fail")
	}
}

func TestCrossNoteManagedAssetRefIsRejected(t *testing.T) {
	svc, vaultDir, _ := newAssetTestVault(t)
	a, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "", Title: "A", Content: ""}, false)
	if err != nil {
		t.Fatal(err)
	}
	idA := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(a.Path))).NoteID
	att, err := svc.SaveUploadedAsset(a.Path, "secret.png", bytes.NewReader([]byte("secret")), false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "", Title: "B", Content: ""}, false)
	if err != nil {
		t.Fatal(err)
	}
	ref := "attachments/" + idA + "/" + att.Name
	bUpdated, err := svc.UpdateNote(b.Path, model.SaveNoteRequest{
		Title:        "B",
		Content:      "![x](" + ref + ")",
		ExpectedETag: b.ETag,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(bUpdated.Attachments) != 0 {
		t.Fatalf("note B must not resolve note A's managed asset: %+v", bUpdated.Attachments)
	}
	if _, err := svc.ResolveAssetAbsPath(b.Path, ref, false); err == nil {
		t.Fatalf("cross-note managed ref %q should be rejected", ref)
	}
	idB := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(b.Path))).NoteID
	if _, ok := resolveAssetVaultRel(b.Path, idB, ref); ok {
		t.Fatal("resolveAssetVaultRel should reject cross-note managed ref")
	}
	if got := resolveNoteAssetVaultRelWithID(b.Path, idB, ref); got != "" {
		t.Fatalf("resolveNoteAssetVaultRelWithID should reject cross-note managed ref, got %q", got)
	}
	// 自己的托管附件仍正常
	if _, err := svc.ResolveAssetAbsPath(a.Path, ref, false); err != nil {
		t.Fatalf("owner note should still resolve its asset: %v", err)
	}
}

func TestDeleteNotebookTrashesAndRestoresManagedAssets(t *testing.T) {
	svc, vaultDir, _ := newAssetTestVault(t)
	created, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "專案", Title: "主筆記", Content: ""}, false)
	if err != nil {
		t.Fatal(err)
	}
	noteID := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(created.Path))).NoteID
	att, err := svc.SaveUploadedAsset(created.Path, "cover.png", bytes.NewReader([]byte("cover")), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateNote(created.Path, model.SaveNoteRequest{
		Title:        "主筆記",
		Content:      "![c](" + att.RelPath + ")",
		ExpectedETag: created.ETag,
	}, false); err != nil {
		t.Fatal(err)
	}
	managedAbs := filepath.Join(vaultDir, "attachments", noteID, att.Name)

	if err := svc.DeleteNotebook("專案", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(managedAbs); !os.IsNotExist(err) {
		t.Fatalf("managed dir should be moved into trash with notebook, err=%v", err)
	}
	items, err := svc.ListTrash(".trash", false)
	if err != nil || len(items) != 1 || items[0].ID == "" {
		t.Fatalf("trash = %+v err=%v", items, err)
	}
	res, err := svc.RestoreTrash(items[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != "專案" {
		t.Fatalf("restored path = %q", res.Path)
	}
	if _, err := os.Stat(managedAbs); err != nil {
		t.Fatalf("managed asset should be restored to root: %v", err)
	}
	detail, err := svc.GetNote("專案/主筆記.md", false)
	if err != nil || len(detail.Attachments) != 1 {
		t.Fatalf("restored note detail = %+v err=%v", detail, err)
	}
}

func TestDeleteNoteTrashesLegacyDirWithExplicitNoteID(t *testing.T) {
	svc, vaultDir, _ := newAssetTestVault(t)
	noteRel := "資料/舊.md"
	noteAbs := filepath.Join(vaultDir, filepath.FromSlash(noteRel))
	if err := os.MkdirAll(filepath.Dir(noteAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	explicitID := "n0123456789"
	legacyDir := filepath.Join(vaultDir, "資料", "attachments", explicitID)
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "pic.png"), []byte("pic"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "---\ntitle: 舊\nnoteId: " + explicitID + "\n---\n\n![p](attachments/" + explicitID + "/pic.png)\n"
	if err := os.WriteFile(noteAbs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := svc.DeleteNote(noteRel, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy asset dir should be trashed, err=%v", err)
	}
	items, err := svc.ListTrash(".trash", false)
	if err != nil || len(items) != 1 {
		t.Fatalf("trash = %+v err=%v", items, err)
	}
	res, err := svc.RestoreTrash(items[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := svc.GetNote(res.Path, false)
	if err != nil || len(restored.Attachments) != 1 {
		t.Fatalf("restored = %+v err=%v", restored, err)
	}
}

func TestMoveNoteAutoRenamesOnFilenameCollision(t *testing.T) {
	svc, vaultDir, _ := newAssetTestVault(t)
	a, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "甲", Title: "筆記", Content: "A"}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "乙", Title: "筆記", Content: "B"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.Path != "甲/筆記.md" || b.Path != "乙/筆記.md" {
		t.Fatalf("setup paths = %q / %q", a.Path, b.Path)
	}
	moved, err := svc.MoveNote(a.Path, model.MoveNoteRequest{TargetNotebook: "乙"}, false)
	if err != nil {
		t.Fatalf("move into folder with same filename should auto-rename: %v", err)
	}
	if moved.Path != "乙/筆記 (2).md" {
		t.Fatalf("auto-renamed path = %q", moved.Path)
	}
	if moved.Title != "筆記" || strings.TrimSpace(moved.Content) != "A" {
		t.Fatalf("moved content should be intact: %+v", moved)
	}
	orig, err := svc.GetNote("乙/筆記.md", false)
	if err != nil || strings.TrimSpace(orig.Content) != "B" {
		t.Fatalf("existing note must not be overwritten: %+v err=%v", orig, err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "甲", "筆記.md")); !os.IsNotExist(err) {
		t.Fatalf("source should be removed, err=%v", err)
	}

	// 第三篇同名再搬進去 → (3)
	c, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "丙", Title: "筆記", Content: "C"}, false)
	if err != nil {
		t.Fatal(err)
	}
	movedC, err := svc.MoveNote(c.Path, model.MoveNoteRequest{TargetNotebook: "乙"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if movedC.Path != "乙/筆記 (3).md" {
		t.Fatalf("third note path = %q", movedC.Path)
	}
}

func TestMoveNoteCollisionIsCaseInsensitiveAndKeepAssets(t *testing.T) {
	svc, vaultDir, _ := newAssetTestVault(t)
	a, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "src", Title: "Note", Content: ""}, false)
	if err != nil {
		t.Fatal(err)
	}
	noteID := mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(a.Path))).NoteID
	att, err := svc.SaveUploadedAsset(a.Path, "pic.png", bytes.NewReader([]byte("png")), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateNote(a.Path, model.SaveNoteRequest{
		Title:        "Note",
		Content:      "![p](" + att.RelPath + ")",
		ExpectedETag: a.ETag,
	}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "dst", Title: "NOTE", Content: "other"}, false); err != nil {
		t.Fatal(err)
	}
	// dst/NOTE.md 已存在；Linux 上大小寫不同不算衝突，但 macOS/Windows 會。模擬同目錄大小寫衝突的字面名稱
	if err := os.WriteFile(filepath.Join(vaultDir, "dst", "note.md"), []byte("---\ntitle: x\n---\n\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	moved, err := svc.MoveNote(a.Path, model.MoveNoteRequest{TargetNotebook: "dst"}, false)
	if err != nil {
		t.Fatalf("move should auto-rename: %v", err)
	}
	if moved.Path != "dst/Note (2).md" {
		t.Fatalf("case-insensitive collision path = %q", moved.Path)
	}
	if len(moved.Attachments) != 1 || moved.Attachments[0].RelPath != att.RelPath {
		t.Fatalf("attachments should follow noteId: %+v", moved.Attachments)
	}
	if mustParseNote(t, filepath.Join(vaultDir, filepath.FromSlash(moved.Path))).NoteID != noteID {
		t.Fatal("noteId should stay the same after collision rename")
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "attachments", noteID, att.Name)); err != nil {
		t.Fatalf("managed asset should not move: %v", err)
	}
}
