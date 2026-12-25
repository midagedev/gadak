package server

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/store"
	"github.com/midagedev/gadak/internal/storetest"
)

func linearIssue(id, key, assignee, at string) store.IssueRecord {
	return store.IssueRecord{
		Item: store.Item{ID: "linear:" + id, SourceID: "linear", ExternalID: id, Key: key,
			Title: key, CreatedAt: at, UpdatedAt: at},
		Issue: store.Issue{ProjectKey: "ENG", Status: "Todo", StatusID: "s1", StatusCategory: "new",
			Assignee: assignee, AssigneeID: assignee, AssigneeEmail: assignee + "@example.com"},
	}
}

func healthOf(h syncHealth) map[string]string {
	out := map[string]string{}
	for _, src := range h.Sources {
		out[src.Key] = src.Status
	}
	return out
}

// GDK-2235: health and the version clients compare read the Jira
// row only, so a Linear workspace was "not synced yet" for ever and answered
// 304 to a changed list.
func TestLinearIsAnIssueSourceOfItsOwn(t *testing.T) {
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		cfg  *config.Config
		jira bool
		want map[string]string
	}{
		{"Linear only", &config.Config{Linear: &config.LinearConfig{APIKey: "k"}}, false,
			map[string]string{"linear": "healthy"}},
		{"Jira and Linear", &config.Config{Site: "https://x.example.com", Email: "a@example.com", Token: "t",
			Linear: &config.LinearConfig{APIKey: "k"}}, true,
			map[string]string{"jira": "healthy", "linear": "healthy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := storetest.Open(filepath.Join(t.TempDir(), "mirror.db"))
			must(err)
			defer db.Close()
			defer shutdownLive(t, db)
			for _, id := range []string{"jira", "linear"} {
				if id == "jira" && !tc.jira {
					continue
				}
				must(db.UpsertSource(ctx, store.Source{ID: id, Kind: id, BaseURL: "https://" + id + ".example.com"}))
				must(db.RecordSync(ctx, id, store.SyncResult{Watermark: "2026-08-01T00:00:00.000Z", FullSync: true}))
			}
			add := func(id, key, who string) {
				t.Helper()
				_, err := db.UpsertIssues(ctx, store.Batch{NoHistory: true,
					Records: []store.IssueRecord{linearIssue(id, key, who, "2026-08-0"+id+"T00:00:00.000Z")}})
				must(err)
			}
			add("1", "ENG-1", "ada")
			h := New(db, tc.cfg)

			first := get(t, h, apiBase+"bootstrap/", nil)
			b := decode[bootstrapResponse](t, first)
			if got := healthOf(b.SyncHealth); len(got) != len(tc.want) || got["jira"] != tc.want["jira"] || got["linear"] != "healthy" {
				t.Errorf("sources = %v, want %v", got, tc.want)
			}
			if b.SyncHealth.Overall != "healthy" {
				t.Errorf("overall = %s", b.SyncHealth.Overall)
			}

			tag := map[string]string{"If-None-Match": first.Header().Get("ETag")}
			if rec := get(t, h, apiBase+"bootstrap/", tag); rec.Code != http.StatusNotModified {
				t.Errorf("nothing changed: %d, want 304", rec.Code)
			}
			must(db.UpsertSource(ctx, store.Source{ID: "confluence", Kind: "confluence"}))
			_, err = db.UpsertPages(ctx, []store.PageRecord{{Item: store.Item{ID: "confluence:p1", SourceID: "confluence",
				Kind: "page", ExternalID: "p1", Key: "p1"}, Page: store.Page{SpaceKey: "ENG", Version: 1}}})
			must(err)
			if rec := get(t, h, apiBase+"bootstrap/", tag); rec.Code != http.StatusNotModified {
				t.Errorf("a wiki page changed: %d, want 304", rec.Code)
			}
			add("2", "ENG-2", "bob")
			next := get(t, h, apiBase+"bootstrap/", tag)
			if next.Code != http.StatusOK {
				t.Fatalf("the list grew: %d, want 200", next.Code)
			}
			if b := decode[bootstrapResponse](t, next); len(b.Members) != 2 {
				t.Errorf("%d people, want 2: bob is new", len(b.Members))
			}

			must(db.RecordSync(ctx, "linear", store.SyncResult{Err: errors.New("key rejected")}))
			d := decode[deltaResponse](t, get(t, h, apiBase+"delta/?since=2026-08-01T00:00:00.000Z", nil))
			if d.SyncHealth.Overall != "failed" || healthOf(d.SyncHealth)["linear"] != "failed" {
				t.Errorf("a failed Linear sync reads %s %v", d.SyncHealth.Overall, healthOf(d.SyncHealth))
			}
		})
	}
}

// A workspace that names no origin and holds no rows still says which source
// it is waiting for.
func TestEmptyWorkspaceHasAnIssueSource(t *testing.T) {
	db, err := storetest.Open(filepath.Join(t.TempDir(), "mirror.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer shutdownLive(t, db)
	b := decode[bootstrapResponse](t, get(t, New(db, &config.Config{}), apiBase+"bootstrap/", nil))
	if got := healthOf(b.SyncHealth); len(got) != 1 || got["jira"] == "" || got["jira"] == "healthy" {
		t.Errorf("sources = %v, want jira alone, not healthy", got)
	}
}

// GDK-2235: a replaced origin must not bring an old version back: a client would be told
// that its list of the retired origin is current.
func TestVersionDoesNotRepeatAfterTheOriginIsReplaced(t *testing.T) {
	db, cfg := fixture(t)
	h := New(db, cfg)
	tag := get(t, h, apiBase+"bootstrap/", nil).Header().Get("ETag")
	if _, err := db.ResetForNewOrigin(context.Background(), []string{"jira"}); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{tag: true}
	for i := range 5 {
		next := get(t, h, apiBase+"bootstrap/", nil).Header().Get("ETag")
		if seen[next] {
			t.Fatalf("version %s was used before the origin was replaced", next)
		}
		seen[next] = true
		if err := db.UpsertSource(context.Background(), store.Source{ID: "jira", Kind: "jira", BaseURL: "https://y.example.com"}); err != nil {
			t.Fatal(err)
		}
		rec := linearIssue(string(rune('1'+i)), "NEW-"+string(rune('1'+i)), "ada", "2026-08-01T00:00:00.000Z")
		rec.Item.ID, rec.Item.SourceID = "jira:"+rec.Item.ExternalID, "jira"
		if _, err := db.UpsertIssues(context.Background(), store.Batch{NoHistory: true, Records: []store.IssueRecord{rec}}); err != nil {
			t.Fatal(err)
		}
	}
}
