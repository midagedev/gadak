package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/linear"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
)

// Finishing a run that was cut off (GDK-2154).

func countRows(rep reportCore) map[string]VerifyRow {
	out := map[string]VerifyRow{}
	for _, r := range rep.Counts {
		out[r.Metric] = r
	}
	return out
}

func resumeDoc() *Doc {
	d := fixtureDoc()
	d.Issues[1].Attachments = []Attachment{
		{Filename: "notes.txt", MimeType: "text/plain", DataBase64: "aGVsbG8=", Size: 5},
		{Filename: "big.txt", MimeType: "text/plain", DataBase64: "aGVsbG8gd29ybGQ=", Size: 11},
	}
	return d
}

// The audit's case: the first comment is refused. The rest of the run goes on,
// the refused comment is named, and the same command again sends only that.
func TestToJiraRefusedChildIsListedAndSentByTheNextRun(t *testing.T) {
	f := newFakeJira()
	f.refuse = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comment") {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"errorMessages":["INVALID_INPUT"]}`)
			return true
		}
		return false
	}
	c := f.start(t)
	rep, err := ToJira(context.Background(), c, resumeDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err == nil || rep == nil {
		t.Fatalf("rep %v err %v, want a report and an error", rep, err)
	}
	if len(rep.Failed) != 1 || !strings.Contains(rep.Failed[0], "STD-2") || !strings.Contains(rep.Failed[0], "INVALID_INPUT") {
		t.Fatalf("failed = %q, want the one comment by its source key", rep.Failed)
	}
	if len(f.links) != 1 || len(f.uploads["ENG-2"]) != 2 || len(f.transitions) != 2 {
		t.Fatalf("the refused comment stopped the rest: links %v uploads %v transitions %v", f.links, f.uploads, f.transitions)
	}
	if row := countRows(rep.reportCore)["comments"]; row.Source != 1 || row.Migrated != 0 {
		t.Errorf("comments row %+v, want 0 of 1", row)
	}

	f.refuse = nil
	rep, err = ToJira(context.Background(), c, resumeDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.created) != 2 || len(f.comments["ENG-2"]) != 1 || len(f.links) != 1 || len(f.uploads["ENG-2"]) != 2 {
		t.Fatalf("after the second run: issues %d comments %d links %d uploads %d, want 2 1 1 2",
			len(f.created), len(f.comments["ENG-2"]), len(f.links), len(f.uploads["ENG-2"]))
	}
	for metric, row := range countRows(rep.reportCore) {
		if row.Source != row.Migrated {
			t.Errorf("%s row %+v, want all of it at the target", metric, row)
		}
	}
	if row := countRows(rep.reportCore)["comments"]; row.Skipped != 0 {
		t.Errorf("comments row %+v — the comment was sent by this run", row)
	}
}

// A target that stops answering stops the run, and what is at the target then
// is what the next run starts from.
func TestToJiraStopsWhenTheTargetIsGoneAndResumes(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusTooManyRequests} {
		t.Run(fmt.Sprint(status), func(t *testing.T) { stopAndResume(t, status) })
	}
}

func stopAndResume(t *testing.T, status int) {
	f := newFakeJira()
	creates := 0
	f.refuse = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method != "POST" || strings.HasSuffix(r.URL.Path, "/search/jql") {
			return false
		}
		if strings.HasSuffix(r.URL.Path, "/issue") {
			creates++
			return false
		}
		w.WriteHeader(status)
		return true
	}
	c := f.start(t)
	rep, err := ToJira(context.Background(), c, resumeDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err == nil || !strings.Contains(err.Error(), "same command again") {
		t.Fatalf("err = %v, want a stop that says how to go on", err)
	}
	if len(rep.Failed) != maxOutOfReach {
		t.Fatalf("failed = %q, want the run to stop at %d", rep.Failed, maxOutOfReach)
	}
	if len(f.links)+len(f.uploads)+len(f.comments) != 0 {
		t.Fatal("setup: the first run was to leave issues only")
	}
	f.refuse = nil
	rep, err = ToJira(context.Background(), c, resumeDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err != nil {
		t.Fatal(err)
	}
	if creates != 2 || len(f.created) != 2 {
		t.Fatalf("creates %d, issues %d, want 2 and 2", creates, len(f.created))
	}
	for metric, row := range countRows(rep.reportCore) {
		if row.Source != row.Migrated {
			t.Errorf("%s row %+v, want all of it at the target", metric, row)
		}
	}
}

// A run right after another one: Cloud's search does not list the last issues
// yet, so the scan waits that out instead of creating them again (GDK-2247).
func TestToJiraWaitsForTheSearchIndex(t *testing.T) {
	f := newFakeJira()
	c := f.start(t)
	opt := JiraOptions{ProjectKey: "ENG"}
	if _, err := ToJira(context.Background(), c, resumeDoc(), nil, opt); err != nil {
		t.Fatal(err)
	}
	created := func(ago time.Duration) string {
		desc, _ := json.Marshal(f.created["ENG-1"]["description"])
		return fmt.Sprintf(`{"issues":[{"key":"ENG-1","fields":{"created":%q,"description":%s}}],"isLast":true}`,
			time.Now().Add(-ago).UTC().Format("2006-01-02T15:04:05.000-0700"), desc)
	}
	for name, ago := range map[string]time.Duration{"seconds old": 5 * time.Second, "the site's clock is ahead": -time.Hour, "old": time.Hour} {
		t.Run(name, func(t *testing.T) {
			lagging, waited := true, time.Duration(0)
			old := pause
			pause = func(_ context.Context, d time.Duration) { waited, lagging = d, false }
			t.Cleanup(func() { pause = old })
			f.refuse = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
				if !lagging || ago == time.Hour || !strings.HasSuffix(r.URL.Path, "/search/jql") {
					return false
				}
				fmt.Fprint(w, created(ago))
				return true
			}
			if _, err := ToJira(context.Background(), c, resumeDoc(), nil, opt); err != nil {
				t.Fatal(err)
			}
			if len(f.created) != 2 {
				t.Errorf("%d issues at the target, want the same 2", len(f.created))
			}
			if want := ago < searchLag; (waited > 0) != want || waited > searchLag {
				t.Errorf("waited %s, want a wait=%v of at most %s", waited, want, searchLag)
			}
		})
	}
}

// An issue whose create was refused costs its own children only; its child
// issue arrives without a parent and gets it from the next run.
func TestToJiraRefusedCreateLeavesTheOthers(t *testing.T) {
	f := newFakeJira()
	f.refuse = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issue") && strings.Contains(string(body), "the parent") {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"errors":{"labels":"no"}}`)
			return true
		}
		return false
	}
	c := f.start(t)
	rep, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err == nil {
		t.Fatal("a refused create must end in an error")
	}
	// The create, the child's parent, the link between the two.
	if len(rep.Failed) != 3 || len(f.created) != 1 || len(f.comments["ENG-1"]) != 1 {
		t.Fatalf("failed %q created %d comments %v", rep.Failed, len(f.created), f.comments)
	}
	f.refuse = nil
	if _, err = ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"}); err != nil {
		t.Fatal(err)
	}
	parent, _ := f.created["ENG-1"]["parent"].(map[string]any)
	if len(f.created) != 2 || parent["key"] != "ENG-2" || len(f.links) != 1 || len(f.comments["ENG-1"]) != 1 {
		t.Fatalf("created %d parent %v links %d comments %d", len(f.created), parent, len(f.links), len(f.comments["ENG-1"]))
	}
}

// Somebody moved the issue on at the target after it arrived. The run leaves
// the status alone and does not count it as migrated.
func TestToJiraLeavesAStatusThatWasChangedAtTheTarget(t *testing.T) {
	f := newFakeJira()
	c := f.start(t)
	if _, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"}); err != nil {
		t.Fatal(err)
	}
	f.transitions["ENG-2"] = "31" // the source says inprogress
	rep, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err != nil {
		t.Fatal(err)
	}
	if f.transitions["ENG-2"] != "31" {
		t.Fatalf("the run moved ENG-2 back: %q", f.transitions["ENG-2"])
	}
	if row := countRows(rep.reportCore)["statuses"]; row.Source != 2 || row.Migrated != 1 {
		t.Errorf("statuses row %+v, want 1 of 2", row)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "STD-2 → ENG-2") {
		t.Errorf("warnings %q must name the issue", rep.Warnings)
	}
}

// What people did at the target between two runs stays: a clone (it carries
// the footer of the issue it was made from), another parent, and a status
// whose change the cut-short changelog does not show.
func TestToJiraLeavesTheTargetsOwnChanges(t *testing.T) {
	f := newFakeJira()
	c := f.start(t)
	if _, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"}); err != nil {
		t.Fatal(err)
	}
	f.created["ENG-3"] = map[string]any{"description": f.created["ENG-2"]["description"]}
	f.order = append(f.order, "ENG-3")
	f.created["ENG-2"]["parent"] = map[string]any{"key": "ENG-9"}
	delete(f.transitions, "ENG-1") // reopened; the source says done
	f.cutLog = map[string]bool{"ENG-1": true}
	f.refuse = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method != "GET" && !strings.HasSuffix(r.URL.Path, "/search/jql") {
			t.Errorf("the second run wrote: %s %s", r.Method, r.URL.Path)
		}
		return false
	}
	rep, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err != nil {
		t.Fatal(err)
	}
	if all := strings.Join(rep.Warnings, "\n"); !strings.Contains(all, "under ENG-9") || !strings.Contains(all, "STD-1 → ENG-1") {
		t.Errorf("warnings %q must name the parent and the status that were left alone", rep.Warnings)
	}
}

// A comment only some people may read must not arrive as one that everybody on
// the target reads. A target that refuses the restriction refuses the comment.
func TestToJiraKeepsACommentRestricted(t *testing.T) {
	path := seedMirror(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`UPDATE comments SET visibility_type = 'role', visibility_value = 'Administrators', jsd_public = 0`)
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

	f := newFakeJira()
	var sent []string
	f.refuse = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/comment") {
			return false
		}
		sent = append(sent, string(body))
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"errorMessages":["no such role"]}`)
		return true
	}
	rep, err := ToJira(context.Background(), f.start(t), doc, st, JiraOptions{ProjectKey: "ENG"})
	if err == nil || rep == nil || !strings.Contains(strings.Join(rep.Failed, "\n"), "no such role") {
		t.Fatalf("rep %+v err %v, want the refused comment listed", rep, err)
	}
	if len(sent) != 1 || !strings.Contains(sent[0], `"visibility":{"type":"role","value":"Administrators"}`) ||
		!strings.Contains(sent[0], `"value":{"internal":true}`) {
		t.Errorf("sent %q, want one comment for Administrators only, internal", sent)
	}
}

func TestMissingComments(t *testing.T) {
	sent := func(c Comment) string { return c.Author + " · " + c.Created + "\n" + c.Body }
	bodies := func(cs []Comment) (out []string) {
		for _, c := range cs {
			out = append(out, c.Body)
		}
		return out
	}
	one, two := Comment{Author: "Ada", Created: "T1", Body: "one"}, Comment{Author: "Ada", Created: "T1", Body: "two"}
	for _, tc := range []struct {
		name            string
		src             []Comment
		have            []string
		absent, unclear []string
	}{
		{"nothing there", []Comment{one}, nil, []string{"one"}, nil},
		{"there", []Comment{one}, []string{"Ada · T1\none"}, nil, nil},
		{"somebody else's comment is not ours", []Comment{one}, []string{"one"}, []string{"one"}, nil},
		{"the author was renamed at the source", []Comment{one}, []string{"Ada L. · T1\none"}, nil, nil},
		{"edited at the target", []Comment{one}, []string{"Ada · T1\none, corrected"}, nil, nil},
		{"same time, one of two there", []Comment{one, two}, []string{"Ada · T1\none"}, []string{"two"}, nil},
		{"same time, the one there is neither", []Comment{one, two}, []string{"Ada · T1\nthree"}, nil, []string{"one", "two"}},
	} {
		absent, unclear := missingComments(tc.src, tc.have, sent)
		if !slices.Equal(bodies(absent), tc.absent) || !slices.Equal(bodies(unclear), tc.unclear) {
			t.Errorf("%s: absent %q unclear %q, want %q %q", tc.name, bodies(absent), bodies(unclear), tc.absent, tc.unclear)
		}
	}
}

func TestMissingFiles(t *testing.T) {
	names := func(as []Attachment) (out []string) {
		for _, a := range as {
			out = append(out, a.Filename)
		}
		return out
	}
	src := []Attachment{{Filename: "a.png", Size: 10}, {Filename: "a.png", Size: 20}, {Filename: "b.log", Size: 30}}
	for _, tc := range []struct {
		name            string
		have            []jira.Attachment
		absent, unclear []string
	}{
		{"nothing there", nil, []string{"a.png", "a.png", "b.log"}, nil},
		{"one of two of a name", []jira.Attachment{{Filename: "a.png", Size: 20}}, []string{"a.png", "b.log"}, nil},
		{"the name with another size", []jira.Attachment{{Filename: "b.log", Size: 7}}, []string{"a.png", "a.png"}, []string{"b.log"}},
		{"the size with another name", []jira.Attachment{{Filename: "b_log", Size: 30}}, []string{"a.png", "a.png"}, []string{"b.log"}},
	} {
		absent, unclear := missingFiles(src, tc.have)
		if !slices.Equal(names(absent), tc.absent) || !slices.Equal(names(unclear), tc.unclear) {
			t.Errorf("%s: absent %q unclear %q, want %q %q", tc.name, names(absent), names(unclear), tc.absent, tc.unclear)
		}
	}
}

// A body that already carries an earlier migration's footer is known by the
// one this run wrote.
func TestMigrateFooterTakesTheLastOne(t *testing.T) {
	if got := parseMigrateFooter("text\n\n---\ngadak-migrate: OLD-1\n\n---\ngadak-migrate: STD-7"); got != "STD-7" {
		t.Fatalf("footer = %q, want STD-7", got)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A blocks B at the source has to read "blocks" on A at the target. The target
// here is the built-in tracker, which answers links the way Jira does; it has
// no text search on descriptions, so the scan asks for the whole project.
func TestToJiraKeepsLinkDirection(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	t.Cleanup(func() { _ = origin.Close() })
	c, err := origin.Client(&config.Config{Kind: "gadak"})
	if err != nil {
		t.Fatal(err)
	}
	tracker := c.HTTP.Transport
	c.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/search/jql") {
			body := `{"jql":"project = STD ORDER BY created ASC","fields":["description"],"maxResults":100}`
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		}
		return tracker.RoundTrip(r)
	})
	doc := &Doc{Issues: []Issue{
		{Key: "SRC-1", Summary: "blocker", StatusCategory: "new", Links: []Link{{Type: "Blocks", Outward: "SRC-2"}}},
		{Key: "SRC-2", Summary: "blocked", StatusCategory: "done", Links: []Link{{Type: "Blocks", Inward: "SRC-1"}},
			Comments: []Comment{{Author: "Ada", Body: "one", Created: "2026-01-01T01:00:00.000Z"}}},
	}}
	for run := 1; run <= 2; run++ {
		rep, err := ToJira(context.Background(), c, doc, nil, JiraOptions{ProjectKey: "STD"})
		if err != nil {
			t.Fatalf("run %d: %v %+v", run, err, rep)
		}
		links, err := c.IssueLinks(context.Background(), "STD-1")
		if err != nil {
			t.Fatal(err)
		}
		if len(links) != 1 || links[0].OutwardIssue == nil || links[0].OutwardIssue.Key != "STD-2" {
			t.Fatalf("run %d: links of the blocker = %+v, want one with STD-2 as outwardIssue", run, links)
		}
		cs, err := c.Comments(context.Background(), "STD-2")
		if err != nil || len(cs) != 1 {
			t.Fatalf("run %d: comments = %d (%v), want 1", run, len(cs), err)
		}
	}
}

// gadak up to 0.25 sent directed links the wrong way round. Such a link is
// reported, not joined by its opposite.
func TestToJiraReportsALinkSentTheWrongWayRound(t *testing.T) {
	f := newFakeJira()
	c := f.start(t)
	if _, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"}); err != nil {
		t.Fatal(err)
	}
	l := f.links[0]
	l["inwardIssue"], l["outwardIssue"] = l["outwardIssue"], l["inwardIssue"]
	rep, err := ToJira(context.Background(), c, fixtureDoc(), nil, JiraOptions{ProjectKey: "ENG"})
	if err == nil || len(rep.Failed) != 1 || !strings.Contains(rep.Failed[0], "the other way round") || len(f.links) != 1 {
		t.Fatalf("err %v rep %+v links %v", err, rep, f.links)
	}
}

// A Jira Server takes a string where Cloud takes a document (GDK-2160).
func TestToJiraServerGetsStringBodies(t *testing.T) {
	f := newFakeJira()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/search"):
			rows := []any{}
			for _, key := range f.order {
				rows = append(rows, map[string]any{"key": key, "fields": map[string]any{"description": f.created[key]["description"]}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": rows, "total": len(rows)})
		case strings.Contains(p, "/issue/createmeta/"):
			fmt.Fprint(w, `{"values":[{"id":"t-task","name":"Task"}],"total":1,"isLast":true}`)
		case strings.Contains(p, "/issuetype/"):
			fmt.Fprint(w, `{"id":"t-task","subtask":true}`)
		default:
			f.serve(t)(w, r)
		}
	}))
	defer srv.Close()
	c := jira.NewServer(srv.URL, "not-a-token")
	c.Retries, c.Backoff = 1, 0
	opt := JiraOptions{ProjectKey: "ENG", Target: &config.Config{Kind: config.OriginJiraServer}}
	for run := 1; run <= 2; run++ {
		if rep, err := ToJira(context.Background(), c, fixtureDoc(), nil, opt); err != nil {
			t.Fatalf("run %d: %v %+v", run, err, rep)
		}
	}
	if desc, _ := f.created["ENG-1"]["description"].(string); desc != "parent body\n\n----\ngadak-migrate: STD-1" {
		t.Errorf("description = %#v, want the text and the footer", f.created["ENG-1"]["description"])
	}
	if len(f.created) != 2 || len(f.comments["ENG-2"]) != 1 {
		t.Fatalf("issues %d comments %d, want 2 and 1 after two runs", len(f.created), len(f.comments["ENG-2"]))
	}
	var body string
	if err := json.Unmarshal(f.comments["ENG-2"][0], &body); err != nil || body != "*Ada · 2026-01-01T01:00:00.000Z*\n\nfirst" {
		t.Errorf("comment = %s (%v), want a wiki string", f.comments["ENG-2"][0], err)
	}
}

// The Linear destination finishes a cut-off run the same way.
func TestToLinearSendsWhatAnEarlierRunDidNot(t *testing.T) {
	var issues []map[string]any
	var relations []map[string]any
	refuse := "commentCreate"
	conn := func(nodes any) map[string]any { return map[string]any{"pageInfo": map[string]any{}, "nodes": nodes} }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Query     string
			Variables struct {
				ID    string
				Input map[string]any
			}
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &q)
		in := q.Variables.Input
		answer := func(data any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": data}) }
		if refuse != "" && strings.Contains(q.Query, refuse) {
			fmt.Fprint(w, `{"errors":[{"message":"refused"}]}`)
			return
		}
		find := func(id any) map[string]any {
			for _, is := range issues {
				if is["id"] == id {
					return is
				}
			}
			t.Errorf("no issue %v", id)
			return map[string]any{}
		}
		push := func(is map[string]any, list string, node map[string]any) {
			c := is[list].(map[string]any)
			c["nodes"] = append(c["nodes"].([]any), node)
		}
		switch {
		case strings.Contains(q.Query, "query Teams"):
			answer(map[string]any{"teams": conn([]any{map[string]any{"id": "team-1", "key": "FIX"}})})
		case strings.Contains(q.Query, "query WorkflowStates"):
			answer(map[string]any{"workflowStates": conn([]any{
				map[string]any{"id": "s1", "type": "started"}, map[string]any{"id": "s2", "type": "completed"}})})
		case strings.Contains(q.Query, "query Labels"):
			answer(map[string]any{"issueLabels": conn([]any{
				map[string]any{"id": "l1", "name": migrateLabel}, map[string]any{"id": "l2", "name": "public"},
				map[string]any{"id": "l3", "name": "Task"}, map[string]any{"id": "l4", "name": "Epic"}})})
		case strings.Contains(q.Query, "query Issues"):
			answer(map[string]any{"issues": conn(issues)})
		case strings.Contains(q.Query, "issueCreate"):
			n := len(issues) + 1
			is := map[string]any{"id": fmt.Sprintf("i-%d", n), "number": n, "identifier": fmt.Sprintf("FIX-%d", n),
				"description": in["description"], "comments": conn([]any{}), "attachments": conn([]any{}),
				"relations": conn([]any{}), "inverseRelations": conn([]any{})}
			if p := in["parentId"]; p != nil {
				is["parent"] = map[string]any{"id": p}
			}
			issues = append(issues, is)
			answer(map[string]any{"issueCreate": map[string]any{"success": true, "issue": is}})
		case strings.Contains(q.Query, "commentCreate"):
			push(find(in["issueId"]), "comments", map[string]any{"body": in["body"]})
			answer(map[string]any{"commentCreate": map[string]any{"success": true}})
		case strings.Contains(q.Query, "attachmentCreate"):
			push(find(in["issueId"]), "attachments", map[string]any{"url": in["url"]})
			answer(map[string]any{"attachmentCreate": map[string]any{"success": true}})
		case strings.Contains(q.Query, "issueRelationCreate"):
			rel := map[string]any{"type": in["type"], "issue": map[string]any{"id": in["issueId"]}, "relatedIssue": map[string]any{"id": in["relatedIssueId"]}}
			relations = append(relations, rel)
			push(find(in["issueId"]), "relations", rel)
			push(find(in["relatedIssueId"]), "inverseRelations", rel)
			answer(map[string]any{"issueRelationCreate": map[string]any{"success": true}})
		default:
			t.Errorf("unexpected document: %.80s", q.Query)
		}
	}))
	defer srv.Close()
	c := linear.New("not-a-key")
	c.Endpoint, c.Retries, c.Backoff = srv.URL, 1, 0
	doc := func() *Doc {
		d := fixtureDoc()
		d.Issues[1].Attachments = []Attachment{{Filename: "a.png", SourceURL: "https://files.example.com/a.png"}}
		return d
	}

	rep, err := ToLinear(context.Background(), c, doc(), nil, LinearOptions{TeamKey: "FIX"})
	if err == nil || rep == nil || len(rep.Failed) != 1 || !strings.Contains(rep.Failed[0], "STD-2") {
		t.Fatalf("rep %+v err %v, want the refused comment listed", rep, err)
	}
	for run := 2; run <= 3; run++ {
		refuse = ""
		rep, err = ToLinear(context.Background(), c, doc(), nil, LinearOptions{TeamKey: "FIX"})
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		child := issues[1]
		count := func(list string) int { return len(child[list].(map[string]any)["nodes"].([]any)) }
		if len(issues) != 2 || count("comments") != 1 || count("attachments") != 1 || len(relations) != 1 {
			t.Fatalf("run %d: issues %d comments %d attachments %d relations %d", run, len(issues), count("comments"), count("attachments"), len(relations))
		}
		for metric, row := range countRows(rep.reportCore) {
			if row.Source != row.Migrated {
				t.Errorf("run %d: %s row %+v, want all of it in Linear", run, metric, row)
			}
		}
	}
	if row := countRows(rep.reportCore)["comments"]; row.Skipped != 1 {
		t.Errorf("comments row %+v on the third run, want it counted as already there", row)
	}

	// Linear cannot restrict a comment, so one that is restricted stays behind.
	d := doc()
	d.Issues[1].Comments = append(d.Issues[1].Comments,
		Comment{Author: "acc-a", Body: "secret", Created: "2026-01-02T01:00:00.000Z", Visibility: &jira.CommentVisibility{Type: "role", Value: "Administrators"}},
		Comment{Author: "acc-a", Body: "agents only", Created: "2026-01-03T01:00:00.000Z", Internal: true})
	rep, err = ToLinear(context.Background(), c, d, nil, LinearOptions{TeamKey: "FIX"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(issues[1]["comments"].(map[string]any)["nodes"].([]any)); n != 1 || !strings.Contains(strings.Join(rep.NotMigrated, "\n"), "restricted comments 2") {
		t.Errorf("%d comments in Linear, not migrated: %q; want the open one alone and the two named", n, rep.NotMigrated)
	}
}
