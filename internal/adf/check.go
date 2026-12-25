package adf

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// What Source writes is read back before it is shown (GDK-2155). Which marks,
// tables and lists survive markdown is the parser's rule, with corners no list
// of ours would keep up with; so the writer asks it, and what comes back as
// something else is kept whole behind a marker like any node markdown lacks.
//
// Two documents are the same here when a reader sees no difference. Not told
// apart:
//
//   - the order of marks, and how a text of one style is cut into nodes;
//   - bold, italics and strike on the spaces at either end of a marked stretch;
//   - spaces at the end of a line, and breaks at the end of a paragraph;
//   - a newline in a text and a hardBreak, which both renderers show alike;
//   - ids and defaults that show nothing (seenAttrs);
//   - an empty paragraph. It is the one that shows, as a gap: people press Enter
//     twice, markdown separates paragraphs anyway, and a marker for every gap
//     would bury the text.

// seen is n as a reader sees it, "" for nothing at all.
func seen(n node, parent string) string {
	if alt, url, ok := webImage(n, parent); ok {
		return "image" + string(mustJSON([]string{strings.Join(strings.Fields(alt), " "), url}))
	}
	var inner string
	switch {
	case n.Type == "paragraph" || n.Type == "heading":
		inner = seenInline(n.Content)
		if inner == "" && n.Type == "paragraph" && len(n.Marks) == 0 {
			return ""
		}
	case n.Type == "codeBlock":
		inner = strconv.Quote(codeOf(n))
	case n.Type == "rule":
	case markdownTypes[n.Type] || containerTypes[n.Type]:
		inner = strings.Join(seenBlocks(n.Content, n.Type), ",")
	default:
		return n.Type + nodeHash(n)
	}
	return n.Type + string(mustJSON([]any{seenAttrs(n), n.Marks})) + "{" + inner + "}"
}

func seenBlocks(ns []node, parent string) []string {
	var out []string
	for _, n := range ns {
		if s := seen(n, parent); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func seenInline(ns []node) string {
	var b strings.Builder
	for _, r := range runsOf(tidy(glyphs(ns, true))) {
		switch {
		case r.node != nil:
			b.WriteString(nodeHash(*r.node))
		case r.brk:
			b.WriteString("/")
		default:
			b.Write(mustJSON([]any{r.text, r.style.nodes()}))
		}
	}
	return b.String()
}

// seenAttrs drops the attributes that show nothing.
func seenAttrs(n node) map[string]any {
	out := map[string]any{}
	for name, v := range n.Attrs {
		switch {
		case v == nil || v == "" || v == false || name == "localId" || name == "uniqueId",
			(name == "colspan" || name == "rowspan") && attrInt(n.Attrs, name, 1) == 1,
			name == "order" && attrInt(n.Attrs, name, 1) == 1,
			name == "level",
			// Where a table of the full width stands.
			n.Type == "table" && name == "layout" && (v == "default" || v == "center" || v == "align-start"),
			n.Type == "table" && name == "displayMode" && v == "default":
			continue
		}
		out[name] = v
	}
	if n.Type == "heading" {
		out["level"] = headingLevel(n)
	}
	return out
}

// readBack is the markdown s as the blocks a save would make of it under the
// block being rendered.
func (w *writer) readBack(s string) []node {
	src := markdownBytes(s)
	c := &conv{src: src, base: w.kept, used: map[int]bool{}, substitute: true}
	content, err := c.blocksIn(parse(src, w.kept), w.cur)
	if err != nil {
		return nil
	}
	return nodesOf(content)
}

// keepMisread marks the blocks of ns that s, their markdown, does not give
// back, and reports whether there is one that was not marked before. alone is
// the markdown of each block.
func (w *writer) keepMisread(s string, alone []string, ns []node) bool {
	got := seenBlocks(w.readBack(s), w.cur)
	want := make([]string, len(ns))
	for i := range ns {
		want[i] = seen(ns[i], w.cur)
	}
	if slices.Equal(got, slices.DeleteFunc(slices.Clone(want), func(s string) bool { return s == "" })) {
		return false
	}
	fresh := false
	mark := func(i int) {
		fresh = fresh || !w.whole[&ns[i]]
		w.whole[&ns[i]] = true
	}
	for i := range ns {
		if want[i] != "" && !slices.Equal(seenBlocks(w.readBack(alone[i]), w.cur), want[i:i+1]) {
			mark(i)
		}
	}
	if fresh {
		return true
	}
	// Each is right alone, so two of them run together: the first out of step,
	// or else every one.
	at := 0
	for i := range ns {
		if want[i] == "" {
			continue
		}
		if at >= len(got) || got[at] != want[i] {
			mark(i)
			break
		}
		at++
	}
	for i := range ns {
		if !fresh && want[i] != "" {
			mark(i)
		}
	}
	return fresh
}

// keepMisreadRun is keepMisread for the runs of one paragraph.
func (w *writer) keepMisreadRun(s string, runs []run) bool {
	var got []glyph
	// After a heading marker nothing in the text can start a block.
	prefix := ""
	if w.sameLine > 0 {
		prefix = "# "
	}
	if back := w.readBack(prefix + s); len(back) == 1 && (back[0].Type == "paragraph" || back[0].Type == "heading") {
		got = tidy(glyphs(back[0].Content, true))
	}
	at := 0
	for i := range runs {
		r := &runs[i]
		want := r.glyphs()
		same := at+len(want) <= len(got)
		for j := 0; same && j < len(want); j++ {
			same = want[j].same(got[at+j])
		}
		if same {
			at += len(want)
			continue
		}
		// The run itself, or the nearest one that is still text.
		for _, j := range append([]int{i}, otherThan(i, len(runs))...) {
			if r := runs[j]; !r.brk && r.node == nil {
				runs[j] = run{node: &node{Type: "text", Text: r.text, Marks: r.style.nodes()}}
				return true
			}
		}
		return false
	}
	return false
}

func otherThan(i, n int) []int {
	var out []int
	for d := 1; d < n; d++ {
		if i-d >= 0 {
			out = append(out, i-d)
		}
		if i+d < n {
			out = append(out, i+d)
		}
	}
	return out
}

func (r run) glyphs() []glyph {
	if r.brk {
		return []glyph{{brk: true}}
	}
	if r.node != nil {
		return glyphs([]node{*r.node}, true) // a kept text reads as text
	}
	out := make([]glyph, 0, len(r.text))
	for _, c := range r.text {
		out = append(out, glyph{r: c, style: r.style})
	}
	return out
}

func (g glyph) same(o glyph) bool {
	if g.node != nil && o.node != nil {
		return nodeHash(*g.node) == nodeHash(*o.node)
	}
	return g == o
}

func nodesOf(blocks []any) []node {
	var out []node
	_ = json.Unmarshal(mustJSON(blocks), &out)
	return out
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v) // every value here came from JSON
	return b
}
