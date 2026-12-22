package adf

import (
	"regexp"
	"strings"

	"github.com/yuin/goldmark/ast"
)

// An image by URL. ADF holds one as a mediaSingle around a media
// node of type "external", which is a block: `![alt](https://…)` becomes one
// when it has its line to itself, and splits the paragraph it stood in. An
// image in running text, in a heading or in a table cell stays text.

// imageParents are the blocks that may hold a mediaSingle by the ADF schema and
// that markdown has too ("" is the document, as MarkdownDoc names it). A table
// cell may not, by that schema.
var imageParents = map[string]bool{"": true, "doc": true, "listItem": true, "blockquote": true}

var webURL = regexp.MustCompile(`^(?i:https?)://[^\s<>]+$`)

func isWebURL(s string) bool { return webURL.MatchString(s) }

// liftedImage stands among inline nodes for an image until paragraph knows
// whether it is alone on its line.
type liftedImage struct{ literal, alt, url string }

func (i liftedImage) block() map[string]any {
	attrs := map[string]any{"type": "external", "url": i.url}
	if i.alt != "" {
		attrs["alt"] = i.alt
	}
	return map[string]any{
		"type":    "mediaSingle",
		"attrs":   map[string]any{"layout": "center"},
		"content": []any{map[string]any{"type": "media", "attrs": attrs}},
	}
}

// paragraph converts a paragraph into itself, or into what is left of it
// around the images that have a line of their own.
func (c *conv) paragraph(n ast.Node) []any {
	saved := c.lift
	c.lift = imageParents[c.parent]
	nodes := c.inlines(n, nil)
	c.lift = saved

	var out, text []any
	flush := func() {
		if len(text) > 0 {
			out = append(out, withContent(map[string]any{"type": "paragraph"}, mergeText(text)))
		}
		text = nil
	}
	for start := 0; start <= len(nodes); {
		end := start
		for end < len(nodes) && !isBreak(nodes[end]) {
			end++
		}
		if image, ok := onlyImage(nodes[start:end]); ok {
			flush()
			out = append(out, image.block())
		} else {
			// The break before this line, unless an image took the line before.
			if start > 0 && (len(text) > 0 || len(out) == 0) {
				text = append(text, nodes[start-1])
			}
			for _, node := range nodes[start:end] {
				if image, ok := node.(liftedImage); ok {
					text = append(text, textNode(image.literal, nil)...)
				} else {
					text = append(text, node)
				}
			}
		}
		start = end + 1
	}
	flush()
	if out == nil {
		return []any{map[string]any{"type": "paragraph"}}
	}
	return out
}

func isBreak(n any) bool {
	m, _ := n.(map[string]any)
	return m != nil && m["type"] == "hardBreak"
}

// onlyImage is the image of a line that has nothing else but spaces.
func onlyImage(line []any) (liftedImage, bool) {
	var found liftedImage
	count := 0
	for _, n := range line {
		if image, ok := n.(liftedImage); ok {
			found = image
			count++
			continue
		}
		m, _ := n.(map[string]any)
		if s, _ := m["text"].(string); m["type"] != "text" || strings.TrimSpace(s) != "" {
			return liftedImage{}, false
		}
	}
	return found, count == 1
}

// altText is the words of an image, without the marks they may have. As typed,
// or with what stands for an escape resolved.
func (c *conv) altText(image ast.Node, resolve bool) string {
	var b strings.Builder
	_ = ast.Walk(image, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := n.(*ast.Text); ok && entering {
			s := string(t.Segment.Value(c.src))
			if resolve && !t.IsRaw() {
				s = resolveEscapes(s)
			}
			b.WriteString(s)
			if t.SoftLineBreak() || t.HardLineBreak() {
				b.WriteString(" ")
			}
		}
		return ast.WalkContinue, nil
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

// webImage is the image that a block under parent holds, if markdown says all
// there is to it. One with a size, a caption, a link or another place on the
// page is kept whole instead (preserve.go).
func webImage(n node, parent string) (alt, url string, ok bool) {
	if n.Type != "mediaSingle" || !imageParents[parent] || len(n.Marks) > 0 || len(n.Content) != 1 {
		return "", "", false
	}
	for name, value := range n.Attrs {
		if name != "localId" && (name != "layout" || value != "center") {
			return "", "", false
		}
	}
	m := n.Content[0]
	if m.Type != "media" || m.Attrs["type"] != "external" || len(m.Marks) > 0 || len(m.Content) > 0 {
		return "", "", false
	}
	for name := range m.Attrs {
		if name != "type" && name != "url" && name != "alt" && name != "localId" {
			return "", "", false
		}
	}
	alt, _ = m.Attrs["alt"].(string)
	url, _ = m.Attrs["url"].(string)
	return alt, url, isWebURL(url)
}

var altEscape = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, "`", "\\`", `*`, `\*`, `_`, `\_`, `~`, `\~`, `<`, `\<`, `&`, `\&`)

func imageMarkdown(alt, url string) string {
	if strings.ContainsAny(url, `()\`) {
		url = "<" + url + ">"
	}
	return "![" + altEscape.Replace(strings.Join(strings.Fields(alt), " ")) + "](" + url + ")"
}
