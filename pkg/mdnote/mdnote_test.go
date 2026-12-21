package mdnote

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTitlePriorityFrontmatterAtxFilename(t *testing.T) {
	t.Run("frontmatter title wins over ATX", func(t *testing.T) {
		raw := []byte("---\ntitle: YAML標題\n---\n\n# 正文標題\n\n內容\n")
		parsed, err := ParseBytes(raw, "檔名", "nb", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Title != "YAML標題" {
			t.Fatalf("got %q", parsed.Title)
		}
	})

	t.Run("ATX when no frontmatter title", func(t *testing.T) {
		raw := []byte("---\ntags:\n  - a\n---\n\n前言\n\n## 次級標題\n\n內容\n")
		parsed, err := ParseBytes(raw, "檔名", "nb", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Title != "次級標題" {
			t.Fatalf("got %q", parsed.Title)
		}
	})

	t.Run("filename when no title and no ATX", func(t *testing.T) {
		raw := []byte("只有段落，沒有標題。\n")
		parsed, err := ParseBytes(raw, "檔名Fallback", "nb", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Title != "檔名Fallback" {
			t.Fatalf("got %q", parsed.Title)
		}
	})
}

func TestParseKeepsAutolinkEmails(t *testing.T) {
	raw := []byte("---\ntitle: account\n---\n\nhouzingm@gmail.com\n\n<houzin@msn.com>\n")
	parsed, err := ParseBytes(raw, "account", "nb", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(parsed.PlainText, "houzingm@gmail.com") {
		t.Fatalf("email autolink dropped from index text: %q", parsed.PlainText)
	}
	if !strings.Contains(parsed.PlainText, "houzin@msn.com") {
		t.Fatalf("angle autolink dropped from index text: %q", parsed.PlainText)
	}
}

func TestParseAndSerializeLosslessFrontmatter(t *testing.T) {
	raw := []byte(`---
created: 2024-07-19 10:16
modified: 2024-07-19 10:30
notebook: _private
private: true
sync: required
tags:
  - wmi
  - windows
title: sct.vpnplus.to 證書更新
---

富邦 \
![](attachments/21501721356172266.png)

[全球人壽.pdf](attachments/全球人壽-皮業績.pdf)
`)

	parsed, err := ParseBytes(raw, "fallback", "fallbackNB", time.Now())
	if err != nil {
		t.Fatalf("ParseBytes failed: %v", err)
	}
	if parsed.Title != "sct.vpnplus.to 證書更新" {
		t.Fatalf("unexpected title: %q", parsed.Title)
	}
	if len(parsed.Tags) != 2 || parsed.Tags[0] != "wmi" {
		t.Fatalf("unexpected tags: %+v", parsed.Tags)
	}
	if parsed.ThumbnailAsset != "attachments/21501721356172266.png" {
		t.Fatalf("unexpected thumbnail: %q", parsed.ThumbnailAsset)
	}
	if len(parsed.ReferencedAssets) != 2 {
		t.Fatalf("expected 2 referenced assets, got %+v", parsed.ReferencedAssets)
	}
	if parsed.ExtraMeta["private"] != true || parsed.ExtraMeta["sync"] != "required" {
		t.Fatalf("expected extra meta preserved, got %+v", parsed.ExtraMeta)
	}

	serialized, err := Serialize(
		raw,
		"新標題",
		"_private",
		parsed.Created,
		"2026-12-02 20:00",
		[]string{"wmi", "security"},
		"# 內容更新\n\n測試段落",
		false,
	)
	if err != nil {
		t.Fatalf("Serialize failed: %v", err)
	}
	textOut := string(serialized)
	if !strings.Contains(textOut, "private: true") || !strings.Contains(textOut, "sync: required") {
		t.Fatalf("custom frontmatter fields lost:\n%s", textOut)
	}
	if !strings.Contains(textOut, "title: 新標題") {
		t.Fatalf("updated title missing:\n%s", textOut)
	}

	tmpPath := filepath.Join(t.TempDir(), "test.md")
	etag, err := WriteFileAtomic(tmpPath, serialized)
	if err != nil || etag == "" {
		t.Fatalf("WriteFileAtomic failed: %v", err)
	}
}

func TestStarredFrontmatter(t *testing.T) {
	raw := []byte("---\ntitle: 收藏\nstarred: true\ntags:\n  - a\n---\n\n正文\n")
	parsed, err := ParseBytes(raw, "fallback", "nb", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.Starred {
		t.Fatal("expected starred=true")
	}
	if _, ok := parsed.ExtraMeta["starred"]; ok {
		t.Fatal("starred should not land in ExtraMeta")
	}

	out, err := Serialize(raw, parsed.Title, "nb", parsed.Created, parsed.Modified, parsed.Tags, parsed.Body, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "starred: true") {
		t.Fatalf("missing starred:\n%s", out)
	}

	cleared, err := Serialize(out, parsed.Title, "nb", parsed.Created, parsed.Modified, parsed.Tags, parsed.Body, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleared), "starred") {
		t.Fatalf("starred key should be removed:\n%s", cleared)
	}
}
