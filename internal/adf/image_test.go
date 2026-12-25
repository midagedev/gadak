package adf

import (
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
)

const picture = "https://example.com/a.png?X-Sig=1&b=2"

// shape names the blocks of a document; an image is its alt and its address.
func shape(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var doc node
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var walk func(n node) string
	walk = func(n node) string {
		switch n.Type {
		case "text":
			return n.Text
		case "hardBreak":
			return "/"
		case "media":
			alt, _ := n.Attrs["alt"].(string)
			return alt + "@" + n.Attrs["url"].(string)
		}
		var parts []string
		for _, c := range n.Content {
			parts = append(parts, walk(c))
		}
		return n.Type + "(" + strings.Join(parts, "") + ")"
	}
	return walk(doc)
}

func TestImageByURL(t *testing.T) {
	image := "![before](" + picture + ")"
	block := "mediaSingle(before@" + picture + ")"
	for _, c := range []struct{ name, src, want string }{
		{"alone", image, block},
		{"without words", "![](" + picture + ")", "mediaSingle(@" + picture + ")"},
		{"one after the other", image + "\n" + image, block + block},
		{"between lines", "a\nb\n" + image + "\nc\nd", "paragraph(a/b)" + block + "paragraph(c/d)"},
		{"in a list", "- a\n\n  " + image, "bulletList(listItem(paragraph(a)" + block + "))"},
		{"first in a list", "- " + image, "bulletList(listItem(" + block + "))"},
		{"in a quote", "> " + image, "blockquote(" + block + ")"},
		{"in brackets", "![a](<https://example.com/a(1).png>)", "mediaSingle(a@https://example.com/a(1).png)"},
		// These stay what was typed.
		{"in running text", "see " + image + " here", "paragraph(see " + image + " here)"},
		{"two on a line", image + " " + image, "paragraph(" + image + " " + image + ")"},
		{"in a heading", "# " + image, "heading(" + image + ")"},
		{"in a link", "[" + image + "](https://example.com)", "paragraph(" + image + ")"},
		{"with marks", "x ![a *b* `c`](https://example.com/a.png)", "paragraph(x ![a b c](https://example.com/a.png))"},
		{"a file", "![a](shot.png)", "paragraph(![a](shot.png))"},
		{"another scheme", "![a](javascript:alert)", "paragraph(![a](javascript:alert))"},
		{"in a table", "| h |\n| --- |\n| " + image + " |", "table(tableRow(tableHeader(paragraph(h)))tableRow(tableCell(paragraph(" + image + "))))"},
	} {
		if got := shape(t, FromMarkdown(c.src)); got != "doc("+c.want+")" {
			t.Errorf("%s: %s, want doc(%s)", c.name, got, c.want)
		}
		with, _, err := FromMarkdownWith(c.src, nil)
		if err != nil || string(with) != string(FromMarkdown(c.src)) {
			t.Errorf("%s: the two converters differ: %s, %v", c.name, with, err)
		}
	}
}

// An edit of a page with an image must not be refused, nor change the image.
func TestImageByURLIsMarkdown(t *testing.T) {
	raw := FromMarkdown("# a\n\n![b [c] *d* \\& e](" + picture + ")\n\n- e\n\n  ![](https://example.com/a(1).png)")
	if loss := FormatLoss(string(raw)); len(loss) > 0 {
		t.Errorf("loss: %v", loss)
	}
	if kept := Preserved(raw); len(kept) > 0 {
		t.Errorf("kept: %v", kept)
	}
	if got := FromMarkdown(Source(raw)); string(got) != string(raw) {
		t.Errorf("%s\ncame back as\n%s\nthrough\n%s", raw, got, Source(raw))
	}
	if got := PlainText(raw); !strings.Contains(got, "b [c] d & e") {
		t.Errorf("not found by its words: %q", got)
	}
}

// What markdown doesn't say about an image is kept whole.
func TestImageWithMoreIsKept(t *testing.T) {
	media := `{"type":"media","attrs":{"type":"external","url":"https://example.com/a.png"}}`
	doc := func(block string) string { return `{"type":"doc","version":1,"content":[` + block + `]}` }
	for name, block := range map[string]string{
		"a size":        `{"type":"mediaSingle","attrs":{"layout":"center","width":50},"content":[` + media + `]}`,
		"another place": `{"type":"mediaSingle","attrs":{"layout":"wide"},"content":[` + media + `]}`,
		"a caption":     `{"type":"mediaSingle","attrs":{"layout":"center"},"content":[` + media + `,{"type":"caption"}]}`,
		"a link":        `{"type":"mediaSingle","attrs":{"layout":"center"},"marks":[{"type":"link","attrs":{"href":"https://example.com"}}],"content":[` + media + `]}`,
		"an attachment": `{"type":"mediaSingle","attrs":{"layout":"center"},"content":[{"type":"media","attrs":{"type":"file","id":"1","collection":""}}]}`,
		"a cell":        `{"type":"table","content":[{"type":"tableRow","content":[{"type":"tableCell","content":[{"type":"mediaSingle","attrs":{"layout":"center"},"content":[` + media + `]}]}]}]}`,
		"a panel":       `{"type":"panel","attrs":{"panelType":"info"},"content":[{"type":"mediaSingle","attrs":{"layout":"center"},"content":[` + media + `]}]}`,
	} {
		raw := json.RawMessage(doc(block))
		if len(FormatLoss(string(raw))) == 0 || len(Preserved(raw)) == 0 {
			t.Errorf("%s: loss %v, kept %v", name, FormatLoss(string(raw)), Preserved(raw))
		}
	}
}

// Whatever lines there are, a second edit finds the same document.
func TestImageRoundTripOfRandomLines(t *testing.T) {
	lines := []string{"a", "**b** c", "", "![x](https://example.com/1.png)", "![](https://example.com/2.png)", " ![y](https://example.com/3.png) ",
		"see ![z](https://example.com/4.png)", "- d", "  ![w](https://example.com/5.png)", "> e", "> ![v](https://example.com/6.png)", "# f"}
	random := rand.New(rand.NewSource(1))
	for range 10_000 {
		var src []string
		for range 1 + random.Intn(7) {
			src = append(src, lines[random.Intn(len(lines))])
		}
		text := strings.Join(src, "\n")
		raw := FromMarkdown(text)
		if again := FromMarkdown(Source(raw)); string(again) != string(raw) {
			t.Fatalf("%q\n%s\n%q\n%s", text, raw, Source(raw), again)
		}
	}
}
