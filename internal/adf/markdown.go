package adf

import (
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/util"
)

// Markdown is the editing source of a body, and ADF is the wire
// (docs/decisions/0012, GDK-1383). FromMarkdown builds the ADF every write
// path sends; Markdown recovers the text a person edits from the ADF an
// origin holds. The two are inverses on the subset below, and the golden
// tests in markdown_test.go pin that both ways — a silent drift there is a
// body that changes on every re-edit.
//
// Subset: paragraph, heading 1–6, hardBreak, rule, bulletList / orderedList
// (nested), listItem, blockquote, codeBlock (language), table with
// single-paragraph cells; marks strong, em, code, strike, link. Line
// semantics: a blank line separates paragraphs, a single newline is a
// hardBreak — what an agent writing markdown into `-m` means, and what
// turns a migrated one-text-node body (GDK-1382) back into its blocks.
// An image by URL alone on its line is a picture (image.go).
// Raw HTML is text. Anything else an ADF carries (panel, media, status,
// mention, textColor, …) has no markdown and FormatLoss names it.

// FromMarkdown parses markdown text into an ADF document.
func FromMarkdown(src string) json.RawMessage {
	b, err := json.Marshal(MarkdownDoc(src))
	if err != nil {
		return json.RawMessage(`{"type":"doc","version":1,"content":[]}`)
	}
	return b
}

// MarkdownDoc is FromMarkdown before marshalling: the doc as a tree of
// map[string]any, for a caller that adds nodes (mentions, media) before
// sending it.
func MarkdownDoc(src string) map[string]any {
	source := markdownBytes(src)
	root := parse(source, nil)
	c := &conv{src: source}
	content := c.blocks(root)
	if content == nil {
		content = []any{}
	}
	return map[string]any{"type": "doc", "version": 1, "content": content}
}

type conv struct {
	src   []byte
	paths *winPaths // of src, made when a text is read
	// Placeholder substitution (preserve.go). substitute is on for
	// MarkdownDocWith; base is the current body's preserved nodes, used the
	// markers consumed so far, parent the type of the block being filled,
	// hoisted the block nodes a table cell's inline text referenced (a cell
	// is one paragraph in GFM, so a block marker there is lifted beside it).
	// err is the first placeholder error; the walk stops adding after it.
	substitute bool
	base       []Kept
	used       map[int]bool
	parent     string
	inCell     bool
	hoisted    []any
	err        error
	// lift: an image met now may become a block of its own (image.go).
	lift bool
}

func (c *conv) fail(err error) {
	if c.err == nil {
		c.err = err
	}
}

func (c *conv) blocks(parent ast.Node) []any {
	out, _ := c.blocksIn(parent, c.parent)
	return out
}

// blocksIn converts parent's children as blocks under parentType. With
// substitution on, a placeholder line becomes its kept node, and a
// container's open marker swallows the siblings up to its close marker as
// the container's new content.
func (c *conv) blocksIn(parent ast.Node, parentType string) ([]any, error) {
	saved := c.parent
	c.parent = parentType
	defer func() { c.parent = saved }()
	var out []any
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		if c.err != nil {
			break
		}
		if hb, ok := n.(*ast.HTMLBlock); ok && c.substitute {
			if num, hash, closing, isMarker := placeholderLine(c.htmlBlockText(hb)); isMarker {
				if closing {
					c.fail(&PlaceholderError{N: num, Msg: "close marker without its open marker"})
					break
				}
				k, err := c.lookup(num, hash)
				if err != nil {
					c.fail(err)
					break
				}
				block, next, err := c.keptBlock(k, n)
				if err != nil {
					c.fail(err)
					break
				}
				out = append(out, block)
				n = next
				continue
			}
		}
		if b := c.block(n); b != nil {
			out = append(out, b...)
		}
	}
	return out, c.err
}

// keptBlock builds the node a block-position marker stands for. For a
// container it converts the siblings after the marker up to the matching
// close marker as the node's content and returns the close marker as the
// node to continue after; for anything else it returns the marker itself.
func (c *conv) keptBlock(k Kept, marker ast.Node) (map[string]any, ast.Node, error) {
	node := keptMap(k)
	if k.Inline {
		// An inline node alone on its line: a paragraph of it.
		return map[string]any{"type": "paragraph", "content": []any{node}}, marker, nil
	}
	if c.parent != "doc" && c.parent != k.Parent {
		return nil, nil, &PlaceholderError{N: k.N, Msg: fmt.Sprintf("a %s sat under %s and cannot sit under %s", k.Type, k.Parent, c.parent)}
	}
	if k.Shown != "" {
		end, err := c.readOnly(k, marker)
		return node, end, err
	}
	if !k.Container {
		return node, marker, nil
	}
	saved := c.parent
	c.parent = k.Type
	defer func() { c.parent = saved }()
	var content []any
	for n := marker.NextSibling(); n != nil; n = n.NextSibling() {
		if hb, ok := n.(*ast.HTMLBlock); ok {
			if num, hash, closing, isMarker := placeholderLine(c.htmlBlockText(hb)); isMarker {
				if closing {
					if num != k.N {
						return nil, nil, &PlaceholderError{N: num, Msg: fmt.Sprintf("close marker inside adf:%d, which is still open", k.N)}
					}
					if len(content) == 0 {
						content = []any{map[string]any{"type": "paragraph"}}
					}
					node["content"] = content
					return node, n, nil
				}
				inner, err := c.lookup(num, hash)
				if err != nil {
					return nil, nil, err
				}
				block, next, err := c.keptBlock(inner, n)
				if err != nil {
					return nil, nil, err
				}
				content = append(content, block)
				n = next
				continue
			}
		}
		if b := c.block(n); b != nil {
			content = append(content, b...)
		}
		if c.err != nil {
			return nil, nil, c.err
		}
	}
	return nil, nil, &PlaceholderError{N: k.N, Msg: fmt.Sprintf("open marker without its close marker (%s)", closeMarker(k.N))}
}

// readOnly finds the close marker of a block whose text stands between its
// markers only to be read, and refuses a text that was changed: the block goes
// back as it was, so the change would be lost without a word.
func (c *conv) readOnly(k Kept, marker ast.Node) (ast.Node, error) {
	c.substitute = false
	defer func() { c.substitute = true }()
	var text []any
	for n := marker.NextSibling(); n != nil; n = n.NextSibling() {
		if hb, ok := n.(*ast.HTMLBlock); ok {
			if num, _, closing, _ := placeholderLine(c.htmlBlockText(hb)); closing && num == k.N {
				shown := &conv{src: markdownBytes(k.Shown)}
				want, _ := shown.blocksIn(parse(shown.src, nil), c.parent)
				if len(text) > 0 && !slices.Equal(seenBlocks(nodesOf(text), c.parent), seenBlocks(nodesOf(want), c.parent)) {
					return nil, &PlaceholderError{N: k.N, Msg: fmt.Sprintf("the text between these markers is read-only — markdown cannot hold all of this %s. Undo the change there, or delete both markers to save the text as plain markdown; Jira itself or --adf-file changes it whole", k.Type)}
				}
				return n, nil
			}
		}
		text = append(text, c.block(n)...)
	}
	return nil, &PlaceholderError{N: k.N, Msg: fmt.Sprintf("open marker without its close marker (%s)", closeMarker(k.N))}
}

func (c *conv) htmlBlockText(v *ast.HTMLBlock) string {
	var b strings.Builder
	for i := 0; i < v.Lines().Len(); i++ {
		seg := v.Lines().At(i)
		b.Write(seg.Value(c.src))
	}
	if v.HasClosure() {
		b.Write(v.ClosureLine.Value(c.src))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (c *conv) block(n ast.Node) []any {
	switch v := n.(type) {
	case *ast.Paragraph, *ast.TextBlock:
		return c.paragraph(n)
	case *ast.Heading:
		return []any{withContent(map[string]any{"type": "heading", "attrs": map[string]any{"level": v.Level}}, c.inlines(n, nil))}
	case *ast.ThematicBreak:
		return []any{map[string]any{"type": "rule"}}
	case *ast.FencedCodeBlock:
		node := map[string]any{"type": "codeBlock"}
		// All of the words after the fence, not only the first: the rest is
		// what the person wrote too (`go title="main"`).
		if v.Info != nil {
			if lang := strings.TrimSpace(string(v.Info.Segment.Value(c.src))); lang != "" {
				node["attrs"] = map[string]any{"language": lang}
			}
		}
		return []any{withContent(node, c.codeText(v))}
	case *ast.CodeBlock:
		return []any{withContent(map[string]any{"type": "codeBlock"}, c.codeText(v))}
	case *ast.Blockquote:
		inner, _ := c.blocksIn(n, "blockquote")
		return []any{withContent(map[string]any{"type": "blockquote"}, orEmptyParagraph(inner))}
	case *ast.List:
		node := map[string]any{"type": "bulletList"}
		if v.IsOrdered() {
			node = map[string]any{"type": "orderedList", "attrs": map[string]any{"order": v.Start}}
		}
		return []any{withContent(node, c.blocks(n))}
	case *ast.ListItem:
		inner, _ := c.blocksIn(n, "listItem")
		return []any{withContent(map[string]any{"type": "listItem"}, orEmptyParagraph(inner))}
	case *ast.HTMLBlock:
		// Raw HTML is text: nothing this package emits is rendered as HTML.
		// (A placeholder line was taken by blocksIn before reaching here.)
		return []any{withContent(map[string]any{"type": "paragraph"}, textNode(c.htmlBlockText(v), nil))}
	case *extast.Table:
		rows := c.blocks(n)
		if len(rows) > 1 && isEmptyRow(rows[0]) {
			// GFM has no table without a header; an empty one stands for none.
			rows = rows[1:]
		}
		return []any{withContent(map[string]any{"type": "table"}, rows)}
	case *extast.TableHeader:
		return []any{withContent(map[string]any{"type": "tableRow"}, c.cells(n, "tableHeader"))}
	case *extast.TableRow:
		return []any{withContent(map[string]any{"type": "tableRow"}, c.cells(n, "tableCell"))}
	}
	return nil
}

// orEmptyParagraph: ADF has no empty list item or quote.
func orEmptyParagraph(content []any) []any {
	if len(content) == 0 {
		return []any{map[string]any{"type": "paragraph"}}
	}
	return content
}

func isEmptyRow(row any) bool {
	cells, _ := row.(map[string]any)["content"].([]any)
	for _, cell := range cells {
		content, _ := cell.(map[string]any)["content"].([]any)
		if len(content) != 1 || content[0].(map[string]any)["content"] != nil {
			return false
		}
	}
	return true
}

// beyondLastCell is what a row holds after as many cells as the header has. GFM
// drops it, and with it the end of a line with a `|` in its text.
func (c *conv) beyondLastCell(cell ast.Node) string {
	if cell.NextSibling() != nil || cell.Lines().Len() == 0 {
		return ""
	}
	rest := string(c.src[cell.Lines().At(0).Stop:])
	rest, _, _ = strings.Cut(rest, "\n")
	rest = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rest), "|"))
	return strings.TrimSpace(strings.TrimSuffix(rest, "|"))
}

func (c *conv) cells(row ast.Node, kind string) []any {
	var out []any
	for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
		c.inCell, c.hoisted = true, nil
		saved := c.parent
		c.parent = kind
		inl := c.inlines(cell, nil)
		if rest := c.beyondLastCell(cell); rest != "" {
			inl = mergeText(append(inl, textNode(" | "+resolveEscapes(rest), nil)...))
		}
		if len(c.hoisted) > 0 {
			// ponytail: a hoisted block lands after the cell's paragraph
			// whatever its original position; a cell with a block before its
			// text comes back reordered. Positional markers if it matters.
			// The writer joined the cell's paragraph and its block markers
			// with spaces; the block is a sibling again, so the spaces go.
			inl = trimEdgeSpace(inl)
		}
		para := withContent(map[string]any{"type": "paragraph"}, inl)
		content := append([]any{para}, c.hoisted...)
		c.parent = saved
		c.inCell, c.hoisted = false, nil
		out = append(out, map[string]any{"type": kind, "content": content})
	}
	return out
}

func (c *conv) codeText(n ast.Node) []any {
	var b strings.Builder
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		b.Write(seg.Value(c.src))
	}
	s := strings.TrimSuffix(b.String(), "\n")
	if s == "" {
		return nil
	}
	return []any{map[string]any{"type": "text", "text": s}}
}

// inlines flattens an inline subtree into ADF text/hardBreak nodes, marks
// accumulating down the tree.
func (c *conv) inlines(parent ast.Node, marks []any) []any {
	var out []any
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		switch v := n.(type) {
		case *ast.Text:
			seg := string(v.Segment.Value(c.src))
			if !v.IsRaw() {
				if c.paths == nil {
					c.paths = newWinPaths(c.src)
				}
				seg = resolveEscapesIn(c.paths, v.Segment.Start, v.Segment.Stop)
				// The backslash that ends a line makes a break of it; the one
				// that ends a path stays as well.
				if end := v.Segment.Stop; v.HardLineBreak() && end < len(c.src) && c.src[end] == '\\' && c.paths.literal(end) {
					seg += `\`
				}
			}
			out = append(out, textNode(seg, marks)...)
			if v.HardLineBreak() || v.SoftLineBreak() {
				out = append(out, map[string]any{"type": "hardBreak"})
			}
		case *ast.String:
			out = append(out, textNode(string(v.Value), marks)...)
		case *ast.CodeSpan:
			var b strings.Builder
			for t := v.FirstChild(); t != nil; t = t.NextSibling() {
				if tt, ok := t.(*ast.Text); ok {
					b.Write(tt.Segment.Value(c.src))
				}
			}
			out = append(out, textNode(b.String(), append(cloneMarks(marks), mark("code")))...)
		case *ast.Emphasis:
			m := "em"
			if v.Level >= 2 {
				m = "strong"
			}
			out = append(out, c.inlines(n, append(cloneMarks(marks), mark(m)))...)
		case *extast.Strikethrough:
			out = append(out, c.inlines(n, append(cloneMarks(marks), mark("strike")))...)
		case *ast.Link:
			attrs := map[string]any{"href": resolveEscapes(string(v.Destination))}
			if len(v.Title) > 0 {
				attrs["title"] = resolveEscapes(string(v.Title))
			}
			inner := c.inlines(n, append(cloneMarks(marks), map[string]any{"type": "link", "attrs": attrs}))
			if len(inner) == 0 || len(v.Destination) == 0 {
				// A link without words, or without an address, is no link in
				// ADF: what was typed stays.
				words, _ := json.Marshal(c.inlines(n, nil))
				inner = textNode("["+PlainText(words)+typedTarget(v.Destination, v.Title), marks)
			}
			out = append(out, inner...)
		case *ast.AutoLink:
			url := string(v.URL(c.src))
			label := string(v.Label(c.src))
			href := url
			if v.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(href), "mailto:") {
				href = "mailto:" + href
			}
			out = append(out, textNode(label, append(cloneMarks(marks), map[string]any{"type": "link", "attrs": map[string]any{"href": href}}))...)
		case *ast.Image:
			// ADF has no inline image by URL: one that cannot be a block of
			// its own stays the author's markdown, as text.
			url := resolveEscapes(string(v.Destination))
			literal := "![" + c.altText(v, false) + typedTarget(v.Destination, v.Title)
			if c.lift && len(marks) == 0 && isWebURL(url) {
				// ADF's image has one place for words.
				alt := strings.TrimSpace(c.altText(v, true) + " " + resolveEscapes(string(v.Title)))
				out = append(out, liftedImage{literal: literal, alt: alt, url: url})
				continue
			}
			out = append(out, textNode(literal, marks)...)
		case *ast.RawHTML:
			var b strings.Builder
			for i := 0; i < v.Segments.Len(); i++ {
				seg := v.Segments.At(i)
				b.Write(seg.Value(c.src))
			}
			if c.substitute {
				if num, hash, closing, isMarker := placeholderLine(b.String()); isMarker {
					if closing {
						c.fail(&PlaceholderError{N: num, Msg: "close marker in running text — a container's markers stand on their own lines"})
						continue
					}
					k, err := c.lookup(num, hash)
					if err != nil {
						c.fail(err)
						continue
					}
					if !k.Inline {
						if c.inCell {
							c.hoisted = append(c.hoisted, keptMap(k))
							continue
						}
						c.fail(&PlaceholderError{N: k.N, Msg: fmt.Sprintf("a %s is a block — its marker stands on a line of its own", k.Type)})
						continue
					}
					out = append(out, keptMap(k))
					continue
				}
			}
			out = append(out, textNode(b.String(), marks)...)
		default:
			out = append(out, c.inlines(n, marks)...)
		}
	}
	return mergeText(out)
}

// typedTarget is the end of a link or image that stays the text it was typed as.
func typedTarget(url, title []byte) string {
	if len(title) > 0 {
		return "](" + string(url) + ` "` + string(title) + `")`
	}
	return "](" + string(url) + ")"
}

// resolveEscapes does for a text segment what goldmark's HTML writer would:
// a backslash before ASCII punctuation is dropped, an entity reference is
// decoded. The parser leaves both in the segment. A backslash of a Windows path
// stays.
func resolveEscapes(s string) string {
	return resolveEscapesIn(newWinPaths([]byte(s)), 0, len(s))
}

// resolveEscapesIn does it for src[from:to], where the path that a segment is
// the middle of can be seen.
func resolveEscapesIn(paths *winPaths, from, to int) string {
	s := string(paths.src[from:to])
	if !strings.ContainsAny(s, "\\&") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\\' && i+1 < len(s) && util.IsPunct(s[i+1]) && !paths.literal(from+i) {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		if ch == '&' {
			if ent := entity.FindString(s[i:]); ent != "" {
				if dec := html.UnescapeString(ent); dec != ent {
					b.WriteString(dec)
					i += len(ent) - 1
					continue
				}
			}
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func mark(kind string) map[string]any { return map[string]any{"type": kind} }

func cloneMarks(m []any) []any { return append([]any(nil), m...) }

func textNode(s string, marks []any) []any {
	if s == "" {
		return nil
	}
	n := map[string]any{"type": "text", "text": s}
	if marks = allowedMarks(marks); len(marks) > 0 {
		n["marks"] = marks
	}
	return []any{n}
}

// allowedMarks is the single owner of which mark sets a text node may carry
// (GDK-1892). The ADF schema lets `code` combine only with `link`; Jira
// answers `code`+`strong` with 400 INVALID_INPUT. Every text node the
// converter emits passes through textNode, so every nesting (`**a `b`**`,
// `~~`b`~~`, `*_x_ `b`*`) is closed here: a code node keeps code (and link)
// and loses the style marks, the text around it keeps them.
func allowedMarks(marks []any) []any {
	hasCode := false
	for _, m := range marks {
		if mm, _ := m.(map[string]any); mm != nil && mm["type"] == "code" {
			hasCode = true
		}
	}
	if !hasCode {
		return marks
	}
	var out []any
	for _, m := range marks {
		if mm, _ := m.(map[string]any); mm != nil && (mm["type"] == "code" || mm["type"] == "link") {
			out = append(out, m)
		}
	}
	return out
}

func withContent(node map[string]any, content []any) map[string]any {
	if len(content) > 0 {
		node["content"] = content
	}
	return node
}

// mergeText joins adjacent text nodes with identical marks — goldmark splits
// text at every delimiter it considered, and one node per word is not a
// document anyone wants to diff.
func mergeText(nodes []any) []any {
	var out []any
	for _, n := range nodes {
		m, _ := n.(map[string]any)
		if len(out) > 0 && m != nil && m["type"] == "text" {
			if prev, _ := out[len(out)-1].(map[string]any); prev != nil && prev["type"] == "text" && sameMarks(prev["marks"], m["marks"]) {
				prev["text"] = prev["text"].(string) + m["text"].(string)
				continue
			}
		}
		out = append(out, n)
	}
	return out
}

func sameMarks(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

// ── ADF → markdown ────────────────────────────────────────────────────────

// Markdown recovers the editing source of an ADF document. A simple document
// (IsSimple: paragraphs, text, hardBreak, codeBlock, no marks) is what an
// older jira.Doc or a migration made of text a person typed — that text is
// returned as it was typed, markdown syntax included, so what looked like a
// wall of `**` and `##` edits as the markdown it always was. Anything richer
// is serialized with escaping, so a literal `*` in a Jira-authored body stays
// literal when it comes back through FromMarkdown; what markdown has no words
// for is flattened to its text (Source keeps it). A bare string body is
// returned as-is.
func Markdown(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var doc node
	if json.Unmarshal(raw, &doc) != nil {
		return PlainText(raw)
	}
	w := &writer{typed: IsSimple(string(raw))}
	w.lines = w.typed && hasEmptyParagraph(doc.Content)
	return strings.TrimRight(w.blocks("doc", doc.Content), "\n")
}

func hasEmptyParagraph(ns []node) bool {
	for _, n := range ns {
		if n.Type == "paragraph" && len(n.Content) == 0 {
			return true
		}
	}
	return false
}

// node is the typed walk shape. omitempty on every field but type: a kept
// node (preserve.go) is re-marshalled from this and must come out as the
// origin sent it — no "text":"" on a panel, no "attrs":null on a paragraph.
type node struct {
	Type    string         `json:"type"`
	Text    string         `json:"text,omitempty"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Marks   []node         `json:"marks,omitempty"`
	Content []node         `json:"content,omitempty"`
}

type writer struct {
	// typed: the document is text a person typed, and comes back as that.
	typed bool
	// lines: the document is an older jira.Doc — one paragraph per typed
	// line, an empty paragraph where the line was blank — so blocks are
	// separated by a newline, not a blank line, and the typed text comes
	// back exactly.
	lines bool
	// placeholders: what markdown cannot carry becomes a marker (preserve.go)
	// instead of its flattened text; kept collects those nodes in the order
	// their markers are numbered, and whole marks the blocks that were read
	// back as something else (check.go). cur is the type of the block whose
	// content is being rendered — a kept node's Parent.
	placeholders bool
	kept         []Kept
	whole        map[*node]bool
	cur          string
	// sameLine is >0 where text follows a marker on its line (a heading, a
	// table cell), so that nothing in it can start a block (GDK-1868).
	sameLine int
	// otherList: the list being rendered follows one of its kind, and takes the
	// other marker so that the two stay two.
	otherList bool
}

// blocks renders the blocks under parent, separated by blank lines.
func (w *writer) blocks(parent string, ns []node) string {
	saved := w.cur
	w.cur = parent
	defer func() { w.cur = saved }()
	for {
		mark := len(w.kept)
		s, alone := w.join(ns)
		if !w.placeholders || !w.keepMisread(s, alone, ns) {
			return s
		}
		w.kept = w.kept[:mark]
	}
}

func (w *writer) join(ns []node) (string, []string) {
	var b strings.Builder
	alone := make([]string, len(ns))
	var prev *node
	other := false
	for i := range ns {
		n := &ns[i]
		other = prev != nil && prev.Type == n.Type && !other && !w.whole[prev] && !w.whole[n]
		w.otherList = other
		s := w.block(n)
		alone[i] = s
		if s == "" && !(w.typed && n.Type == "paragraph") {
			continue
		}
		if prev != nil {
			b.WriteString("\n")
			if !w.lines && !w.tight(prev, n) {
				b.WriteString("\n")
			}
		}
		b.WriteString(s)
		prev = n
	}
	return b.String(), alone
}

// tight: a list nested under an item's paragraph has no blank line before it,
// which is also the only way md→ADF→md is the identity for "- b\n  - b2". It may
// follow the paragraph directly only when its first item has text, and an
// ordered one only when it starts at 1 (CommonMark).
func (w *writer) tight(prev, n *node) bool {
	if w.cur != "listItem" || prev.Type != "paragraph" || w.whole[prev] || w.whole[n] || len(n.Content) == 0 {
		return false
	}
	return (n.Type == "bulletList" || (n.Type == "orderedList" && attrInt(n.Attrs, "order", 1) == 1)) &&
		PlainText(mustJSON(n.Content[0])) != ""
}

func (w *writer) block(n *node) string {
	if alt, url, ok := webImage(*n, w.cur); ok {
		return imageMarkdown(alt, url)
	}
	if w.placeholders && (w.whole[n] || preservedBlock(*n)) {
		return w.keepBlock(n)
	}
	otherList := w.otherList
	switch n.Type {
	case "paragraph":
		return w.inline("paragraph", n.Content)
	case "heading":
		w.sameLine++
		text := w.inline("heading", n.Content)
		w.sameLine--
		return strings.TrimRight(strings.Repeat("#", headingLevel(*n))+" "+
			escapeClosingHash(strings.ReplaceAll(text, "\n", " ")), " ")
	case "rule":
		return "---"
	case "codeBlock":
		body := codeOf(*n)
		lang, _ := n.Attrs["language"].(string)
		tick := "`"
		if strings.Contains(lang, tick) {
			tick = "~"
		}
		fence := strings.Repeat(tick, 3)
		for strings.Contains(body, fence) {
			fence += tick
		}
		return fence + lang + "\n" + body + "\n" + fence
	case "blockquote":
		return prefixLines(w.blocks("blockquote", n.Content), "> ", "> ")
	case "bulletList", "orderedList":
		items := make([]string, len(n.Content))
		for i := range n.Content {
			marker := listMarker(*n, i, otherList)
			items[i] = prefixLines(w.blocks("listItem", n.Content[i].Content), marker, strings.Repeat(" ", len(marker)))
		}
		return strings.Join(items, "\n")
	case "table":
		return w.table(*n)
	case "mediaSingle", "mediaGroup", "media", "mediaInline":
		return w.inline(w.cur, []node{*n})
	default:
		// Unknown block (panel, expand, extension, …): its blocks, flattened.
		// (Only without placeholders — with them, preservedBlock caught it.)
		if len(n.Content) > 0 && isBlock(n.Content[0].Type) {
			return w.blocks(n.Type, n.Content)
		}
		return w.inline(n.Type, n.Content)
	}
}

func headingLevel(n node) int { return min(max(attrInt(n.Attrs, "level", 1), 1), 6) }

func codeOf(n node) string {
	var b strings.Builder
	for _, c := range n.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

func listMarker(list node, item int, other bool) string {
	switch {
	case list.Type == "orderedList" && other:
		return strconv.Itoa(attrInt(list.Attrs, "order", 1)+item) + ") "
	case list.Type == "orderedList":
		return strconv.Itoa(attrInt(list.Attrs, "order", 1)+item) + ". "
	case other:
		return "* "
	}
	return "- "
}

func isBlock(t string) bool {
	switch t {
	case "paragraph", "heading", "rule", "codeBlock", "blockquote", "bulletList", "orderedList", "table", "panel", "expand", "mediaSingle", "mediaGroup":
		return true
	}
	return false
}

// maxColspan is HTML's own limit; a number from an origin sizes a loop here.
const maxColspan = 1000

func (w *writer) table(n node) string {
	var rows [][]string
	header := false
	width := 0
	// A merged cell leaves the rest of its place empty, so that what follows
	// stands under its own column. taken counts the rows a column is merged into.
	taken := map[int]int{}
	for ri, row := range n.Content {
		var cells []string
		skip := func() {
			for taken[len(cells)] > 0 {
				taken[len(cells)]--
				cells = append(cells, "")
			}
		}
		for _, cell := range row.Content {
			header = header || (ri == 0 && cell.Type == "tableHeader")
			skip()
			text := w.cell(cell)
			for range min(max(attrInt(cell.Attrs, "colspan", 1), 1), maxColspan) {
				taken[len(cells)] = attrInt(cell.Attrs, "rowspan", 1) - 1
				cells = append(cells, text)
				text = ""
			}
		}
		skip()
		width = max(width, len(cells))
		rows = append(rows, cells)
	}
	if width == 0 {
		return ""
	}
	if !header {
		// GFM needs a header row; an ADF table without one gets an empty one.
		rows = append([][]string{nil}, rows...)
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

// cell is a cell on one line: GFM has no blocks in it. One that has them comes
// back as something else, and its table is kept whole for it.
func (w *writer) cell(cell node) string {
	saved := w.cur
	w.cur = cell.Type
	w.sameLine++
	defer func() { w.cur = saved; w.sameLine-- }()
	var parts []string
	for i := range cell.Content {
		if s := w.block(&cell.Content[i]); s != "" {
			parts = append(parts, strings.ReplaceAll(s, "\n", " "))
		}
	}
	return strings.ReplaceAll(strings.Join(parts, " "), "|", "\\|")
}

// prefixLines puts first before the first line of s and rest before the others.
func prefixLines(s, first, rest string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		prefix := rest
		if i == 0 {
			prefix = first
		}
		if l == "" {
			prefix = strings.TrimRight(prefix, " ")
		}
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}

// inline renders inline nodes under parent: marks become delimiters, hardBreak
// a newline, a mention its @label, everything else its visible text.
func (w *writer) inline(parent string, ns []node) string {
	if w.typed {
		var b strings.Builder
		for _, n := range ns {
			if n.Type == "hardBreak" {
				b.WriteString("\n")
			}
			b.WriteString(n.Text)
		}
		return b.String()
	}
	saved := w.cur
	w.cur = parent
	defer func() { w.cur = saved }()
	runs := runsOf(tidy(glyphs(ns, w.placeholders)))
	for {
		mark := len(w.kept)
		s := writeTokens(tokensOf(runs, func(n node) string { return w.keep(n, w.cur, true) }), w.sameLine == 0)
		if !w.placeholders || !w.keepMisreadRun(s, runs) {
			return s
		}
		w.kept = w.kept[:mark]
	}
}

func inlineLabel(n node) string {
	if s, _ := n.Attrs["text"].(string); s != "" {
		return s
	}
	switch n.Type {
	case "emoji":
		if s, _ := n.Attrs["shortName"].(string); s != "" {
			return s
		}
	case "date":
		if ts, _ := n.Attrs["timestamp"].(string); ts != "" {
			return ts
		}
	case "inlineCard":
		if u, _ := n.Attrs["url"].(string); u != "" {
			return u
		}
	}
	return ""
}

// escapeClosingHash protects a heading's trailing `#` run: CommonMark reads
// it (with the space before it, and trailing spaces after) as the heading's
// closing sequence and drops it, so the first `#` of the run is escaped. A
// run not preceded by a space or the start of the text closes nothing —
// `## foo#` keeps its `#` — and is left alone.
func escapeClosingHash(s string) string {
	end := len(s)
	for end > 0 && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	start := end
	for start > 0 && s[start-1] == '#' {
		start--
	}
	if start == end || (start > 0 && s[start-1] != ' ' && s[start-1] != '\t') {
		return s
	}
	return s[:start] + `\` + s[start:]
}

func attrInt(attrs map[string]any, key string, def int) int {
	switch v := attrs[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// trimEdgeSpace strips leading space from the first text node and trailing
// space from the last, dropping either if that empties it.
func trimEdgeSpace(nodes []any) []any {
	if len(nodes) == 0 {
		return nodes
	}
	if m, ok := nodes[0].(map[string]any); ok && m["type"] == "text" {
		m["text"] = strings.TrimLeft(m["text"].(string), " ")
		if m["text"] == "" {
			nodes = nodes[1:]
		}
	}
	if len(nodes) == 0 {
		return nil
	}
	if m, ok := nodes[len(nodes)-1].(map[string]any); ok && m["type"] == "text" {
		m["text"] = strings.TrimRight(m["text"].(string), " ")
		if m["text"] == "" {
			nodes = nodes[:len(nodes)-1]
		}
	}
	return nodes
}
