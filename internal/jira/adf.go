package jira

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// adfNode is one node of an Atlassian Document Format (ADF) tree.
type adfNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text"`
	Attrs   map[string]any `json:"attrs"`
	Marks   []adfMark      `json:"marks"`
	Content []adfNode      `json:"content"`
}

type adfMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs"`
}

// adfMaxDepth bounds recursion; deeper nodes are kept as plain text.
const adfMaxDepth = 64

// adfToMarkdown renders the content of an ADF doc as Markdown. Text is not
// escaped, so plain descriptions come back exactly as they were written.
func adfToMarkdown(doc adfNode) string {
	return adfBlocks(doc.Content, 1, "\n\n")
}

// adfBlocks renders block nodes, drops the ones that render empty, and joins
// the rest with sep.
func adfBlocks(nodes []adfNode, depth int, sep string) string {
	parts := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if s := adfBlock(n, depth); strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, sep)
}

func adfBlock(n adfNode, depth int) string {
	if depth > adfMaxDepth {
		return adfPlainText(n)
	}
	switch n.Type {
	case "paragraph":
		return adfInline(n.Content, depth+1)
	case "heading":
		return adfHeading(n, depth)
	case "bulletList", "decisionList":
		return adfList(n, depth, adfBulletMarker)
	case "orderedList":
		return adfList(n, depth, adfOrderedMarker(n))
	case "taskList":
		return adfList(n, depth, adfTaskMarker)
	case "blockquote", "panel":
		return adfQuote(n, depth)
	case "codeBlock":
		return adfCodeBlock(n)
	case "rule":
		return "---"
	case "table":
		return adfTable(n, depth)
	case "expand", "nestedExpand":
		return adfExpand(n, depth)
	case "blockCard", "embedCard":
		return adfFirstStringAttr(n.Attrs, "url")
	case "mediaSingle", "mediaGroup":
		return adfCaption(n, depth)
	}
	return adfChildren(n, depth)
}

// adfChildren renders an unknown node's content as inline text when it holds
// inline nodes, and as blocks otherwise.
func adfChildren(n adfNode, depth int) string {
	if len(n.Content) == 0 {
		return n.Text
	}
	if adfIsInline(n.Content[0].Type) {
		return adfInline(n.Content, depth+1)
	}
	return adfBlocks(n.Content, depth+1, "\n\n")
}

// adfCaption keeps a media caption; the media itself has no text form.
func adfCaption(n adfNode, depth int) string {
	for _, c := range n.Content {
		if c.Type == "caption" {
			return adfInline(c.Content, depth+1)
		}
	}
	return ""
}

func adfHeading(n adfNode, depth int) string {
	text := strings.ReplaceAll(adfInline(n.Content, depth+1), "\n", " ")
	if text == "" {
		return ""
	}
	level := min(max(adfIntAttr(n.Attrs, "level", 1), 1), 6)
	return strings.Repeat("#", level) + " " + text
}

type adfMarker func(i int, item adfNode) string

func adfBulletMarker(int, adfNode) string { return "- " }

func adfOrderedMarker(list adfNode) adfMarker {
	start := min(max(adfIntAttr(list.Attrs, "order", 1), 0), 999999999)
	return func(i int, _ adfNode) string { return strconv.Itoa(start+i) + ". " }
}

func adfTaskMarker(_ int, item adfNode) string {
	if state, _ := item.Attrs["state"].(string); state == "DONE" {
		return "- [x] "
	}
	return "- [ ] "
}

var adfListTypes = map[string]bool{
	"bulletList": true, "orderedList": true, "taskList": true, "decisionList": true,
}

// adfList renders one line group per item: the marker on the first line and
// the item's later lines indented under it, so nested lists keep their level.
// A list held directly by the list (as taskList allows) nests under the item
// before it.
func adfList(n adfNode, depth int, marker adfMarker) string {
	items := make([]string, 0, len(n.Content))
	width, count := 0, 0
	for _, item := range n.Content {
		if adfListTypes[item.Type] {
			nested := strings.Repeat(" ", width) + adfIndent(adfBlock(item, depth+1), width)
			items = append(items, strings.TrimRight(nested, " "))
			continue
		}
		m := marker(count, item)
		count++
		width = len(m)
		body := adfListItemBody(item, depth+1)
		items = append(items, strings.TrimRight(m+adfIndent(body, width), " "))
	}
	return strings.Join(items, "\n")
}

// adfListItemBody keeps a nested list tight under its item and separates the
// item's paragraphs with a blank line, as Markdown needs.
func adfListItemBody(item adfNode, depth int) string {
	if len(item.Content) > 0 && adfIsInline(item.Content[0].Type) {
		return adfInline(item.Content, depth+1)
	}
	var b strings.Builder
	for _, block := range item.Content {
		s := adfBlock(block, depth+1)
		if strings.TrimSpace(s) == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString(adfItemSeparator(block))
		}
		b.WriteString(s)
	}
	return b.String()
}

func adfItemSeparator(block adfNode) string {
	if adfListTypes[block.Type] {
		return "\n"
	}
	return "\n\n"
}

func adfIndent(body string, width int) string {
	pad := strings.Repeat(" ", width)
	lines := strings.Split(body, "\n")
	for i := 1; i < len(lines); i++ {
		if lines[i] != "" {
			lines[i] = pad + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}

func adfQuote(n adfNode, depth int) string {
	lines := strings.Split(adfBlocks(n.Content, depth+1, "\n\n"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight("> "+line, " ")
	}
	return strings.Join(lines, "\n")
}

func adfCodeBlock(n adfNode) string {
	var b strings.Builder
	for _, c := range n.Content {
		b.WriteString(c.Text)
	}
	text := b.String()
	fence := strings.Repeat("`", max(3, adfLongestRun(text, '`')+1))
	lang, _ := n.Attrs["language"].(string)
	return fence + lang + "\n" + text + "\n" + fence
}

func adfExpand(n adfNode, depth int) string {
	body := adfBlocks(n.Content, depth+1, "\n\n")
	title, _ := n.Attrs["title"].(string)
	if title == "" {
		return body
	}
	if body == "" {
		return "**" + title + "**"
	}
	return "**" + title + "**\n\n" + body
}

// adfTable renders a GFM table. GFM needs a header row, so the first row is
// always the header.
func adfTable(n adfNode, depth int) string {
	var rows [][]string
	width := 0
	for _, row := range n.Content {
		cells := make([]string, 0, len(row.Content))
		for _, cell := range row.Content {
			cells = append(cells, adfTableCell(cell, depth+2))
		}
		width = max(width, len(cells))
		rows = append(rows, cells)
	}
	if width == 0 {
		return ""
	}
	lines := make([]string, 0, len(rows)+1)
	for i, cells := range rows {
		for len(cells) < width {
			cells = append(cells, "")
		}
		lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
		if i == 0 {
			lines = append(lines, "|"+strings.Repeat(" --- |", width))
		}
	}
	return strings.Join(lines, "\n")
}

func adfTableCell(cell adfNode, depth int) string {
	text := adfBlocks(cell.Content, depth, " ")
	text = strings.ReplaceAll(text, "\n", " ")
	return strings.ReplaceAll(text, "|", `\|`)
}

var adfInlineTypes = map[string]bool{
	"text": true, "hardBreak": true, "mention": true, "emoji": true,
	"inlineCard": true, "date": true, "status": true, "mediaInline": true,
	"placeholder": true,
}

func adfIsInline(nodeType string) bool { return adfInlineTypes[nodeType] }

// adfInline renders inline nodes. Jira splits a link into one text node per
// formatting run, so consecutive nodes with the same href form one link.
func adfInline(nodes []adfNode, depth int) string {
	var b strings.Builder
	for i := 0; i < len(nodes); {
		href := adfLinkHref(nodes[i])
		if href == "" {
			b.WriteString(adfInlineNode(nodes[i], depth))
			i++
			continue
		}
		var text strings.Builder
		for ; i < len(nodes) && adfLinkHref(nodes[i]) == href; i++ {
			text.WriteString(adfApplyMarks(adfEscapeLinkText(nodes[i]), nodes[i].Marks))
		}
		b.WriteString("[" + text.String() + "](" + adfLinkDestination(href) + ")")
	}
	return b.String()
}

func adfLinkHref(n adfNode) string {
	if n.Type != "text" {
		return ""
	}
	for _, m := range n.Marks {
		if m.Type == "link" {
			href, _ := m.Attrs["href"].(string)
			return href
		}
	}
	return ""
}

// adfEscapeLinkText escapes brackets that would end the link text early; code
// spans are left alone because Markdown shows them verbatim.
func adfEscapeLinkText(n adfNode) string {
	for _, m := range n.Marks {
		if m.Type == "code" {
			return n.Text
		}
	}
	return adfLinkTextEscaper.Replace(n.Text)
}

var adfLinkTextEscaper = strings.NewReplacer("[", `\[`, "]", `\]`)

var adfLinkDestinationEscaper = strings.NewReplacer(" ", "%20", "(", "%28", ")", "%29", "<", "%3C", ">", "%3E")

func adfLinkDestination(href string) string { return adfLinkDestinationEscaper.Replace(href) }

func adfInlineNode(n adfNode, depth int) string {
	if depth > adfMaxDepth {
		return adfPlainText(n)
	}
	switch n.Type {
	case "text":
		return adfApplyMarks(n.Text, n.Marks)
	case "hardBreak":
		return "\n"
	case "emoji":
		return adfFirstStringAttr(n.Attrs, "text", "shortName")
	case "mention":
		if text := adfFirstStringAttr(n.Attrs, "text"); text != "" {
			return text
		}
		return "@" + adfFirstStringAttr(n.Attrs, "id")
	case "status":
		return adfFirstStringAttr(n.Attrs, "text")
	case "inlineCard":
		return adfFirstStringAttr(n.Attrs, "url")
	case "date":
		return adfDate(n.Attrs)
	}
	if n.Text != "" {
		return n.Text
	}
	return adfInline(n.Content, depth+1)
}

// adfDate renders a date node's millisecond timestamp as YYYY-MM-DD (UTC).
func adfDate(attrs map[string]any) string {
	raw := adfFirstStringAttr(attrs, "timestamp")
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return raw
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02")
}

var adfWrapMarks = []struct{ mark, delim string }{
	{"em", "*"},
	{"strong", "**"},
	{"strike", "~~"},
}

// adfApplyMarks wraps text in Markdown for its marks, code innermost. Links are
// added by adfInline. Marks without a Markdown form (underline, text color)
// are dropped.
func adfApplyMarks(text string, marks []adfMark) string {
	if text == "" || len(marks) == 0 {
		return text
	}
	byType := make(map[string]adfMark, len(marks))
	for _, m := range marks {
		byType[m.Type] = m
	}
	if _, ok := byType["code"]; ok {
		text = adfCodeSpan(text)
	}
	for _, w := range adfWrapMarks {
		if _, ok := byType[w.mark]; ok {
			text = adfWrap(text, w.delim)
		}
	}
	return text
}

// adfWrap puts delim around text, leaving leading and trailing spaces outside
// so the emphasis still parses.
func adfWrap(text, delim string) string {
	core := strings.TrimSpace(text)
	if core == "" {
		return text
	}
	start := strings.Index(text, core)
	return text[:start] + delim + core + delim + text[start+len(core):]
}

func adfCodeSpan(text string) string {
	fence := strings.Repeat("`", adfLongestRun(text, '`')+1)
	if strings.HasPrefix(text, "`") || strings.HasSuffix(text, "`") {
		text = " " + text + " "
	}
	return fence + text + fence
}

func adfLongestRun(s string, r rune) int {
	longest, run := 0, 0
	for _, c := range s {
		if c != r {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	return longest
}

// adfPlainText collects the text under n without recursion.
func adfPlainText(n adfNode) string {
	var b strings.Builder
	stack := []adfNode{n}
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !adfIsInline(top.Type) && b.Len() > 0 {
			b.WriteString(" ")
		}
		b.WriteString(top.Text)
		for i := len(top.Content) - 1; i >= 0; i-- {
			stack = append(stack, top.Content[i])
		}
	}
	return b.String()
}

func adfIntAttr(attrs map[string]any, key string, fallback int) int {
	switch v := attrs[key].(type) {
	case float64:
		if v >= -1e9 && v <= 1e9 {
			return int(v)
		}
	case string:
		if i, err := strconv.Atoi(v); err == nil {
			return i
		}
	}
	return fallback
}

func adfFirstStringAttr(attrs map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := attrs[k].(type) {
		case string:
			if v != "" {
				return v
			}
		case float64:
			return fmt.Sprint(int64(v))
		}
	}
	return ""
}

// plainTextToADFContent turns text into ADF paragraphs: a blank line starts a
// new paragraph and a single newline is a hardBreak, so adfToMarkdown gives
// the same text back, except that runs of blank lines become one, leading and
// trailing newlines go, and whitespace-only paragraphs are dropped.
func plainTextToADFContent(text string) []any {
	var content []any
	var lines []string
	flush := func() {
		if len(lines) > 0 {
			content = append(content, adfParagraph(lines))
			lines = nil
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			flush()
			continue
		}
		lines = append(lines, line)
	}
	flush()
	if len(content) == 0 {
		content = append(content, adfParagraph(nil))
	}
	return content
}

func adfParagraph(lines []string) map[string]any {
	inline := make([]any, 0, 2*len(lines))
	for i, line := range lines {
		if i > 0 {
			inline = append(inline, map[string]any{"type": "hardBreak"})
		}
		inline = append(inline, map[string]any{"type": "text", "text": line})
	}
	return map[string]any{"type": "paragraph", "content": inline}
}
