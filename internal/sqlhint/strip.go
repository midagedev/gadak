package sqlhint

import (
	"strings"
	"unicode"
)

// quotedEnd returns the end of the string or quoted name that starts at i, or
// i when none does. SQLite quotes with '…', "…", `…` and […]; a doubled quote
// stands for itself, except in brackets. An open one runs to the end.
func quotedEnd(s string, i int) int {
	closer := s[i]
	switch closer {
	case '\'', '"', '`':
	case '[':
		closer = ']'
	default:
		return i
	}
	for i++; i < len(s); i++ {
		if s[i] != closer {
			continue
		}
		if closer != ']' && i+1 < len(s) && s[i+1] == closer {
			i++
			continue
		}
		return i + 1
	}
	return i
}

// StripComments removes -- line comments and /* */ block comments outside of
// strings and quoted names. A block comment is replaced
// with a space so "SELECT/*x*/1" stays two tokens.
func StripComments(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if end := quotedEnd(s, i); end > i {
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if s[i] == '-' && i+1 < len(s) && s[i+1] == '-' {
			i += 2
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if s[i] == '/' && i+1 < len(s) && s[i+1] == '*' {
			i += 2
			for i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			if i+1 < len(s) {
				i += 2
			}
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// FirstKeyword returns the leading ASCII identifier of s after skipping
// leading space. Strip comments first (StripComments); this does not.
func FirstKeyword(s string) string {
	s = strings.TrimLeftFunc(s, unicode.IsSpace)
	if s == "" {
		return ""
	}
	end := 0
	for end < len(s) {
		r := s[end]
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' {
			end++
			continue
		}
		break
	}
	return s[:end]
}
