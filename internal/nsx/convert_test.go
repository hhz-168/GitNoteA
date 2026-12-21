package nsx

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// buildNSX writes a synthetic .nsx archive with the same layout Note
// Station produces: config.json, one JSON member per notebook/note and
// attachment payloads named file_<md5>.
func buildNSX(t *testing.T, members map[string]any, payloads map[string][]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.nsx")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, v := range members {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w, _ := zw.Create(name)
		_, _ = w.Write(data)
	}
	for name, data := range payloads {
		w, _ := zw.Create(name)
		_, _ = w.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func sampleNSX(t *testing.T) string {
	t.Helper()
	png := append([]byte("\x89PNG\r\n\x1a\n"), []byte("fake-png-data")...)
	pdf := []byte("%PDF-1.4 fake")
	members := map[string]any{
		"config.json": map[string]any{
			"notebook": []string{"nb1"},
			"note":     []string{"note1", "note2", "noteTrash", "noteMissing"},
			"todo":     []string{"todo1"},
			// Real exports store shortcut as an object, not a list.
			"shortcut": map[string]any{"id": []string{"x"}, "stack": []string{}, "tag": []string{}},
		},
		"nb1": map[string]any{"title": "工作筆記", "ctime": 1700000000, "mtime": 1700000100},
		"note1": map[string]any{
			"parent_id": "nb1",
			"title":     "會議記錄",
			"ctime":     1700000000,
			"mtime":     1700003600,
			"tag":       []string{"會議", "重要"},
			"content": `<div>第一行</div><div></div>` +
				`<div style="padding-left: 0px"><input class="syno-notestation-editor-checkbox">待辦一</div>` +
				`<div style="padding-left: 30px"><input class="syno-notestation-editor-checkbox syno-notestation-editor-checkbox-checked">子待辦</div>` +
				`<p><strong>粗體</strong> 與 <a href="https://example.com">連結</a></p>` +
				`<img class="syno-notestation-image-object" src="webman/3rdparty/NoteStation/images/transparent.gif" ref="ref-img-1">` +
				`<table><tr><th>名稱</th><th>值</th></tr><tr><td>a|b</td><td>1</td></tr></table>` +
				`<p>內部連結 <a href="notestation://remote/self/xyz">第二篇</a></p>`,
			"attachment": map[string]any{
				"a1": map[string]any{"md5": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "name": "截圖 1.png", "ref": "ref-img-1", "type": "image/png", "size": len(png)},
				"a2": map[string]any{"md5": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "name": "報告.pdf", "type": "application/pdf", "size": len(pdf)},
				"a3": map[string]any{"md5": "cccccccccccccccccccccccccccccccc", "name": "遺失的檔案.docx", "type": "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
			},
		},
		"note2": map[string]any{
			"parent_id": "nb1", "title": "第二篇", "content": "<div>內容</div>",
			"ctime": 1700000000, "mtime": 1700000000,
		},
		"noteTrash": map[string]any{
			"parent_id": "1027_#00000000", "title": "垃圾桶筆記", "content": "<div>bye</div>",
		},
		"todo1": map[string]any{"title": "買牛奶", "done": false, "star": true},
	}
	payloads := map[string][]byte{
		"file_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa":       png,
		"file_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb":       pdf,
		"file_thumb_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": []byte("thumb"),
		"file_dddddddddddddddddddddddddddddddd":       []byte("%PDF orphan"),
		// noteMissing and attachment cccc... intentionally absent.
	}
	return buildNSX(t, members, payloads)
}

// TestConvertManagedVault covers the git-note import mode: noteId in
// frontmatter, attachments under <vault>/attachments/<noteId>/ with link-safe
// names, and nothing written outside the notes besides those attachments.
func TestConvertManagedVault(t *testing.T) {
	vault := t.TempDir()
	report, err := Convert([]string{sampleNSX(t)}, Options{
		OutputDir: vault, VaultRoot: vault, Frontmatter: true,
		SkipReportFile: true, SkipOrphanAttachments: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.AttachmentsCopied != 2 || report.AttachmentsOrphaned != 1 {
		t.Errorf("copied=%d orphaned=%d, want 2/1", report.AttachmentsCopied, report.AttachmentsOrphaned)
	}
	for _, unwanted := range []string{"conversion-report.json", "_orphan-attachments", "_Trash"} {
		if _, err := os.Stat(filepath.Join(vault, unwanted)); err == nil {
			t.Errorf("%s should not be written in managed mode", unwanted)
		}
	}

	md, err := os.ReadFile(filepath.Join(vault, "工作筆記", "會議記錄.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(md)
	idx := strings.Index(text, "noteId: ")
	if idx < 0 {
		t.Fatalf("missing noteId frontmatter:\n%s", text)
	}
	noteID := strings.TrimSpace(strings.SplitN(text[idx+len("noteId: "):], "\n", 2)[0])
	wantLink := "attachments/" + noteID + "/aaaaaaaa-截圖_1.png"
	if !strings.Contains(text, "]("+wantLink+")") {
		t.Errorf("expected link %q in note:\n%s", wantLink, text)
	}
	if _, err := os.Stat(filepath.Join(vault, filepath.FromSlash(wantLink))); err != nil {
		t.Errorf("managed attachment not written: %v", err)
	}
	foundOrphanWarning := false
	for _, w := range report.Warnings {
		if w.Kind == "attachment_orphaned" {
			foundOrphanWarning = true
		}
	}
	if !foundOrphanWarning {
		t.Errorf("skipped orphan attachment must be reported as a warning, got %+v", report.Warnings)
	}
}

func TestConvertUncompressedBudget(t *testing.T) {
	big := strings.Repeat("<div>重複內容 repeat</div>", 2000)
	members := map[string]any{
		"config.json": map[string]any{"notebook": []string{"nb1"}, "note": []string{"note1"}},
		"nb1":         map[string]any{"title": "工作"},
		"note1":       map[string]any{"parent_id": "nb1", "title": "大筆記", "content": big},
	}
	path := buildNSX(t, members, nil)
	out := t.TempDir()
	_, err := Convert([]string{path}, Options{
		OutputDir:            out,
		VaultRoot:            out,
		Frontmatter:          true,
		SkipReportFile:       true,
		MaxUncompressedBytes: 1024,
	})
	if !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("expected ErrArchiveTooLarge, got %v", err)
	}
	if entries, _ := os.ReadDir(out); len(entries) != 0 {
		t.Errorf("budget failure must not leave output files, got %d entries", len(entries))
	}
}

func TestConvertSample(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	report, err := Convert([]string{sampleNSX(t)}, Options{
		OutputDir: out, IncludeTrash: true, Frontmatter: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.NotesConverted != 3 || report.NotesMissing != 1 {
		t.Errorf("notes converted=%d missing=%d, want 3/1", report.NotesConverted, report.NotesMissing)
	}
	if report.AttachmentsCopied != 2 || report.AttachmentsMissing != 1 {
		t.Errorf("attachments copied=%d missing=%d, want 2/1", report.AttachmentsCopied, report.AttachmentsMissing)
	}
	if report.AttachmentsOrphaned != 1 || report.ThumbnailsSkipped != 1 {
		t.Errorf("orphaned=%d thumbs=%d, want 1/1", report.AttachmentsOrphaned, report.ThumbnailsSkipped)
	}
	if !report.HasProblems() {
		t.Error("report should flag problems (missing attachment/note)")
	}

	md, err := os.ReadFile(filepath.Join(out, "工作筆記", "會議記錄.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(md)
	for _, want := range []string{
		"title: '會議記錄'",
		"- '會議'",
		"- [ ] 待辦一",
		"  - [x] 子待辦",
		"**粗體**",
		"![image](attachments/aaaaaaaa-截圖%201.png)",
		"| 名稱 | 值 |",
		`a\|b`,
		"[第二篇](第二篇.md)",
		"## Attachments",
		"[報告.pdf](attachments/bbbbbbbb-報告.pdf)",
		"遺失的檔案.docx *(missing from .nsx export)*",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("markdown missing %q\n---\n%s", want, s)
		}
	}
	if strings.Contains(s, "transparent.gif") {
		t.Errorf("transparent.gif placeholder leaked into markdown:\n%s", s)
	}
	for _, rel := range []string{
		"工作筆記/attachments/aaaaaaaa-截圖 1.png",
		"工作筆記/attachments/bbbbbbbb-報告.pdf",
		"_Trash/垃圾桶筆記.md",
		"_orphan-attachments/file_dddddddddddddddddddddddddddddddd.pdf",
		"Todos.md",
		"conversion-report.json",
	} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); err != nil {
			t.Errorf("expected output %s: %v", rel, err)
		}
	}
}

func TestInspect(t *testing.T) {
	res, err := Inspect(sampleNSX(t))
	if err != nil {
		t.Fatal(err)
	}
	if res.Notebooks != 1 || res.Notes != 4 || res.Todos != 1 || res.Trash != 1 {
		t.Errorf("unexpected inspect result: %+v", res)
	}
	if res.Attachments != 3 || res.Thumbnails != 1 {
		t.Errorf("attachments=%d thumbs=%d, want 3/1", res.Attachments, res.Thumbnails)
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		`a/b:c*d?e"f<g>h|i`: "a-b-c-d-e-f-g-h-i",
		"  筆記  標題  ":        "筆記 標題",
		"CON":               "CON_",
		"":                  "Untitled",
		"...":               "Untitled",
	}
	for in, want := range cases {
		if got := sanitizeName(in, "Untitled"); got != want {
			t.Errorf("sanitizeName(%q)=%q, want %q", in, got, want)
		}
	}
}
