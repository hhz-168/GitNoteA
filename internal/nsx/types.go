package nsx

import (
	"encoding/json"
	"errors"
)

// Config is the config.json member inside a Synology Note Station .nsx
// export. The .nsx file itself is a ZIP archive: config.json lists the
// archive member names that hold notebook / note / todo JSON documents,
// and attachments live in members named "file_<md5>".
type Config struct {
	Note     []string `json:"note"`
	Notebook []string `json:"notebook"`
	Todo     []string `json:"todo"`
	// Shortcut is an object ({id: [...], stack: [...], tag: [...]}) in
	// real exports, not a list. It is not needed for conversion.
	Shortcut json.RawMessage `json:"shortcut"`
}

type Notebook struct {
	ID    string `json:"-"`
	Title string `json:"title"`
	Stack string `json:"stack"`
	CTime int64  `json:"ctime"`
	MTime int64  `json:"mtime"`
}

type Attachment struct {
	MD5    string `json:"md5"`
	Name   string `json:"name"`
	Ref    string `json:"ref"`
	Source string `json:"source"`
	// Type is "image" / "binary" in older exports, a MIME type in others.
	Type   string `json:"type"`
	Ext    string `json:"ext"`
	Size   int64  `json:"size"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	CTime  int64  `json:"ctime"`
}

type Note struct {
	ID         string                `json:"-"`
	ParentID   string                `json:"parent_id"`
	Title      string                `json:"title"`
	Content    string                `json:"content"`
	Brief      string                `json:"brief"`
	Tag        []string              `json:"tag"`
	Attachment map[string]Attachment `json:"attachment"`
	CTime      int64                 `json:"ctime"`
	MTime      int64                 `json:"mtime"`
	Encrypt    bool                  `json:"encrypt"`
	SourceURL  string                `json:"source_url"`
	Latitude   *float64              `json:"latitude"`
	Longitude  *float64              `json:"longitude"`
}

type Todo struct {
	ID       string `json:"-"`
	ParentID string `json:"parent_id"`
	NoteID   string `json:"note_id"`
	Title    string `json:"title"`
	Star     bool   `json:"star"`
	Done     bool   `json:"done"`
	Comment  string `json:"comment"`
	Priority int    `json:"priority"`
	DueDate  int64  `json:"due_date"`
}

type Options struct {
	OutputDir    string
	IncludeTrash bool
	Frontmatter  bool
	// Overwrite allows replacing files from a previous conversion in the
	// same output folder instead of creating "name (2)" duplicates.
	// Duplicate titles within one run are still de-duplicated.
	Overwrite bool
	// AttachmentsDir is the folder name created inside each notebook
	// folder for images and files. Default "attachments".
	AttachmentsDir string
	// VaultRoot enables git-note managed asset mode when non-empty:
	// each note gets a stable noteId in frontmatter and attachments are
	// written to <VaultRoot>/attachments/<noteId>/<name>.
	VaultRoot string
	// SkipReportFile skips writing conversion-report.json into OutputDir.
	SkipReportFile bool
	// SkipOrphanAttachments counts orphan attachments in Report without
	// writing _orphan-attachments/ into OutputDir.
	SkipOrphanAttachments bool
	// MaxUncompressedBytes caps the total number of uncompressed bytes read
	// from the archive (JSON members + attachment payloads) to stop zip
	// bombs. Zero uses DefaultMaxUncompressedBytes.
	MaxUncompressedBytes int64
}

// DefaultMaxUncompressedBytes is used when Options.MaxUncompressedBytes is zero.
const DefaultMaxUncompressedBytes int64 = 32 << 30

// ErrArchiveTooLarge is returned when an archive exceeds MaxUncompressedBytes.
var ErrArchiveTooLarge = errors.New("nsx: uncompressed archive size exceeds the allowed limit")

type Warning struct {
	Kind    string `json:"kind"`
	Note    string `json:"note,omitempty"`
	NoteID  string `json:"note_id,omitempty"`
	Message string `json:"message"`
}

// Report is written to conversion-report.json in the output folder and
// summarised on stdout. Its main job is proving that images and files
// did not silently disappear during conversion.
type Report struct {
	Inputs []string `json:"inputs"`
	Output string   `json:"output"`

	Notebooks      int `json:"notebooks"`
	NotesFound     int `json:"notes_found"`
	NotesConverted int `json:"notes_converted"`
	NotesInTrash   int `json:"notes_in_trash"`
	NotesOrphaned  int `json:"notes_without_notebook"`
	NotesEncrypted int `json:"notes_encrypted"`
	NotesMissing   int `json:"notes_missing_from_archive"`
	Todos          int `json:"todos"`

	AttachmentsReferenced int   `json:"attachments_referenced"`
	AttachmentsCopied     int   `json:"attachments_copied"`
	AttachmentsMissing    int   `json:"attachments_missing"`
	AttachmentsOrphaned   int   `json:"attachments_orphaned_in_archive"`
	ThumbnailsSkipped     int   `json:"thumbnails_skipped"`
	AttachmentBytes       int64 `json:"attachment_bytes_copied"`

	UnresolvedInternalLinks int       `json:"unresolved_internal_links"`
	Warnings                []Warning `json:"warnings,omitempty"`
}

func (r *Report) warn(kind, noteTitle, noteID, msg string) {
	r.Warnings = append(r.Warnings, Warning{Kind: kind, Note: noteTitle, NoteID: noteID, Message: msg})
}

// HasProblems reports whether anything referenced by the notes could not
// be carried over. Used by the CLI's -strict flag.
func (r *Report) HasProblems() bool {
	return r.AttachmentsMissing > 0 || r.NotesMissing > 0 || r.NotesEncrypted > 0
}
