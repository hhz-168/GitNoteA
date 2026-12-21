package nsx

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/houzin/webnote/internal/importutil"
)

type converter struct {
	opts   Options
	report *Report
	// usedPaths tracks output files (lower-cased, slash-separated,
	// relative to the output root) so duplicate titles never overwrite
	// each other, including on case-insensitive Windows filesystems.
	usedPaths map[string]bool
	// copiedAttachments caches "folder|md5" -> output file name.
	copiedAttachments map[string]string
	referencedMD5     map[string]bool
	orphanCopied      map[string]bool
}

// Convert converts one or more .nsx exports into a Markdown folder tree:
//
//	output/
//	  <Notebook>/
//	    <Note>.md
//	    attachments/<md5-prefix>-<original name>
//	  _Orphan/            notes whose notebook is not in the export
//	  _Trash/             trashed notes (unless IncludeTrash is false)
//	  _orphan-attachments/ files present in the archive but referenced
//	                       by no note, copied so nothing is lost
//	  conversion-report.json
func Convert(inputs []string, opts Options) (*Report, error) {
	if opts.OutputDir == "" {
		opts.OutputDir = "nsx-output"
	}
	if opts.AttachmentsDir == "" {
		opts.AttachmentsDir = "attachments"
	}
	if err := os.MkdirAll(opts.OutputDir, 0o755); err != nil {
		return nil, err
	}
	c := &converter{
		opts:              opts,
		report:            &Report{Inputs: inputs, Output: opts.OutputDir},
		usedPaths:         map[string]bool{},
		copiedAttachments: map[string]string{},
		referencedMD5:     map[string]bool{},
		orphanCopied:      map[string]bool{},
	}
	for _, input := range inputs {
		if err := c.convertFile(input); err != nil {
			return c.report, fmt.Errorf("%s: %w", input, err)
		}
	}

	if !opts.SkipReportFile {
		reportPath := filepath.Join(opts.OutputDir, "conversion-report.json")
		data, err := json.MarshalIndent(c.report, "", "  ")
		if err == nil {
			_ = os.WriteFile(reportPath, append(data, '\n'), 0o644)
		}
	}
	return c.report, nil
}

type archive struct {
	files map[string]*zip.File
	// remaining is the uncompressed-byte budget left while reading members.
	remaining int64
	// tooLarge is set when a member cannot be read without blowing the budget.
	tooLarge bool
}

func openArchive(name string, maxUncompressed int64) (*zip.ReadCloser, *archive, error) {
	rc, err := zip.OpenReader(name)
	if err != nil {
		return nil, nil, fmt.Errorf("open .nsx (zip) archive: %w", err)
	}
	if maxUncompressed <= 0 {
		maxUncompressed = DefaultMaxUncompressedBytes
	}
	a := &archive{files: map[string]*zip.File{}, remaining: maxUncompressed}
	for _, f := range rc.File {
		key := strings.TrimPrefix(path.Clean("/"+f.Name), "/")
		a.files[key] = f
		// Members are normally at the archive root, but tolerate a
		// wrapping folder by also indexing the base name.
		if base := path.Base(key); base != key {
			if _, exists := a.files[base]; !exists {
				a.files[base] = f
			}
		}
	}
	return rc, a, nil
}

func (a *archive) read(name string) ([]byte, bool) {
	f, ok := a.files[name]
	if !ok {
		return nil, false
	}
	if f.UncompressedSize64 > uint64(a.remaining) {
		a.tooLarge = true
		return nil, false
	}
	r, err := f.Open()
	if err != nil {
		return nil, false
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, a.remaining+1))
	if int64(len(data)) > a.remaining {
		a.tooLarge = true
		return nil, false
	}
	if err != nil {
		return nil, false
	}
	a.remaining -= int64(len(data))
	return data, true
}

// peek returns up to n leading bytes of a member plus its uncompressed size.
func (a *archive) peek(name string, n int) ([]byte, int64, bool) {
	f, ok := a.files[name]
	if !ok {
		return nil, 0, false
	}
	if a.remaining <= 0 || f.UncompressedSize64 > uint64(a.remaining) {
		a.tooLarge = true
		return nil, 0, false
	}
	r, err := f.Open()
	if err != nil {
		return nil, 0, false
	}
	defer r.Close()
	size := n
	if int64(size) > a.remaining {
		size = int(a.remaining)
	}
	buf := make([]byte, size)
	got, err := io.ReadFull(r, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, 0, false
	}
	a.remaining -= int64(got)
	return buf[:got], int64(f.UncompressedSize64), true
}

// copyTo streams a member to dst through a fixed-size buffer.
func (a *archive) copyTo(name, dst string) (int64, error) {
	f, ok := a.files[name]
	if !ok {
		return 0, os.ErrNotExist
	}
	if a.remaining <= 0 || f.UncompressedSize64 > uint64(a.remaining) {
		a.tooLarge = true
		return 0, ErrArchiveTooLarge
	}
	r, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	out, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	n, err := io.CopyBuffer(out, io.LimitReader(r, a.remaining+1), make([]byte, importutil.CopyBufferSize))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > a.remaining {
		err = ErrArchiveTooLarge
		a.tooLarge = true
	}
	if err == nil {
		a.remaining -= n
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return n, err
}

func (a *archive) readJSON(name string, v any) bool {
	data, ok := a.read(name)
	if !ok {
		return false
	}
	return json.Unmarshal(data, v) == nil
}

type noteRecord struct {
	note     Note
	folder   string // relative to output root, slash-separated
	fileName string
	relPath  string // folder/fileName
	noteID   string // git-note managed noteId (non-empty when VaultRoot is set)
	// assetNames tracks file names already used under attachments/<noteID>/.
	assetNames map[string]bool
	trash      bool
	orphan     bool
	notebook   string
	attachRel  map[string]string // md5 -> path relative to the note file, "" if missing
}

func (c *converter) convertFile(input string) error {
	rc, arc, err := openArchive(input, c.opts.MaxUncompressedBytes)
	if err != nil {
		return err
	}
	defer rc.Close()

	var config Config
	if !arc.readJSON("config.json", &config) {
		if arc.tooLarge {
			return ErrArchiveTooLarge
		}
		return fmt.Errorf("config.json not found or invalid; is this a Synology Note Station export?")
	}

	notebooks := map[string]Notebook{}
	notebookFolder := map[string]string{}
	usedFolders := map[string]string{} // lower folder -> notebook id
	for _, id := range config.Notebook {
		var nb Notebook
		if !arc.readJSON(id, &nb) {
			if arc.tooLarge {
				return ErrArchiveTooLarge
			}
			c.report.warn("notebook_missing", "", id, "notebook listed in config.json but not readable in archive")
			continue
		}
		nb.ID = id
		notebooks[id] = nb
		folder := sanitizeName(nb.Title, "Untitled notebook")
		// 根目錄的 attachments/ 是 git-note 託管附件保留目錄，筆記本不能同名。
		if strings.EqualFold(folder, "attachments") {
			folder = folder + " (notebook)"
		}
		if other, taken := usedFolders[strings.ToLower(folder)]; taken && other != id {
			folder = folder + " (" + shortID(id) + ")"
		}
		usedFolders[strings.ToLower(folder)] = id
		notebookFolder[id] = folder
	}
	c.report.Notebooks += len(notebooks)
	c.report.NotesFound += len(config.Note)

	// First pass: read notes and assign output paths, so internal
	// notestation:// links can be resolved by title in the second pass.
	var records []*noteRecord
	titleToPaths := map[string][]string{}
	for _, id := range config.Note {
		var note Note
		if !arc.readJSON(id, &note) {
			if arc.tooLarge {
				return ErrArchiveTooLarge
			}
			c.report.NotesMissing++
			c.report.warn("note_missing", "", id,
				"note listed in config.json but missing/unreadable in archive (often an encrypted note that was not exported)")
			continue
		}
		note.ID = id
		if isUntitled(note.Title) {
			if t := clipperTitle(note.Content); t != "" {
				note.Title = t
			}
		}
		if strings.TrimSpace(note.Title) == "" {
			note.Title = "Untitled"
		}
		rec := &noteRecord{note: note, attachRel: map[string]string{}}
		switch {
		case isTrash(note.ParentID):
			rec.trash = true
			rec.folder = "_Trash"
			rec.notebook = "_Trash"
			c.report.NotesInTrash++
		default:
			if folder, ok := notebookFolder[note.ParentID]; ok {
				rec.folder = folder
				rec.notebook = notebooks[note.ParentID].Title
			} else if len(notebooks) == 1 {
				// Single-notebook exports sometimes have a parent_id
				// that does not match the notebook member name.
				for nbID, folder := range notebookFolder {
					rec.folder = folder
					rec.notebook = notebooks[nbID].Title
				}
			} else {
				rec.orphan = true
				rec.folder = "_Orphan"
				rec.notebook = "_Orphan"
				c.report.NotesOrphaned++
				c.report.warn("note_orphaned", note.Title, id,
					"parent notebook "+note.ParentID+" not in export; placed in _Orphan")
			}
		}
		if rec.trash && !c.opts.IncludeTrash {
			continue
		}
		if c.opts.VaultRoot != "" {
			rec.noteID = importutil.NewNoteID()
		}
		rec.fileName = c.uniqueFileName(rec.folder, sanitizeName(note.Title, "Untitled"), ".md")
		rec.relPath = rec.folder + "/" + rec.fileName
		records = append(records, rec)
		titleToPaths[note.Title] = append(titleToPaths[note.Title], rec.relPath)
	}

	// Second pass: copy attachments, convert bodies, write notes.
	for _, rec := range records {
		if err := c.convertNote(arc, rec, titleToPaths); err != nil {
			return err
		}
		c.report.NotesConverted++
	}

	if err := c.convertTodos(arc, config); err != nil {
		return err
	}
	c.copyOrphanAttachments(arc)
	if arc.tooLarge {
		return ErrArchiveTooLarge
	}
	return nil
}

func (c *converter) convertNote(arc *archive, rec *noteRecord, titleToPaths map[string][]string) error {
	note := rec.note
	if note.Encrypt {
		c.report.NotesEncrypted++
		c.report.warn("note_encrypted", note.Title, note.ID,
			"note is marked encrypted; body may be empty or unreadable without Note Station")
	}

	// Copy attachments first so the HTML resolver knows what exists.
	refToRel := map[string]string{}
	refToName := map[string]string{}
	type attInfo struct {
		att Attachment
		rel string // relative to note, "" if missing
		ext string
	}
	var atts []attInfo
	keys := make([]string, 0, len(note.Attachment))
	for k := range note.Attachment {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		att := note.Attachment[k]
		c.report.AttachmentsReferenced++
		if att.MD5 != "" {
			c.referencedMD5[att.MD5] = true
		}
		rel, ext, err := c.copyAttachment(arc, rec, att)
		if err != nil {
			return err
		}
		if rel == "" {
			c.report.AttachmentsMissing++
			c.report.warn("attachment_missing", note.Title, note.ID,
				fmt.Sprintf("attachment %q (md5 %s) referenced but file_%s is not in the .nsx archive; re-export from Note Station", att.Name, att.MD5, att.MD5))
		}
		rec.attachRel[att.MD5] = rel
		if att.Ref != "" {
			refToRel[att.Ref] = rel
			refToName[att.Ref] = att.Name
		}
		atts = append(atts, attInfo{att: att, rel: rel, ext: ext})
	}

	resolve := func(ref string, isImage bool, text string) (string, bool) {
		if rel, ok := refToRel[ref]; ok {
			if rel == "" {
				return "#missing-attachment-" + ref, true
			}
			return rel, true
		}
		if strings.HasPrefix(ref, "notestation://") {
			// The ID in notestation:// links does not match the note
			// member name, so match by link text when it is unique.
			if paths := titleToPaths[text]; len(paths) == 1 {
				return relativeLink(rec.folder, paths[0]), true
			}
			c.report.UnresolvedInternalLinks++
			c.report.warn("internal_link_unresolved", note.Title, note.ID,
				"could not resolve internal link to "+fmt.Sprintf("%q", text)+" ("+ref+"); original link kept")
			return ref, true
		}
		return "", false
	}

	body := htmlToMarkdown(note.Content, resolve)

	// Attachments that are not inline in the body still get listed, so
	// PDFs and other files are reachable from the Markdown note.
	var extra []string
	for _, info := range atts {
		inline := info.att.Ref != "" && strings.Contains(note.Content, info.att.Ref)
		if inline {
			continue
		}
		name := info.att.Name
		if name == "" {
			name = "attachment"
		}
		if info.rel == "" {
			extra = append(extra, "- "+name+" *(missing from .nsx export)*")
		} else if isImageAttachment(info.att, info.ext) {
			extra = append(extra, "- !["+name+"]("+escapeURL(info.rel)+")")
		} else {
			extra = append(extra, "- ["+name+"]("+escapeURL(info.rel)+")")
		}
	}
	if len(extra) > 0 {
		body = strings.TrimRight(body, "\n") + "\n\n## Attachments\n\n" + strings.Join(extra, "\n") + "\n"
	}
	if note.Encrypt && strings.TrimSpace(body) == "" {
		body = "> This note was encrypted in Note Station and its content could not be converted.\n"
	}

	var out strings.Builder
	if c.opts.Frontmatter {
		out.WriteString(frontmatter(rec))
	}
	out.WriteString(body)

	absPath := filepath.Join(c.opts.OutputDir, filepath.FromSlash(rec.relPath))
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(absPath, []byte(out.String()), 0o644); err != nil {
		return err
	}
	if note.MTime > 0 {
		mtime := epochTime(note.MTime)
		_ = os.Chtimes(absPath, mtime, mtime)
	}
	return nil
}

// copyAttachment writes one attachment into <notebook>/attachments and
// returns its path relative to the note file. An empty path means the
// payload is missing from the archive.
func (c *converter) copyAttachment(arc *archive, rec *noteRecord, att Attachment) (string, string, error) {
	if att.MD5 == "" {
		return "", "", nil
	}
	managed := c.opts.VaultRoot != "" && rec.noteID != ""
	cacheKey := rec.folder + "|" + att.MD5
	if managed {
		cacheKey = rec.noteID + "|" + att.MD5
	}
	if name, ok := c.copiedAttachments[cacheKey]; ok {
		if managed {
			return "attachments/" + rec.noteID + "/" + name, filepath.Ext(name), nil
		}
		return c.opts.AttachmentsDir + "/" + name, filepath.Ext(name), nil
	}
	member := "file_" + att.MD5
	sniff, _, ok := arc.peek(member, 512)
	if !ok {
		return "", "", nil
	}
	// Clipped attachments sometimes carry percent-encoded names
	// ("Screenshot%202023.png"); decode so the file on disk and the
	// Markdown link agree after the renderer decodes the link.
	rawName := att.Name
	if decoded, err := url.PathUnescape(rawName); err == nil {
		rawName = decoded
	}
	name := sanitizeName(strings.TrimPrefix(rawName, "ns_attach_image_"), "attachment")
	ext := extensionFor(name, att.Type, sniff)
	if ext == "" && att.Ext != "" {
		ext = "." + strings.TrimPrefix(strings.ToLower(att.Ext), ".")
	}
	if filepath.Ext(name) == "" && ext != "" {
		name += ext
	}
	if len(att.MD5) >= 8 {
		name = att.MD5[:8] + "-" + name
	}
	var absPath string
	var relLink string
	if managed {
		if rec.assetNames == nil {
			rec.assetNames = map[string]bool{}
		}
		name = importutil.UniqueAssetName(rec.assetNames, importutil.ManagedAssetName(name, "attachment"))
		absPath = filepath.Join(c.opts.VaultRoot, "attachments", rec.noteID, name)
		relLink = "attachments/" + rec.noteID + "/" + name
	} else {
		name = c.uniqueFileName(rec.folder+"/"+c.opts.AttachmentsDir, strings.TrimSuffix(name, filepath.Ext(name)), filepath.Ext(name))
		absPath = filepath.Join(c.opts.OutputDir, filepath.FromSlash(rec.folder), c.opts.AttachmentsDir, name)
		relLink = c.opts.AttachmentsDir + "/" + name
	}
	written, err := arc.copyTo(member, absPath)
	if err != nil {
		return "", "", err
	}
	c.copiedAttachments[cacheKey] = name
	c.report.AttachmentsCopied++
	c.report.AttachmentBytes += written
	if att.Size > 0 && att.Size != written {
		c.report.warn("attachment_size_mismatch", rec.note.Title, rec.note.ID,
			fmt.Sprintf("attachment %q size in metadata is %d bytes but archive payload is %d bytes", att.Name, att.Size, written))
	}
	return relLink, filepath.Ext(name), nil
}

// copyOrphanAttachments copies file_* members that no note referenced.
// They may be leftovers, but copying them (and reporting the count) is
// safer than silently dropping files.
func (c *converter) copyOrphanAttachments(arc *archive) {
	var names []string
	for name := range arc.files {
		if strings.Contains(name, "/") {
			continue
		}
		if strings.HasPrefix(name, "file_thumb") {
			c.report.ThumbnailsSkipped++
			continue
		}
		if strings.HasPrefix(name, "file_") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		md5 := strings.TrimPrefix(name, "file_")
		if c.referencedMD5[md5] || c.orphanCopied[md5] {
			continue
		}
		sniff, size, ok := arc.peek(name, 512)
		if !ok || size == 0 {
			continue
		}
		if c.opts.SkipOrphanAttachments {
			c.orphanCopied[md5] = true
			c.report.AttachmentsOrphaned++
			c.report.warn("attachment_orphaned", "", "",
				"archive file "+name+" is not referenced by any note; skipped")
			continue
		}
		outName := name + sniffExtension(sniff)
		absPath := filepath.Join(c.opts.OutputDir, "_orphan-attachments", outName)
		written, err := arc.copyTo(name, absPath)
		if err != nil {
			continue
		}
		c.orphanCopied[md5] = true
		c.report.AttachmentsOrphaned++
		c.report.AttachmentBytes += written
		c.report.warn("attachment_orphaned", "", "",
			"archive file "+name+" is not referenced by any note; copied to _orphan-attachments/"+outName)
	}
}

func (c *converter) convertTodos(arc *archive, config Config) error {
	if len(config.Todo) == 0 {
		return nil
	}
	var todos []Todo
	for _, id := range config.Todo {
		var todo Todo
		if arc.readJSON(id, &todo) {
			todo.ID = id
			todos = append(todos, todo)
		} else if arc.tooLarge {
			return ErrArchiveTooLarge
		}
	}
	if len(todos) == 0 {
		return nil
	}
	c.report.Todos += len(todos)
	var b strings.Builder
	if c.opts.Frontmatter {
		b.WriteString("---\ntitle: 'Note Station Todos'\n---\n\n")
	}
	b.WriteString("# Note Station Todos\n\n")
	for _, t := range todos {
		mark := "[ ]"
		if t.Done {
			mark = "[x]"
		}
		line := "- " + mark + " " + t.Title
		if t.Star {
			line += " ⭐"
		}
		if t.DueDate > 0 {
			line += " (due " + epochTime(t.DueDate).Format("2006-01-02") + ")"
		}
		b.WriteString(line + "\n")
		if strings.TrimSpace(t.Comment) != "" {
			b.WriteString("  - " + strings.TrimSpace(t.Comment) + "\n")
		}
	}
	name := c.uniqueFileName("", "Todos", ".md")
	_ = os.WriteFile(filepath.Join(c.opts.OutputDir, name), []byte(b.String()), 0o644)
	return nil
}

func (c *converter) uniqueFileName(folder, stem, ext string) string {
	for i := 1; ; i++ {
		name := stem + ext
		if i > 1 {
			name = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		rel := name
		if folder != "" {
			rel = folder + "/" + name
		}
		key := strings.ToLower(rel)
		if c.usedPaths[key] {
			continue
		}
		if !c.opts.Overwrite {
			if _, err := os.Stat(filepath.Join(c.opts.OutputDir, filepath.FromSlash(rel))); err == nil {
				c.usedPaths[key] = true
				continue
			}
		}
		c.usedPaths[key] = true
		return name
	}
}

func frontmatter(rec *noteRecord) string {
	note := rec.note
	var b strings.Builder
	b.WriteString("---\n")
	if rec.noteID != "" {
		b.WriteString("noteId: " + rec.noteID + "\n")
	}
	b.WriteString("title: " + yamlString(note.Title) + "\n")
	if note.CTime > 0 {
		b.WriteString("created: " + epochTime(note.CTime).Format(time.RFC3339) + "\n")
	}
	if note.MTime > 0 {
		b.WriteString("updated: " + epochTime(note.MTime).Format(time.RFC3339) + "\n")
	}
	if len(note.Tag) > 0 {
		b.WriteString("tags:\n")
		for _, tag := range note.Tag {
			b.WriteString("  - " + yamlString(tag) + "\n")
		}
	}
	b.WriteString("notebook: " + yamlString(rec.notebook) + "\n")
	if note.SourceURL != "" {
		b.WriteString("source_url: " + yamlString(note.SourceURL) + "\n")
	}
	if note.Latitude != nil && note.Longitude != nil {
		b.WriteString(fmt.Sprintf("latitude: %v\nlongitude: %v\n", *note.Latitude, *note.Longitude))
	}
	b.WriteString("synology_id: " + yamlString(note.ID) + "\n")
	b.WriteString("---\n\n")
	return b.String()
}

func yamlString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func epochTime(v int64) time.Time {
	if v > 100_000_000_000 { // milliseconds
		return time.UnixMilli(v).UTC()
	}
	return time.Unix(v, 0).UTC()
}

func isTrash(parentID string) bool {
	return strings.HasSuffix(parentID, "#00000000")
}

func isUntitled(title string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	return t == "" || t == "untitled" || t == "untitled note"
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[len(id)-8:]
	}
	return id
}

func head(data []byte, n int) []byte {
	if len(data) > n {
		return data[:n]
	}
	return data
}

// relativeLink returns a Markdown link from a note in fromFolder to a
// target path relative to the output root.
func relativeLink(fromFolder, targetRel string) string {
	fromParts := strings.Split(strings.Trim(fromFolder, "/"), "/")
	targetParts := strings.Split(targetRel, "/")
	common := 0
	for common < len(fromParts) && common < len(targetParts)-1 &&
		fromParts[common] == targetParts[common] {
		common++
	}
	var parts []string
	for i := common; i < len(fromParts); i++ {
		if fromParts[i] != "" {
			parts = append(parts, "..")
		}
	}
	parts = append(parts, targetParts[common:]...)
	joined := strings.Join(parts, "/")
	// `#` 會被當成連結錨點、`%` 會讓後續百分比解讀出錯，一併跳脫。
	r := strings.NewReplacer("%", "%25", " ", "%20", "(", "%28", ")", "%29", "#", "%23")
	return r.Replace(joined)
}

// Inspect summarises an .nsx archive without converting it.
type InspectResult struct {
	Notebooks   int
	Notes       int
	Todos       int
	Attachments int // file_* payloads, excluding thumbnails
	Thumbnails  int
	Encrypted   int
	Trash       int
}

func Inspect(input string) (*InspectResult, error) {
	rc, arc, err := openArchive(input, 0)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	var config Config
	if !arc.readJSON("config.json", &config) {
		return nil, fmt.Errorf("config.json not found or invalid; is this a Synology Note Station export?")
	}
	res := &InspectResult{
		Notebooks: len(config.Notebook),
		Notes:     len(config.Note),
		Todos:     len(config.Todo),
	}
	for name := range arc.files {
		if strings.Contains(name, "/") {
			continue
		}
		switch {
		case strings.HasPrefix(name, "file_thumb"):
			res.Thumbnails++
		case strings.HasPrefix(name, "file_"):
			res.Attachments++
		}
	}
	for _, id := range config.Note {
		var note Note
		if arc.readJSON(id, &note) {
			if note.Encrypt {
				res.Encrypted++
			}
			if isTrash(note.ParentID) {
				res.Trash++
			}
		}
	}
	return res, nil
}
