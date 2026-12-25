package adf

import (
	"html"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/util"
)

// Inline content as markdown. The nodes become runs — text in one style, a line
// break, a node kept whole — and the runs become tokens, in which a mark is
// opened and closed once however many runs it spans. Whether the result reads
// back as the same runs is not judged here but asked of the parser (check.go).

// style is what markdown can say about a stretch of text.
type style struct {
	strong, em, strike, code, link bool
	href, title                    string
}

func styleOf(marks []node) style {
	var s style
	for _, m := range marks {
		switch m.Type {
		case "strong":
			s.strong = true
		case "em":
			s.em = true
		case "strike":
			s.strike = true
		case "code":
			s.code = true
		case "link":
			s.link = true
			s.href, _ = m.Attrs["href"].(string)
			s.title, _ = m.Attrs["title"].(string)
		}
	}
	return s
}

// nodes is the marks of s as ADF has them.
func (s style) nodes() []node {
	var out []node
	for _, m := range []struct {
		on   bool
		kind string
	}{{s.strong, "strong"}, {s.em, "em"}, {s.strike, "strike"}, {s.code, "code"}} {
		if m.on {
			out = append(out, node{Type: m.kind})
		}
	}
	if s.link {
		attrs := map[string]any{"href": s.href}
		if s.title != "" {
			attrs["title"] = s.title
		}
		out = append(out, node{Type: "link", Attrs: attrs})
	}
	return out
}

// glyph is one character of inline content, or a break, or a node.
type glyph struct {
	r     rune
	style style
	brk   bool
	node  *node
}

func (g glyph) isText() bool { return !g.brk && g.node == nil }

// blank is a space whose style does not show.
func (g glyph) blank() bool { return g.isText() && !g.style.code && util.IsSpaceRune(g.r) }

type run struct {
	text  string
	style style
	brk   bool
	node  *node
}

// glyphs flattens inline nodes. With keep, a node markdown has no words for is
// one glyph; without, it is its label.
func glyphs(ns []node, keep bool) []glyph {
	var out []glyph
	add := func(s string, st style) {
		for _, r := range s {
			out = append(out, glyph{r: r, style: st, brk: r == '\n'})
		}
	}
	for i := range ns {
		n := &ns[i]
		if keep && preservedInline(*n) {
			// Two texts of one colour are one: a save would join them (mergeText).
			if last := len(out) - 1; last >= 0 && n.Type == "text" && out[last].node != nil && out[last].node.Type == "text" &&
				reflect.DeepEqual(out[last].node.Marks, n.Marks) {
				joined := *out[last].node
				joined.Text += n.Text
				out[last].node = &joined
				continue
			}
			out = append(out, glyph{node: n})
			continue
		}
		switch n.Type {
		case "text":
			add(n.Text, styleOf(n.Marks))
		case "hardBreak":
			out = append(out, glyph{brk: true})
		case "mention", "emoji", "status", "date", "inlineCard":
			add(inlineLabel(*n), style{})
		case "media", "mediaInline":
			alt, _ := n.Attrs["alt"].(string)
			add(alt, style{})
		default:
			out = append(out, glyphs(n.Content, keep)...)
		}
	}
	return out
}

// tidy takes away what a reader does not see and markdown cannot write: bold,
// italics and strike on the spaces at either end of a marked stretch, the
// spaces at the end of a line, and the breaks at the end of the paragraph.
func tidy(gs []glyph) []glyph {
	for _, flag := range []func(*style) *bool{
		func(s *style) *bool { return &s.strong },
		func(s *style) *bool { return &s.em },
		func(s *style) *bool { return &s.strike },
	} {
		marked := func(g *glyph) bool { return g.isText() && *flag(&g.style) }
		for i := 0; i < len(gs); i++ {
			if !marked(&gs[i]) {
				continue
			}
			end := i + 1
			for end < len(gs) && (gs[end].brk || marked(&gs[end])) {
				end++
			}
			for j := i; j < end && (gs[j].brk || gs[j].blank()); j++ {
				*flag(&gs[j].style) = false
			}
			for j := end - 1; j >= i && (gs[j].brk || gs[j].blank()); j-- {
				*flag(&gs[j].style) = false
			}
			i = end
		}
	}
	var out []glyph
	trim := func(all bool) {
		for len(out) > 0 {
			last := out[len(out)-1]
			if !(last.blank() && last.r < 0x80) && !(all && last.brk) {
				return
			}
			out = out[:len(out)-1]
		}
	}
	for _, g := range gs {
		if g.brk {
			trim(false)
			g.style = style{}
		}
		out = append(out, g)
	}
	trim(true)
	return out
}

func runsOf(gs []glyph) []run {
	var out []run
	for _, g := range gs {
		if last := len(out) - 1; g.isText() && last >= 0 && out[last].text != "" && out[last].style == g.style {
			out[last].text += string(g.r)
			continue
		}
		r := run{style: g.style, brk: g.brk, node: g.node}
		if g.isText() {
			r.text = string(g.r)
		}
		out = append(out, r)
	}
	return out
}

// ── tokens ───────────────────────────────────────────────────────────────

// Marks, in the order they nest when they span the same runs.
const (
	markLink = iota
	markStrong
	markEm
	markStrike
	markCount
)

func (s style) has(mark int) bool {
	return [markCount]bool{s.link, s.strong, s.em, s.strike}[mark]
}

// carries reports that a mark open for from goes on through to.
func carries(from, to style, mark int) bool {
	return from.has(mark) && to.has(mark) && (mark != markLink || (from.href == to.href && from.title == to.title))
}

type token struct {
	text   []rune // written escaped
	raw    string // written as it is: a code span, a marker
	brk    bool
	open   string // delimiters
	close  string
	inLink bool
	// The first or last character of text as an entity, which is punctuation
	// to the delimiter beside it.
	entityFirst, entityLast bool
}

func tokensOf(runs []run, keep func(node) string) []token {
	styles := make([]style, len(runs))
	for i, r := range runs {
		styles[i] = r.style
	}
	// A break is inside whatever goes on after it.
	for i, r := range runs {
		if !r.brk || i == 0 {
			continue
		}
		next := i + 1
		for next < len(runs) && runs[next].brk {
			next++
		}
		if next < len(runs) {
			styles[i] = common(styles[i-1], runs[next].style)
		}
	}
	var out []token
	type opened struct{ mark, at int }
	var stack []opened
	closeTo := func(depth int, st style) {
		for len(stack) > depth {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			t := token{close: out[top.at].open}
			if top.mark == markLink {
				t.close = "](" + linkTarget(st.href, st.title) + ")"
			}
			out = append(out, t)
		}
	}
	prev := style{}
	for i, r := range runs {
		st := styles[i]
		depth := 0
		for depth < len(stack) && carries(prev, st, stack[depth].mark) {
			depth++
		}
		closeTo(depth, prev)
		for {
			mark, reach := -1, 0
			for m := range markCount {
				if !st.has(m) || slices.ContainsFunc(stack, func(o opened) bool { return o.mark == m }) {
					continue
				}
				n := 1
				for i+n < len(styles) && carries(st, styles[i+n], m) {
					n++
				}
				if n > reach {
					mark, reach = m, n
				}
			}
			if mark < 0 {
				break
			}
			stack = append(stack, opened{mark, len(out)})
			out = append(out, token{open: [markCount]string{"[", "**", "*", "~~"}[mark]})
		}
		switch {
		case r.node != nil:
			out = append(out, token{raw: keep(*r.node)})
		case r.brk:
			out = append(out, token{brk: true})
		case st.code:
			out = append(out, token{raw: codeSpan(r.text)})
		default:
			out = append(out, token{text: []rune(r.text), inLink: st.link})
		}
		prev = st
	}
	closeTo(0, prev)
	settleDelimiters(out)
	return out
}

func common(a, b style) style {
	s := style{strong: a.strong && b.strong, em: a.em && b.em, strike: a.strike && b.strike}
	if carries(a, b, markLink) {
		s.link, s.href, s.title = true, a.href, a.title
	}
	return s
}

// settleDelimiters picks `_` for italics with no letter against them, and gives a delimiter
// that CommonMark would not take for one the punctuation it needs.
func settleDelimiters(ts []token) {
	var opens []int
	for i := range ts {
		switch {
		case ts[i].open != "":
			opens = append(opens, i)
		case ts[i].close != "":
			from := opens[len(opens)-1]
			opens = opens[:len(opens)-1]
			if ts[i].close == "*" && isEdge(before(ts, from)) && isEdge(after(ts, i)) {
				ts[from].open, ts[i].close = "_", "_"
			}
		}
	}
	needsPunct := func(delim string, outer, inner rune) bool {
		return util.IsPunctRune(inner) && !isEdge(outer) && !(len(delim) == 2 && beside(outer, inner))
	}
	for i, t := range ts {
		prev, next := before(ts, i), after(ts, i)
		delim := t.open
		if t.close != "" {
			delim = t.close
			prev, next = next, prev
		}
		if delim == "" || delim == "[" || delim[0] == ']' {
			continue
		}
		if t.open != "" && needsPunct(delim, prev, next) {
			ts[i-1].entityLast = true
		}
		if t.close != "" && needsPunct(delim, prev, next) {
			ts[i+1].entityFirst = true
		}
		// A tilde against `~~` would make the run longer.
		if delim == "~~" && before(ts, i) == '~' {
			ts[i-1].entityLast = true
		}
		if delim == "~~" && after(ts, i) == '~' {
			ts[i+1].entityFirst = true
		}
	}
}

func isEdge(r rune) bool { return util.IsSpaceRune(r) || util.IsPunctRune(r) }

// before and after are the characters on either side of a token.
func before(ts []token, i int) rune {
	if i == 0 || ts[i-1].brk {
		return '\n'
	}
	t := ts[i-1]
	if t.text != nil {
		return t.text[len(t.text)-1]
	}
	s := []rune(t.raw + t.open + t.close)
	return s[len(s)-1]
}

func after(ts []token, i int) rune {
	if i+1 >= len(ts) || ts[i+1].brk {
		return '\n'
	}
	t := ts[i+1]
	if t.text != nil {
		return t.text[0]
	}
	return []rune(t.raw + t.open + t.close)[0]
}

// ── tokens → text ────────────────────────────────────────────────────────

// inlineWriter writes tokens. leading: a line may start a block, so what would
// start one is escaped — not in a heading or a table cell, whose text follows a
// marker on the same line.
type inlineWriter struct {
	strings.Builder
	leading   bool
	lineStart bool
}

func writeTokens(ts []token, leading bool) string {
	w := &inlineWriter{leading: leading, lineStart: true}
	for i, t := range ts {
		switch {
		case t.brk:
			if w.lineStart {
				// A blank line would end the paragraph; this one is a break too.
				w.WriteString(`\`)
			}
			w.WriteString("\n")
			w.lineStart = true
			continue
		case t.text != nil:
			w.text(ts, i)
		default:
			w.WriteString(t.raw + t.open + t.close)
		}
		w.lineStart = false
	}
	return w.String()
}

var listNumber = regexp.MustCompile(`^\d+[.)]`)

func (w *inlineWriter) text(ts []token, i int) {
	t := ts[i]
	for j := 0; j < len(t.text); j++ {
		r := t.text[j]
		prev, next := before(ts, i), after(ts, i)
		if j > 0 {
			prev = t.text[j-1]
		}
		if j+1 < len(t.text) {
			next = t.text[j+1]
		}
		if r == '_' {
			prev, next = aroundRun(t.text, j, before(ts, i), after(ts, i))
		}
		starts := w.lineStart
		w.lineStart = false
		switch {
		case (j == 0 && t.entityFirst) || (j == len(t.text)-1 && t.entityLast),
			// Spaces that start a line are dropped, or make it code.
			starts && (r == ' ' || r == '\t'):
			w.WriteString("&#" + strconv.Itoa(int(r)) + ";")
			continue
		case starts && w.leading:
			rest := string(t.text[j:])
			if number := listNumber.FindString(rest); number != "" {
				w.WriteString(number[:len(number)-1] + `\` + number[len(number)-1:])
				j += len(number) - 1
				continue
			}
			if startsBlock(r, next) || ((r == '|' || r == ':') && isDelimiterRow(ts, i, rest)) {
				w.WriteString(`\`)
				break
			}
			fallthrough
		default:
			if needsEscape(r, prev, next) || (r == ']' && t.inLink) ||
				(r == '!' && j+1 == len(t.text) && next == '[') ||
				(r == '&' && isEntity(t.text[j:])) {
				w.WriteString(`\`)
			}
		}
		w.WriteRune(r)
	}
}

// aroundRun is what stands on either side of the run of one character at rs[at].
func aroundRun(rs []rune, at int, before, after rune) (rune, rune) {
	from, to := at, at
	for from > 0 && rs[from-1] == rs[at] {
		from--
	}
	for to+1 < len(rs) && rs[to+1] == rs[at] {
		to++
	}
	if from > 0 {
		before = rs[from-1]
	}
	if to+1 < len(rs) {
		after = rs[to+1]
	}
	return before, after
}

// startsBlock: r at the start of a line makes it a heading, quote, list or rule.
func startsBlock(r, next rune) bool {
	switch r {
	case '#', '>', '+', '-', '=':
		return true
	case '*', '_':
		return util.IsSpaceRune(next)
	}
	return false
}

// isDelimiterRow: the line would make the one above it the head of a table.
func isDelimiterRow(ts []token, i int, line string) bool {
	for i++; i < len(ts) && !ts[i].brk; i++ {
		line += string(ts[i].text) + ts[i].raw + ts[i].open + ts[i].close
	}
	return strings.Contains(line, "-") && strings.Trim(line, " \t|:-") == ""
}

// needsEscape: r between prev and next would be read as syntax. Only where it
// could open or close something — a_b and 2 * 3 are left alone, because
// CommonMark leaves them alone too.
func needsEscape(r, prev, next rune) bool {
	switch r {
	case '\\', '`', '[':
		return true
	case '*':
		return !util.IsSpaceRune(prev) || !util.IsSpaceRune(next)
	case '_':
		return !(!isEdge(prev) && !isEdge(next)) && !(util.IsSpaceRune(prev) && util.IsSpaceRune(next))
	case '~':
		return next == '~' || prev == '~'
	case '<':
		return next < 0x80 && !isEdge(next) || next == '/' || next == '!' || next == '?'
	}
	return false
}

var entity = regexp.MustCompile(`^&#?[0-9A-Za-z]{1,31};`)

func isEntity(rs []rune) bool {
	if len(rs) > 40 {
		rs = rs[:40]
	}
	s := entity.FindString(string(rs))
	return s != "" && html.UnescapeString(s) != s
}

// linkTarget is what stands between the parentheses of a link or an image.
func linkTarget(url, title string) string {
	depth, plain := 0, url != "" && !strings.HasPrefix(url, "<")
	for _, r := range url {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r <= ' ':
			plain = false
		}
		plain = plain && depth >= 0
	}
	target := escapeIn(url, `\`)
	if !plain || depth != 0 {
		target = "<" + escapeIn(url, `\<>`) + ">"
	}
	if title != "" {
		target += ` "` + escapeIn(title, `\"`) + `"`
	}
	return target
}

// escapeIn escapes the characters of set, and an ampersand that starts an entity.
func escapeIn(s, set string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if strings.ContainsRune(set, r) || (r == '&' && isEntity(rs[i:])) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func codeSpan(s string) string {
	fence := "`"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	// One space on either side is taken off again.
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") ||
		(strings.HasPrefix(s, " ") && strings.HasSuffix(s, " ") && strings.TrimSpace(s) != "") {
		s = " " + s + " "
	}
	return fence + s + fence
}
