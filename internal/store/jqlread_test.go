package store

import (
	"context"
	"fmt"
	"math/rand"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/jql"
)

// IssueLitesMatching must accept exactly the rows that jql.Match accepts out
// of the whole mirror, whatever the spelling of the stored values. The oracle
// is that whole read, which is what both callers did before GDK-2102.
func TestIssueLitesMatchingIsMatchOverTheWholeMirror(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.UpsertSource(context.Background(), Source{ID: "jira", Kind: "jira"}); err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(1))
	projects := []any{"NMA", "nma", " NMB", "", nil}
	categories := []any{"new", "inprogress", "InProgress", "indeterminate", "done", " Done ", "", nil, "other"}
	statuses := []any{"To Do", "to do", "진행 중", "ÉTAT", "état", "Done\u00a0", nil, ""}
	types := []any{"Bug", "bug", "작업", nil}
	priorities := []any{"High", " high", "Low", "", nil}
	people := []any{"Dana", "dana", "K", "\u212a", "", " ", nil}
	emails := []any{"dana@example.com", "DANA@example.com", "", nil}
	ids := []any{"u1", "u2", "", " ", nil}
	pick := func(from []any) any { return from[r.Intn(len(from))] }
	for i := range 600 {
		id, key := fmt.Sprintf("jira:%d", i), fmt.Sprintf("NMA-%d", i)
		at := fmt.Sprintf("2026-01-01T00:%02d:%02dZ", i/60, i%60)
		if _, err := db.sql.Exec(`INSERT INTO items (id, source_id, kind, key, title, created_at, updated_at, synced_at) VALUES (?, 'jira', 'issue', ?, 't', ?, ?, ?)`, id, key, at, at, at); err != nil {
			t.Fatal(err)
		}
		if _, err := db.sql.Exec(`INSERT INTO issues_raw (item_id, key, project_key, status_category, status, issue_type, priority,
			assignee, assignee_email, assignee_id, reporter, reporter_email, reporter_id, parent_key, updated_at,
			status_id, issue_type_id, priority_id)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, key, pick(projects), pick(categories), pick(statuses), pick(types), pick(priorities),
			pick(people), pick(emails), pick(ids), pick(people), pick(emails), pick(ids), pick([]any{"NMA-1", "nma-2", "", nil}), at,
			pick([]any{"3", "10018", nil}), pick([]any{"10004", nil}), pick([]any{"2", ""})); err != nil {
			t.Fatal(err)
		}
	}
	all, err := db.IssueLites(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	words := func(from ...string) []string {
		var out []string
		for range r.Intn(3) {
			out = append(out, from[r.Intn(len(from))])
		}
		return out
	}
	some, narrow := 0, 0
	for n := range 1000 {
		var f jql.Filter
		// Each clause is there in one filter of five, so that most filters accept something.
		fill := func(to *[]string, from ...string) {
			if r.Intn(5) == 0 {
				*to = words(from...)
			}
		}
		fill(&f.JiraProject, "NMA", "nmb", "")
		fill(&f.JiraProjectNot, "NMA", "")
		fill(&f.StatusCategory, "new", "inprogress", "Done", "")
		fill(&f.StatusCategoryNot, "done", "inprogress")
		fill(&f.Status, "to do", "진행 중", "état", "done", "3")
		fill(&f.StatusNot, "To Do", "", "3")
		fill(&f.IssueType, "BUG", "작업", "10004")
		fill(&f.IssueTypeNot, "bug")
		fill(&f.Priority, "high", "")
		fill(&f.PriorityNot, "HIGH", "2")
		fill(&f.AssigneeEmail, "dana@example.com", "k", "u1", "currentUser()")
		fill(&f.AssigneeEmailNot, "u2", "Dana")
		fill(&f.ReporterEmail, "dana", "K", "u2")
		fill(&f.ReporterEmailNot, "u1")
		fill(&f.Keys, "nma-3", "NMA-4", "NMA-5", "gone-1")
		fill(&f.Parent, "nma-1", "NMA-2")
		f.Unassigned = r.Intn(10) == 0
		fill(&f.NotEmpty, jql.AxisAssignee, jql.AxisReporter, jql.AxisPriority, jql.AxisLabels)

		want := []string{}
		for _, l := range all {
			if jql.Match(LiteToIssue(l), f) {
				want = append(want, l.IssueKey)
			}
		}
		rows, err := db.IssueLitesMatching(context.Background(), f)
		if err != nil {
			t.Fatalf("filter %d: %v", n, err)
		}
		got := []string{}
		for _, l := range rows {
			got = append(got, l.IssueKey)
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			sort.Strings(got)
			sort.Strings(want)
			t.Fatalf("filter %+v:\n got %d %v\nwant %d %v", f, len(got), got, len(want), want)
		}
		if len(want) > 0 {
			some++
		}
		if where, _, _ := db.narrowIssues(context.Background(), f); where != "" {
			narrow++
		}
	}
	if some < 200 || narrow < 700 {
		t.Errorf("too little was tried: %d filters accepted a row, %d narrowed the read", some, narrow)
	}
}

// A column with more accepted values than an IN list should hold is left out of the clause.
func TestNarrowIssuesLeavesOutAWideColumn(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.UpsertSource(context.Background(), Source{ID: "jira", Kind: "jira"}); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, maxNarrowValues+1)
	for i := range keys {
		keys[i] = fmt.Sprintf("NMA-%d", i)
		id := "jira:" + keys[i]
		if _, err := db.sql.Exec(`INSERT INTO items (id, source_id, kind, key, title, updated_at, synced_at) VALUES (?, 'jira', 'issue', ?, 't', '2026', '2026')`, id, keys[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := db.sql.Exec(`INSERT INTO issues_raw (item_id, key, project_key) VALUES (?, ?, 'NMA')`, id, keys[i]); err != nil {
			t.Fatal(err)
		}
	}
	for n, want := range map[int]bool{maxNarrowValues: true, maxNarrowValues + 1: false} {
		f := jql.Filter{Keys: keys[:n]}
		where, _, err := db.narrowIssues(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		if (where != "") != want {
			t.Errorf("%d keys: clause %.60q", n, where)
		}
		if rows, err := db.IssueLitesMatching(context.Background(), f); err != nil || len(rows) != n {
			t.Errorf("%d keys: %d rows, %v", n, len(rows), err)
		}
	}
}
