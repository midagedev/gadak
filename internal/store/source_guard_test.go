package store

import (
	"context"
	"errors"
	"testing"
)

// What a source's writes may touch, and what a failed or partial answer may
// not. Every rule here could be broken without a red test before.

func openTwoSources(t *testing.T) *DB {
	t.Helper()
	db := openWithSource(t)
	if err := db.UpsertSource(context.Background(), Source{ID: "linear", Kind: "linear"}); err != nil {
		t.Fatal(err)
	}
	return db
}

func ofSource(r IssueRecord, source string) IssueRecord {
	r.Item.ID, r.Item.SourceID = source+":"+r.Item.ExternalID, source
	return r
}

func mustUpsert(t *testing.T, db *DB, recs ...IssueRecord) {
	t.Helper()
	for _, r := range recs { // one source per batch
		if _, err := db.UpsertIssues(context.Background(), Batch{Records: []IssueRecord{r}}); err != nil {
			t.Fatal(err)
		}
	}
}

func count(t *testing.T, db *DB, query string, args ...any) (n int) {
	t.Helper()
	if err := db.sql.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestFailedSyncKeepsTheMarkersOfTheLastGoodOne(t *testing.T) {
	db := openWithSource(t)
	ctx := context.Background()
	if err := db.RecordSync(ctx, "jira", SyncResult{FullSync: true, Locale: "ko", Scope: "NMB"}); err != nil {
		t.Fatal(err)
	}
	const then = "2026-01-01T00:00:00.000Z"
	if _, err := db.sql.Exec(`UPDATE sources SET synced_at = ?`, then); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordSync(ctx, "jira", SyncResult{Err: errors.New("503")}); err != nil {
		t.Fatal(err)
	}
	st, err := db.SyncState(ctx, "jira")
	if err != nil {
		t.Fatal(err)
	}
	if st.SyncedAt == nil || *st.SyncedAt != then {
		t.Errorf("synced_at = %v after a failed run, want the last good one", st.SyncedAt)
	}
	// Without either the next pass takes the scope or language as changed and
	// reads everything again.
	if st.Locale != "ko" || st.ScopeHash != "NMB" {
		t.Errorf("locale %q, scope %q after a failed run, want ko and NMB", st.Locale, st.ScopeHash)
	}
}

func TestPruneWithoutASpaceListDeletesNothing(t *testing.T) {
	db := openTemp(t)
	seedTwoSpacePages(t, db)
	for _, keep := range [][]string{nil, {""}} {
		if n, err := db.PruneConfluenceSpaces(context.Background(), "confluence", keep); err != nil || n != 0 {
			t.Fatalf("keep %q: pruned %d pages (%v), want none", keep, n, err)
		}
	}
	if got := count(t, db, `SELECT COUNT(*) FROM pages`); got != 2 {
		t.Errorf("%d pages left, want 2", got)
	}
}

func TestLinkRemovalStaysInItsSource(t *testing.T) {
	db := openTwoSources(t)
	a, b := epicIssue("1", "NMB-1", "a", "", 0), epicIssue("2", "NMB-2", "b", "", 0)
	a.Links = []Link{{Type: "Blocks", Direction: "outward", TargetKey: "NMB-2"}}
	b.Links = []Link{{Type: "Blocks", Direction: "inward", TargetKey: "NMB-1"}}
	mustUpsert(t, db, a, b, ofSource(b, "linear"))
	inward := `SELECT COUNT(*) FROM links WHERE direction = 'inward' AND item_id = ?`

	// A cut-short list proves nothing about the far end.
	a.Links, a.LinksPartial, a.Item.UpdatedAt = nil, true, "2026-08-01T00:00:00.000Z"
	mustUpsert(t, db, a)
	if count(t, db, inward, "jira:2") != 1 {
		t.Error("a partial answer deleted the far end of a link it did not list")
	}

	a.Links, a.LinksPartial = []Link{{Type: "Blocks", Direction: "outward", TargetKey: "NMB-2"}}, false
	a.Item.UpdatedAt = "2026-08-02T00:00:00.000Z"
	mustUpsert(t, db, a)
	a.Links, a.Item.UpdatedAt = nil, "2026-08-03T00:00:00.000Z"
	mustUpsert(t, db, a)
	if count(t, db, inward, "jira:2") != 0 {
		t.Error("the far end of a removed link is still there")
	}
	if count(t, db, inward, "linear:2") != 1 {
		t.Error("a Jira link's removal deleted a Linear issue's row")
	}
}

// Two trackers can use one key. A Linear child makes no epic of the Jira issue
// that happens to have its parent's key.
func TestEpicsAreRaisedByTheirOwnSource(t *testing.T) {
	db := openTwoSources(t)
	mustUpsert(t, db, epicIssue("1", "NMB-1", "a story", "", 0), ofSource(epicIssue("2", "NMB-2", "a child", "NMB-1", 0), "linear"))
	level := `SELECT hierarchy_level FROM issues_raw WHERE item_id = 'jira:1'`
	if _, err := db.UpsertIssues(context.Background(), Batch{
		Records: []IssueRecord{epicIssue("3", "NMB-3", "b", "", 0)}, EpicsFromChildren: true}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkEpicParents(context.Background(), "jira"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, level); n != 0 {
		t.Errorf("level %d after a full pass, want 0", n)
	}
	mustUpsert(t, db, epicIssue("4", "NMB-4", "its own child", "NMB-1", 0))
	if err := db.MarkEpicParents(context.Background(), "jira"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, level); n != 1 {
		t.Errorf("premise: level %d with a child of its own, want 1", n)
	}
}

func TestSprintListingStaysInItsSource(t *testing.T) {
	db := openTwoSources(t)
	mustUpsert(t, db, sprintIssue("1", "NMB-1", 7, "Sprint 7", "active"),
		ofSource(sprintIssue("2", "LIN-1", 7, "Cycle 7", "active"), "linear"))
	if err := db.ReplaceAgile(context.Background(), "jira", nil, []SprintRow{{ID: 7, Name: "Sprint 7", State: "closed"}}); err != nil {
		t.Fatal(err)
	}
	q := `SELECT COUNT(*) FROM issues_raw WHERE key = ? AND sprint_name = ? AND sprint_state = ?`
	if count(t, db, q, "NMB-1", "Sprint 7", "closed") != 1 {
		t.Error("premise: the Jira issue did not follow its sprint")
	}
	if count(t, db, q, "LIN-1", "Cycle 7", "active") != 1 {
		t.Error("a Jira sprint rewrote a Linear issue that holds the same sprint number")
	}
	// A sprint listed without its name does not take the name from its issues.
	if err := db.ReplaceAgile(context.Background(), "jira", nil, []SprintRow{{ID: 7, State: "active"}}); err != nil {
		t.Fatal(err)
	}
	if count(t, db, q, "NMB-1", "Sprint 7", "active") != 1 {
		t.Error("an unnamed sprint wiped the name on its issue")
	}
}

func TestPageChangesWithoutANewVersionAreWritten(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	if err := db.UpsertSource(ctx, Source{ID: "confluence", Kind: "confluence"}); err != nil {
		t.Fatal(err)
	}
	rec := PageRecord{
		Item: Item{ID: "confluence:p1", SourceID: "confluence", Kind: "page", ExternalID: "p1", Key: "p1", Title: "Doc", CreatedAt: ago(3), UpdatedAt: ago(1)},
		Page: Page{SpaceKey: "ENG", Version: 2, Status: "current", ParentID: "p0", Labels: []string{"ops"}},
	}
	upsert := func(what string, want int) {
		t.Helper()
		if n, err := db.UpsertPages(ctx, []PageRecord{rec}); err != nil || n != want {
			t.Errorf("%s: %d pages written (%v), want %d", what, n, err, want)
		}
	}
	upsert("new", 1)
	upsert("same again", 0)
	rec.Page.ParentID = "p9"
	upsert("moved", 1)
	rec.Page.Labels = []string{"ops", "runbook"}
	upsert("relabelled", 1)
	rec.Comments = []Comment{{ID: "confluence:c1", ExternalID: "c1", BodyText: "yes", CreatedAt: ago(1), UpdatedAt: ago(1)}}
	upsert("commented", 1)
	rec.Comments[0].BodyText = "no"
	upsert("comment edited", 1)
	upsert("same comment again", 0)
}

func TestTombstonesEnd(t *testing.T) {
	db := openTemp(t)
	seedTwoSpacePages(t, db)
	ctx := context.Background()
	if _, err := db.sql.Exec(`INSERT INTO deleted_items (source_id, key, deleted_at) VALUES
		('confluence', 'old', datetime('now', '-91 days')), ('confluence', 'recent', datetime('now', '-89 days'))`); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := db.sql.QueryRow(`SELECT key FROM items WHERE id = 'confluence:b1'`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if n, err := db.DeleteItems(ctx, "confluence", []string{key}); err != nil || n != 1 {
		t.Fatalf("deleted %d (%v), want 1", n, err)
	}
	dead := func(k string) int { return count(t, db, `SELECT COUNT(*) FROM deleted_items WHERE key = ?`, k) }
	if dead("old") != 0 || dead("recent") != 1 || dead(key) != 1 {
		t.Errorf("tombstones: old %d, recent %d, new %d; want 0, 1, 1", dead("old"), dead("recent"), dead(key))
	}
	if _, err := db.UpsertPages(ctx, []PageRecord{{
		Item: Item{ID: "confluence:b1", SourceID: "confluence", Kind: "page", ExternalID: "b1", Key: key, Title: "Back", CreatedAt: ago(3), UpdatedAt: ago(1)},
		Page: Page{SpaceKey: "BBB", Version: 2, Status: "current"},
	}}); err != nil {
		t.Fatal(err)
	}
	if dead(key) != 0 {
		t.Error("a page that came back is still listed as deleted")
	}
}
