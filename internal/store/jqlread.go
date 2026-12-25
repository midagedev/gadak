package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/midagedev/gadak/internal/jql"
)

// maxNarrowValues is how many values of one column may go into an IN list. A
// column that keeps more is not worth narrowing on, and SQLite caps the
// number of bound parameters.
const maxNarrowValues = 500

// narrowAxis is one column that a filter can constrain: its value goes into a
// jql.Issue, so jql.Match and nothing else decides which values are wanted.
type narrowAxis struct {
	column string
	used   bool
	set    func(it *jql.Issue, value string)
}

func narrowAxes(f jql.Filter) []narrowAxis {
	has := func(lists ...[]string) bool {
		for _, l := range lists {
			if len(l) > 0 {
				return true
			}
		}
		return false
	}
	assignee := f.Unassigned || has(f.AssigneeEmail, f.AssigneeEmailNot) || slices.Contains(f.NotEmpty, jql.AxisAssignee)
	reporter := has(f.ReporterEmail, f.ReporterEmailNot) || slices.Contains(f.NotEmpty, jql.AxisReporter)
	priority := has(f.Priority, f.PriorityNot) || slices.Contains(f.NotEmpty, jql.AxisPriority)
	all := []narrowAxis{
		{"project_key", has(f.JiraProject, f.JiraProjectNot), func(it *jql.Issue, v string) { it.Project = v }},
		{"status_category", has(f.StatusCategory, f.StatusCategoryNot), func(it *jql.Issue, v string) { it.StatusCategory = v }},
		{"status", has(f.Status, f.StatusNot), func(it *jql.Issue, v string) { it.Status = v }},
		{"status_id", has(f.Status, f.StatusNot), func(it *jql.Issue, v string) { it.StatusID = v }},
		{"issue_type", has(f.IssueType, f.IssueTypeNot), func(it *jql.Issue, v string) { it.Type = v }},
		{"issue_type_id", has(f.IssueType, f.IssueTypeNot), func(it *jql.Issue, v string) { it.TypeID = v }},
		{"priority", priority, func(it *jql.Issue, v string) { it.Priority = v }},
		{"priority_id", priority, func(it *jql.Issue, v string) { it.PriorityID = v }},
		{"assignee", assignee, func(it *jql.Issue, v string) { it.Assignee = v }},
		{"assignee_email", assignee, func(it *jql.Issue, v string) { it.AssigneeEmail = v }},
		{"assignee_id", assignee, func(it *jql.Issue, v string) { it.AssigneeID = v }},
		{"reporter", reporter, func(it *jql.Issue, v string) { it.Reporter = v }},
		{"reporter_email", reporter, func(it *jql.Issue, v string) { it.ReporterEmail = v }},
		{"reporter_id", reporter, func(it *jql.Issue, v string) { it.ReporterID = v }},
		{"key", has(f.Keys), func(it *jql.Issue, v string) { it.Key = v }},
		{"parent_key", has(f.Parent), func(it *jql.Issue, v string) { it.ParentKey = v }},
	}
	used := all[:0]
	for _, a := range all {
		if a.used {
			used = append(used, a)
		}
	}
	return used
}

// narrowed is f with only the clauses that narrowAxes covers.
func narrowed(f jql.Filter) jql.Filter {
	var notEmpty []string
	for _, axis := range f.NotEmpty {
		switch axis {
		case jql.AxisAssignee, jql.AxisReporter, jql.AxisPriority:
			notEmpty = append(notEmpty, axis)
		}
	}
	return jql.Filter{
		NotEmpty:    notEmpty,
		JiraProject: f.JiraProject, JiraProjectNot: f.JiraProjectNot,
		StatusCategory: f.StatusCategory, StatusCategoryNot: f.StatusCategoryNot,
		Status: f.Status, StatusNot: f.StatusNot,
		IssueType: f.IssueType, IssueTypeNot: f.IssueTypeNot,
		Priority: f.Priority, PriorityNot: f.PriorityNot,
		AssigneeEmail: f.AssigneeEmail, AssigneeEmailNot: f.AssigneeEmailNot, Unassigned: f.Unassigned,
		ReporterEmail: f.ReporterEmail, ReporterEmailNot: f.ReporterEmailNot,
		Keys: f.Keys, Parent: f.Parent,
	}
}

// IssueLitesMatching returns the rows that jql.Match accepts, newest first.
//
// Reading a whole row costs far more than reading the few columns a query
// names, so the distinct values of those columns are read and matched first,
// and only rows that hold accepted values are read in full (GDK-2102). The
// rules for case, blanks and categories stay in jql.Match: SQL only ever
// compares a column with values that came out of it, and every row that is
// read is matched again with the whole filter, except Q, which only the
// full-text index can answer.
func (db *DB) IssueLitesMatching(ctx context.Context, f jql.Filter) ([]IssueLite, error) {
	where, args, err := db.narrowIssues(ctx, f)
	if err != nil {
		return nil, err
	}
	const newestFirst = ` ORDER BY it.updated_at DESC, it.rowid DESC`
	var rows []IssueLite
	if strings.TrimSpace(f.Q) == "" {
		rows, err = db.issueLites(ctx, issueLiteSelect+where+newestFirst, args...)
	} else {
		if where == "" {
			where = ` WHERE 1`
		}
		err = eachFTSQuery(f.Q, func(match string) (err error) {
			rows, err = db.issueLites(ctx, issueLiteSelect+where+` AND it.rowid IN (SELECT rowid FROM items_fts WHERE items_fts MATCH ?)`+newestFirst,
				append(slices.Clone(args), match)...)
			return err
		})
	}
	if err != nil {
		return nil, err
	}
	matched := make([]IssueLite, 0)
	for _, l := range rows {
		if jql.Match(LiteToIssue(l), f) {
			matched = append(matched, l)
		}
	}
	return matched, nil
}

// narrowIssues returns a WHERE clause that every row f accepts satisfies, or
// "" when f names no column that can narrow the read.
func (db *DB) narrowIssues(ctx context.Context, f jql.Filter) (string, []any, error) {
	axes := narrowAxes(f)
	if len(axes) == 0 {
		return "", nil, nil
	}
	f = narrowed(f)
	columns := make([]string, len(axes))
	values := make([]sql.NullString, len(axes))
	targets := make([]any, len(axes))
	keep := make([]map[string]bool, len(axes))
	null := make([]bool, len(axes))
	for i, a := range axes {
		columns[i], targets[i], keep[i] = a.column, &values[i], map[string]bool{}
	}
	rows, err := db.sql.QueryContext(ctx, `SELECT DISTINCT `+strings.Join(columns, ", ")+` FROM issues_raw`)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	some := false
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return "", nil, err
		}
		var it jql.Issue
		for i, a := range axes {
			a.set(&it, values[i].String)
		}
		if !jql.Match(it, f) {
			continue
		}
		some = true
		for i, v := range values {
			if v.Valid {
				keep[i][v.String] = true
			} else {
				null[i] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	if !some {
		return ` WHERE 0`, nil, nil
	}
	var clauses []string
	var args []any
	for i, a := range axes {
		if len(keep[i]) > maxNarrowValues {
			continue
		}
		var or []string
		if n := len(keep[i]); n > 0 {
			or = append(or, `i.`+a.column+` IN (`+strings.Repeat("?,", n-1)+`?)`)
			for v := range keep[i] {
				args = append(args, v)
			}
		}
		if null[i] {
			or = append(or, `i.`+a.column+` IS NULL`)
		}
		clauses = append(clauses, `(`+strings.Join(or, ` OR `)+`)`)
	}
	if len(clauses) == 0 {
		return "", nil, nil
	}
	return ` WHERE ` + strings.Join(clauses, ` AND `), args, nil
}
