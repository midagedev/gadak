package sync

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/jql"
	"github.com/midagedev/gadak/internal/store"
)

func filterDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.UpsertSource(context.Background(), store.Source{ID: "jira", Kind: "jira", BaseURL: "https://x.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:1", SourceID: "jira", ExternalID: "1", Key: "NMA-1",
				Title: "t", CreatedAt: "2026-08-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{
				ProjectKey: "NMA", IssueType: "Task", Status: "Open", StatusCategory: "new",
				Assignee: "Me", AssigneeID: "acc-me", Reporter: "Rep", ReporterID: "acc-rp",
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	return db
}

func compiled(t *testing.T, db *store.DB, text string, me jql.Identity) (jql.Filter, []string) {
	t.Helper()
	body, _, unsupported := compileFilter(context.Background(), db, text, me)
	var parsed struct {
		Filters jql.Filter `json:"filters"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	return parsed.Filters, unsupported
}

// I4 FAIL-first: email-hidden roster + currentUser() must compile to account_id,
// not the configured email.
func TestCompileFilterCurrentUserUsesAccountID(t *testing.T) {
	f, unsupported := compiled(t, filterDB(t), `assignee = currentUser()`, jql.Identity{
		Email:     "me@hidden.example",
		AccountID: "acc-me",
	})
	if len(unsupported) != 0 {
		t.Fatalf("unsupported %v", unsupported)
	}
	if got := f.AssigneeEmail; len(got) != 1 || got[0] != "acc-me" {
		t.Fatalf("compiled assignee %+v (want acc-me, not the email)", got)
	}
}

func TestCompileFilterKnowsReportersByName(t *testing.T) {
	f, unsupported := compiled(t, filterDB(t), `reporter = Rep`, jql.Identity{})
	if len(unsupported) != 0 || len(f.ReporterEmail) != 1 || f.ReporterEmail[0] != "acc-rp" {
		t.Fatalf("reporter %v, unsupported %v", f.ReporterEmail, unsupported)
	}
}

// An imported filter over a project that is not here says so, as --jql does.
func TestCompileFilterNamesAnUnknownProject(t *testing.T) {
	_, unsupported := compiled(t, filterDB(t), `project = ZZZ`, jql.Identity{})
	if !strings.Contains(strings.Join(unsupported, " "), "ZZZ") {
		t.Fatalf("unsupported %v, want the project named", unsupported)
	}
}
