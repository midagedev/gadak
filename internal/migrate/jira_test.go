package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/midagedev/gadak/internal/adf"
	"github.com/midagedev/gadak/internal/cloudtest"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/store"
)

func TestJiraPriorityIndex(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		rank, srcN, dstN, want int
	}{
		{"unset stays unset", 0, 5, 5, -1},
		{"no target catalog", 3, 5, 0, -1},
		{"same size is position for position", 1, 5, 5, 0},
		{"same size, least urgent", 5, 5, 5, 4},
		{"wider source pins the top", 1, 5, 3, 0},
		{"wider source pins the bottom", 5, 5, 3, 2},
		{"wider source, middle is proportional", 3, 5, 3, 1},
		{"narrower source spreads", 2, 3, 5, 2},
		{"narrower source, bottom", 3, 3, 5, 4},
		{"single-entry source", 1, 1, 4, 0},
		{"rank past a shorter target clamps", 9, 0, 3, 2},
	} {
		if got := jiraPriorityIndex(tc.rank, tc.srcN, tc.dstN); got != tc.want {
			t.Errorf("%s: jiraPriorityIndex(%d,%d,%d) = %d, want %d",
				tc.name, tc.rank, tc.srcN, tc.dstN, got, tc.want)
		}
	}
}

func TestJiraSymmetricLinkFoldsAPairOnce(t *testing.T) {
	issues := []Issue{
		{Key: "A", Links: []Link{{Type: "Blocks", Outward: "B"}, {Type: "Relates", Outward: "C"}}},
		{Key: "B", Links: []Link{{Type: "blocks", Inward: "A"}}},
		{Key: "C", Links: []Link{{Type: "Relates", Inward: "A"}}},
	}
	got := foldRelations(issues, jiraLinkName, jiraSymmetricLink)
	want := map[string]bool{"A blocks B": true, "A relates C": true}
	if len(got) != len(want) {
		t.Fatalf("relations %+v, want %d", got, len(want))
	}
	for _, r := range got {
		if !want[r.from+" "+r.typ+" "+r.to] {
			t.Errorf("unexpected relation %+v", r)
		}
	}
}

// The footer has to survive the round trip the idempotency scan actually
// makes: written into ADF, read back as the plain text Jira's search returns.
func TestJiraDescriptionFooterSurvivesPlainText(t *testing.T) {
	raw := jiraDescription(Issue{Key: "STD-7", Description: "line one\n\nline two"})
	if got := parseMigrateFooter(adf.PlainText(raw)); got != "STD-7" {
		t.Fatalf("footer round trip = %q, want STD-7 (plain text was %q)", got, adf.PlainText(raw))
	}
	if !strings.Contains(adf.PlainText(raw), "line two") {
		t.Fatalf("the body must survive beside the footer: %q", adf.PlainText(raw))
	}
	// An origin ADF body is carried verbatim, not re-wrapped from its text.
	rich := jiraDescription(Issue{Key: "STD-8",
		Description:    "flattened",
		DescriptionADF: `{"type":"doc","version":1,"content":[{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Steps"}]}]}`})
	if !strings.Contains(string(rich), `"heading"`) {
		t.Fatalf("origin ADF must ride as written: %s", rich)
	}
	if strings.Contains(string(rich), "flattened") {
		t.Fatalf("the flattened text must not be added beside the ADF: %s", rich)
	}
	if got := parseMigrateFooter(adf.PlainText(rich)); got != "STD-8" {
		t.Fatalf("footer on a rich body = %q", got)
	}
}

// --dry-run must not open a single connection: the client points at a
// server that fails the test on any request (the Linear sibling's gate).
func TestToJiraDryRunIsOffline(t *testing.T) {
	srv := httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("dry-run made a request: %s", r.URL.Path)
		w.WriteHeader(500)
	})))
	defer srv.Close()
	c := jira.New(srv.URL, "a@example.com", "not-a-token")

	sqlDB, err := store.OpenReadOnly(seedMirror(t))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	doc, st, err := Build(context.Background(), sqlDB, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ToJira(context.Background(), c, doc, st, JiraOptions{ProjectKey: "ENG", DryRun: true, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun || rep.Project != "ENG" {
		t.Fatalf("report %+v", rep)
	}
	byMetric := map[string]VerifyRow{}
	for _, r := range rep.Counts {
		byMetric[r.Metric] = r
	}
	if byMetric["issues"].Source != 2 || byMetric["comments"].Source != 1 || byMetric["links"].Source != 1 {
		t.Fatalf("counts %+v", rep.Counts)
	}
	if !strings.Contains(strings.Join(rep.NotMigrated, "\n"), "history") {
		t.Fatalf("history must be reported as not migrated: %q", rep.NotMigrated)
	}
}

func TestToJiraRefusesWithoutProject(t *testing.T) {
	_, err := ToJira(context.Background(), nil, &Doc{}, nil, JiraOptions{DryRun: true})
	if err == nil || !strings.Contains(err.Error(), "--project") {
		t.Fatalf("err = %v, want a refusal naming --project", err)
	}
}

// fakeJira is the httptest stand-in for a Jira site: canned catalogs, a
// recorded POST log, and a mutable set of issues the idempotency scan reads
// back. Statuses are deliberately named in a language the mapping must not
// key on.
type fakeJira struct {
	mu sync.Mutex
	// created maps target key → the fields body the run POSTed.
	created map[string]map[string]any
	order   []string
	// comments, links, transitions and uploads are the recorded side calls.
	comments    map[string][]json.RawMessage
	links       []map[string]any
	transitions map[string]string
	uploads     map[string][]jira.Attachment
	// refuse answers a write itself; true means it did.
	refuse func(w http.ResponseWriter, r *http.Request, body []byte) bool
	// linkTypes is the site catalog; a test can shorten it.
	linkTypes string
	// priorities is the site catalog, most urgent first.
	priorities string
	next       int
	// cutLog names the issues whose inline changelog comes without its entries.
	cutLog map[string]bool
}

func newFakeJira() *fakeJira {
	return &fakeJira{
		created: map[string]map[string]any{}, comments: map[string][]json.RawMessage{},
		transitions: map[string]string{}, uploads: map[string][]jira.Attachment{},
		linkTypes:  `{"id":"lt-1","name":"Blocks"},{"id":"lt-2","name":"Relates"}`,
		priorities: `{"id":"p1","name":"Highest"},{"id":"p2","name":"High"},{"id":"p3","name":"Medium"},{"id":"p4","name":"Low"},{"id":"p5","name":"Lowest"}`,
	}
}

func (f *fakeJira) start(t *testing.T) *jira.Client {
	t.Helper()
	srv := httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(f.serve(t))))
	t.Cleanup(srv.Close)
	c := jira.New(srv.URL, "a@example.com", "not-a-token")
	c.Retries, c.Backoff = 1, 0
	return c
}

// issueJSON is GET /issue/{key}: what the run so far has put there.
func (f *fakeJira) issueJSON(key string) string {
	fields := map[string]any{"attachment": f.uploads[key], "labels": f.created[key]["labels"], "parent": f.created[key]["parent"]}
	category, histories := "new", []any{}
	if id := f.transitions[key]; id != "" {
		category = map[string]string{"21": "indeterminate", "31": "done"}[id]
		histories = append(histories, map[string]any{"items": []any{map[string]any{"fieldId": "status"}}})
	}
	fields["status"] = map[string]any{"statusCategory": map[string]any{"key": category}}
	links := []any{}
	for _, l := range f.links {
		in, out := l["inwardIssue"].(map[string]any)["key"], l["outwardIssue"].(map[string]any)["key"]
		switch key {
		case in:
			links = append(links, map[string]any{"type": l["type"], "outwardIssue": l["outwardIssue"]})
		case out:
			links = append(links, map[string]any{"type": l["type"], "inwardIssue": l["inwardIssue"]})
		}
	}
	fields["issuelinks"] = links
	total := len(histories)
	if f.cutLog[key] {
		total, histories = total+1, []any{}
	}
	b, _ := json.Marshal(map[string]any{"key": key, "fields": fields,
		"changelog": map[string]any{"total": total, "histories": histories}})
	return string(b)
}

func (f *fakeJira) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		p := r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		if f.refuse != nil && f.refuse(w, r, body) {
			return
		}
		switch {
		case r.Method == "GET" && strings.HasSuffix(p, "/issue/createmeta"):
			// Sub-task first on purpose: the default type must skip it.
			fmt.Fprint(w, `{"projects":[{"key":"ENG","name":"Eng","issuetypes":[`+
				`{"id":"t-sub","name":"Sub-task","subtask":true},`+
				`{"id":"t-task","name":"Task"},{"id":"t-bug","name":"Bug"}]}]}`)
		case r.Method == "GET" && strings.HasSuffix(p, "/priority"):
			fmt.Fprint(w, "["+f.priorities+"]")
		case r.Method == "GET" && strings.HasSuffix(p, "/issueLinkType"):
			fmt.Fprint(w, `{"issueLinkTypes":[`+f.linkTypes+`]}`)
		case r.Method == "POST" && strings.HasSuffix(p, "/search/jql"):
			var q struct {
				JQL string `json:"jql"`
			}
			_ = json.Unmarshal(body, &q)
			if !strings.Contains(q.JQL, migrateLabel) {
				t.Errorf("the idempotency scan must ask for the footer marker: %q", q.JQL)
			}
			rows := []string{}
			for _, key := range f.order {
				desc, _ := json.Marshal(f.created[key]["description"])
				rows = append(rows, fmt.Sprintf(`{"key":%q,"fields":{"description":%s}}`, key, desc))
			}
			fmt.Fprintf(w, `{"issues":[%s],"isLast":true}`, strings.Join(rows, ","))
		case r.Method == "POST" && strings.HasSuffix(p, "/issue"):
			var in struct {
				Fields map[string]any `json:"fields"`
			}
			if err := json.Unmarshal(body, &in); err != nil {
				t.Errorf("create body: %v", err)
			}
			f.next++
			key := fmt.Sprintf("ENG-%d", f.next)
			f.created[key] = in.Fields
			f.order = append(f.order, key)
			fmt.Fprintf(w, `{"id":"%d","key":%q}`, f.next, key)
		case r.Method == "GET" && strings.Contains(p, "/transitions"):
			// Names are Korean and match nothing; only the category can
			// carry the mapping.
			fmt.Fprint(w, `{"transitions":[`+
				`{"id":"21","name":"진행 중으로","to":{"id":"3","name":"진행 중","statusCategory":{"key":"indeterminate"}}},`+
				`{"id":"31","name":"완료로","to":{"id":"10001","name":"완료","statusCategory":{"key":"done"}}}]}`)
		case r.Method == "POST" && strings.Contains(p, "/transitions"):
			var in struct {
				Transition struct {
					ID string `json:"id"`
				} `json:"transition"`
			}
			_ = json.Unmarshal(body, &in)
			f.transitions[issueKeyOf(p, "/transitions")] = in.Transition.ID
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "POST" && strings.HasSuffix(p, "/comment"):
			var in struct {
				Body json.RawMessage `json:"body"`
			}
			_ = json.Unmarshal(body, &in)
			if bytes.Contains(body, []byte("visibility")) || bytes.Contains(body, []byte("sd.public.comment")) {
				t.Errorf("a comment anybody may read was sent restricted: %s", body)
			}
			key := issueKeyOf(p, "/comment")
			f.comments[key] = append(f.comments[key], in.Body)
			fmt.Fprint(w, `{"id":"c1"}`)
		case r.Method == "POST" && strings.HasSuffix(p, "/issueLink"):
			var in map[string]any
			_ = json.Unmarshal(body, &in)
			f.links = append(f.links, in)
			w.WriteHeader(http.StatusCreated)
		case r.Method == "POST" && strings.HasSuffix(p, "/attachments"):
			key := issueKeyOf(p, "/attachments")
			r.Body = io.NopCloser(bytes.NewReader(body))
			file, head, err := r.FormFile("file")
			if err != nil {
				t.Errorf("upload body: %v", err)
				return
			}
			_ = file.Close()
			f.uploads[key] = append(f.uploads[key], jira.Attachment{Filename: head.Filename, Size: head.Size})
			fmt.Fprint(w, `[{"id":"att-1","filename":"notes.txt"}]`)
		case r.Method == "GET" && strings.HasSuffix(p, "/comment"):
			rows := []any{}
			for _, b := range f.comments[issueKeyOf(p, "/comment")] {
				rows = append(rows, map[string]any{"body": b})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"comments": rows, "total": len(rows)})
		case r.Method == "GET" && f.created[issueKeyOf(p, "")] != nil:
			fmt.Fprint(w, f.issueJSON(issueKeyOf(p, "")))
		case r.Method == "PUT" && f.created[issueKeyOf(p, "")] != nil:
			var in struct {
				Fields map[string]any `json:"fields"`
			}
			_ = json.Unmarshal(body, &in)
			for k, v := range in.Fields {
				f.created[issueKeyOf(p, "")][k] = v
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, p)
			w.WriteHeader(http.StatusBadRequest)
		}
	}
}

func issueKeyOf(path, suffix string) string {
	p := strings.TrimSuffix(path, suffix)
	i := strings.LastIndex(p, "/")
	return p[i+1:]
}

// fixtureDoc is the migration input the write-path tests share: two issues
// (one a child of the other), one comment, one link, one label.
func fixtureDoc() *Doc {
	return &Doc{
		Users:      []User{{AccountID: "acc-a", DisplayName: "Ada"}},
		Priorities: []Priority{{ID: "1", Name: "Highest"}, {ID: "2", Name: "High"}, {ID: "3", Name: "Medium"}, {ID: "4", Name: "Low"}, {ID: "5", Name: "Lowest"}},
		IssueTypes: []IssueType{{ID: "10001", Name: "Task"}, {ID: "10002", Name: "Epic"}},
		Issues: []Issue{
			{Key: "STD-1", Summary: "the parent", Description: "parent body",
				Type: "10002", StatusCategory: "done", PriorityRank: 2, Labels: []string{"public"}},
			{Key: "STD-2", Summary: "the child", Description: "child body",
				Type: "10001", StatusCategory: "inprogress", PriorityRank: 1, Parent: "STD-1",
				Comments: []Comment{{Author: "acc-a", Body: "first", Created: "2026-01-01T01:00:00.000Z"}},
				Links:    []Link{{Type: "Blocks", Outward: "STD-1"}}},
		},
	}
}

// The write path's shape gate: two issues with the right fields, one
// comment carrying its author, one link, one parent — and the type/priority
// mapping resolved through the target's own catalogs.
func TestToJiraCreatesIssuesCommentsLinksAndParent(t *testing.T) {
	f := newFakeJira()
	c := f.start(t)
	rep, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.created) != 2 {
		t.Fatalf("created %d issues, want 2: %+v", len(f.created), f.created)
	}
	// Parent-first: STD-1 has no parent, so it is created first and its key
	// is what STD-2's parent field carries.
	parentKey, childKey := f.order[0], f.order[1]
	parent, child := f.created[parentKey], f.created[childKey]
	if parent["summary"] != "the parent" || child["summary"] != "the child" {
		t.Fatalf("order wrong: %v / %v", parent["summary"], child["summary"])
	}
	if got := child["parent"].(map[string]any)["key"]; got != parentKey {
		t.Errorf("child parent = %v, want %s", got, parentKey)
	}
	// The source type name has no counterpart ("Epic" is absent from the
	// project) so the parent falls back to the first non-subtask type; the
	// child's "Task" matches by name.
	if got := parent["issuetype"].(map[string]any)["id"]; got != "t-task" {
		t.Errorf("parent issuetype = %v, want the default t-task (never t-sub)", got)
	}
	if got := child["issuetype"].(map[string]any)["id"]; got != "t-task" {
		t.Errorf("child issuetype = %v, want t-task by name", got)
	}
	// priority_rank 1 → the target catalog's first entry; 2 → its second.
	if got := child["priority"].(map[string]any)["id"]; got != "p1" {
		t.Errorf("child priority = %v, want p1 (rank 1)", got)
	}
	if got := parent["priority"].(map[string]any)["id"]; got != "p2" {
		t.Errorf("parent priority = %v, want p2 (rank 2)", got)
	}
	if labels, _ := parent["labels"].([]any); len(labels) != 1 || labels[0] != "public" {
		t.Errorf("parent labels = %v, want [public]", parent["labels"])
	}
	// One comment, with the source author and time as its first line.
	if len(f.comments[childKey]) != 1 {
		t.Fatalf("comments on %s = %d, want 1", childKey, len(f.comments[childKey]))
	}
	text := adf.PlainText(f.comments[childKey][0])
	if !strings.HasPrefix(text, "Ada · 2026-01-01T01:00:00.000Z") || !strings.Contains(text, "first") {
		t.Errorf("comment body = %q, want the author·time header then the body", text)
	}
	// One link, of the site's Blocks type, in the source's direction: the
	// child blocks the parent, so the child is the link's inward end
	// (origin.ResolveLinkType; TestToJiraKeepsLinkDirection reads it back).
	if len(f.links) != 1 {
		t.Fatalf("links = %+v, want 1", f.links)
	}
	l := f.links[0]
	if l["type"].(map[string]any)["id"] != "lt-1" ||
		l["inwardIssue"].(map[string]any)["key"] != childKey ||
		l["outwardIssue"].(map[string]any)["key"] != parentKey {
		t.Errorf("link = %+v, want lt-1, inward end %s, outward end %s", l, childKey, parentKey)
	}
	byMetric := map[string]VerifyRow{}
	for _, r := range rep.Counts {
		byMetric[r.Metric] = r
	}
	for _, m := range []string{"issues", "comments", "parents", "links"} {
		if r := byMetric[m]; r.Source != r.Migrated || r.Skipped != 0 {
			t.Errorf("%s row %+v, want source == migrated and nothing skipped", m, r)
		}
	}
}

// The status mapping must key on status_category alone. The fake's
// transition names are Korean and its status names are too, so a name-based
// implementation has nothing to match — and the categories are the only
// thing that can pick 21 for inprogress and 31 for done.
func TestToJiraTransitionsByCategoryNotName(t *testing.T) {
	f := newFakeJira()
	c := f.start(t)
	if _, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"}); err != nil {
		t.Fatal(err)
	}
	parentKey, childKey := f.order[0], f.order[1]
	if got := f.transitions[parentKey]; got != "31" {
		t.Errorf("done issue took transition %q, want 31 (the done-category one)", got)
	}
	if got := f.transitions[childKey]; got != "21" {
		t.Errorf("inprogress issue took transition %q, want 21 (the indeterminate-category one)", got)
	}
	if len(f.transitions) != 2 {
		t.Errorf("transitions %+v — a `new` issue must not be transitioned at all", f.transitions)
	}
}

// Re-running over a project that already holds the run's output writes
// nothing: every issue and every child is found at the target and counted as
// already there.
func TestToJiraReRunSkipsEverything(t *testing.T) {
	f := newFakeJira()
	c := f.start(t)
	if _, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"}); err != nil {
		t.Fatal(err)
	}
	before := len(f.created)
	f.refuse = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method == "GET" || strings.HasSuffix(r.URL.Path, "/search/jql") {
			return false
		}
		t.Errorf("the re-run wrote: %s %s", r.Method, r.URL.Path)
		return false
	}

	rep, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.created) != before {
		t.Fatalf("the re-run created %d more issues", len(f.created)-before)
	}
	byMetric := map[string]VerifyRow{}
	for _, r := range rep.Counts {
		byMetric[r.Metric] = r
	}
	for _, m := range []string{"issues", "statuses", "comments", "parents", "links", "labels"} {
		r := byMetric[m]
		if r.Skipped != r.Source || r.Migrated != r.Source {
			t.Errorf("%s row %+v, want everything counted as already there", m, r)
		}
	}
}

// A link type the target site does not have falls back to Relates, once,
// with a warning that names the type.
func TestToJiraUnknownLinkTypeFallsBackToRelates(t *testing.T) {
	f := newFakeJira()
	f.linkTypes = `{"id":"lt-2","name":"Relates"}`
	c := f.start(t)
	rep, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.links) != 1 || f.links[0]["type"].(map[string]any)["id"] != "lt-2" {
		t.Fatalf("links = %+v, want one Relates", f.links)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), `"blocks"`) {
		t.Fatalf("the fallback must name the type: %q", rep.Warnings)
	}
}

// Attachment bytes ride the export (InlineAttachments fills DataBase64) and
// are uploaded per issue; --skip-attachments uploads none and says so.
func TestToJiraUploadsAttachmentBytesUnlessSkipped(t *testing.T) {
	doc := func() *Doc {
		d := fixtureDoc()
		d.Issues[1].Attachments = []Attachment{{Filename: "notes.txt",
			MimeType: "text/plain", DataBase64: "aGVsbG8="}}
		return d
	}
	f := newFakeJira()
	c := f.start(t)
	if _, err := ToJira(context.Background(), c, doc(), nil, JiraOptions{ProjectKey: "ENG"}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.uploads[f.order[1]]); n != 1 {
		t.Fatalf("uploads on the child = %d, want 1 (%+v)", n, f.uploads)
	}

	f2 := newFakeJira()
	c2 := f2.start(t)
	rep, err := ToJira(context.Background(), c2, doc(), nil, JiraOptions{ProjectKey: "ENG", SkipAttachments: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(f2.uploads) != 0 {
		t.Fatalf("--skip-attachments uploaded %+v", f2.uploads)
	}
	if !strings.Contains(strings.Join(rep.NotMigrated, "\n"), "--skip-attachments") {
		t.Fatalf("the skip must be reported: %q", rep.NotMigrated)
	}
}

// An issue with a security level would be open to everyone at the target, so
// it goes only when that is asked for, and the report names it either way.
func TestRestrictedIssuesAreNotSentUnasked(t *testing.T) {
	path := seedMirror(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var key string
	err = db.QueryRow(`UPDATE issues_raw SET security_level_id = '10100', security_level = 'Staff'
		WHERE key = (SELECT MIN(key) FROM issues_raw) RETURNING key`).Scan(&key)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	ro, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	doc, st, err := Build(context.Background(), ro, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if st.RestrictedIssues != 1 {
		t.Errorf("stats count %d restricted issues, want 1", st.RestrictedIssues)
	}
	for _, include := range []bool{false, true} {
		jr, err := ToJira(context.Background(), nil, doc, st, JiraOptions{ProjectKey: "ENG", DryRun: true, IncludeRestricted: include})
		if err != nil {
			t.Fatal(err)
		}
		lr, err := ToLinear(context.Background(), nil, doc, st, LinearOptions{TeamKey: "ENG", DryRun: true, IncludeRestricted: include})
		if err != nil {
			t.Fatal(err)
		}
		want, says := len(doc.Issues)-1, "issues with a security level 1 ("+key+"): not sent"
		if include {
			want, says = len(doc.Issues), "security levels of 1 issues (--include-restricted)"
		}
		for to, rep := range map[string]reportCore{"jira": jr.reportCore, "linear": lr.reportCore} {
			if rep.Counts[0].Metric != "issues" || rep.Counts[0].Source != want {
				t.Errorf("%s, include=%v: %+v, want %d issues", to, include, rep.Counts[0], want)
			}
			if !strings.Contains(strings.Join(rep.NotMigrated, "\n"), says) {
				t.Errorf("%s, include=%v: %q does not say %q", to, include, rep.NotMigrated, says)
			}
		}
	}
}
