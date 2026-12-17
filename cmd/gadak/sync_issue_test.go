package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/origin"
)

// Both refusals return before any origin call, so the test needs no site.
func TestSyncIssueRefusesWithoutSite(t *testing.T) {
	meHome(t)
	_, err := capture(t, func() error { return cmdSync([]string{"--issue", "PROJ-123"}) })
	if !errors.Is(err, config.ErrNotConfigured) {
		t.Fatalf("sync --issue on an unconfigured workspace = %v, want ErrNotConfigured", err)
	}
}

func TestSyncIssueRefusesPassFlags(t *testing.T) {
	meHome(t)
	for _, extra := range [][]string{{"--full"}, {"--watch"}, {"--if-stale", "1m"}, {"--source", "jira"}} {
		args := append([]string{"--issue", "PROJ-123"}, extra...)
		_, err := capture(t, func() error { return cmdSync(args) })
		if err == nil || !strings.Contains(err.Error(), "--issue cannot be combined") {
			t.Errorf("sync %v = %v, want the --issue combination refusal", args, err)
		}
	}
}

func TestSyncIssueRefusesEmptyKey(t *testing.T) {
	meHome(t)
	_, err := capture(t, func() error { return cmdSync([]string{"--issue", ""}) })
	if err == nil || !strings.Contains(err.Error(), "--issue needs a key") {
		t.Fatalf("sync --issue with an empty key = %v, want a refusal, not a whole pass", err)
	}
}

// The case the flag exists for: a project the workspace does not mirror. The
// key is unreadable before and readable after, and no other issue is fetched.
func TestSyncIssueImportsFromOutsideTheScope(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.created["SLC-7"] = createdIssue{key: "SLC-7", id: "2007", project: "SLC", summary: "outside the scope", typeID: "10004", typeName: "Bug"}

	if _, err := capture(t, func() error { return cmdIssue([]string{"SLC-7"}) }); err == nil {
		t.Fatal("SLC-7 must not be in the mirror yet")
	}
	out, err := capture(t, func() error { return cmdSync([]string{"--issue", "slc-7"}) })
	if err != nil {
		t.Fatalf("sync --issue: %v", err)
	}
	if strings.TrimSpace(out) != "synced SLC-7" {
		t.Errorf("stdout = %q", out)
	}
	got, err := capture(t, func() error { return cmdSQL([]string{"--no-header", "select summary from issues where key = 'SLC-7'"}) })
	if err != nil || strings.TrimSpace(got) != "outside the scope" {
		t.Fatalf("after the import: %q, %v", got, err)
	}
}

// A Linear-only workspace has the same verb: the key names no source there
// either, and the workspace has one answer for it.
func TestSyncIssueImportsFromLinear(t *testing.T) {
	linearOnlyHome(t)
	var page struct {
		Data struct {
			Issues struct {
				Nodes []json.RawMessage `json:"nodes"`
			} `json:"issues"`
		} `json:"data"`
	}
	if err := json.Unmarshal(linearCLITestdata(t, "issues_page1.json"), &page); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(string(raw), "query Issue(") {
			_, _ = w.Write([]byte(`{"data":{}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"issue":` + string(page.Data.Issues.Nodes[0]) + `}}`))
	}))
	t.Cleanup(srv.Close)
	origin.LinearEndpoint = srv.URL
	t.Cleanup(func() { origin.LinearEndpoint = "" })

	if _, err := capture(t, func() error { return cmdSync([]string{"--issue", "FIX-1"}) }); err != nil {
		t.Fatalf("sync --issue on Linear: %v", err)
	}
	got, err := capture(t, func() error { return cmdSQL([]string{"--no-header", "select summary from issues where key = 'FIX-1'"}) })
	if err != nil || strings.TrimSpace(got) != "Fixture issue 1" {
		t.Fatalf("after the import: %q, %v", got, err)
	}
	base, err := capture(t, func() error {
		return cmdSQL([]string{"--no-header", "select base_url from sources where id = 'linear'"})
	})
	if err != nil || strings.TrimSpace(base) != "https://linear.app" {
		t.Fatalf("sources.base_url after the import: %q, %v", base, err)
	}
}

// Named by the caller and not there: an exit 0 with no output would read as a
// pass that found no changes (GDK-2045).
func TestSyncSourceRefusesJiraWithoutASite(t *testing.T) {
	meHome(t)
	cfg := &config.Config{Linear: &config.LinearConfig{APIKey: "not-a-key"}, Confluence: &config.ConfluenceConfig{}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"jira", "confluence"} {
		out, err := capture(t, func() error { return cmdSync([]string{"--source", source}) })
		if err == nil || !strings.Contains(err.Error(), "no Jira site") {
			t.Errorf("sync --source %s on a Linear-only workspace = %v (stdout %q), want a refusal", source, err, out)
		}
	}
}
