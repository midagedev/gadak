// Package sqlhint is the shared SQL-error help used by gadak sql and
// gadak_query (MCP), and the owner of SQL comment stripping (StripComments)
// used by the group-query and MCP SELECT gates. Status, issue type, and
// priority names are localized per account; filtering on the display column
// is the locale trap that returns zero rows silently. A "no such column"
// error also gets a did-you-mean when the unknown name is close to a real
// column (GDK-255: issue_key → key) or a prefix of one (GDK-1899: created →
// created_at, description → both description_adf and description_text).
package sqlhint

import (
	"database/sql"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
)

// zeroRowWarning is the sentence both surfaces print when a query compared a
// display-name column and returned nothing.
const zeroRowWarning = "zero rows with a display-name filter; status/priority/type are localized — retry with status_category, priority_rank, or issue_type_id"

// displayNameFilterRe matches a comparison against a display-name column:
// status, issue_type (also the Jira-API spelling issuetype), or priority.
// Word boundaries keep the stable id/category spellings from matching —
// status_id, status_category, issue_type_id, priority_rank all continue with
// `_…` where the pattern requires `=`, and a leading `_` is not a boundary.
var displayNameFilterRe = regexp.MustCompile(`(?i)\b(status|issue_type|issuetype|priority)\s*=`)

// ZeroRowDisplayNameWarning returns zeroRowWarning when rowCount is 0 and
// query compares a localized display-name column. Comments are stripped
// first so a commented example is not a filter.
func ZeroRowDisplayNameWarning(query string, rowCount int) string {
	if rowCount != 0 {
		return ""
	}
	if !displayNameFilterRe.MatchString(StripComments(query)) {
		return ""
	}
	return zeroRowWarning
}

// hintTables are the agent-facing relations whose columns we offer as
// did-you-mean candidates. Since schemaV41 `issues` is the full view
// (issues_full is its alias), so it carries the issue_key-vs-key mismatch
// and summary alike; items/pages/comments catch the rest of a typo. The
// physical issues_raw table is internal and must never be advertised here.
var hintTables = []string{"issues", "items", "pages", "comments"}

var noSuchColumnRe = regexp.MustCompile(`(?i)no such column:\s+([^\s(]+)`)

// ambiguousColumnRe matches SQLite's "ambiguous column name: X" — two
// relations in one FROM both carrying X.
var ambiguousColumnRe = regexp.MustCompile(`(?i)ambiguous column name:\s+([^\s(]+)`)

// WithColumnSuggestion appends `did you mean "col"?` to a SQLite
// "no such column" error when one column from hintTables is close enough.
// When the name exists verbatim on a hint table, the query hit the wrong
// table — say which one holds it (GDK-974: summary lives on issues_full,
// and the miss was silent). Distant names stay unadorned — a bad guess is
// worse than none.
//
// A "no such column"-shaped miss is not the only silent zero: json_each in
// the FROM list makes `key`/`value` ambiguous against issues_full, and the
// bare SQLite sentence does not say the function brought its own columns
// (GDK-595). query is the statement that failed, so the hint can be scoped
// to it — an ambiguity between two ordinary tables stays unhinted.
func WithColumnSuggestion(db *sql.DB, query string, err error) error {
	if err == nil || db == nil {
		return err
	}
	name, ok := parseNoSuchColumn(err.Error())
	if !ok {
		if col, amb := parseAmbiguousColumn(err.Error()); amb && (col == "key" || col == "value") &&
			strings.Contains(strings.ToLower(StripComments(query)), "json_each") {
			return fmt.Errorf(`%w; hint: json_each exposes its own "key"/"value" columns — qualify as issues_full.key or alias the tables (see RECIPES)`, err)
		}
		return err
	}
	if hint := pagesFullHint(db, query, name); hint != "" {
		return fmt.Errorf("%w; %s", err, hint)
	}
	if table := itemChildTable(db, query); table != "" && (strings.EqualFold(name, "key") || strings.EqualFold(name, "issue_key")) {
		return fmt.Errorf("%w; %s has no key — it hangs off items: JOIN items it ON it.id = %s.item_id and select it.key", err, table, table)
	}
	cols, owner, colErr := hintColumns(db)
	if colErr != nil || len(cols) == 0 {
		return err
	}
	if table, ok := owner[strings.ToLower(name)]; ok {
		return fmt.Errorf("%w; column %q exists on %s — query %s", err, name, table, table)
	}
	sug := suggestColumns(name, cols)
	if len(sug) == 0 {
		return err
	}
	quoted := make([]string, len(sug))
	for i, s := range sug {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	// One candidate keeps the exact single-name sentence; several join as
	// `"a" or "b"` / `"a", "b" or "c"` (GDK-1899).
	tail := quoted[len(quoted)-1]
	if len(quoted) > 1 {
		tail = strings.Join(quoted[:len(quoted)-1], ", ") + " or " + tail
	}
	return fmt.Errorf("%w; did you mean %s?", err, tail)
}

// pagesFullHint answers a miss on a query over the bare pages table. Its own
// columns are the wiki-only half; title and the dates sit on items, and
// naming items sent the reader to write the join by hand (GDK-2082, GDK-2083).
// pages_full already is that join. "" when the query does not read pages
// alone, or the view has nothing close to the name.
func pagesFullHint(db *sql.DB, query, name string) string {
	if !strings.EqualFold(itemChildTable(db, query), "pages") {
		return ""
	}
	cols := tableColumns(db, "pages_full")
	for _, c := range cols {
		if strings.EqualFold(c, name) {
			return fmt.Sprintf("%q is on pages_full (pages joined to its title and dates) — query pages_full", c)
		}
	}
	if sug := suggestColumns(name, cols); len(sug) > 0 {
		return fmt.Sprintf("query pages_full, which has %s", strings.Join(sug, ", "))
	}
	return ""
}

// fromTableRe captures the relation name after FROM or JOIN.
var fromTableRe = regexp.MustCompile(`(?i)\b(?:from|join)\s+["` + "`" + `\[]?([A-Za-z_][A-Za-z0-9_]*)`)

// itemChildTable returns the first relation in query's FROM/JOIN list that
// hangs off items.id through an item_id column (comments, attachments,
// changelog, links, ...), or "" when there is none or the query already
// reads items/issues — there `key` is a real column and the plain
// did-you-mean stays right (GDK-2053).
func itemChildTable(db *sql.DB, query string) string {
	var child string
	for _, m := range fromTableRe.FindAllStringSubmatch(StripComments(query), -1) {
		table := m[1]
		switch strings.ToLower(table) {
		case "items", "issues", "issues_full":
			return ""
		}
		if child != "" || !tableHasColumn(db, table, "item_id") {
			continue
		}
		child = table
	}
	return child
}

func tableHasColumn(db *sql.DB, table, column string) bool {
	for _, name := range tableColumns(db, table) {
		if strings.EqualFold(name, column) {
			return true
		}
	}
	return false
}

func tableColumns(db *sql.DB, table string) []string {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt *string
		if rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk) != nil {
			return nil
		}
		out = append(out, name)
	}
	return out
}

// columnNameFrom is the shape SQLite's column-naming errors share: capture
// the name with re, unquote it, and strip any table qualifier — the "no
// such column" and "ambiguous column name" parsers differ only in the
// pattern, so the unquote/strip rule lives once and cannot drift between
// the two sentences.
func columnNameFrom(re *regexp.Regexp, msg string) (string, bool) {
	m := re.FindStringSubmatch(msg)
	if len(m) < 2 {
		return "", false
	}
	name := strings.Trim(m[1], "`\"[]")
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	if name == "" {
		return "", false
	}
	return name, true
}

func parseAmbiguousColumn(msg string) (string, bool) {
	return columnNameFrom(ambiguousColumnRe, msg)
}

func parseNoSuchColumn(msg string) (string, bool) {
	return columnNameFrom(noSuchColumnRe, msg)
}

// hintColumns lists the candidate columns and which hint table owns each
// name (first table in hintTables order wins, so issues_full claims key).
func hintColumns(db *sql.DB) ([]string, map[string]string, error) {
	owner := map[string]string{}
	var out []string
	for _, table := range hintTables {
		rows, err := db.Query("PRAGMA table_info(" + table + ")")
		if err != nil {
			continue
		}
		for rows.Next() {
			var cid int
			var name, typ string
			var notnull int
			var dflt *string
			var pk int
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
				rows.Close()
				return nil, nil, err
			}
			if name == "" {
				continue
			}
			k := strings.ToLower(name)
			if _, ok := owner[k]; ok {
				continue
			}
			owner[k] = table
			out = append(out, name)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, nil, err
		}
	}
	return out, owner, nil
}

func suggestColumn(unknown string, columns []string) string {
	if sug := suggestColumns(unknown, columns); len(sug) == 1 {
		return sug[0]
	}
	return ""
}

// suggestColumns returns every column worth offering for an unknown name:
// the suffix rule first (issue_key → key), then the prefix rule
// (created → created_at, description → description_adf and description_text
// — GDK-1899: the most common agent shape is a name that is a prefix of the
// real column, too far for edit distance), with Levenshtein as the last
// resort. More than one answer is real — an agent that typed a prefix
// deserves every continuation, and picking one would hide the others.
func suggestColumns(unknown string, columns []string) []string {
	if unknown == "" || len(columns) == 0 {
		return nil
	}
	lower := strings.ToLower(unknown)
	for _, c := range columns {
		if strings.EqualFold(c, unknown) {
			return nil
		}
	}
	// Prefer "<prefix>_<column>" over raw edit distance so issue_key → key
	// wins instead of issue_type (which is closer by Levenshtein).
	best := ""
	for _, c := range columns {
		if strings.HasSuffix(lower, "_"+strings.ToLower(c)) && len(c) > len(best) {
			best = c
		}
	}
	if best != "" {
		return []string{best}
	}
	// A name that is a prefix of a real column: every "<name>_*" column is
	// a candidate, ordered shortest first then alphabetical, so the caller
	// reads them in schema order rather than pragma order.
	var cands []string
	for _, c := range columns {
		if strings.HasPrefix(strings.ToLower(c), lower+"_") {
			cands = append(cands, c)
		}
	}
	if len(cands) > 0 {
		sort.Slice(cands, func(i, j int) bool {
			if len(cands[i]) != len(cands[j]) {
				return len(cands[i]) < len(cands[j])
			}
			return cands[i] < cands[j]
		})
		return cands
	}
	// The mirror image (GDK-2029): a real column with a suffix glued on —
	// assignee_name, reporter_display_name, status_name. The longest column
	// the name starts with wins, so reporter_display_name answers reporter
	// and assignee_email_address answers assignee_email rather than the
	// shorter assignee. Placed after the two rules above so issue_key still
	// resolves to key, and before the edit distance, which reads these as
	// far-away neighbours and declines.
	best = ""
	for _, c := range columns {
		if strings.HasPrefix(lower, strings.ToLower(c)+"_") && len(c) > len(best) {
			best = c
		}
	}
	if best != "" {
		return []string{best}
	}
	// Levenshtein fallback — a unique winner within distanceOK.
	bestDist := math.MaxInt
	winner := ""
	ties := 0
	for _, c := range columns {
		d := levenshtein(lower, strings.ToLower(c))
		if d < bestDist {
			bestDist = d
			winner = c
			ties = 1
		} else if d == bestDist {
			ties++
		}
	}
	if ties != 1 || !distanceOK(bestDist, len(unknown)) {
		return nil
	}
	return []string{winner}
}

func distanceOK(dist, nameLen int) bool {
	if dist == 1 {
		return true
	}
	if dist == 2 && nameLen >= 6 {
		return true
	}
	return false
}

func levenshtein(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return len(b)
	}
	if b == "" {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := cur[j-1] + 1
			sub := prev[j-1] + cost
			cur[j] = min(del, ins, sub)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
