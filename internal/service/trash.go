package service

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/pkg/mdnote"
)

// trashManifestName 放在每個垃圾桶項目的根目錄，記錄刪除前的位置。
const trashManifestName = ".restore.json"

// trashNotebookManagedDir 是「刪除整個筆記本」時暫存托管附件（vault 根 attachments/<noteId>/）
// 的隱藏子目錄，放在垃圾桶的筆記本資料夾內。隱藏名稱可避免與使用者自己的 attachments 夾碰撞，
// 還原時再搬回共用根目錄；清空垃圾桶時隨資料夾一起刪除。
const trashNotebookManagedDir = ".managed-assets"

type trashManifest struct {
	Kind         string `json:"kind"` // note | notebook
	OriginalPath string `json:"originalPath"`
	DeletedAt    string `json:"deletedAt,omitempty"`
}

func writeTrashManifest(dir string, m trashManifest) error {
	if m.DeletedAt == "" {
		m.DeletedAt = time.Now().Format(time.RFC3339)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, trashManifestName), data, 0o644)
}

func readTrashManifest(dir string) (trashManifest, bool) {
	var m trashManifest
	data, err := os.ReadFile(filepath.Join(dir, trashManifestName))
	if err != nil {
		return m, false
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, false
	}
	if m.Kind != "note" && m.Kind != "notebook" {
		return m, false
	}
	return m, true
}

// trashOriginalPath 由 .trash/<項目>/... 的路徑反查刪除前的位置。
func (v *VaultService) trashOriginalPath(trashRel string) (string, bool) {
	parts := strings.Split(strings.Trim(filepath.ToSlash(trashRel), "/"), "/")
	if len(parts) < 2 || parts[0] != ".trash" || parts[1] == "" || strings.Contains(parts[1], "..") {
		return "", false
	}
	m, ok := readTrashManifest(filepath.Join(v.rootPath, ".trash", parts[1]))
	if !ok {
		return "", false
	}
	return m.OriginalPath, true
}

// EmptyTrash 永久刪除 .trash 第一層的項目。
// 未解鎖私密區時，私密項目與來源不明的舊項目會保留，避免在鎖住時刪到私密內容。
func (v *VaultService) EmptyTrash(privateUnlocked bool) (deleted int, kept int, err error) {
	trashRoot := filepath.Join(v.rootPath, ".trash")
	entries, err := os.ReadDir(trashRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if !privateUnlocked {
			desc := v.describeTrashEntry(trashRoot, entry)
			if !desc.Restorable || v.IsPrivatePath(desc.OriginalPath) {
				kept++
				continue
			}
		}
		if err := os.RemoveAll(filepath.Join(trashRoot, entry.Name())); err != nil {
			return deleted, kept, err
		}
		deleted++
	}
	return deleted, kept, nil
}

type trashEntryInfo struct {
	Restorable   bool
	Kind         string // note | notebook
	OriginalPath string
	NoteFile     string // 新格式：項目目錄裡的 .md 檔名
}

// describeTrashEntry 判斷 .trash 第一層的某個項目能不能還原、要還原到哪裡。
// 新格式有 .restore.json；舊版刪除的筆記與資料夾沒有紀錄，筆記用 frontmatter 的 notebook 推回去，資料夾放回根目錄。
func (v *VaultService) describeTrashEntry(parentAbs string, entry fs.DirEntry) trashEntryInfo {
	name := entry.Name()
	abs := filepath.Join(parentAbs, name)
	display := trashDisplayName(name)

	if entry.IsDir() {
		if m, ok := readTrashManifest(abs); ok {
			orig, err := cleanRestorePath(m.OriginalPath)
			if err != nil {
				return trashEntryInfo{}
			}
			info := trashEntryInfo{Restorable: true, Kind: m.Kind, OriginalPath: orig}
			if m.Kind == "note" {
				info.NoteFile = findTrashNoteFile(abs)
				if info.NoteFile == "" {
					return trashEntryInfo{}
				}
			}
			return info
		}
		if validNoteAssetID(display) || strings.HasSuffix(display, "_attachments") {
			return trashEntryInfo{}
		}
		orig, err := cleanRestorePath(display)
		if err != nil {
			return trashEntryInfo{}
		}
		return trashEntryInfo{Restorable: true, Kind: "notebook", OriginalPath: orig}
	}

	if !strings.EqualFold(filepath.Ext(name), ".md") {
		return trashEntryInfo{}
	}
	notebook := ""
	if raw, err := os.ReadFile(abs); err == nil {
		if parsed, err := mdnote.ParseBytes(raw, "", "", time.Now()); err == nil {
			notebook = strings.TrimSpace(parsed.Notebook)
		}
	}
	orig := display
	if notebook != "" {
		orig = strings.Trim(filepath.ToSlash(notebook), "/") + "/" + display
	}
	orig, err := cleanRestorePath(orig)
	if err != nil {
		return trashEntryInfo{}
	}
	return trashEntryInfo{Restorable: true, Kind: "note", OriginalPath: orig}
}

func findTrashNoteFile(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") && strings.EqualFold(filepath.Ext(e.Name()), ".md") {
			return e.Name()
		}
	}
	return ""
}

// cleanRestorePath 檢查還原目標：不能跳出 vault，也不能放進 .trash、.git 之類的隱藏目錄。
func cleanRestorePath(p string) (string, error) {
	cleaned := strings.Trim(filepath.ToSlash(strings.TrimSpace(p)), "/")
	if cleaned == "" || strings.Contains(cleaned, ":") {
		return "", ErrInvalidRelPath
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return "", ErrInvalidRelPath
		}
	}
	return cleaned, nil
}

// uniqueRestorePath 目標已存在時加上「(還原)」後綴，避免覆蓋現有檔案。
func (v *VaultService) uniqueRestorePath(rel string, isNote bool) string {
	ext := ""
	base := rel
	if isNote {
		ext = filepath.Ext(rel)
		base = strings.TrimSuffix(rel, ext)
	}
	candidate := rel
	for i := 1; ; i++ {
		abs, err := v.safeVaultAbsPath(candidate)
		if err != nil {
			return candidate
		}
		if _, err := os.Stat(abs); os.IsNotExist(err) {
			return candidate
		}
		suffix := " (還原)"
		if i > 1 {
			suffix = fmt.Sprintf(" (還原 %d)", i)
		}
		candidate = base + suffix + ext
	}
}

// RestoreTrash 把垃圾桶第一層的項目放回原位。原位置已有同名項目時，加上「(還原)」後綴。
func (v *VaultService) RestoreTrash(id string, privateUnlocked bool) (*model.RestoreTrashResult, error) {
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") || strings.HasPrefix(id, ".") {
		return nil, ErrInvalidRelPath
	}
	trashRoot := filepath.Join(v.rootPath, ".trash")
	entries, err := os.ReadDir(trashRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoteNotFound
		}
		return nil, err
	}
	var entry fs.DirEntry
	for _, e := range entries {
		if e.Name() == id {
			entry = e
			break
		}
	}
	if entry == nil {
		return nil, ErrNoteNotFound
	}

	desc := v.describeTrashEntry(trashRoot, entry)
	if !desc.Restorable {
		return nil, fmt.Errorf("%w: 這個項目沒有可還原的位置", ErrInvalidRelPath)
	}
	if v.IsPrivatePath(desc.OriginalPath) && !privateUnlocked {
		return nil, ErrPrivateLocked
	}

	srcAbs := filepath.Join(trashRoot, id)
	if desc.Kind == "notebook" {
		return v.restoreNotebook(srcAbs, desc)
	}
	return v.restoreNote(srcAbs, entry.IsDir(), desc)
}

// restoreNotebookManagedAssets 把刪除筆記本時暫存於垃圾桶的托管附件搬回 vault 根目錄 attachments/<noteId>/。
func (v *VaultService) restoreNotebookManagedAssets(nbAbs string) {
	managedRoot := filepath.Join(nbAbs, trashNotebookManagedDir)
	entries, err := os.ReadDir(managedRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !validNoteAssetID(e.Name()) {
			continue
		}
		if err := v.mergeDirInto(filepath.Join(managedRoot, e.Name()), v.managedAssetDir(e.Name())); err != nil {
			slog.Warn("restore notebook managed asset dir failed", "id", e.Name(), "err", err)
		}
	}
	_ = os.RemoveAll(managedRoot)
}

func (v *VaultService) restoreNotebook(srcAbs string, desc trashEntryInfo) (*model.RestoreTrashResult, error) {
	dstRel := v.uniqueRestorePath(desc.OriginalPath, false)
	dstAbs, err := v.safeVaultAbsPath(dstRel)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dstAbs), 0o755); err != nil {
		return nil, err
	}
	if err := os.Rename(srcAbs, dstAbs); err != nil {
		return nil, err
	}
	_ = os.Remove(filepath.Join(dstAbs, trashManifestName))
	v.restoreNotebookManagedAssets(dstAbs)

	_ = filepath.WalkDir(dstAbs, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p == dstAbs {
				return nil
			}
			lower := strings.ToLower(d.Name())
			if strings.HasPrefix(lower, ".") {
				return filepath.SkipDir
			}
			if _, ignored := v.ignoreDirs[lower]; ignored {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".md") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel, err := filepath.Rel(v.rootPath, p)
		if err != nil {
			return nil
		}
		if doc, err := v.buildIndexedDoc(p, filepath.ToSlash(rel)); err == nil {
			_ = v.store.Upsert(*doc)
		}
		return nil
	})
	if v.onSSE != nil {
		v.onSSE("index_rebuilt", dstRel)
	}
	return &model.RestoreTrashResult{Kind: "notebook", Path: dstRel}, nil
}

func (v *VaultService) restoreNote(srcAbs string, isDir bool, desc trashEntryInfo) (*model.RestoreTrashResult, error) {
	dstRel := v.uniqueRestorePath(desc.OriginalPath, true)
	dstAbs, err := v.safeVaultAbsPath(dstRel)
	if err != nil {
		return nil, err
	}
	dstDir := filepath.Dir(dstAbs)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return nil, err
	}

	noteSrc := srcAbs
	if isDir {
		noteSrc = filepath.Join(srcAbs, desc.NoteFile)
	}

	noteID := ""
	if raw, err := os.ReadFile(noteSrc); err == nil {
		dir := filepath.ToSlash(filepath.Dir(dstRel))
		if dir == "." {
			dir = ""
		}
		if parsed, parseErr := mdnote.ParseBytes(raw, "", dir, time.Now()); parseErr == nil && validNoteAssetID(parsed.NoteID) {
			noteID = parsed.NoteID
		}
	}

	if noteID != "" {
		// 新式筆記：noteId 穩定不變，直接搬回原檔；托管附件從垃圾桶搬回根目錄，
		// 其他可攜式附件維持相對路徑。內文連結完全不用改寫。
		if err := os.Rename(noteSrc, dstAbs); err != nil {
			return nil, err
		}
		if isDir {
			managedSrc := filepath.Join(srcAbs, "attachments", noteID)
			if _, statErr := os.Stat(managedSrc); statErr == nil {
				if err := v.mergeDirInto(managedSrc, v.managedAssetDir(noteID)); err != nil {
					return nil, err
				}
			}
			_ = filepath.WalkDir(srcAbs, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil || d.IsDir() || p == noteSrc || d.Name() == trashManifestName {
					return nil
				}
				rel, relErr := filepath.Rel(srcAbs, p)
				if relErr != nil {
					return nil
				}
				relSlash := filepath.ToSlash(rel)
				if strings.HasPrefix(relSlash, "attachments/"+noteID+"/") {
					return nil
				}
				restorePath := filepath.Join(dstDir, filepath.FromSlash(relSlash))
				if _, statErr := os.Stat(restorePath); statErr == nil {
					return nil
				}
				if mkErr := os.MkdirAll(filepath.Dir(restorePath), 0o755); mkErr != nil {
					return nil
				}
				_ = os.Rename(p, restorePath)
				return nil
			})
			_ = os.RemoveAll(srcAbs)
		}
	} else {
		// 舊式（無 noteId）：沿用原本 oldID → newID 改寫與目錄搬回流程
		oldID := noteAssetID(desc.OriginalPath)
		newID := noteAssetID(dstRel)
		idChanged := oldID != newID
		if idChanged && isDir {
			raw, err := os.ReadFile(noteSrc)
			if err != nil {
				return nil, err
			}
			fixed := strings.ReplaceAll(string(raw), "attachments/"+oldID+"/", "attachments/"+newID+"/")
			if _, err := mdnote.WriteFileAtomic(dstAbs, []byte(fixed)); err != nil {
				return nil, err
			}
			_ = os.Remove(noteSrc)
		} else if err := os.Rename(noteSrc, dstAbs); err != nil {
			return nil, err
		}

		if isDir {
			_ = filepath.WalkDir(srcAbs, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil || d.IsDir() || p == noteSrc || d.Name() == trashManifestName {
					return nil
				}
				rel, err := filepath.Rel(srcAbs, p)
				if err != nil {
					return nil
				}
				relSlash := filepath.ToSlash(rel)
				if idChanged {
					relSlash = strings.Replace(relSlash, "attachments/"+oldID+"/", "attachments/"+newID+"/", 1)
				}
				dst := filepath.Join(dstDir, filepath.FromSlash(relSlash))
				if _, err := os.Stat(dst); err == nil {
					return nil
				}
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return nil
				}
				_ = os.Rename(p, dst)
				return nil
			})
			_ = os.RemoveAll(srcAbs)
		}
	}

	if doc, err := v.buildIndexedDoc(dstAbs, dstRel); err == nil {
		_ = v.store.Upsert(*doc)
		if v.onSSE != nil {
			v.onSSE("note_updated", dstRel)
		}
	}
	return &model.RestoreTrashResult{Kind: "note", Path: dstRel}, nil
}
