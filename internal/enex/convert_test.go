package enex

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/houzin/webnote/pkg/mdnote"
)

func TestConvertManagedAssets(t *testing.T) {
	imgBytes := []byte("\x89PNG\r\n\x1a\nfake-png-payload")
	sum := md5.Sum(imgBytes)
	hashHex := hex.EncodeToString(sum[:])
	imgB64 := base64.StdEncoding.EncodeToString(imgBytes)

	sample := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE en-export SYSTEM "http://xml.evernote.com/pub/evernote-export3.dtd">
<en-export export-date="20261218T000000Z" application="Evernote">
  <note>
    <title>測試筆記</title>
    <content><![CDATA[<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE en-note SYSTEM "http://xml.evernote.com/pub/enml2.dtd">
<en-note><div>Hello <b>Evernote</b></div><div><en-media type="image/png" hash="` + hashHex + `"/></div></en-note>]]></content>
    <created>20260102T030405Z</created>
    <updated>20260103T040506Z</updated>
    <tag>work</tag>
    <tag>synology</tag>
    <resource>
      <data encoding="base64">` + imgB64 + `</data>
      <mime>image/png</mime>
      <resource-attributes>
        <file-name>my photo (1).png</file-name>
      </resource-attributes>
    </resource>
  </note>
</en-export>`

	tmp := t.TempDir()
	report, err := Convert(strings.NewReader(sample), Options{
		OutputDir: tmp,
		VaultRoot: tmp,
	})
	if err != nil {
		t.Fatalf("Convert failed: %v", err)
	}
	if report.NotesConverted != 1 {
		t.Fatalf("expected 1 note converted, got %d", report.NotesConverted)
	}
	if report.AttachmentsCopied != 1 || report.AttachmentsMissing != 0 {
		t.Fatalf("unexpected attachment counts: copied=%d missing=%d", report.AttachmentsCopied, report.AttachmentsMissing)
	}

	mdBytes, err := os.ReadFile(filepath.Join(tmp, "測試筆記.md"))
	if err != nil {
		t.Fatalf("read output note: %v", err)
	}
	md := string(mdBytes)
	if !strings.Contains(md, "noteId: n") {
		t.Fatalf("expected managed noteId in frontmatter, got:\n%s", md)
	}
	if !strings.Contains(md, "attachments/n") || !strings.Contains(md, "/my_photo_1.png)") {
		t.Fatalf("expected managed attachment link in markdown, got:\n%s", md)
	}
	parsed, err := mdnote.ParseBytes(mdBytes, "x", "", time.Now())
	if err != nil {
		t.Fatalf("parse output note: %v", err)
	}
	if len(parsed.ReferencedAssets) != 1 || !strings.HasSuffix(parsed.ReferencedAssets[0], "/my_photo_1.png") {
		t.Fatalf("git-note parser should resolve the attachment ref, got %+v", parsed.ReferencedAssets)
	}

	entries, err := os.ReadDir(filepath.Join(tmp, "attachments"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 noteId folder under attachments/, got err=%v len=%d", err, len(entries))
	}
	attPath := filepath.Join(tmp, "attachments", entries[0].Name(), "my_photo_1.png")
	got, err := os.ReadFile(attPath)
	if err != nil {
		t.Fatalf("read managed attachment: %v", err)
	}
	if string(got) != string(imgBytes) {
		t.Fatalf("attachment payload mismatch")
	}

	// 同一輸出目錄再次匯入不可覆蓋既有筆記，應改用不重名的檔名。
	before := string(mdBytes)
	if _, err := Convert(strings.NewReader(sample), Options{OutputDir: tmp, VaultRoot: tmp}); err != nil {
		t.Fatalf("second Convert failed: %v", err)
	}
	if after, err := os.ReadFile(filepath.Join(tmp, "測試筆記.md")); err != nil || string(after) != before {
		t.Fatalf("existing note was overwritten or removed: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "測試筆記 (2).md")); err != nil {
		t.Fatalf("second note should use a non-clashing name: %v", err)
	}
}
