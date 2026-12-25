package adf

import (
	"regexp"

	"github.com/yuin/goldmark/util"
)

// pathHead is how a Windows path starts: `\\server\share` or `C:\dir`. What
// stands before it is not part of a word, and it goes on with something that is
// not escaped: the writer doubles each backslash of a formatted body, so its
// output never has this shape.
var pathHead = regexp.MustCompile(`(?:^|[^\\A-Za-z0-9])(\\\\[A-Za-z0-9][A-Za-z0-9.$-]*\\[\pL\pN.$]|[A-Za-z]:\\[\pL\pN.])`)

// pathLookback bounds how far back a path may have begun.
const pathLookback = 4096

// winPaths tells the backslashes of Windows paths from those that escape
// (GDK-2256). CommonMark reads `\\nas\_old` as `\nas_old`, and nobody who types
// or pastes a path means that.
type winPaths struct {
	src []byte
	// The word last looked at, and where a path begins in it (-1: nowhere).
	from, to, head int
}

func newWinPaths(src []byte) *winPaths { return &winPaths{src: src, head: -1} }

// literal reports that the backslash at i is a character of a path.
func (p *winPaths) literal(i int) bool {
	if i+1 < len(p.src) {
		switch p.src[i+1] {
		case '"', '|', '`':
			// No file name has these; a table or a quotation does.
			return false
		}
	}
	if i < p.from || i >= p.to {
		p.from, p.to, p.head = i, i+1, -1
		for p.from > 0 && i-p.from < pathLookback && !util.IsSpace(p.src[p.from-1]) {
			p.from--
		}
		for p.to < len(p.src) && !util.IsSpace(p.src[p.to]) {
			p.to++
		}
		if m := pathHead.FindSubmatchIndex(p.src[p.from:p.to]); m != nil {
			p.head = p.from + m[2]
		}
	}
	return p.head >= 0 && p.head <= i
}
