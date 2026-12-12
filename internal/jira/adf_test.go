package jira

import (
	"encoding/json"
	"strings"
	"testing"
)

func adfDoc(blocks ...string) json.RawMessage {
	return json.RawMessage(`{"type":"doc","version":1,"content":[` + strings.Join(blocks, ",") + `]}`)
}

func adfPara(inline ...string) string {
	return `{"type":"paragraph","content":[` + strings.Join(inline, ",") + `]}`
}

func adfText(text string, marks ...string) string {
	b, _ := json.Marshal(text)
	if len(marks) == 0 {
		return `{"type":"text","text":` + string(b) + `}`
	}
	return `{"type":"text","text":` + string(b) + `,"marks":[` + strings.Join(marks, ",") + `]}`
}

func adfItem(blocks ...string) string {
	return `{"type":"listItem","content":[` + strings.Join(blocks, ",") + `]}`
}

func adfBullets(items ...string) string {
	return `{"type":"bulletList","content":[` + strings.Join(items, ",") + `]}`
}

func TestDescriptionToPlainTextRendersADFAsMarkdown(t *testing.T) {
	tests := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{
			name: "issue 7404 repro: bullet list between paragraphs",
			raw: adfDoc(
				adfPara(adfText("Intro")),
				adfBullets(adfItem(adfPara(adfText("one"))), adfItem(adfPara(adfText("two")))),
				adfPara(adfText("Outro")),
			),
			want: "Intro\n\n- one\n- two\n\nOutro",
		},
		{
			name: "nested bullet list",
			raw: adfDoc(adfBullets(
				adfItem(adfPara(adfText("parent")), adfBullets(adfItem(adfPara(adfText("child"))))),
				adfItem(adfPara(adfText("sibling"))),
			)),
			want: "- parent\n  - child\n- sibling",
		},
		{
			name: "ordered list keeps its start number and indents nested content",
			raw: adfDoc(`{"type":"orderedList","attrs":{"order":3},"content":[` +
				adfItem(adfPara(adfText("third"))) + `,` +
				adfItem(adfPara(adfText("fourth")), adfBullets(adfItem(adfPara(adfText("note"))))) + `]}`),
			want: "3. third\n4. fourth\n   - note",
		},
		{
			name: "ordered list without attrs starts at 1",
			raw:  adfDoc(`{"type":"orderedList","content":[` + adfItem(adfPara(adfText("a"))) + `,` + adfItem(adfPara(adfText("b"))) + `]}`),
			want: "1. a\n2. b",
		},
		{
			name: "headings keep their level",
			raw: adfDoc(
				`{"type":"heading","attrs":{"level":1},"content":[`+adfText("Title")+`]}`,
				`{"type":"heading","attrs":{"level":3},"content":[`+adfText("Section")+`]}`,
				adfPara(adfText("body")),
			),
			want: "# Title\n\n### Section\n\nbody",
		},
		{
			name: "inline marks",
			raw: adfDoc(adfPara(
				adfText("plain "),
				adfText("bold", `{"type":"strong"}`),
				adfText(" "),
				adfText("italic", `{"type":"em"}`),
				adfText(" "),
				adfText("gone", `{"type":"strike"}`),
				adfText(" "),
				adfText("x := 1", `{"type":"code"}`),
				adfText(" "),
				adfText("docs", `{"type":"link","attrs":{"href":"https://example.com/d"}}`),
			)),
			want: "plain **bold** *italic* ~~gone~~ `x := 1` [docs](https://example.com/d)",
		},
		{
			name: "combined marks and spaces kept outside the delimiters",
			raw: adfDoc(adfPara(
				adfText("a"),
				adfText(" both ", `{"type":"strong"}`, `{"type":"em"}`),
				adfText("b"),
				adfText("linked code", `{"type":"code"}`, `{"type":"link","attrs":{"href":"https://x.test"}}`),
			)),
			want: "a ***both*** b[`linked code`](https://x.test)",
		},
		{
			name: "code span holding a backtick",
			raw:  adfDoc(adfPara(adfText("a`b", `{"type":"code"}`))),
			want: "``a`b``",
		},
		{
			name: "marks without a Markdown form are dropped, text kept",
			raw:  adfDoc(adfPara(adfText("under", `{"type":"underline"}`, `{"type":"textColor","attrs":{"color":"#ff0000"}}`))),
			want: "under",
		},
		{
			name: "hardBreak inside a paragraph and inside a list item",
			raw: adfDoc(
				adfPara(adfText("line one"), `{"type":"hardBreak"}`, adfText("line two")),
				adfBullets(adfItem(adfPara(adfText("item"), `{"type":"hardBreak"}`, adfText("more")))),
			),
			want: "line one\nline two\n\n- item\n  more",
		},
		{
			name: "blockquote and panel",
			raw: adfDoc(
				`{"type":"blockquote","content":[`+adfPara(adfText("quoted"))+`,`+adfPara(adfText("again"))+`]}`,
				`{"type":"panel","attrs":{"panelType":"info"},"content":[`+adfPara(adfText("note"))+`]}`,
			),
			want: "> quoted\n>\n> again\n\n> note",
		},
		{
			name: "code block with language and a fence inside",
			raw: adfDoc(
				`{"type":"codeBlock","attrs":{"language":"go"},"content":[`+adfText("fmt.Println(1)\n```")+`]}`,
				`{"type":"codeBlock","content":[`+adfText("plain")+`]}`,
			),
			want: "````go\nfmt.Println(1)\n```\n````\n\n```\nplain\n```",
		},
		{
			name: "rule",
			raw:  adfDoc(adfPara(adfText("above")), `{"type":"rule"}`, adfPara(adfText("below"))),
			want: "above\n\n---\n\nbelow",
		},
		{
			name: "table with header row, pipe escaped, short row padded",
			raw: adfDoc(`{"type":"table","content":[` +
				`{"type":"tableRow","content":[` +
				`{"type":"tableHeader","content":[` + adfPara(adfText("Name")) + `]},` +
				`{"type":"tableHeader","content":[` + adfPara(adfText("Value")) + `]}]},` +
				`{"type":"tableRow","content":[` +
				`{"type":"tableCell","content":[` + adfPara(adfText("a|b")) + `]},` +
				`{"type":"tableCell","content":[` + adfPara(adfText("1", `{"type":"strong"}`)) + `,` + adfPara(adfText("2")) + `]}]},` +
				`{"type":"tableRow","content":[` +
				`{"type":"tableCell","content":[` + adfPara(adfText("only")) + `]}]}` +
				`]}`),
			want: "| Name | Value |\n| --- | --- |\n| a\\|b | **1** 2 |\n| only |  |",
		},
		{
			name: "task list",
			raw: adfDoc(`{"type":"taskList","attrs":{"localId":"l"},"content":[` +
				`{"type":"taskItem","attrs":{"localId":"a","state":"DONE"},"content":[` + adfText("shipped") + `]},` +
				`{"type":"taskItem","attrs":{"localId":"b","state":"TODO"},"content":[` + adfText("open") + `]}]}`),
			want: "- [x] shipped\n- [ ] open",
		},
		{
			name: "mention, emoji, inline card, status and date",
			raw: adfDoc(adfPara(
				`{"type":"mention","attrs":{"id":"1","text":"@Alice"}}`,
				adfText(" "),
				`{"type":"emoji","attrs":{"shortName":":smile:","text":"😄"}}`,
				adfText(" "),
				`{"type":"emoji","attrs":{"shortName":":custom:"}}`,
				adfText(" "),
				`{"type":"inlineCard","attrs":{"url":"https://example.com/card"}}`,
				adfText(" "),
				`{"type":"status","attrs":{"text":"IN REVIEW","color":"blue"}}`,
				adfText(" "),
				`{"type":"date","attrs":{"timestamp":"1736899200000"}}`,
			)),
			want: "@Alice 😄 :custom: https://example.com/card IN REVIEW 2025-01-15",
		},
		{
			name: "expand keeps its title and body",
			raw:  adfDoc(`{"type":"expand","attrs":{"title":"Details"},"content":[` + adfPara(adfText("hidden")) + `]}`),
			want: "**Details**\n\nhidden",
		},
		{
			name: "empty paragraphs and media are skipped",
			raw: adfDoc(
				adfPara(adfText("a")),
				`{"type":"paragraph","content":[]}`,
				`{"type":"paragraph"}`,
				`{"type":"mediaSingle","content":[{"type":"media","attrs":{"id":"x","type":"file"}}]}`,
				adfPara(adfText("b")),
			),
			want: "a\n\nb",
		},
		{
			name: "unknown block keeps its inline text",
			raw:  adfDoc(`{"type":"futureBlock","content":[` + adfText("kept", `{"type":"strong"}`) + `]}`),
			want: "**kept**",
		},
		{
			name: "unknown block keeps its block children",
			raw:  adfDoc(`{"type":"layoutSection","content":[{"type":"layoutColumn","content":[` + adfPara(adfText("left")) + `]},{"type":"layoutColumn","content":[` + adfPara(adfText("right")) + `]}]}`),
			want: "left\n\nright",
		},
		{
			name: "task list nested directly in a task list keeps its level and state",
			raw: adfDoc(`{"type":"taskList","content":[` +
				`{"type":"taskItem","attrs":{"state":"TODO"},"content":[` + adfText("parent") + `]},` +
				`{"type":"taskList","content":[{"type":"taskItem","attrs":{"state":"DONE"},"content":[` + adfText("child") + `]}]},` +
				`{"type":"taskItem","attrs":{"state":"DONE"},"content":[` + adfText("next") + `]}]}`),
			want: "- [ ] parent\n      - [x] child\n- [x] next",
		},
		{
			name: "list item with two paragraphs keeps them apart, nested list stays tight",
			raw: adfDoc(adfBullets(
				adfItem(adfPara(adfText("first")), adfPara(adfText("second")), adfBullets(adfItem(adfPara(adfText("sub"))))),
				adfItem(adfPara(adfText("other"))),
			)),
			want: "- first\n\n  second\n  - sub\n- other",
		},
		{
			name: "list nested in a blockquote",
			raw:  adfDoc(`{"type":"blockquote","content":[` + adfBullets(adfItem(adfPara(adfText("a")), adfBullets(adfItem(adfPara(adfText("b")))))) + `]}`),
			want: "> - a\n>   - b",
		},
		{
			name: "ordered list start is clamped to what Markdown accepts",
			raw: adfDoc(
				`{"type":"orderedList","attrs":{"order":-5},"content":[`+adfItem(adfPara(adfText("neg")))+`]}`,
				`{"type":"orderedList","attrs":{"order":1e20},"content":[`+adfItem(adfPara(adfText("huge")))+`]}`,
			),
			want: "0. neg\n\n1. huge",
		},
		{
			name: "block and embed cards keep their URL",
			raw: adfDoc(
				`{"type":"blockCard","attrs":{"url":"https://example.com/a"}}`,
				`{"type":"embedCard","attrs":{"url":"https://example.com/b","layout":"center"}}`,
			),
			want: "https://example.com/a\n\nhttps://example.com/b",
		},
		{
			name: "link split into formatting runs is one link; brackets and spaces escaped",
			raw: adfDoc(adfPara(
				adfText("click ", `{"type":"link","attrs":{"href":"https://x.test/a b(1)"}}`),
				adfText("here", `{"type":"strong"}`, `{"type":"link","attrs":{"href":"https://x.test/a b(1)"}}`),
				adfText(" or "),
				adfText("see [1]", `{"type":"link","attrs":{"href":"https://y.test"}}`),
				adfText("a]b", `{"type":"code"}`, `{"type":"link","attrs":{"href":"https://y.test"}}`),
			)),
			want: "[click **here**](https://x.test/a%20b%281%29) or [see \\[1\\]`a]b`](https://y.test)",
		},
		{
			name: "hardBreak in a heading becomes a space",
			raw:  adfDoc(`{"type":"heading","attrs":{"level":2},"content":[` + adfText("one") + `,{"type":"hardBreak"},` + adfText("two") + `]}`),
			want: "## one two",
		},
		{
			name: "mention without text falls back to its id",
			raw:  adfDoc(adfPara(`{"type":"mention","attrs":{"id":"557058:abc"}}`)),
			want: "@557058:abc",
		},
		{
			name: "media caption is kept",
			raw:  adfDoc(`{"type":"mediaSingle","content":[{"type":"media","attrs":{"id":"x","type":"file"}},{"type":"caption","content":[` + adfText("diagram") + `]}]}`),
			want: "diagram",
		},
		{
			name: "list inside a table cell is flattened to one line",
			raw: adfDoc(`{"type":"table","content":[{"type":"tableRow","content":[` +
				`{"type":"tableHeader","content":[` + adfBullets(adfItem(adfPara(adfText("x"))), adfItem(adfPara(adfText("y")))) + `]}]}]}`),
			want: "| - x - y |\n| --- |",
		},
		{
			name: "text is not escaped",
			raw:  adfDoc(adfPara(adfText("2 * 3 = 6, see _notes_ and #42"))),
			want: "2 * 3 = 6, see _notes_ and #42",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DescriptionToPlainText(tt.raw); got != tt.want {
				t.Errorf("DescriptionToPlainText() =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestDescriptionToPlainTextKeepsNonADFFallbacks(t *testing.T) {
	tests := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{"null", json.RawMessage(`null`), ""},
		{"empty", json.RawMessage(``), ""},
		{"v2 plain string", json.RawMessage(`"line one\nline two"`), "line one\nline two"},
		{"object that is not a doc", json.RawMessage(`{"type":"paragraph","content":[]}`), `{"type":"paragraph","content":[]}`},
		{"not JSON", json.RawMessage(`not json`), "not json"},
		{"doc with no content", json.RawMessage(`{"type":"doc","version":1}`), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DescriptionToPlainText(tt.raw); got != tt.want {
				t.Errorf("DescriptionToPlainText() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDescriptionToPlainTextBoundsDeepNesting(t *testing.T) {
	const levels = 500
	var b strings.Builder
	for range levels {
		b.WriteString(`{"type":"bulletList","content":[{"type":"listItem","content":[`)
	}
	b.WriteString(adfPara(adfText("deep")))
	for range levels {
		b.WriteString(`]}]}`)
	}
	got := DescriptionToPlainText(adfDoc(b.String()))
	if !strings.Contains(got, "deep") {
		t.Fatalf("text under %d nested lists was lost: %q", levels, got)
	}
	if lines := strings.Count(got, "\n") + 1; lines > adfMaxDepth {
		t.Fatalf("rendered %d lines; nodes past depth %d should collapse to plain text", lines, adfMaxDepth)
	}
	if len(got) > adfMaxDepth*adfMaxDepth {
		t.Fatalf("rendered %d bytes; output past depth %d should not keep growing", len(got), adfMaxDepth)
	}
}

func TestPlainTextToADFRoundTripsThroughDescriptionToPlainText(t *testing.T) {
	texts := []string{
		"one line",
		"Hello\nWorld",
		"first paragraph\n\nsecond paragraph",
		"Intro\n\n- one\n- two\n\nOutro",
		"  indented line\nnext",
		"# heading-like text\n\n**not parsed**, kept as typed",
	}
	for _, text := range texts {
		t.Run(text, func(t *testing.T) {
			if got := DescriptionToPlainText(PlainTextToADF(text)); got != text {
				t.Errorf("round trip = %q, want %q", got, text)
			}
		})
	}
}

func TestPlainTextToADFRoundTripNormalizations(t *testing.T) {
	tests := []struct{ text, want string }{
		{"a\n\n\nb", "a\n\nb"},
		{"\nleading", "leading"},
		{"trailing\n", "trailing"},
		{"a\n\n \n\nb", "a\n\nb"},
	}
	for _, tt := range tests {
		if got := DescriptionToPlainText(PlainTextToADF(tt.text)); got != tt.want {
			t.Errorf("round trip of %q = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestDescriptionToPlainTextSeparatesBlocksPastTheDepthLimit(t *testing.T) {
	deep := adfNode{Type: "paragraph", Content: []adfNode{{Type: "text", Text: "a"}}}
	pair := adfNode{Type: "blockquote", Content: []adfNode{deep, {Type: "paragraph", Content: []adfNode{{Type: "text", Text: "b"}}}}}
	if got := adfBlock(pair, adfMaxDepth+1); got != "a b" {
		t.Errorf("plain-text fallback = %q, want %q", got, "a b")
	}
}

func TestPlainTextToADFParagraphsAndHardBreaks(t *testing.T) {
	var doc adfNode
	if err := json.Unmarshal(PlainTextToADF("a\nb\n\n\nc\n"), &doc); err != nil {
		t.Fatalf("PlainTextToADF output is not JSON: %v", err)
	}
	var got []string
	for _, block := range doc.Content {
		var types []string
		for _, inline := range block.Content {
			types = append(types, inline.Type+":"+inline.Text)
		}
		got = append(got, block.Type+"["+strings.Join(types, " ")+"]")
	}
	want := []string{"paragraph[text:a hardBreak: text:b]", "paragraph[text:c]"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("blocks = %v, want %v", got, want)
	}

	var blank adfNode
	if err := json.Unmarshal(PlainTextToADF("\n\n"), &blank); err != nil {
		t.Fatalf("PlainTextToADF output is not JSON: %v", err)
	}
	if len(blank.Content) != 1 || blank.Content[0].Type != "paragraph" {
		t.Errorf("blank-only text = %+v, want one empty paragraph", blank.Content)
	}
}

func TestJiraPullCallSitesRenderADFLists(t *testing.T) {
	ji := &Issue{
		ID:  "10001",
		Key: "PROJ-1",
		Fields: IssueFields{
			Summary: "Definition of Done",
			Description: adfDoc(
				adfPara(adfText("Done when:")),
				adfBullets(adfItem(adfPara(adfText("tests pass"))), adfItem(adfPara(adfText("docs updated")))),
			),
		},
	}
	want := "Done when:\n\n- tests pass\n- docs updated"

	ti := jiraToTrackerIssue(ji, nil)
	if ti.Description != want {
		t.Errorf("jiraToTrackerIssue description = %q, want %q", ti.Description, want)
	}
	mapper := &jiraFieldMapper{apiVersion: "3"}
	conv := mapper.IssueToBeads(&ti)
	if conv == nil || conv.Issue == nil {
		t.Fatal("IssueToBeads returned no issue")
	}
	if got := conv.Issue.Description; got != want {
		t.Errorf("IssueToBeads description = %q, want %q", got, want)
	}
}
