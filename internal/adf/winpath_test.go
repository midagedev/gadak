package adf

import (
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
)

func paragraphOf(nodes ...any) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"type": "doc", "version": 1, "content": []any{
		map[string]any{"type": "paragraph", "content": nodes},
	}})
	return raw
}

func textOf(s string, marks ...string) any {
	n := map[string]any{"type": "text", "text": s}
	var ms []any
	for _, m := range marks {
		ms = append(ms, map[string]any{"type": m})
	}
	if ms != nil {
		n["marks"] = ms
	}
	return n
}

// A path is what it says, as it is shown, as it is edited and as it is typed.
func TestWindowsPathsKeepTheirBackslashes(t *testing.T) {
	for _, s := range []string{
		`\\192.0.2.7\data\models`,
		`see \\nas\share\_old\v1.2 (new)`,
		`(\\nas\share\a.txt)`,
		`경로: \\nas\공유\결과`,
		`경로\\nas\공유`,
		`F:\Projects\_Clouds\work`,
		`C:\cases\..\x`,
		`runs at D:\runs\<shape>\batch_{a,b}\*.log`,
		`C:\dir\`,
		`\\nas\c$\[old]\x`,
	} {
		raw := paragraphOf(textOf(s))
		if got := PlainText(FromMarkdown(s)); got != s {
			t.Errorf("typed %q is stored as %q", s, got)
		}
		p := Present(raw, s, DialectMarkdown)
		if got := PlainText(p.Display); got != s {
			t.Errorf("%q is shown as %q", s, got)
		}
		back, _, err := FromMarkdownWith(p.Source, raw)
		if err != nil || PlainText(back) != s {
			t.Errorf("%q becomes %q by an edit that changes nothing (%v)", s, PlainText(back), err)
		}
	}
	// A path that ends a line ends with its backslash, and the line ends too.
	if got := PlainText(FromMarkdown("C:\\dir\\\nnext")); got != "C:\\dir\\\nnext" {
		t.Errorf("a path at the end of a line: %q", got)
	}
}

func TestMarkdownEscapesOutsideAPathStillEscape(t *testing.T) {
	for in, want := range map[string]string{
		`a \* b \_c\_ \[x\]`:    `a * b _c_ [x]`,
		`2 \\ 3`:                `2 \ 3`,
		`\\nas\\share\\x`:       `\nas\share\x`,
		`C:\\dir\\_x`:           `C:\dir\_x`,
		`C:\*x\*`:               `C:*x*`,
		`https:\\_x`:            `https:\_x`,
		`say \"C:\dir\x\" once`: `say "C:\dir\x" once`,
	} {
		if got := PlainText(FromMarkdown(in)); got != want {
			t.Errorf("%q reads as %q, want %q", in, got, want)
		}
	}
	table := FromMarkdown("| a | b |\n|---|---|\n| C:\\dir\\x \\| y | z |")
	if got := PlainText(table); !strings.Contains(got, `C:\dir\x | y`) {
		t.Errorf("a cell with a path and an escaped bar: %q", got)
	}
}

// The writer's own output never looks like a path that was typed: a formatted
// body with backslashes in any place comes back as it was.
func TestFormattedBodiesWithBackslashesRoundTrip(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	parts := []string{`\`, `\\`, `C:`, `C:\`, `nas`, `_`, `*`, `.`, `[`, `]`, ` `, `x`, `가`, `$`, `|`, `<`, `~`, `"`, "`"}
	for range 20000 {
		var b strings.Builder
		b.WriteString("a")
		for range 1 + rnd.Intn(9) {
			b.WriteString(parts[rnd.Intn(len(parts))])
		}
		b.WriteString("z")
		s := b.String()
		raw := paragraphOf(textOf("bold", "strong"), textOf(" "+s))
		src := Source(raw)
		back, _, err := FromMarkdownWith(src, raw)
		if err != nil || PlainText(back) != "bold "+s {
			t.Fatalf("%q -> %q -> %q (%v)", s, src, PlainText(back), err)
		}
	}
}
