// Package archcite extracts citations of code from comments and from living
// documents. It is the checker behind the gate tests beside it: a path under
// cmd/, internal/ or web/src/ must exist, and path#Symbol must name something
// the file declares. Dead citations are otherwise invisible: no other gate
// reads prose, and the reader trusts the pointer until it lies.
//
// How to cite: path#Symbol, path#Type.Member, path#"text on one line" where
// the file has no useful symbol, or the bare path. The path is written in
// full, from the repo root or from the citing file's directory. A living
// document never cites path:line (GDK-2239).
//
// That the symbol exists does not make the sentence true; that part still
// needs eyes.
package archcite

import (
	"regexp"
	"strings"
)

// citeRe matches one repo-path citation: a root (cmd, internal, web/src),
// then slash-separated segments of letters, digits, '_' and '-' with
// dotted extensions (done-words.test.ts) — a bare root is not a citation,
// one segment is (internal/store, internal/pairing.Offer). The leading
// boundary keeps import paths (…/gadak/internal/jql) and words (recmd)
// from matching: the character before the root must not be a word
// character, '.', '/' or '-'. RE2 has no lookbehind, so the boundary is a
// consuming group — FindAll still returns every citation, because a
// non-match boundary character is not part of two matches' prefixes.
var citeRe = regexp.MustCompile(
	`(?:^|[^A-Za-z0-9_./-])((?:cmd|internal|web/src)/[A-Za-z0-9_-]+(?:\.[A-Za-z0-9]+)*(?:/[A-Za-z0-9_-]+(?:\.[A-Za-z0-9]+)*)*)`)

// citation is one repo-path citation with the line it sat on.
type citation struct {
	Path string
	Line int    // 1-based line of Text within the file
	Text string // the comment line, for the failure message
}

// citations extracts the citations from comment text, which may span
// lines. start is the 1-based line of text's first line.
func citations(text string, start int) []citation {
	var out []citation
	line := start
	for _, l := range strings.Split(text, "\n") {
		for _, m := range citeRe.FindAllStringSubmatch(l, -1) {
			out = append(out, citation{Path: m[1], Line: line, Text: strings.TrimRight(l, " \t\r")})
		}
		line++
	}
	return out
}
