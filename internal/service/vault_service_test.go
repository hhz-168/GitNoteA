package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/pkg/ftsindex"
)

func TestVaultServiceCRUDAndPrivateIsolation(t *testing.T) {
	vaultDir := t.TempDir()

	// 建立一般筆記與附件
	insDir := filepath.Join(vaultDir, "保險", "attachments")
	if err := os.MkdirAll(insDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(insDir, "policy.pdf"), []byte("%PDF-1.4"), 0o644)
	_ = os.WriteFile(filepath.Join(vaultDir, "保險", "我的保險.md"), []byte(`---
created: 2020-01-01 10:00
modified: 2020-01-02 10:00
notebook: 保險
tags:
  - 醫療
title: 我的保險
---

保單內容 [policy.pdf](attachments/policy.pdf)
`), 0o644)

	// 建立私密筆記
	privDir := filepath.Join(vaultDir, "_private", "家 password")
	if err := os.MkdirAll(privDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(privDir, "bank.md"), []byte(`---
title: 銀行帳號密碼
---
超級機密 PIN 9999
`), 0o644)

	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := config.Config{
		Vault: config.VaultConfig{
			Path:       vaultDir,
			IgnoreDirs: []string{".obsidian", ".trash", "attachments"},
		},
		Auth: config.AuthConfig{
			Enabled:   true,
			Username:  "houzin",
			Password:  "pass123",
			JWTSecret: "secret-key",
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      true,
			FolderPrefix: "_private",
			PIN:          "888888",
			TTLMinutes:   15,
		},
	}

	svc := NewVaultService(cfg, store, nil)
	cnt, err := svc.RebuildIndex()
	if err != nil || cnt != 2 {
		t.Fatalf("expected 2 indexed notes, got %d, err=%v", cnt, err)
	}

	// 1. 未解鎖時讀取 _private 筆記應被拒絕
	if _, err := svc.GetNote("_private/家 password/bank.md", false); !errors.Is(err, ErrPrivateLocked) {
		t.Fatalf("expected ErrPrivateLocked, got %v", err)
	}

	// 2. 解鎖後可正常讀取
	privNote, err := svc.GetNote("_private/家 password/bank.md", true)
	if err != nil || privNote.Title != "銀行帳號密碼" {
		t.Fatalf("expected unlocked note, got %+v, err=%v", privNote, err)
	}

	// 3. 驗證附件解析與防止目錄穿越
	attAbs, err := svc.ResolveAssetAbsPath("保險/我的保險.md", "attachments/policy.pdf", false)
	if err != nil || !strings.HasSuffix(attAbs, "policy.pdf") {
		t.Fatalf("ResolveAssetAbsPath failed: %v", err)
	}
	if _, err := svc.ResolveAssetAbsPath("保險/我的保險.md", "../../etc/passwd", false); !errors.Is(err, ErrInvalidRelPath) {
		t.Fatalf("expected path traversal blocked, got %v", err)
	}

	// 4. 測試新增、ETag 衝突保護與安全移入 .trash
	created, err := svc.CreateNote(model.SaveNoteRequest{
		Notebook: "保險",
		Title:    "旅遊平安險",
		Tags:     []string{"日本", "旅遊"},
		Content:  "富士山投保紀錄",
	}, false)
	if err != nil {
		t.Fatalf("CreateNote failed: %v", err)
	}

	if _, err := svc.UpdateNote(created.Path, model.SaveNoteRequest{
		Title:        "旅遊平安險",
		Content:      "舊 ETag 測試",
		ExpectedETag: "stale-etag",
	}, false); !errors.Is(err, ErrETagConflict) {
		t.Fatalf("expected ErrETagConflict, got %v", err)
	}

	if err := svc.DeleteNote(created.Path, false); err != nil {
		t.Fatalf("DeleteNote failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(insDir, "policy.pdf")); err != nil {
		t.Fatalf("shared attachment should remain: %v", err)
	}
	trashEntries, _ := os.ReadDir(filepath.Join(vaultDir, ".trash"))
	if len(trashEntries) != 1 {
		t.Fatalf("expected deleted file moved to .trash, got %d entries", len(trashEntries))
	}
}

func TestDeleteNoteTrashesExclusiveImagesOnly(t *testing.T) {
	vaultDir := t.TempDir()
	attDir := filepath.Join(vaultDir, "新美齊", "attachments")
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "only-a.png"), []byte("png-a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "shared.png"), []byte("png-shared"), 0o644); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(vaultDir, "新美齊", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("甲.md", "---\ntitle: 甲\n---\n\n![](attachments/only-a.png)\n\n![](attachments/shared.png)\n")
	write("乙.md", "---\ntitle: 乙\n---\n\n![](attachments/shared.png)\n")

	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewVaultService(config.Config{
		Vault: config.VaultConfig{Path: vaultDir, IgnoreDirs: []string{".trash", "attachments"}},
	}, store, nil)
	if _, err := svc.RebuildIndex(); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteNote("新美齊/甲.md", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(attDir, "only-a.png")); !os.IsNotExist(err) {
		t.Fatalf("exclusive image should be removed, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(attDir, "shared.png")); err != nil {
		t.Fatalf("shared image should stay, err=%v", err)
	}
}

func TestDeleteNoteRemovesItsAssetDirectory(t *testing.T) {
	vaultDir := t.TempDir()
	noteRel := "新美齊/甲.md"
	if err := os.MkdirAll(filepath.Join(vaultDir, "新美齊"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultDir, noteRel), []byte("---\ntitle: 甲\n---\n\n![x](attachments/broken name.jpg)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	assetDir := filepath.Join(vaultDir, "新美齊", "attachments", noteAssetID(noteRel))
	if err := os.MkdirAll(assetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "Here TOKYO UENO.jpg"), []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewVaultService(config.Config{Vault: config.VaultConfig{Path: vaultDir}}, store, nil)
	if err := svc.DeleteNote(noteRel, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(assetDir); !os.IsNotExist(err) {
		t.Fatalf("note asset directory should be removed, err=%v", err)
	}
}

func TestDeleteNotebookMovesFolderAndNotes(t *testing.T) {
	vaultDir := t.TempDir()
	noteDir := filepath.Join(vaultDir, "旅遊", "attachments")
	if err := os.MkdirAll(noteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultDir, "旅遊", "東京.md"), []byte("---\ntitle: 東京\n---\n\n飯店\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noteDir, "hotel.jpg"), []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(vaultDir, "_private"), 0o755); err != nil {
		t.Fatal(err)
	}

	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewVaultService(config.Config{
		Vault:       config.VaultConfig{Path: vaultDir},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private"},
	}, store, nil)
	if _, err := svc.RebuildIndex(); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteNotebook("_private", true); err == nil {
		t.Fatal("expected private root deletion to be rejected")
	}
	if err := svc.DeleteNotebook("旅遊", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "旅遊")); !os.IsNotExist(err) {
		t.Fatalf("notebook folder should be gone, err=%v", err)
	}
	docs, _, err := store.List(ftsindex.ListFilter{IncludePrivate: true, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 0 {
		t.Fatalf("indexed notes should be removed, got %d", len(docs))
	}
	items, err := svc.ListTrash(".trash", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Name != "旅遊" || items[0].Kind != "folder" || !items[0].Restorable || items[0].OriginalPath != "旅遊" {
		t.Fatalf("trash listing = %+v", items)
	}

	res, err := svc.RestoreTrash(items[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "notebook" || res.Path != "旅遊" {
		t.Fatalf("restore result = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "旅遊", "東京.md")); err != nil {
		t.Fatalf("note should be back, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "旅遊", trashManifestName)); !os.IsNotExist(err) {
		t.Fatalf("manifest should be removed, err=%v", err)
	}
	docs, _, err = store.List(ftsindex.ListFilter{IncludePrivate: true, Limit: 20})
	if err != nil || len(docs) != 1 {
		t.Fatalf("restored notebook should be indexed again, docs=%d err=%v", len(docs), err)
	}
}

func TestEmptyTrashKeepsPrivateWhenLocked(t *testing.T) {
	vaultDir := t.TempDir()
	for _, nb := range []string{"工作", "_private/家 password"} {
		if err := os.MkdirAll(filepath.Join(vaultDir, nb), 0o755); err != nil {
			t.Fatal(err)
		}
		body := "---\ntitle: 甲\nnotebook: " + nb + "\n---\n\nx\n"
		if err := os.WriteFile(filepath.Join(vaultDir, nb, "甲.md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewVaultService(config.Config{
		Vault:       config.VaultConfig{Path: vaultDir, IgnoreDirs: []string{".trash", "attachments"}},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private"},
	}, store, nil)
	if _, err := svc.RebuildIndex(); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteNote("工作/甲.md", false); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteNote("_private/家 password/甲.md", true); err != nil {
		t.Fatal(err)
	}

	deleted, kept, err := svc.EmptyTrash(false)
	if err != nil || deleted != 1 || kept != 1 {
		t.Fatalf("locked empty: deleted=%d kept=%d err=%v", deleted, kept, err)
	}
	if left, _ := svc.ListTrash(".trash", true); len(left) != 1 {
		t.Fatalf("private item should remain, got %+v", left)
	}

	deleted, kept, err = svc.EmptyTrash(true)
	if err != nil || deleted != 1 || kept != 0 {
		t.Fatalf("unlocked empty: deleted=%d kept=%d err=%v", deleted, kept, err)
	}
	if left, _ := svc.ListTrash(".trash", true); len(left) != 0 {
		t.Fatalf("trash should be empty, got %+v", left)
	}
}

func TestRestoreNoteBringsImagesBackAndAvoidsOverwrite(t *testing.T) {
	vaultDir := t.TempDir()
	noteRel := "旅遊/東京.md"
	noteDir := filepath.Join(vaultDir, "旅遊")
	assetDir := filepath.Join(noteDir, "attachments", noteAssetID(noteRel))
	if err := os.MkdirAll(assetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\ntitle: 東京\nnotebook: 旅遊\n---\n\n![a](attachments/only.png)\n\n![b](attachments/" + noteAssetID(noteRel) + "/web.jpg)\n"
	if err := os.WriteFile(filepath.Join(vaultDir, noteRel), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noteDir, "attachments", "only.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "web.jpg"), []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewVaultService(config.Config{Vault: config.VaultConfig{Path: vaultDir, IgnoreDirs: []string{".trash", "attachments"}}}, store, nil)
	if _, err := svc.RebuildIndex(); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteNote(noteRel, false); err != nil {
		t.Fatal(err)
	}

	items, err := svc.ListTrash(".trash", false)
	if err != nil || len(items) != 1 || items[0].Kind != "note" || items[0].OriginalPath != noteRel {
		t.Fatalf("trash listing = %+v err=%v", items, err)
	}
	// 垃圾桶裡的筆記可直接開啟，圖片也能解析
	if _, err := svc.GetNote(items[0].Path, false); err != nil {
		t.Fatalf("trashed note should be readable: %v", err)
	}
	if _, err := svc.UpdateNote(items[0].Path, model.SaveNoteRequest{Title: "東京", Content: "x"}, false); err == nil {
		t.Fatal("trashed note must not be editable")
	}

	// 原位置被新筆記佔用時，還原成「(還原)」版本並帶著圖片
	if err := os.WriteFile(filepath.Join(vaultDir, noteRel), []byte("---\ntitle: 新的\n---\n\nnew\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := svc.RestoreTrash(items[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != "旅遊/東京 (還原).md" {
		t.Fatalf("restore path = %q", res.Path)
	}
	newID := noteAssetID(res.Path)
	restored, err := os.ReadFile(filepath.Join(vaultDir, filepath.FromSlash(res.Path)))
	if err != nil || !strings.Contains(string(restored), "attachments/"+newID+"/web.jpg") {
		t.Fatalf("links should point at the new asset dir: %v\n%s", err, restored)
	}
	for _, p := range []string{
		filepath.Join(noteDir, "attachments", "only.png"),
		filepath.Join(noteDir, "attachments", newID, "web.jpg"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("asset should be restored: %v", err)
		}
	}
	if left, _ := svc.ListTrash(".trash", false); len(left) != 0 {
		t.Fatalf("trash should be empty, got %+v", left)
	}
	if s, _ := os.ReadFile(filepath.Join(vaultDir, noteRel)); !strings.Contains(string(s), "new") {
		t.Fatal("existing note must stay untouched")
	}
}

// 私密區停用（Enabled=false）時，_private 只是一般資料夾：IsPrivatePath 為 false，未解鎖旗標也能讀寫
func TestVaultServicePrivateZoneDisabledTreatsPrivateFolderAsNormal(t *testing.T) {
	vaultDir := t.TempDir()
	privDir := filepath.Join(vaultDir, "_private", "家")
	if err := os.MkdirAll(privDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(privDir, "bank.md"), []byte("---\ntitle: 銀行\n---\n機密內容\n"), 0o644)

	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := config.Config{
		Vault: config.VaultConfig{Path: vaultDir, IgnoreDirs: []string{".obsidian", ".trash", "attachments"}},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      false,
			FolderPrefix: "_private",
			PIN:          "888888",
			TTLMinutes:   15,
		},
	}
	svc := NewVaultService(cfg, store, nil)
	if _, err := svc.RebuildIndex(); err != nil {
		t.Fatal(err)
	}

	if svc.IsPrivatePath("_private/家/bank.md") {
		t.Fatal("IsPrivatePath must be false when private zone is disabled")
	}
	// privateUnlocked=false 也不應被拒絕
	note, err := svc.GetNote("_private/家/bank.md", false)
	if err != nil || note.Title != "銀行" || note.IsPrivate {
		t.Fatalf("read without unlock should succeed, got %+v err=%v", note, err)
	}
	created, err := svc.CreateNote(model.SaveNoteRequest{Notebook: "_private/家", Title: "新筆記", Content: "x"}, false)
	if err != nil {
		t.Fatalf("create in _private without unlock should succeed: %v", err)
	}
	if _, err := svc.UpdateNote(created.Path, model.SaveNoteRequest{Title: "新筆記", Content: "y"}, false); err != nil {
		t.Fatalf("update in _private without unlock should succeed: %v", err)
	}
	hits, err := svc.Search("機密", false, 10)
	if err != nil || len(hits) == 0 || hits[0].IsPrivate {
		t.Fatalf("search should find note and not flag it private: %+v err=%v", hits, err)
	}
}
