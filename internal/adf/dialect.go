package adf

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// md reads the markdown of every write. It is CommonMark with GFM tables and
// strikethrough, except where CommonMark would lose what a person typed:
//
//   - No link reference definitions (GDK-2156). `[API]: passed` at the start of
//     a paragraph is one to CommonMark, which takes the line out of the text;
//     here it stays a line. `[text][ref]` stays as typed.
//   - One `~` is a tilde (GDK-2062): goldmark's own strikethrough takes it for a
//     delimiter, so 61~69% and 36~37% in one paragraph became one strike.
//   - `**` and `~~` work beside Korean, Chinese and Japanese letters
//     (GDK-2155, see beside).
//   - A placeholder of an inline node is text wherever it stands (preserve.go).
var md = goldmark.New(
	goldmark.WithParser(parser.NewParser(
		parser.WithBlockParsers(swap(parser.DefaultBlockParsers(), parser.NewHTMLBlockParser(), htmlBlocks{parser.NewHTMLBlockParser()})...),
		parser.WithInlineParsers(swap(parser.DefaultInlineParsers(), parser.NewEmphasisParser(), delimiters{"*_", 1, emphasis{}})...),
		parser.WithInlineParsers(util.Prioritized(delimiters{"~", 2, strike{}}, 500)),
	)),
	goldmark.WithExtensions(extension.Table),
)

func swap(list []util.PrioritizedValue, old, replacement any) []util.PrioritizedValue {
	for i := range list {
		if list[i].Value == old {
			list[i].Value = replacement
		}
	}
	return list
}

type emphasis struct{}

func (emphasis) IsDelimiter(b byte) bool                          { return b == '*' || b == '_' }
func (emphasis) CanOpenCloser(open, close *parser.Delimiter) bool { return open.Char == close.Char }
func (emphasis) OnMatch(consumes int) ast.Node                    { return ast.NewEmphasis(consumes) }

type strike struct{}

func (strike) IsDelimiter(b byte) bool                          { return b == '~' }
func (strike) CanOpenCloser(open, close *parser.Delimiter) bool { return open.Char == close.Char }
func (strike) OnMatch(int) ast.Node                             { return extast.NewStrikethrough() }

// delimiters is goldmark's emphasis and strikethrough parser in one, with a
// least length of a run and the wider rule of beside.
type delimiters struct {
	chars     string
	min       int
	processor parser.DelimiterProcessor
}

func (d delimiters) Trigger() []byte { return []byte(d.chars) }

func (d delimiters) Parse(_ ast.Node, block text.Reader, pc parser.Context) ast.Node {
	before := block.PrecendingCharacter()
	line, segment := block.PeekLine()
	run := parser.ScanDelimiter(line, before, d.min, d.processor)
	if run == nil || (run.Char == '~' && (run.OriginalLength > 2 || before == '~')) {
		return nil
	}
	after := ' '
	if run.OriginalLength < len(line) {
		after = util.ToRune(line, run.OriginalLength)
	}
	if run.OriginalLength >= 2 && run.Char != '_' {
		run.CanOpen = run.CanOpen || beside(before, after)
		run.CanClose = run.CanClose || beside(after, before)
	}
	run.Segment = segment.WithStop(segment.Start + run.OriginalLength)
	block.Advance(run.OriginalLength)
	pc.PushDelimiter(run)
	return run
}

// beside reports a delimiter with a Korean, Chinese or Japanese letter outside
// it and punctuation inside. CommonMark lets it neither open nor close, which
// suits a language with spaces between words: Korean puts a particle straight
// after the word, and Chinese and Japanese have no spaces, so `**중요:**이` and
// `これは**「重要」**です` stayed asterisks.
//
// Only for `**` and `~~`. One `*` is also a footnote mark — `가격*(VAT 별도),
// 배송비*(별도)` — and would vanish as italics.
func beside(outer, inner rune) bool { return isCJKLetter(outer) && util.IsPunctRune(inner) }

func isCJKLetter(r rune) bool {
	return unicode.In(r, unicode.Hangul, unicode.Han, unicode.Hiragana, unicode.Katakana) || r == 'ー'
}

// keptKey holds, during a parse, the preserved nodes that markers may name.
var keptKey = parser.NewContextKey()

// htmlBlocks is goldmark's HTML block parser, which would take a whole line
// that starts with a comment. A line of text may start with the placeholder of a
// mention, or be one: that is a paragraph, and only the marker of a block has a
// line to itself.
type htmlBlocks struct{ parser.BlockParser }

var leadingMarker = regexp.MustCompile(`^\s*<!--\s*/?adf:(\d+)(?::[0-9a-f]{8})?(?:\s[^>]*?)?\s*-->`)

func (p htmlBlocks) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, _ := reader.PeekLine()
	if m := leadingMarker.FindSubmatchIndex(line); m != nil {
		kept, _ := pc.Get(keptKey).([]Kept)
		k, known := keptNumber(kept, string(line[m[2]:m[3]]))
		if (known && k.Inline) || strings.TrimSpace(string(line[m[1]:])) != "" {
			return nil, parser.NoChildren
		}
	}
	return p.BlockParser.Open(parent, reader, pc)
}

// markdownBytes is what parse reads. goldmark misses the word after a fence that
// ends the input without a newline.
func markdownBytes(src string) []byte {
	return []byte(strings.TrimSuffix(strings.ReplaceAll(src, "\r\n", "\n"), "\n") + "\n")
}

// parse reads src, whose markers stand for kept.
func parse(src []byte, kept []Kept) ast.Node {
	pc := parser.NewContext()
	pc.Set(keptKey, kept)
	return md.Parser().Parse(text.NewReader(src), parser.WithContext(pc))
}
