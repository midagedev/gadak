package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/dashboards"
	"github.com/midagedev/gadak/internal/jql"
	"github.com/midagedev/gadak/internal/store"
)

func demoHomeWithConfig(t *testing.T, cfg *config.Config) {
	t.Helper()
	sqlDemoHome(t)
	for _, k := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "GADAK_ACTOR"} {
		t.Setenv(k, "")
	}
	if cfg != nil {
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
	}
}

func demoCount(t *testing.T, query string, args ...any) int {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type searchDoc struct {
	Total       int              `json:"total"`
	Truncated   bool             `json:"truncated"`
	Issues      []map[string]any `json:"issues"`
	Pages       []map[string]any `json:"pages"`
	Unsupported []string         `json:"unsupported"`
}

func searchDocOf(t *testing.T, args ...string) (searchDoc, string) {
	t.Helper()
	out, errOut, err := captureBoth(t, func() error { return cmdSearch(append(args, "--json")) })
	var doc searchDoc
	if err != nil {
		t.Fatalf("search %v: %v", args, err)
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("search %v: %v\n%s", args, err, out)
	}
	return doc, errOut
}

// GDK-2172: the CLI and a dashboard find what `gadak search` finds.
func TestSearchJQLTextFindsWhatSearchFinds(t *testing.T) {
	demoHomeWithConfig(t, nil)
	plain, _ := searchDocOf(t, "retry", "--limit", "500")
	byJQL, _ := searchDocOf(t, "--jql", "text ~ retry", "--limit", "0")
	if len(plain.Issues) == 0 || byJQL.Total != len(plain.Issues) {
		t.Errorf("text ~ retry: %d issues, search retry: %d", byJQL.Total, len(plain.Issues))
	}
	db, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res, err := dashboards.ExecuteJQL(context.Background(), db, jql.Identity{}, "text ~ retry")
	if err != nil || len(res.Rows) != len(plain.Issues) {
		t.Errorf("dashboard: %d rows (%v), want %d", len(res.Rows), err, len(plain.Issues))
	}
}

// GDK-2173: a person nobody knows is a refusal, not every issue.
func TestUnknownPersonIsRefused(t *testing.T) {
	demoHomeWithConfig(t, nil)
	db, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{`assignee = "Zed Nobody"`, `reporter != "Zed Nobody" ORDER BY created`} {
		for name, run := range map[string]func() error{
			"search":     func() error { return cmdSearch([]string{"--jql", q, "--json"}) },
			"views open": func() error { return viewsOpen([]string{"--no-open", "--jql", q}) },
			"views save": func() error { return viewsSave([]string{"zed", "--jql", q}) },
			"dashboard": func() error {
				_, err := dashboards.ExecuteJQL(context.Background(), db, jql.Identity{}, q)
				return err
			},
		} {
			if out, _, err := captureBoth(t, run); err == nil || !strings.Contains(err.Error(), "Zed Nobody") {
				t.Errorf("%s %s: %v, want a refusal that names the person (stdout %.80q)", name, q, err, out)
			}
		}
	}
}

// GDK-2174: "me" is the account id where there is no email, and the actor on
// the built-in tracker; never the actor elsewhere.
func TestCurrentUserWithoutAnEmail(t *testing.T) {
	dana := `SELECT COUNT(*) FROM issues WHERE assignee_id = 'demo-dana'`
	demoHomeWithConfig(t, &config.Config{Site: "https://jira.example.com", AccountID: "demo-dana"})
	want := demoCount(t, dana)
	if doc, _ := searchDocOf(t, "--jql", "assignee = currentUser()"); doc.Total != want {
		t.Errorf("Jira Server: %d, want %d", doc.Total, want)
	}

	demoHomeWithConfig(t, &config.Config{Kind: config.OriginGadak})
	t.Setenv("GADAK_ACTOR", "demo-dana|Dana")
	if doc, _ := searchDocOf(t, "--jql", "assignee = currentUser()"); doc.Total != want {
		t.Errorf("built-in tracker: %d, want %d", doc.Total, want)
	}

	demoHomeWithConfig(t, &config.Config{Site: "https://jira.example.com"})
	t.Setenv("GADAK_ACTOR", "demo-dana|Dana")
	if _, _, err := captureBoth(t, func() error { return cmdSearch([]string{"--jql", "assignee = currentUser()"}) }); err == nil {
		t.Error("Jira without an identity: answered as the agent's name")
	}
}

// GDK-2175: a person by name opens the same view that saving it makes.
func TestViewsOpenKnowsPeopleByName(t *testing.T) {
	demoHomeWithConfig(t, nil)
	out, errOut, err := captureBoth(t, func() error {
		return viewsOpen([]string{"--no-open", "--json", "--jql", `assignee = "Dana Whitfield" AND project = NMB`})
	})
	if err != nil || !strings.Contains(out, "as=demo-dana") || !strings.Contains(out, "pj=NMB") || strings.Contains(errOut, "not in the mirror") {
		t.Errorf("views open: %v\n%s%s", err, out, errOut)
	}
}

// GDK-2177: total counts the matches; a cut list says so.
func TestSearchSaysHowMuchWasCut(t *testing.T) {
	demoHomeWithConfig(t, nil)
	open := demoCount(t, `SELECT COUNT(*) FROM issues WHERE status_category != 'done'`)
	doc, errOut := searchDocOf(t, "--jql", "statusCategory != Done")
	if doc.Total != open || !doc.Truncated || len(doc.Issues) != 20 {
		t.Errorf("jql: total %d truncated %v rows %d, want %d true 20", doc.Total, doc.Truncated, len(doc.Issues), open)
	}
	if want := "20 of " + strconv.Itoa(open); !strings.Contains(errOut, want) {
		t.Errorf("jql stderr %q, want %q", errOut, want)
	}
	all, errOut := searchDocOf(t, "the", "--limit", "10000")
	if all.Truncated || strings.Contains(errOut, " of ") {
		t.Errorf("uncut search: truncated %v stderr %q", all.Truncated, errOut)
	}
	if few, _ := searchDocOf(t, "the", "--limit", "5"); few.Total != all.Total || !few.Truncated || len(few.Issues)+len(few.Pages) != 5 {
		t.Errorf("text: total %d truncated %v, want %d true", few.Total, few.Truncated, all.Total)
	}
	for name, run := range map[string]func() error{
		"list": func() error { return cmdList(nil) }, "next": func() error { return cmdNext(nil) },
	} {
		if _, errOut, err := captureBoth(t, run); err != nil || !strings.Contains(errOut, "30 of "+strconv.Itoa(open)) {
			t.Errorf("%s: %v, stderr %q", name, err, errOut)
		}
	}
}

// GDK-2181: an issue nobody has prioritised is not the next thing to do.
func TestListPutsUnprioritisedLast(t *testing.T) {
	mirror(t, "https://unused.example.com")
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	rec := func(n, prio string) store.IssueRecord {
		return store.IssueRecord{
			Item:  store.Item{ID: "jira:" + n, SourceID: "jira", Kind: "issue", ExternalID: n, Key: "NMB-" + n, Title: n, CreatedAt: "2026-07-10T00:00:00.000Z", UpdatedAt: "2026-07-20T00:00:00.000Z"},
			Issue: store.Issue{ProjectKey: "NMB", IssueType: "Bug", IssueTypeID: "1", Status: "s", StatusID: "3", StatusCategory: "inprogress", Priority: prio},
		}
	}
	_, err = db.UpsertIssues(context.Background(), store.Batch{Categories: map[string]string{"3": "inprogress"}, Priorities: []string{"Highest", "High", "Medium"},
		Records: []store.IssueRecord{rec("71", ""), rec("72", "Medium"), rec("73", "Highest")}})
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]func() error{
		"list": func() error { return cmdList([]string{"--all"}) }, "next": func() error { return cmdNext(nil) },
		"recipe": func() error { return cmdSQL([]string{nextRecipeSQL}) },
	} {
		out, err := capture(t, args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		top, mid, none := strings.Index(out, "NMB-73"), strings.Index(out, "NMB-72"), strings.Index(out, "NMB-71")
		if top < 0 || mid < top || none < mid {
			t.Errorf("%s: want NMB-73, NMB-72, then NMB-71 which has no priority:\n%s", name, out)
		}
	}
}
