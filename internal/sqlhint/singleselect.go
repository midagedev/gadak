package sqlhint

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// The single-statement SELECT/WITH gate. Two surfaces refuse the same shapes —
// the MCP query tool and the saved groupQuery in settings — and both used to
// re-walk StripComments → TrimSpace → semicolon scan → FirstKeyword in their
// own copy (GDK-928). The walk lives here now; the rejection wording stays
// with the caller, because the two surfaces address different readers (an
// agent reading a tool error, a user saving a setting) and merging their
// sentences would be a user-visible change, not a cleanup. CheckRead below is
// the wider gate of the other surfaces, over the same walk.

// SingleSelectVerdict is what ClassifySingleSelect concluded.
type SingleSelectVerdict int

const (
	// SingleSelectOK: exactly one statement, starting with SELECT or WITH.
	SingleSelectOK SingleSelectVerdict = iota
	// SingleSelectEmpty: nothing left once comments and space are stripped.
	SingleSelectEmpty
	// SingleSelectMultiStatement: a semicolon other than one trailing.
	SingleSelectMultiStatement
	// SingleSelectNoKeyword: non-empty, but no leading keyword to read.
	SingleSelectNoKeyword
	// SingleSelectOtherKeyword: a leading keyword that is not SELECT or WITH.
	// The returned keyword is the one found, verbatim, for the caller's message.
	SingleSelectOtherKeyword
)

// ClassifySingleSelect reports whether q is a single SELECT or WITH statement.
// The second result is the leading keyword as written, set only for
// SingleSelectOtherKeyword. Callers own the error sentences.
func ClassifySingleSelect(q string) (SingleSelectVerdict, string) {
	verdict, kw, _ := classify(q)
	if verdict == SingleSelectOK {
		switch strings.ToUpper(kw) {
		case "SELECT", "WITH":
			return SingleSelectOK, ""
		}
		return SingleSelectOtherKeyword, kw
	}
	return verdict, kw
}

// classify is the walk both gates share: one statement, its leading keyword
// and what follows that. The keyword is not judged.
func classify(q string) (verdict SingleSelectVerdict, kw, rest string) {
	s := strings.TrimSpace(StripComments(q))
	if s == "" {
		return SingleSelectEmpty, "", ""
	}
	// Allow one trailing semicolon; anything else is multi-statement.
	body := strings.TrimRight(s, " \t\n\r;")
	if hasSeparator(body) {
		return SingleSelectMultiStatement, "", ""
	}
	kw = FirstKeyword(body)
	if kw == "" {
		return SingleSelectNoKeyword, "", ""
	}
	return SingleSelectOK, kw, strings.TrimSpace(body[len(kw):])
}

// hasSeparator reports a semicolon outside strings and quoted names.
func hasSeparator(s string) bool {
	for i := 0; i < len(s); {
		if end := quotedEnd(s, i); end > i {
			i = end
			continue
		}
		if s[i] == ';' {
			return true
		}
		i++
	}
	return false
}

// CheckRead is the gate of the surfaces that promise any read of the
// workspace: `gadak sql`, recipes and dashboards. It is wider than
// ClassifySingleSelect by what people run to look at a schema or a slow query.
// The connection is read-only below it; what this refuses by itself is a
// second statement, which would run unseen, and a statement that opens
// another file.
func CheckRead(q string) error {
	verdict, kw, rest := classify(q)
	switch verdict {
	case SingleSelectOK:
	case SingleSelectMultiStatement:
		return errors.New("one statement at a time — this is several. Run each one by itself")
	default:
		return errors.New("there is no SQL statement here")
	}
	switch strings.ToUpper(kw) {
	case "SELECT", "WITH", "VALUES":
		return nil
	case "EXPLAIN":
		// Some pragmas act while SQLite compiles them, EXPLAIN or not, so the
		// explained statement has to pass as well.
		if m := queryPlan.FindString(rest); m != "" {
			rest = rest[len(m):]
		}
		return CheckRead(rest)
	case "PRAGMA":
		m := pragmaShape.FindStringSubmatch(rest)
		if m == nil {
			return notARead("this PRAGMA")
		}
		takesArg, known := readPragmas[strings.ToLower(m[1])]
		switch {
		case !known:
			return notARead(kw + " " + m[1])
		case m[2] != "" && !takesArg:
			return notARead(kw + " " + m[1] + " with a value")
		}
		return nil
	}
	return notARead(kw)
}

func notARead(what string) error {
	return fmt.Errorf("this is read-only: SELECT, WITH, VALUES, EXPLAIN and the PRAGMAs that report something — not %s", what)
}

var (
	queryPlan   = regexp.MustCompile(`(?i)^QUERY\s+PLAN\b`)
	pragmaShape = regexp.MustCompile(`(?s)^(?:\w+\s*\.\s*)?(\w+)\s*(.*)$`)
)

// readPragmas report and change nothing. True: the argument says what to
// report on. For the others an argument would be a new value.
var readPragmas = map[string]bool{
	"table_info": true, "table_xinfo": true, "table_list": true,
	"index_list": true, "index_info": true, "index_xinfo": true,
	"foreign_key_list": true, "foreign_key_check": true,
	"integrity_check": true, "quick_check": true,

	"database_list": false, "collation_list": false, "function_list": false,
	"module_list": false, "pragma_list": false, "compile_options": false,
	"user_version": false, "schema_version": false, "application_id": false,
	"data_version": false, "page_count": false, "page_size": false,
	"freelist_count": false, "encoding": false, "journal_mode": false,
	"auto_vacuum": false, "foreign_keys": false, "synchronous": false,
	"busy_timeout": false, "cache_size": false, "query_only": false,
}
