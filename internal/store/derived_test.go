package store

import (
	"context"
	"testing"
	"time"
)

// Columns gadak derives itself move without an origin stamp, so a client can
// learn of them only through items.synced_at and the source's version. These
// tests hold both directions: a real change reaches the delta, an idle pass
// leaves both alone.

func openWithSource(t *testing.T) *DB {
	t.Helper()
	db := openTemp(t)
	if err := db.UpsertSource(context.Background(), Source{ID: "jira", Kind: "jira"}); err != nil {
		t.Fatal(err)
	}
	return db
}

func versionOf(t *testing.T, db *DB) int64 {
	t.Helper()
	st, err := db.SyncState(context.Background(), "jira")
	if err != nil {
		t.Fatal(err)
	}
	return st.Version
}

// moved runs write twice: the first must advance the version and put exactly
// want into the delta, the second must do neither.
func moved(t *testing.T, db *DB, write func() error, want ...string) {
	t.Helper()
	for _, idle := range []bool{false, true} {
		time.Sleep(3 * time.Millisecond) // stamps are milliseconds
		since, before := Now(), versionOf(t, db)
		if err := write(); err != nil {
			t.Fatal(err)
		}
		rows, err := db.IssueLitesSince(context.Background(), since)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, r := range rows {
			got[r.IssueKey] = true
		}
		if idle {
			if len(got) != 0 || versionOf(t, db) != before {
				t.Errorf("idle pass: delta %v, version %d -> %d; want neither to move", got, before, versionOf(t, db))
			}
			continue
		}
		if versionOf(t, db) == before {
			t.Errorf("version stayed at %d although rows changed", before)
		}
		for _, k := range want {
			if !got[k] {
				t.Errorf("delta %v does not carry %s", got, k)
			}
		}
		if len(got) != len(want) {
			t.Errorf("delta %v, want exactly %v", got, want)
		}
	}
}

func sprintIssue(id, key string, sprint int64, name, state string) IssueRecord {
	r := epicIssue(id, key, key, "", 0)
	r.Issue.SprintID, r.Issue.SprintName, r.Issue.SprintState = &sprint, name, state
	return r
}

func TestClosedAndRenamedSprintReachesTheDelta(t *testing.T) {
	db := openWithSource(t)
	ctx := context.Background()
	if _, err := db.UpsertIssues(ctx, Batch{Records: []IssueRecord{
		sprintIssue("1", "NMB-1", 7, "Sprint 7", "active"),
		sprintIssue("2", "NMB-2", 8, "Sprint 8", "future"),
	}}); err != nil {
		t.Fatal(err)
	}
	boards := []BoardRow{{ID: 1, Name: "Board", Type: "scrum", ProjectKey: "NMB"}}
	s8 := SprintRow{ID: 8, BoardID: 1, Name: "Sprint 8", State: "future"}
	replace := func(s7 SprintRow) func() error {
		return func() error { return db.ReplaceAgile(ctx, "jira", boards, []SprintRow{s7, s8}) }
	}
	// Only the listing is new here, and that alone moves the version.
	moved(t, db, replace(SprintRow{ID: 7, BoardID: 1, Name: "Sprint 7", State: "active"}))
	moved(t, db, replace(SprintRow{ID: 7, BoardID: 1, Name: "Login week", State: "closed"}), "NMB-1")
	var name, state string
	if err := db.sql.QueryRow(`SELECT sprint_name, sprint_state FROM issues_raw WHERE key = 'NMB-1'`).Scan(&name, &state); err != nil {
		t.Fatal(err)
	}
	if name != "Login week" || state != "closed" {
		t.Errorf("issue says %q/%q, the sprint says Login week/closed", name, state)
	}
}

func TestRenamedVersionReachesItsIssues(t *testing.T) {
	db := openWithSource(t)
	ctx := context.Background()
	// The names carry what encoding/json escapes and SQLite does not.
	r := epicIssue("1", "NMB-1", "a", "", 0)
	r.Issue.FixVersions, r.Issue.FixVersionIDs = []string{"R&D <1>", "2.0"}, []string{"10", "20"}
	r.Issue.AffectsVersions = []string{"2.0", "R&D <1>"}
	other := epicIssue("2", "NMB-2", "b", "", 0)
	other.Issue.FixVersions, other.Issue.FixVersionIDs = []string{"R&D <1>"}, []string{"10"}
	// One id for two names: which name it is of cannot be told.
	unpaired := epicIssue("3", "NMB-3", "c", "", 0)
	unpaired.Issue.FixVersions, unpaired.Issue.FixVersionIDs = []string{"1.0", "2.0"}, []string{"20"}
	if _, err := db.UpsertIssues(ctx, Batch{Records: []IssueRecord{r, other, unpaired}}); err != nil {
		t.Fatal(err)
	}
	catalog := func(second string) func() error {
		return func() error {
			return db.ReplaceProjectVersions(ctx, "NMB", []VersionRow{{ID: "10", Name: "R&D <1>"}, {ID: "20", Name: second}})
		}
	}
	if err := catalog("2.0")(); err != nil {
		t.Fatal(err)
	}
	moved(t, db, catalog("2.0 GA"), "NMB-1")
	var affects string
	if err := db.sql.QueryRow(`SELECT affects_versions FROM issues_raw WHERE key = 'NMB-1'`).Scan(&affects); err != nil {
		t.Fatal(err)
	}
	if affects != `["2.0 GA","R&D <1>"]` {
		t.Errorf("affects versions = %s, want the new name in place of the old", affects)
	}
	rows, err := db.IssueLitesByKeys(ctx, []string{"NMB-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := rows[0].FixVersions; len(got) != 2 || got[0] != "R&D <1>" || got[1] != "2.0 GA" {
		t.Errorf("fix versions = %q, want the renamed second name in place", got)
	}
	if rows, err = db.IssueLitesByKeys(ctx, []string{"NMB-3"}); err != nil {
		t.Fatal(err)
	}
	if got := rows[0].FixVersions; len(got) != 2 || got[0] != "1.0" || got[1] != "2.0" {
		t.Errorf("fix versions = %q, want both names as they came", got)
	}
}

// Both recomputes used to rewrite the whole table without telling anyone.
func TestSweepsTellTheDeltaWhatTheyMoved(t *testing.T) {
	db := openWithSource(t)
	ctx := context.Background()
	blocked := epicIssue("3", "NMB-3", "blocked", "NMB-1", 0)
	blocked.Links = []Link{{Type: "Blocks", Direction: "inward", TargetKey: "NMB-2"}}
	if _, err := db.UpsertIssues(ctx, Batch{Records: []IssueRecord{
		epicIssue("1", "NMB-1", "epic", "", 1), epicIssue("2", "NMB-2", "blocker", "", 0), blocked,
	}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		column string
		sweep  func(context.Context) error
	}{{"epic_key", db.RecomputeEpicKeys}, {"open_blockers", db.RecomputeOpenBlockers}} {
		if _, err := db.sql.Exec(`UPDATE issues_raw SET ` + c.column + ` = 9 WHERE key = 'NMB-3'`); err != nil {
			t.Fatal(err)
		}
		moved(t, db, func() error { return c.sweep(ctx) }, "NMB-3")
	}
}

// An issue moved to another project keeps its id and changes its key. Every
// row that named it by the old key has to follow, or the blocked issue reads
// as free and the children lose their parent.
func TestMovedIssueKeepsItsLinksAndChildren(t *testing.T) {
	db := openWithSource(t)
	ctx := context.Background()
	epic := epicIssue("1", "NMB-1", "epic", "", 1)
	epic.Links = []Link{{Type: "Blocks", Direction: "outward", TargetKey: "NMB-3"}}
	blocked := epicIssue("3", "NMB-3", "blocked", "", 0)
	blocked.Links = []Link{{Type: "Blocks", Direction: "inward", TargetKey: "NMB-1"}}
	if _, err := db.UpsertIssues(ctx, Batch{Records: []IssueRecord{
		epic, epicIssue("2", "NMB-2", "child", "NMB-1", 0), blocked,
	}}); err != nil {
		t.Fatal(err)
	}
	epic.Item.Key, epic.Item.UpdatedAt, epic.Issue.ProjectKey = "OPS-9", ago(0), "OPS"
	since := Now()
	moved(t, db, func() error {
		_, err := db.UpsertIssues(ctx, Batch{Records: []IssueRecord{epic}})
		return err
	}, "OPS-9", "NMB-2", "NMB-3")

	// A parent that is no epic: only parent_key names it.
	story := epicIssue("5", "NMB-5", "story", "", 0)
	if _, err := db.UpsertIssues(ctx, Batch{Records: []IssueRecord{story, epicIssue("6", "NMB-6", "subtask", "NMB-5", -1)}}); err != nil {
		t.Fatal(err)
	}
	story.Item.Key, story.Item.UpdatedAt = "NMB-50", ago(0)
	moved(t, db, func() error {
		_, err := db.UpsertIssues(ctx, Batch{Records: []IssueRecord{story}})
		return err
	}, "NMB-50", "NMB-6")

	var parent, epicKey, target string
	if err := db.sql.QueryRow(`SELECT parent_key, epic_key FROM issues_raw WHERE key = 'NMB-2'`).Scan(&parent, &epicKey); err != nil {
		t.Fatal(err)
	}
	if err := db.sql.QueryRow(`SELECT l.target_key FROM links l JOIN issues_raw i ON i.item_id = l.item_id WHERE i.key = 'NMB-3'`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if parent != "OPS-9" || epicKey != "OPS-9" || target != "OPS-9" {
		t.Errorf("parent %s, epic %s, link target %s; all must follow the key to OPS-9", parent, epicKey, target)
	}
	if n := openBlockersOf(t, db, "NMB-3"); n != 1 {
		t.Errorf("open_blockers = %d, want 1: the blocker moved, it did not finish", n)
	}
	gone, err := db.DeletedKeysSince(ctx, since, TombstoneIssues)
	if err != nil {
		t.Fatal(err)
	}
	if len(gone) != 2 || gone[0] != "NMB-1" || gone[1] != "NMB-5" {
		t.Errorf("deleted keys = %v, want the old keys so a client drops those rows", gone)
	}
}
