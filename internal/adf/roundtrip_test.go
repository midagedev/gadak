package adf

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// GDK-2155, GDK-2156: a body that is read, and saved without a change or with
// one word changed, is the body it was; and what a person types is there after
// the save. Checked over generated bodies, because the listed examples were only
// the ones somebody had met.

// ── the reader's view ────────────────────────────────────────────────────
//
// view is what a reader sees of a document: every character with its marks, and
// the blocks around them. It is written apart from the converter's own
// comparison (check.go) on purpose. What it leaves out is listed there.

func view(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("not a document: %v\n%s", err, raw)
	}
	return viewNode(doc)
}

func viewNode(n map[string]any) string {
	kind, _ := n["type"].(string)
	attrs := map[string]any{}
	given, _ := n["attrs"].(map[string]any)
	for k, v := range given {
		if k == "localId" || v == nil || v == false || ((k == "colspan" || k == "rowspan" || k == "order") && v == 1.0) ||
			(k == "layout" && kind == "table" && v == "default") {
			continue
		}
		attrs[k] = v
	}
	children, _ := n["content"].([]any)
	var inner string
	switch kind {
	case "paragraph", "heading":
		inner = viewLine(children)
		if inner == "" && kind == "paragraph" && n["marks"] == nil {
			return ""
		}
	default:
		for _, c := range children {
			inner += viewNode(c.(map[string]any))
		}
	}
	if text, ok := n["text"].(string); ok {
		inner = text
	}
	a, _ := json.Marshal(attrs)
	m, _ := json.Marshal(n["marks"])
	return "<" + kind + string(a) + string(m) + " " + inner + ">"
}

func viewLine(nodes []any) string {
	type char struct {
		s, link string
		marks   []string
	}
	var chars []char
	for _, c := range nodes {
		n := c.(map[string]any)
		if n["type"] == "hardBreak" {
			chars = append(chars, char{s: "\n"})
			continue
		}
		text, ok := n["text"].(string)
		if !ok {
			b, _ := json.Marshal(n)
			chars = append(chars, char{s: string(b)})
			continue
		}
		var marks []string
		link := ""
		list, _ := n["marks"].([]any)
		for _, m := range list {
			b, _ := json.Marshal(m)
			if m.(map[string]any)["type"] == "link" {
				link = string(b)
				continue
			}
			marks = append(marks, string(b))
		}
		slices.Sort(marks)
		for _, r := range text {
			chars = append(chars, char{string(r), link, marks})
		}
	}
	const code = `{"type":"code"}`
	space := func(c char) bool { return strings.TrimSpace(c.s) == "" && !slices.Contains(c.marks, code) }
	// The style of a space shows only inside a stretch of that style, and a text
	// with a mark markdown lacks is a stretch of its own (a kept node).
	inside := func(i, step int, mark string) bool {
		for i += step; i >= 0 && i < len(chars) && slices.Contains(chars[i].marks, mark); i += step {
			if strings.Contains(strings.Join(chars[i].marks, ""), "textColor") {
				return false
			}
			if !space(chars[i]) {
				return true
			}
		}
		return false
	}
	shown := make([][]string, len(chars))
	for i, c := range chars {
		for _, m := range c.marks {
			if !space(c) || (inside(i, -1, m) && inside(i, 1, m)) {
				shown[i] = append(shown[i], m)
			}
		}
	}
	for i := range chars {
		chars[i].marks = shown[i]
	}
	var lines []string
	line := ""
	flush := func() {
		lines = append(lines, line)
		line = ""
	}
	pending := ""
	for _, c := range chars {
		one := c.s + c.link + strings.Join(c.marks, "")
		switch {
		case c.s == "\n":
			pending = ""
			flush()
		case (c.s == " " || c.s == "\t") && !slices.Contains(c.marks, code):
			pending += one
		default:
			line += pending + one
			pending = ""
		}
	}
	flush()
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

// ── generated bodies ─────────────────────────────────────────────────────

type bodies struct{ *rand.Rand }

func (g bodies) pick(list ...string) string { return list[g.Intn(len(list))] }

func obj(kind string, content ...any) map[string]any {
	n := map[string]any{"type": kind}
	if len(content) > 0 {
		n["content"] = content
	}
	return n
}

func with(n map[string]any, key string, value any) map[string]any {
	if n[key] == nil {
		n[key] = map[string]any{}
	}
	switch v := value.(type) {
	case map[string]any:
		for k, one := range v {
			n[key].(map[string]any)[k] = one
		}
	default:
		n[key] = v
	}
	return n
}

var words = []string{
	"word", "a", "한국어", "중요:", "이 부분", "입니다", "(테스트)", "「重要」", "です", "中文。", "ー", "Note:", "see", "3", "é", "“q”", "😀",
	" ", "  ", "\t", " x", "x ", "\u00a0", "\u3000", "*", "**", "_", "__", "~", "~~", "`", "``", "a_b", "_a_", "*a*", "2 * 3", "* x", "- x", "+ x", "+1", "-", "1. x", "2) y", "1.", "# x", "#", "> q", "=", "===", "---", "***", "___", "|", "a | b", "|---|---|", ":-:", "~~~", "```", "    code",
	"[x]", "[", "]", "[API]: passed", "](", "[t](u)", "![i](https://x.y/a.png)", "!", "(", ")", "<", ">", "<b>", "</b>", "<!-- c -->", "<!-- adf:1:0badf00d panel -->", "<https://x.y>", "&", "&amp;", "&lt;div&gt;", "&#35;", ";", "\\", "\\*", "C:\\temp\\", "https://x.y/_a_/b_c?d=*e*", "@Dana",
}

func (g bodies) text() string {
	s := ""
	for range 1 + g.Intn(3) {
		s += words[g.Intn(len(words))]
	}
	return s
}

func (g bodies) marks() []any {
	var out []any
	if g.Intn(8) == 0 {
		out = append(out, obj("code"))
	} else {
		for _, kind := range []string{"strong", "em", "strike"} {
			if g.Intn(4) == 0 {
				out = append(out, obj(kind))
			}
		}
	}
	if g.Intn(8) == 0 {
		link := with(obj("link"), "attrs", map[string]any{"href": g.pick("https://x.y/a", "https://x.y/a(b)", "https://x.y/a)b", "https://x.y/a b", "https://x.y/?a=1&amp;b=2", "https://x.y/\\_", "/rel", "<x>")})
		if g.Intn(3) == 0 {
			with(link, "attrs", map[string]any{"title": g.pick("T", `a "q" b`, "a\\", "&lt;")})
		}
		out = append(out, link)
	}
	if g.Intn(20) == 0 {
		out = append(out, with(obj("textColor"), "attrs", map[string]any{"color": "#ff0000"}))
	}
	g.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

func (g bodies) line(breaks bool) []any {
	var out []any
	for range g.Intn(5) {
		switch n := g.Intn(12); {
		case n == 0 && breaks:
			out = append(out, obj("hardBreak"))
		case n == 1:
			out = append(out, with(obj("mention"), "attrs", map[string]any{"id": g.pick("1", "2"), "text": g.pick("@Dana", "@A > B", "@x--y", "@a|b", "@`c`")}))
		case n == 2:
			out = append(out, with(obj("status"), "attrs", map[string]any{"text": g.pick("DONE", "-", "")}))
		default:
			text := obj("text")
			text["text"] = g.text()
			if marks := g.marks(); marks != nil {
				text["marks"] = marks
			}
			out = append(out, text)
		}
	}
	return out
}

func (g bodies) table() map[string]any {
	table := obj("table")
	columns := 1 + g.Intn(3)
	rich := g.Intn(2) == 0
	var rows []any
	for r := range 1 + g.Intn(3) {
		var cells []any
		for range columns {
			cell := obj(g.pick("tableCell"), obj("paragraph", g.line(false)...))
			if r == 0 && g.Intn(10) > 0 {
				cell["type"] = "tableHeader"
			}
			if rich && g.Intn(4) == 0 {
				cell["content"] = g.blocks(2)
			}
			if rich && g.Intn(6) == 0 {
				with(cell, "attrs", map[string]any{g.pick("colspan", "rowspan"): 2})
			}
			cells = append(cells, cell)
		}
		rows = append(rows, obj("tableRow", cells...))
	}
	table["content"] = rows
	if g.Intn(4) == 0 {
		with(table, "attrs", map[string]any{"layout": g.pick("default", "wide"), "localId": "abc", "isNumberColumnEnabled": g.Intn(4) == 0})
	}
	return table
}

func (g bodies) blocks(depth int) []any {
	var out []any
	for range 1 + g.Intn(3) {
		out = append(out, g.block(depth))
	}
	return out
}

func (g bodies) block(depth int) map[string]any {
	kind := g.Intn(14)
	if depth >= 3 && kind > 6 {
		kind = 0
	}
	switch kind {
	case 4:
		return with(obj("heading", g.line(g.Intn(9) == 0)...), "attrs", map[string]any{"level": 1 + g.Intn(6)})
	case 5:
		code := obj("codeBlock")
		if s := g.pick("x := 1", "a\n\n\tb  \n", "```\n~~~", "", "   x\n"); s != "" {
			code["content"] = []any{map[string]any{"type": "text", "text": s}}
		}
		if lang := g.pick("", "go", "plain text", "c++", "a`b"); lang != "" {
			with(code, "attrs", map[string]any{"language": lang})
		}
		return code
	case 6:
		return obj("rule")
	case 7, 8, 9:
		list := obj(g.pick("bulletList", "orderedList"))
		if list["type"] == "orderedList" && g.Intn(2) == 0 {
			with(list, "attrs", map[string]any{"order": g.pickInt(0, 1, 3, 99)})
		}
		var items []any
		for range 1 + g.Intn(3) {
			items = append(items, obj("listItem", append([]any{obj("paragraph", g.line(true)...)}, g.maybeBlocks(depth+1)...)...))
		}
		list["content"] = items
		return list
	case 10:
		return obj("blockquote", g.blocks(depth+1)...)
	case 11:
		return g.table()
	case 12:
		return with(obj("panel", g.blocks(depth+1)...), "attrs", map[string]any{"panelType": "info"})
	case 13:
		if g.Intn(2) == 0 {
			p := obj("paragraph", g.line(true)...)
			p["marks"] = []any{with(obj("alignment"), "attrs", map[string]any{"align": "center"})}
			return p
		}
		return with(obj("taskList", obj("taskItem", g.line(false)...)), "attrs", map[string]any{"localId": "t"})
	}
	return obj("paragraph", g.line(true)...)
}

func (g bodies) maybeBlocks(depth int) []any {
	if g.Intn(3) > 0 {
		return nil
	}
	return g.blocks(depth)
}

func (g bodies) pickInt(list ...int) int { return list[g.Intn(len(list))] }

func (g bodies) doc() json.RawMessage {
	b, _ := json.Marshal(map[string]any{"type": "doc", "version": 1, "content": g.blocks(0)})
	return b
}

// save is what a save does with an edited text.
func save(src string, base json.RawMessage) (json.RawMessage, error) {
	if !HasPlaceholders(src) {
		return FromMarkdown(src), nil
	}
	doc, _, err := FromMarkdownWith(src, base)
	return doc, err
}

const generated = 300

func TestUneditedSaveIsTheSameBody(t *testing.T) {
	g := bodies{rand.New(rand.NewSource(1))}
	for i := range generated {
		raw := g.doc()
		if IsSimple(string(raw)) {
			continue // typed text, which is markdown (decision 0012)
		}
		if kept, loss := Preserved(raw), FormatLoss(string(raw)); len(kept) > 0 && len(loss) == 0 {
			t.Fatalf("#%d: %d nodes are kept and no loss is named\n%s", i, len(kept), raw)
		}
		sameAfterSave(t, i, raw, raw, func(src string) string { return src })
	}
}

func TestEditedWordLeavesTheRestAlone(t *testing.T) {
	g := bodies{rand.New(rand.NewSource(2))}
	for i := range generated {
		body := func(word string, rest []any) json.RawMessage {
			b, _ := json.Marshal(map[string]any{"type": "doc", "version": 1, "content": append([]any{
				with(obj("heading", map[string]any{"type": "text", "text": "Head"}), "attrs", map[string]any{"level": 1}),
				obj("paragraph", map[string]any{"type": "text", "text": "the " + word + " here"})}, rest...)})
			return b
		}
		rest := g.blocks(0)
		sameAfterSave(t, i, body("first", rest), body("second", rest), func(src string) string {
			return strings.Replace(src, "the first here", "the second here", 1)
		})
	}
}

func sameAfterSave(t *testing.T, i int, raw, want json.RawMessage, edit func(string) string) {
	t.Helper()
	src := edit(Source(raw))
	doc, err := save(src, raw)
	if err != nil {
		t.Fatalf("#%d: %v\nbody %s\ntext %s", i, err, raw, src)
	}
	if got, want := view(t, doc), view(t, want); got != want {
		t.Fatalf("#%d: the save changed the body\n%s\nbody %s\ntext %s", i, firstDifference(got, want), raw, src)
	}
}

// Every letter a person types is in the document: as text, an address or the
// name after a fence. Entities are left out of the typed text here, being
// another way to write one character.
func TestTypedTextNeverVanishes(t *testing.T) {
	g := bodies{rand.New(rand.NewSource(3))}
	starts := []string{"", "", "- ", "1. ", "> ", "## ", "| a | b |\n|---|---|\n| ", "   ", "      ", "```", "[^1]: ", "[a b]: ", "[ref]: https://x.y/", "[t][ref] "}
	for i := range 4 * generated {
		var lines []string
		for range 1 + g.Intn(4) {
			line := g.pick(starts...) + g.text() + g.pick("", "", " | tail | more", "[]()", "![](https://x.y/e.png \"title\")", "[](https://x.y/lost)")
			lines = append(lines, line)
		}
		src := strings.NewReplacer("&amp;", "", "&lt;", "", "&gt;", "", ";", "", "[t](u)", "[t](").Replace(strings.Join(lines, g.pick("\n", "\n\n")))
		doc := FromMarkdown(src)
		have := map[rune]int{}
		for _, r := range allStrings(doc) {
			have[r]++
		}
		for _, r := range src {
			if unicode.IsLetter(r) {
				if have[r]--; have[r] < 0 {
					t.Fatalf("#%d: %q is gone\ntyped %q\nsaved %s", i, r, src, doc)
				}
			}
		}
	}
}

// allStrings is every text and attribute of a document, node names left out.
func allStrings(raw json.RawMessage) string {
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			b.WriteString(v + "\n")
		case []any:
			for _, one := range v {
				walk(one)
			}
		case map[string]any:
			for name, one := range v {
				if name != "type" {
					walk(one)
				}
			}
		}
	}
	var doc any
	_ = json.Unmarshal(raw, &doc)
	walk(doc)
	return b.String()
}

func TestTypedLinesStayVisible(t *testing.T) {
	for _, line := range []string{
		"[API]: passed", "[한국어]: 완료", "[1]: https://x.y", `[a]: b "c"`, "[API]:\npassed", "[x]: y\n[z]: w",
		"[]()", "[](https://x.y)", "[text]()",
	} {
		if got := PlainText(FromMarkdown(line)); got != line {
			t.Errorf("typed %q, saved %q", line, got)
		}
	}
	// GFM drops a cell the header has no column for.
	if got := PlainText(FromMarkdown("| a |\n|---|\n| 1 | 2 | 3 |")); !strings.Contains(got, "1 | 2 | 3") {
		t.Errorf("cells beyond the header are gone: %q", got)
	}
}

func TestTypedMarksBesideKorean(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"**중요:**이 부분", "strong(중요:)이 부분"},
		{"**\"인용\"**입니다", `strong("인용")입니다`},
		{"이것은**(중요)**합니다", "이것은strong((중요))합니다"},
		{"これは**「重要」**です", "これはstrong(「重要」)です"},
		{"**注意：**请看", "strong(注意：)请看"},
		{"~~취소.~~했음", "strike(취소.)했음"},
		{"**굵게**는 되고", "strong(굵게)는 되고"},
		// Not bold to CommonMark either way: a space inside, or Latin letters.
		{"** 중요 **입니다", "** 중요 **입니다"},
		{"**Note:**see", "**Note:**see"},
		// One `*` is also a footnote mark.
		{"가격*(VAT 별도), 배송비*(별도)", "가격*(VAT 별도), 배송비*(별도)"},
	} {
		var doc node
		if err := json.Unmarshal(FromMarkdown(tc.src), &doc); err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, n := range doc.Content[0].Content {
			if len(n.Marks) == 1 {
				got += n.Marks[0].Type + "(" + n.Text + ")"
			} else {
				got += n.Text
			}
		}
		if got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.src, got, tc.want)
		}
	}
}

func firstDifference(got, want string) string {
	at := 0
	for at < len(got) && at < len(want) && got[at] == want[at] {
		at++
	}
	around := func(s string) string { return s[max(0, at-150):min(len(s), at+150)] }
	return fmt.Sprintf("got  %q\nwant %q", around(got), around(want))
}
