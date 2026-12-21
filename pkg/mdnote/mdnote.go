package mdnote

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
)

const TimeLayout = "2006-01-02 15:04"

// ParsedNote 代表解析後的單篇 Markdown 筆記（保留未知 YAML 欄位以達無損寫回）
type ParsedNote struct {
	Title            string         `json:"title"`
	Notebook         string         `json:"notebook"`
	Created          string         `json:"created"`
	Modified         string         `json:"modified"`
	Tags             []string       `json:"tags"`
	Starred          bool           `json:"starred"`
	// NoteID 是筆記的永久識別碼（沿用附件目錄命名 n + 10 位十六進位）。
	// 托管型附件集中在 vault 根目錄 attachments/<noteId>/，搬移或改目錄都不用改連結。
	NoteID           string         `json:"noteId,omitempty"`
	ExtraMeta        map[string]any `json:"extraMeta,omitempty"`
	Body             string         `json:"content"`
	PlainText        string         `json:"-"`
	Excerpt          string         `json:"excerpt"`
	ThumbnailAsset   string         `json:"thumbnailAsset,omitempty"`
	ReferencedAssets []string       `json:"referencedAssets,omitempty"`
	ETag             string         `json:"etag"`
	rawYAMLNode      *yaml.Node     `json:"-"`
	hasFrontmatter   bool           `json:"-"`
}

var mdParser = goldmark.New(
	goldmark.WithExtensions(
		extension.GFM,
	),
)

// ComputeETag 計算原始位元組的 SHA-256 前 16 bytes 十六進位字串
func ComputeETag(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// ParseBytes 解析原始 Markdown 檔案內容（含選用之 YAML Frontmatter）
func ParseBytes(raw []byte, fallbackTitle, fallbackNotebook string, fallbackModTime time.Time) (*ParsedNote, error) {
	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	fmText, body, hasFM := splitFrontmatter(normalized)

	note := &ParsedNote{
		// 標題優先序：frontmatter title → 正文第一個 ATX 標題 → fallbackTitle（檔名）
		Title:          "",
		Notebook:       fallbackNotebook,
		Tags:           []string{},
		ExtraMeta:      map[string]any{},
		Body:           body,
		ETag:           ComputeETag(raw),
		hasFrontmatter: hasFM,
	}

	if hasFM && strings.TrimSpace(fmText) != "" {
		var docNode yaml.Node
		if err := yaml.Unmarshal([]byte(fmText), &docNode); err == nil && len(docNode.Content) > 0 {
			note.rawYAMLNode = &docNode
			var rawMap map[string]any
			if err := yaml.Unmarshal([]byte(fmText), &rawMap); err == nil {
				applyFrontmatterMap(note, rawMap)
			}
		}
	}

	if strings.TrimSpace(note.Title) == "" {
		if atx := firstATXHeading(body); atx != "" {
			note.Title = atx
		} else {
			note.Title = fallbackTitle
		}
	}
	if strings.TrimSpace(note.Notebook) == "" {
		note.Notebook = fallbackNotebook
	}
	if note.Created == "" && !fallbackModTime.IsZero() {
		note.Created = fallbackModTime.Format(TimeLayout)
	}
	if note.Modified == "" && !fallbackModTime.IsZero() {
		note.Modified = fallbackModTime.Format(TimeLayout)
	}

	plain, thumb, refs := extractMarkdownSignals([]byte(body))
	note.PlainText = plain
	note.Excerpt = truncateRunes(plain, 150)
	note.ThumbnailAsset = thumb
	note.ReferencedAssets = refs

	return note, nil
}

// ParseFile 從磁碟讀取並解析 .md 檔案
func ParseFile(absPath, relVaultPath string) (*ParsedNote, os.FileInfo, error) {
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, nil, err
	}
	raw, err := os.ReadFile(absPath)
	if err != nil {
		return nil, nil, err
	}

	relSlash := filepath.ToSlash(relVaultPath)
	base := filepath.Base(relSlash)
	fallbackTitle := strings.TrimSuffix(base, filepath.Ext(base))
	dir := filepath.ToSlash(filepath.Dir(relSlash))
	if dir == "." {
		dir = ""
	}

	parsed, err := ParseBytes(raw, fallbackTitle, dir, info.ModTime())
	if err != nil {
		return nil, nil, err
	}
	// 筆記本路徑以實際資料夾階層為準（支援 _private/家 password 等多層目錄，根目錄檔案為 ""）
	parsed.Notebook = dir
	return parsed, info, nil
}

// Serialize 將筆記結構無損序列化回含 YAML Frontmatter 的 Markdown 位元組。
// starred=false 時刪除 frontmatter 的 starred key（不寫 starred: false）。
// 既有 frontmatter 的未知欄位（例如 noteId）會原樣保留。
func Serialize(existingRaw []byte, title, notebook, created, modified string, tags []string, body string, starred bool) ([]byte, error) {
	return serialize(existingRaw, title, notebook, created, modified, tags, body, starred, "")
}

// SerializeWithNoteID 同 Serialize，但會把 noteId 寫入 frontmatter（空字串＝保留原本的）。
func SerializeWithNoteID(existingRaw []byte, title, notebook, created, modified string, tags []string, body string, starred bool, noteID string) ([]byte, error) {
	return serialize(existingRaw, title, notebook, created, modified, tags, body, starred, noteID)
}

func serialize(existingRaw []byte, title, notebook, created, modified string, tags []string, body string, starred bool, noteID string) ([]byte, error) {
	var rootMapNode *yaml.Node

	if len(existingRaw) > 0 {
		normalized := strings.ReplaceAll(string(existingRaw), "\r\n", "\n")
		fmText, _, hasFM := splitFrontmatter(normalized)
		if hasFM && strings.TrimSpace(fmText) != "" {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(fmText), &doc); err == nil && len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
				rootMapNode = doc.Content[0]
			}
		}
	}

	if rootMapNode == nil {
		rootMapNode = &yaml.Node{Kind: yaml.MappingNode}
	}

	if created == "" {
		created = time.Now().Format(TimeLayout)
	}
	if modified == "" {
		modified = time.Now().Format(TimeLayout)
	}

	upsertYAMLString(rootMapNode, "created", created)
	upsertYAMLString(rootMapNode, "modified", modified)
	if notebook != "" {
		upsertYAMLString(rootMapNode, "notebook", notebook)
	}
	upsertYAMLString(rootMapNode, "title", title)
	if len(tags) > 0 {
		upsertYAMLStringSlice(rootMapNode, "tags", cleanTags(tags))
	} else {
		removeYAMLKey(rootMapNode, "tags")
	}
	if starred {
		upsertYAMLBool(rootMapNode, "starred", true)
	} else {
		removeYAMLKey(rootMapNode, "starred")
	}
	if strings.TrimSpace(noteID) != "" {
		upsertYAMLString(rootMapNode, "noteId", strings.TrimSpace(noteID))
	}

	var fmBuf bytes.Buffer
	enc := yaml.NewEncoder(&fmBuf)
	enc.SetIndent(2)
	if err := enc.Encode(rootMapNode); err != nil {
		return nil, fmt.Errorf("encode frontmatter: %w", err)
	}
	_ = enc.Close()

	cleanBody := strings.ReplaceAll(body, "\r\n", "\n")
	cleanBody = strings.TrimLeft(cleanBody, "\n")

	var out bytes.Buffer
	out.WriteString("---\n")
	out.WriteString(strings.TrimRight(fmBuf.String(), "\n"))
	out.WriteString("\n---\n\n")
	out.WriteString(cleanBody)
	if !strings.HasSuffix(cleanBody, "\n") && cleanBody != "" {
		out.WriteString("\n")
	}
	return out.Bytes(), nil
}

// WriteFileAtomic 採用「暫存檔 -> fsync -> rename」原子寫入磁碟，避免與 Obsidian Sync 產生半寫入衝突
func WriteFileAtomic(absPath string, data []byte) (string, error) {
	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", dir, err)
	}

	tmpFile, err := os.CreateTemp(dir, ".webnote-tmp-*")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("write temp file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("close temp file: %w", err)
	}

	if err := os.Rename(tmpName, absPath); err != nil {
		return "", fmt.Errorf("atomic rename: %w", err)
	}
	cleanup = false
	return ComputeETag(data), nil
}

// firstATXHeading 取得正文第一個 ATX 標題文字（#～######）
func firstATXHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "#") {
			continue
		}
		level := 0
		for level < len(trimmed) && trimmed[level] == '#' {
			level++
		}
		if level < 1 || level > 6 {
			continue
		}
		if level < len(trimmed) {
			ch := trimmed[level]
			if ch != ' ' && ch != '\t' {
				continue
			}
		}
		title := strings.TrimSpace(trimmed[level:])
		title = strings.TrimRight(title, " \t#")
		title = strings.TrimSpace(title)
		if title != "" {
			return title
		}
	}
	return ""
}

func splitFrontmatter(content string) (fm string, body string, ok bool) {
	if !strings.HasPrefix(content, "---\n") {
		return "", content, false
	}
	rest := content[4:]
	idx := strings.Index(rest, "\n---\n")
	if idx >= 0 {
		fm = rest[:idx]
		body = strings.TrimPrefix(rest[idx+5:], "\n")
		return fm, body, true
	}
	if strings.HasSuffix(rest, "\n---") {
		fm = rest[:len(rest)-4]
		return fm, "", true
	}
	return "", content, false
}

func applyFrontmatterMap(note *ParsedNote, m map[string]any) {
	for k, v := range m {
		switch k {
		case "title":
			note.Title = stringifyYAMLVal(v)
		case "notebook":
			note.Notebook = stringifyYAMLVal(v)
		case "created":
			note.Created = stringifyYAMLVal(v)
		case "modified":
			note.Modified = stringifyYAMLVal(v)
		case "tags":
			note.Tags = parseTagsVal(v)
		case "starred":
			note.Starred = parseBoolVal(v)
		case "noteId":
			note.NoteID = stringifyYAMLVal(v)
		default:
			if v != nil {
				note.ExtraMeta[k] = v
			}
		}
	}
}

func stringifyYAMLVal(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(val)
	case time.Time:
		return val.Format(TimeLayout)
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", val))
	}
}

func parseTagsVal(v any) []string {
	if v == nil {
		return []string{}
	}
	switch val := v.(type) {
	case []any:
		out := make([]string, 0, len(val))
		for _, item := range val {
			s := stringifyYAMLVal(item)
			if s != "" {
				out = append(out, s)
			}
		}
		return cleanTags(out)
	case string:
		parts := strings.FieldsFunc(val, func(r rune) bool {
			return r == ',' || r == '，' || r == ';'
		})
		return cleanTags(parts)
	default:
		return []string{}
	}
}

func parseBoolVal(v any) bool {
	switch val := v.(type) {
	case bool:
		return val
	case string:
		s := strings.TrimSpace(strings.ToLower(val))
		return s == "true" || s == "yes" || s == "1"
	case int:
		return val != 0
	case int64:
		return val != 0
	case float64:
		return val != 0
	default:
		return false
	}
}

func cleanTags(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, t := range in {
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "#"))
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, exists := seen[key]; !exists {
			seen[key] = struct{}{}
			out = append(out, trimmed)
		}
	}
	return out
}

func upsertYAMLString(mapNode *yaml.Node, key, val string) {
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		if mapNode.Content[i].Value == key {
			mapNode.Content[i+1] = &yaml.Node{
				Kind:  yaml.ScalarNode,
				Tag:   "!!str",
				Value: val,
			}
			return
		}
	}
	mapNode.Content = append(mapNode.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val},
	)
}

func upsertYAMLBool(mapNode *yaml.Node, key string, val bool) {
	node := &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!bool",
		Value: "false",
	}
	if val {
		node.Value = "true"
	}
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		if mapNode.Content[i].Value == key {
			mapNode.Content[i+1] = node
			return
		}
	}
	mapNode.Content = append(mapNode.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		node,
	)
}

func upsertYAMLStringSlice(mapNode *yaml.Node, key string, vals []string) {
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, v := range vals {
		seq.Content = append(seq.Content, &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!str",
			Value: v,
		})
	}
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		if mapNode.Content[i].Value == key {
			mapNode.Content[i+1] = seq
			return
		}
	}
	mapNode.Content = append(mapNode.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		seq,
	)
}

func removeYAMLKey(mapNode *yaml.Node, key string) {
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		if mapNode.Content[i].Value == key {
			mapNode.Content = append(mapNode.Content[:i], mapNode.Content[i+2:]...)
			return
		}
	}
}

func extractMarkdownSignals(src []byte) (plainText string, firstImage string, refs []string) {
	reader := text.NewReader(src)
	doc := mdParser.Parser().Parse(reader)

	var textBuf strings.Builder
	refSet := map[string]struct{}{}

	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch node := n.(type) {
		case *ast.Image:
			if entering {
				dest := strings.TrimSpace(string(node.Destination))
				if isRelativeAsset(dest) {
					if firstImage == "" {
						firstImage = dest
					}
					if _, ok := refSet[dest]; !ok {
						refSet[dest] = struct{}{}
						refs = append(refs, dest)
					}
				}
			}
		case *ast.AutoLink:
			if entering {
				// 信箱與網址會被 Goldmark 轉成沒有子文字節點的自動連結，必須另外收錄標籤文字才能被搜尋
				textBuf.Write(node.Label(src))
				textBuf.WriteByte(' ')
			}
		case *ast.Link:
			if entering {
				dest := strings.TrimSpace(string(node.Destination))
				if isRelativeAsset(dest) {
					if _, ok := refSet[dest]; !ok {
						refSet[dest] = struct{}{}
						refs = append(refs, dest)
					}
				}
			}
		case *ast.Text:
			if entering {
				segment := string(node.Segment.Value(src))
				// 移除舊版 Synology Note 轉換常見的單獨反斜線硬換行殘留
				if segment != "\\" {
					textBuf.WriteString(segment)
				}
				if node.SoftLineBreak() || node.HardLineBreak() {
					textBuf.WriteByte(' ')
				}
			}
		case *ast.CodeSpan:
			if entering {
				for c := node.FirstChild(); c != nil; c = c.NextSibling() {
					if t, ok := c.(*ast.Text); ok {
						textBuf.Write(t.Segment.Value(src))
					}
				}
				return ast.WalkSkipChildren, nil
			}
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			if entering {
				lines := node.Lines()
				for i := 0; i < lines.Len(); i++ {
					seg := lines.At(i)
					textBuf.Write(seg.Value(src))
				}
				textBuf.WriteByte(' ')
			}
		case *ast.Paragraph, *ast.Heading, *ast.ListItem:
			if !entering {
				textBuf.WriteByte(' ')
			}
		}
		return ast.WalkContinue, nil
	})

	cleaned := collapseSpaces(textBuf.String())
	return cleaned, firstImage, refs
}

func isRelativeAsset(dest string) bool {
	if dest == "" {
		return false
	}
	lower := strings.ToLower(dest)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(lower, "data:") {
		return false
	}
	norm := strings.TrimPrefix(filepath.ToSlash(dest), "./")
	return strings.HasPrefix(norm, "attachments/") || strings.Contains(norm, "/attachments/")
}

func collapseSpaces(s string) string {
	// 過濾純分隔線 "====" 或 "----"
	var b strings.Builder
	prevSpace := true
	for _, r := range s {
		if r == '\u00a0' || r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '=' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	i := 0
	for pos := range s {
		if i == maxRunes {
			return strings.TrimSpace(s[:pos]) + "…"
		}
		i++
	}
	return s
}
