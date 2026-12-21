package enex

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/houzin/webnote/internal/importutil"
	"github.com/mattn/godown"
	enexdec "github.com/wormi4ok/evernote2md/encoding/enex"
)

// Options controls Evernote .enex conversion into a git-note vault.
type Options struct {
	// OutputDir is where .md notes are written (e.g. vault root or a subfolder).
	OutputDir string
	// VaultRoot is the vault root where managed attachments live:
	// <VaultRoot>/attachments/<noteId>/<filename>.
	// Defaults to OutputDir when empty.
	VaultRoot string
	// NotebookName is the optional notebook label recorded in frontmatter.
	NotebookName string
}

// Warning describes a non-fatal conversion issue for one note or attachment.
type Warning struct {
	Kind    string `json:"kind"`
	Note    string `json:"note,omitempty"`
	Message string `json:"message"`
}

// Report summarizes an .enex import run.
type Report struct {
	Notebooks             int       `json:"notebooks"`
	NotesFound            int       `json:"notes_found"`
	NotesConverted        int       `json:"notes_converted"`
	AttachmentsReferenced int       `json:"attachments_referenced"`
	AttachmentsCopied     int       `json:"attachments_copied"`
	AttachmentsMissing    int       `json:"attachments_missing"`
	AttachmentBytes       int64     `json:"attachment_bytes_copied"`
	Warnings              []Warning `json:"warnings,omitempty"`
}

func (r *Report) warn(kind, noteTitle, msg string) {
	r.Warnings = append(r.Warnings, Warning{Kind: kind, Note: noteTitle, Message: msg})
}

var (
	reEnMedia     = regexp.MustCompile(`(?is)<en-media\b([^>]*?)(?:/>|>\s*</en-media>)`)
	reAttrHash    = regexp.MustCompile(`(?i)\bhash\s*=\s*["']([^"']+)["']`)
	reAttrType    = regexp.MustCompile(`(?i)\btype\s*=\s*["']([^"']+)["']`)
	reInvalidChar = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)
	reSpaces      = regexp.MustCompile(`\s+`)
)

// ConvertFile reads an Evernote .enex file and writes Markdown notes + managed
// attachments into OutputDir / VaultRoot.
func ConvertFile(inputPath string, opts Options) (*Report, error) {
	f, err := os.Open(inputPath)
	if err != nil {
		return nil, fmt.Errorf("open .enex file: %w", err)
	}
	defer f.Close()
	return Convert(f, opts)
}

// Convert streams an Evernote .enex export from r and writes Markdown notes and
// git-note managed attachments (<VaultRoot>/attachments/<noteId>/<name>).
func Convert(r io.Reader, opts Options) (*Report, error) {
	if opts.OutputDir == "" {
		return nil, errors.New("output directory is required")
	}
	if opts.VaultRoot == "" {
		opts.VaultRoot = opts.OutputDir
	}
	if err := os.MkdirAll(opts.OutputDir, 0o755); err != nil {
		return nil, err
	}

	dec, err := enexdec.NewStreamDecoder(r)
	if err != nil {
		return nil, fmt.Errorf("parse .enex: %w", err)
	}

	report := &Report{Notebooks: 1}
	usedNames := map[string]bool{}
	// 既有檔案也要算進已用名稱，否則重試或沿用目錄時會默默覆蓋舊筆記。
	if entries, err := os.ReadDir(opts.OutputDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				usedNames[strings.ToLower(e.Name())] = true
			}
		}
	}

	for {
		var note enexdec.Note
		if err := dec.Next(&note); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return report, fmt.Errorf("read .enex note: %w", err)
		}
		report.NotesFound++
		if err := convertNote(&note, opts, usedNames, report); err != nil {
			report.warn("note_convert_failed", note.Title, err.Error())
			continue
		}
		report.NotesConverted++
	}
	return report, nil
}

type savedResource struct {
	relLink string
	name    string
	isImage bool
	used    bool
}

func convertNote(note *enexdec.Note, opts Options, usedNames map[string]bool, report *Report) error {
	noteID := importutil.NewNoteID()
	title := strings.TrimSpace(note.Title)
	if title == "" {
		title = "Untitled"
	}

	// Decode and persist all resources under <VaultRoot>/attachments/<noteId>/.
	resByHash := map[string]*savedResource{}
	var resOrder []*savedResource
	usedAttNames := map[string]bool{}

	for idx, res := range note.Resources {
		raw, err := decodeResourceData(res.Data)
		if err != nil || len(raw) == 0 {
			report.warn("attachment_decode_failed", title, fmt.Sprintf("resource #%d could not be decoded", idx+1))
			continue
		}
		sum := md5.Sum(raw)
		hashHex := strings.ToLower(hex.EncodeToString(sum[:]))

		name := strings.TrimSpace(res.Attributes.Filename)
		ext := filepath.Ext(name)
		if ext == "" {
			ext = extensionForMime(res.Mime, raw)
		}
		if name == "" {
			name = hashHex[:8] + ext
		} else if filepath.Ext(name) == "" && ext != "" {
			name += ext
		}
		name = importutil.UniqueAssetName(usedAttNames, importutil.ManagedAssetName(name, hashHex[:8]))

		absAtt := filepath.Join(opts.VaultRoot, "attachments", noteID, name)
		if err := os.MkdirAll(filepath.Dir(absAtt), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(absAtt, raw, 0o644); err != nil {
			return err
		}

		sr := &savedResource{
			relLink: "attachments/" + noteID + "/" + name,
			name:    name,
			isImage: strings.HasPrefix(strings.ToLower(res.Mime), "image/"),
		}
		resByHash[hashHex] = sr
		resOrder = append(resOrder, sr)
		report.AttachmentsCopied++
		report.AttachmentBytes += int64(len(raw))
	}

	// Rewrite <en-media hash="..."> tags to standard HTML <img> or <a> pointing
	// to attachments/<noteId>/<name> before passing to evernote2md's converter.
	contentHTML := string(note.Content)
	rewritten := reEnMedia.ReplaceAllStringFunc(contentHTML, func(tag string) string {
		report.AttachmentsReferenced++
		hm := reAttrHash.FindStringSubmatch(tag)
		if len(hm) < 2 {
			report.AttachmentsMissing++
			return "<em>(missing attachment)</em>"
		}
		hash := strings.ToLower(strings.TrimSpace(hm[1]))
		sr, ok := resByHash[hash]
		if !ok {
			report.AttachmentsMissing++
			report.warn("attachment_missing", title, "referenced resource hash "+hash+" not found in .enex")
			return "<em>(missing attachment)</em>"
		}
		sr.used = true
		if sr.isImage {
			return fmt.Sprintf(`<img src="%s" alt="%s" />`, sr.relLink, escapeHTMLAttr(sr.name))
		}
		// Check type attribute as fallback for image detection.
		if tm := reAttrType.FindStringSubmatch(tag); len(tm) >= 2 && strings.HasPrefix(strings.ToLower(tm[1]), "image/") {
			return fmt.Sprintf(`<img src="%s" alt="%s" />`, sr.relLink, escapeHTMLAttr(sr.name))
		}
		return fmt.Sprintf(`<a href="%s">%s</a>`, sr.relLink, escapeHTMLAttr(sr.name))
	})

	var mdBuf bytes.Buffer
	if err := godown.Convert(&mdBuf, strings.NewReader(rewritten), nil); err != nil {
		return fmt.Errorf("convert ENML to markdown: %w", err)
	}
	body := strings.TrimSpace(mdBuf.String())

	// Append any resources not referenced by <en-media> in the body.
	var extra []string
	for _, sr := range resOrder {
		if sr.used {
			continue
		}
		if sr.isImage {
			extra = append(extra, fmt.Sprintf("- ![%s](%s)", sr.name, sr.relLink))
		} else {
			extra = append(extra, fmt.Sprintf("- [%s](%s)", sr.name, sr.relLink))
		}
	}
	if len(extra) > 0 {
		body = strings.TrimRight(body, "\n") + "\n\n## Attachments\n\n" + strings.Join(extra, "\n")
	}

	var out strings.Builder
	out.WriteString(buildFrontmatter(noteID, title, note, opts.NotebookName))
	out.WriteString(body)
	if !strings.HasSuffix(body, "\n") {
		out.WriteString("\n")
	}

	fileName := uniqueName(usedNames, sanitizeName(title, "Untitled")+".md")
	absPath := filepath.Join(opts.OutputDir, fileName)
	if err := os.WriteFile(absPath, []byte(out.String()), 0o644); err != nil {
		return err
	}
	if ts, ok := parseEvernoteTime(note.Updated); ok {
		_ = os.Chtimes(absPath, ts, ts)
	} else if ts, ok := parseEvernoteTime(note.Created); ok {
		_ = os.Chtimes(absPath, ts, ts)
	}
	return nil
}

func buildFrontmatter(noteID, title string, note *enexdec.Note, notebook string) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("noteId: " + noteID + "\n")
	b.WriteString("title: " + yamlString(title) + "\n")
	if ts, ok := parseEvernoteTime(note.Created); ok {
		b.WriteString("created: " + ts.Format(time.RFC3339) + "\n")
	}
	if ts, ok := parseEvernoteTime(note.Updated); ok {
		b.WriteString("updated: " + ts.Format(time.RFC3339) + "\n")
	}
	if len(note.Tags) > 0 {
		b.WriteString("tags:\n")
		for _, tag := range note.Tags {
			tag = strings.TrimSpace(tag)
			if tag != "" {
				b.WriteString("  - " + yamlString(tag) + "\n")
			}
		}
	}
	if notebook != "" {
		b.WriteString("notebook: " + yamlString(notebook) + "\n")
	}
	if u := strings.TrimSpace(note.Attributes.SourceUrl); u != "" {
		b.WriteString("source_url: " + yamlString(u) + "\n")
	}
	b.WriteString("---\n\n")
	return b.String()
}

func decodeResourceData(d enexdec.Data) ([]byte, error) {
	cleaned := bytes.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, d.Content)
	if len(cleaned) == 0 {
		return nil, nil
	}
	if d.Encoding == "" || strings.EqualFold(d.Encoding, "base64") {
		if out, err := base64.StdEncoding.DecodeString(string(cleaned)); err == nil {
			return out, nil
		}
		return base64.RawStdEncoding.DecodeString(string(cleaned))
	}
	return d.Content, nil
}

func parseEvernoteTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"20060102T150405Z", time.RFC3339} {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts.UTC(), true
		}
	}
	return time.Time{}, false
}

func extensionForMime(mimeType string, data []byte) string {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if mt == "" && len(data) > 0 {
		mt = http.DetectContentType(data)
	}
	switch mt {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "application/pdf":
		return ".pdf"
	}
	if exts, err := mime.ExtensionsByType(mt); err == nil && len(exts) > 0 {
		return exts[0]
	}
	return ""
}

func sanitizeName(raw, fallback string) string {
	s := reInvalidChar.ReplaceAllString(strings.TrimSpace(raw), "_")
	s = reSpaces.ReplaceAllString(s, " ")
	s = strings.Trim(s, ". ")
	if s == "" {
		return fallback
	}
	if len([]rune(s)) > 120 {
		s = string([]rune(s)[:120])
	}
	return s
}

func uniqueName(used map[string]bool, name string) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	candidate := name
	for i := 2; used[strings.ToLower(candidate)]; i++ {
		candidate = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
	used[strings.ToLower(candidate)] = true
	return candidate
}

func escapeHTMLAttr(s string) string {
	r := strings.NewReplacer(`&`, `&amp;`, `"`, `&quot;`, `<`, `&lt;`, `>`, `&gt;`)
	return r.Replace(s)
}

func yamlString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
