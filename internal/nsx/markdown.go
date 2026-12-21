package nsx

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// linkResolver maps a Synology-internal reference found in note HTML to
// the Markdown target that should replace it. It returns the target and
// whether the reference was understood. Returning ok=false keeps the
// original reference so nothing is silently dropped.
type linkResolver func(ref string, isImage bool, text string) (target string, ok bool)

type htmlConverter struct {
	resolve linkResolver
	inTable bool
}

var (
	youtubeRe          = regexp.MustCompile(`(?i)youtube(?:-nocookie)?\.com/(?:embed/|watch\?v=)([\w-]{6,})|youtu\.be/([\w-]{6,})`)
	headingMarkRe      = regexp.MustCompile(`^\s*#{1,6}\s+`)
	blankLinesRe       = regexp.MustCompile(`\n{3,}`)
	checklistPaddingRe = regexp.MustCompile(`padding-left:\s*(\d+)`)
)

// htmlToMarkdown converts Note Station note HTML to Markdown without
// needing pandoc. It handles the Synology-specific bits other converters
// special-case: image placeholders whose real reference is in the "ref"
// attribute, checklist divs with padding-left indentation, web-clipper
// titles, and embedded YouTube iframes.
func htmlToMarkdown(content string, resolve linkResolver) string {
	if strings.TrimSpace(content) == "" {
		return ""
	}
	doc, err := html.Parse(strings.NewReader(content))
	if err != nil {
		return strings.TrimSpace(content) + "\n"
	}
	c := &htmlConverter{resolve: resolve}
	var body *html.Node
	var find func(*html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "body" {
			body = n
			return
		}
		for ch := n.FirstChild; ch != nil && body == nil; ch = ch.NextSibling {
			find(ch)
		}
	}
	find(doc)
	if body == nil {
		body = doc
	}
	out := c.renderChildren(body)
	out = blankLinesRe.ReplaceAllString(out, "\n\n")
	lines := strings.Split(out, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	out = strings.Trim(strings.Join(lines, "\n"), "\n")
	if out == "" {
		return ""
	}
	return out + "\n"
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

func (c *htmlConverter) renderChildren(n *html.Node) string {
	var b strings.Builder
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		b.WriteString(c.render(ch))
	}
	return b.String()
}

func (c *htmlConverter) render(n *html.Node) string {
	switch n.Type {
	case html.TextNode:
		return escapeMarkdown(n.Data, c.inTable)
	case html.ElementNode:
		// handled below
	default:
		return ""
	}

	switch n.Data {
	case "script", "style", "head", "meta", "link":
		return ""
	case "br":
		return "\n"
	case "hr":
		return "\n\n---\n\n"
	case "h1", "h2", "h3", "h4", "h5", "h6":
		level, _ := strconv.Atoi(n.Data[1:])
		text := strings.TrimSpace(c.renderChildren(n))
		text = headingMarkRe.ReplaceAllString(text, "")
		if text == "" {
			return ""
		}
		return "\n\n" + strings.Repeat("#", level) + " " + text + "\n\n"
	case "p":
		text := strings.TrimSpace(c.renderChildren(n))
		if text == "" {
			return "\n\n"
		}
		return "\n\n" + text + "\n\n"
	case "div":
		return c.renderDiv(n)
	case "span", "font":
		return c.wrapStyled(n, c.renderChildren(n))
	case "strong", "b":
		return wrapInline(c.renderChildren(n), "**")
	case "em", "i":
		return wrapInline(c.renderChildren(n), "*")
	case "del", "s", "strike":
		return wrapInline(c.renderChildren(n), "~~")
	case "u":
		text := c.renderChildren(n)
		if strings.TrimSpace(text) == "" {
			return text
		}
		return "<u>" + text + "</u>"
	case "code":
		text := textContent(n)
		if strings.Contains(text, "`") {
			return "`` " + text + " ``"
		}
		return "`" + text + "`"
	case "pre":
		text := strings.Trim(textContent(n), "\n")
		fence := "```"
		for strings.Contains(text, fence) {
			fence += "`"
		}
		return "\n\n" + fence + "\n" + text + "\n" + fence + "\n\n"
	case "blockquote":
		text := strings.TrimSpace(c.renderChildren(n))
		if text == "" {
			return ""
		}
		var lines []string
		for _, line := range strings.Split(text, "\n") {
			lines = append(lines, "> "+line)
		}
		return "\n\n" + strings.Join(lines, "\n") + "\n\n"
	case "ul", "ol":
		return "\n\n" + c.renderList(n, n.Data == "ol", 0) + "\n"
	case "li":
		return c.renderChildren(n)
	case "table":
		return c.renderTable(n)
	case "a":
		return c.renderLink(n)
	case "img":
		return c.renderImage(n)
	case "iframe":
		return c.renderIframe(n)
	case "input":
		if attr(n, "type") == "checkbox" {
			if hasClass(n, "syno-notestation-editor-checkbox-checked") || attr(n, "checked") != "" {
				return "[x] "
			}
			return "[ ] "
		}
		return ""
	case "video", "audio", "source":
		if src := attr(n, "src"); src != "" {
			return "[" + n.Data + "](" + escapeURL(src) + ")"
		}
		return c.renderChildren(n)
	default:
		return c.renderChildren(n)
	}
}

// renderDiv handles Note Station's div-per-line layout and checklist divs.
func (c *htmlConverter) renderDiv(n *html.Node) string {
	if item, ok := c.checklistItem(n); ok {
		return item
	}
	// A div that only wraps block elements should not add its own breaks.
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type == html.ElementNode {
			switch ch.Data {
			case "ul", "ol", "table", "blockquote", "pre", "h1", "h2", "h3", "h4", "h5", "h6", "div", "p":
				return c.renderChildren(n)
			}
		}
	}
	text := strings.TrimSpace(c.renderChildren(n))
	if text == "" {
		return "\n\n" // intentional blank line in the original note
	}
	return text + "\n"
}

// checklistItem detects Synology checklist divs: a div holding an
// <input class="syno-notestation-editor-checkbox">, with indentation in
// padding-left (multiples of 30px) and state in a "checked" class.
func (c *htmlConverter) checklistItem(n *html.Node) (string, bool) {
	var input *html.Node
	var find func(*html.Node)
	find = func(node *html.Node) {
		if input != nil {
			return
		}
		if node.Type == html.ElementNode && node.Data == "input" &&
			hasClass(node, "syno-notestation-editor-checkbox") {
			input = node
			return
		}
		for ch := node.FirstChild; ch != nil; ch = ch.NextSibling {
			find(ch)
		}
	}
	find(n)
	if input == nil {
		return "", false
	}
	level := 0
	if style := attr(n, "style"); style != "" {
		if m := checklistPaddingRe.FindStringSubmatch(style); m != nil {
			px, _ := strconv.Atoi(m[1])
			level = px / 30
		}
	}
	var b strings.Builder
	var render func(*html.Node)
	render = func(node *html.Node) {
		if node == input {
			return
		}
		if node != n && node.Type == html.ElementNode && node.Data == "div" {
			// Nested divs are separate checklist items / blocks; the
			// outer render pass reaches them through their parent only
			// when they are siblings, so render them inline here.
			b.WriteString(c.render(node))
			return
		}
		if node.Type == html.TextNode {
			b.WriteString(escapeMarkdown(node.Data, c.inTable))
			return
		}
		if node != n && node.Type == html.ElementNode {
			// Inline formatting elements: render normally, but they may
			// contain the checkbox input, which render() would emit as
			// "[ ]" — strip that by rendering children manually for
			// plain wrappers.
			if node.Data == "span" || node.Data == "font" || node.Data == "label" {
				for ch := node.FirstChild; ch != nil; ch = ch.NextSibling {
					render(ch)
				}
				return
			}
			b.WriteString(c.render(node))
			return
		}
		for ch := node.FirstChild; ch != nil; ch = ch.NextSibling {
			render(ch)
		}
	}
	render(n)
	text := strings.TrimSpace(b.String())
	mark := "[ ]"
	if hasClass(input, "syno-notestation-editor-checkbox-checked") {
		mark = "[x]"
	}
	return strings.Repeat("  ", level) + "- " + mark + " " + text + "\n", true
}

func (c *htmlConverter) renderList(n *html.Node, ordered bool, depth int) string {
	var b strings.Builder
	index := 1
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type != html.ElementNode || ch.Data != "li" {
			continue
		}
		var inline strings.Builder
		var nested strings.Builder
		checkbox := ""
		for item := ch.FirstChild; item != nil; item = item.NextSibling {
			if item.Type == html.ElementNode && (item.Data == "ul" || item.Data == "ol") {
				nested.WriteString(c.renderList(item, item.Data == "ol", depth+1))
				continue
			}
			if item.Type == html.ElementNode && item.Data == "input" && attr(item, "type") == "checkbox" {
				if hasClass(item, "syno-notestation-editor-checkbox-checked") || attr(item, "checked") != "" {
					checkbox = "[x] "
				} else {
					checkbox = "[ ] "
				}
				continue
			}
			inline.WriteString(c.render(item))
		}
		text := strings.TrimSpace(inline.String())
		marker := "- "
		if ordered {
			marker = strconv.Itoa(index) + ". "
			index++
		}
		b.WriteString(strings.Repeat("  ", depth) + marker + checkbox + text + "\n")
		b.WriteString(nested.String())
	}
	return b.String()
}

func (c *htmlConverter) renderTable(n *html.Node) string {
	var rows [][]string
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "tr" {
			var cells []string
			for ch := node.FirstChild; ch != nil; ch = ch.NextSibling {
				if ch.Type == html.ElementNode && (ch.Data == "td" || ch.Data == "th") {
					sub := &htmlConverter{resolve: c.resolve, inTable: true}
					cell := strings.TrimSpace(sub.renderChildren(ch))
					cell = strings.ReplaceAll(cell, "\n", "<br>")
					cells = append(cells, cell)
				}
			}
			if len(cells) > 0 {
				rows = append(rows, cells)
			}
			return
		}
		for ch := node.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(n)
	if len(rows) == 0 {
		return ""
	}
	cols := 0
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	var b strings.Builder
	b.WriteString("\n\n")
	for i, r := range rows {
		for len(r) < cols {
			r = append(r, "")
		}
		b.WriteString("| " + strings.Join(r, " | ") + " |\n")
		if i == 0 {
			b.WriteString("|" + strings.Repeat(" --- |", cols) + "\n")
		}
	}
	b.WriteString("\n")
	return b.String()
}

func (c *htmlConverter) renderLink(n *html.Node) string {
	href := strings.TrimSpace(attr(n, "href"))
	text := strings.TrimSpace(c.renderChildren(n))
	if href == "" {
		return text
	}
	if c.resolve != nil {
		if target, ok := c.resolve(href, false, text); ok {
			href = target
		}
	}
	if text == "" {
		text = href
	}
	return "[" + text + "](" + escapeURL(href) + ")"
}

func (c *htmlConverter) renderImage(n *html.Node) string {
	src := strings.TrimSpace(attr(n, "src"))
	ref := strings.TrimSpace(attr(n, "ref"))
	alt := strings.TrimSpace(attr(n, "alt"))
	// Synology image placeholders point src at a transparent gif and put
	// the real attachment reference in the ref attribute.
	candidate := src
	if ref != "" && (src == "" || strings.HasSuffix(src, "transparent.gif")) {
		candidate = ref
	}
	if candidate == "" {
		return ""
	}
	if c.resolve != nil {
		if target, ok := c.resolve(candidate, true, alt); ok {
			candidate = target
		}
	}
	if alt == "" {
		alt = "image"
	}
	return "![" + escapeMarkdown(alt, c.inTable) + "](" + escapeURL(candidate) + ")"
}

func (c *htmlConverter) renderIframe(n *html.Node) string {
	src := strings.TrimSpace(attr(n, "src"))
	if src == "" {
		return ""
	}
	if m := youtubeRe.FindStringSubmatch(src); m != nil {
		id := m[1]
		if id == "" {
			id = m[2]
		}
		return "\n\n[![YouTube](https://img.youtube.com/vi/" + id + "/mqdefault.jpg)](https://www.youtube.com/watch?v=" + id + ")\n\n"
	}
	return "\n\n[" + src + "](" + escapeURL(src) + ")\n\n"
}

func (c *htmlConverter) wrapStyled(n *html.Node, text string) string {
	style := strings.ToLower(attr(n, "style"))
	if strings.Contains(style, "line-through") {
		text = wrapInline(text, "~~")
	}
	if strings.Contains(style, "font-weight: bold") || strings.Contains(style, "font-weight:bold") ||
		strings.Contains(style, "font-weight: 700") || strings.Contains(style, "font-weight:700") {
		text = wrapInline(text, "**")
	}
	if strings.Contains(style, "font-style: italic") || strings.Contains(style, "font-style:italic") {
		text = wrapInline(text, "*")
	}
	return text
}

func wrapInline(text, marker string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return text
	}
	leading := text[:len(text)-len(strings.TrimLeft(text, " \t\n"))]
	trailing := text[len(strings.TrimRight(text, " \t\n")):]
	return leading + marker + trimmed + marker + trailing
}

func textContent(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			b.WriteString(node.Data)
		}
		if node.Type == html.ElementNode && node.Data == "br" {
			b.WriteString("\n")
		}
		for ch := node.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(n)
	return b.String()
}

var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`,
)

func escapeMarkdown(s string, inTable bool) string {
	s = markdownEscaper.Replace(s)
	if inTable {
		s = strings.ReplaceAll(s, "|", `\|`)
	}
	return s
}

// escapeURL percent-encodes characters that would break a Markdown link
// destination, while leaving already-encoded URLs and relative paths
// readable.
func escapeURL(raw string) string {
	if strings.HasPrefix(raw, "data:") || strings.HasPrefix(raw, "#") {
		return raw
	}
	if !strings.Contains(raw, "://") && !strings.HasPrefix(raw, "mailto:") {
		// Relative path: encode only what breaks Markdown link syntax,
		// keep CJK file names readable and resolvable by note apps.
		r := strings.NewReplacer("%", "%25", " ", "%20", "(", "%28", ")", "%29", "#", "%23")
		return r.Replace(raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return strings.ReplaceAll(raw, " ", "%20")
	}
	return u.String()
}

// clipperTitle extracts the article title Synology Web Clipper stores in
// the body when the note title itself is just "Untitled Note".
func clipperTitle(content string) string {
	doc, err := html.Parse(strings.NewReader(content))
	if err != nil {
		return ""
	}
	var found string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if found != "" {
			return
		}
		if n.Type == html.ElementNode && hasClass(n, "syno-clipper-reader-title") {
			found = strings.TrimSpace(textContent(n))
			return
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(doc)
	return found
}
