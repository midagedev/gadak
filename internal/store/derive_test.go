package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

// Status ids are the same on both sites; only the display names differ. Every
// case below is run twice, once per naming, and the results must be identical.
var (
	englishNames = map[string]string{"1": "To Do", "3": "In Progress", "5": "Done", "9": "Awaiting Release"}
	koreanNames  = map[string]string{"1": "해야 할 일", "3": "진행 중", "5": "완료", "9": "릴리즈 대기"}
	// The category map a connector builds from the site's status list.
	categories = map[string]string{"1": "new", "3": "inprogress", "5": "done"} // "9" deliberately absent
)

func statusChange(at, fromID, toID string, names map[string]string) ChangeEntry {
	return ChangeEntry{
		At: at, Field: "status",
		FromValue: names[fromID], FromID: fromID,
		ToValue: names[toID], ToID: toID,
	}
}

func TestDerive(t *testing.T) {
	cases := []struct {
		name            string
		changelog       func(names map[string]string) []ChangeEntry
		currentCategory string
		want            Derived
	}{
		{
			name:            "no transitions",
			changelog:       func(map[string]string) []ChangeEntry { return nil },
			currentCategory: "new",
			want:            Derived{},
		},
		{
			name: "resolved once",
			changelog: func(n map[string]string) []ChangeEntry {
				return []ChangeEntry{
					statusChange("2026-07-01T00:00:00Z", "1", "3", n),
					statusChange("2026-07-05T00:00:00Z", "3", "5", n),
				}
			},
			currentCategory: "done",
			want: Derived{
				StatusChangedAt: str("2026-07-05T00:00:00Z"),
				ResolvedAt:      str("2026-07-05T00:00:00Z"),
			},
		},
		{
			name: "done to todo is a reopen",
			changelog: func(n map[string]string) []ChangeEntry {
				return []ChangeEntry{
					statusChange("2026-07-05T00:00:00Z", "3", "5", n),
					statusChange("2026-07-09T00:00:00Z", "5", "1", n),
				}
			},
			currentCategory: "new",
			want: Derived{
				StatusChangedAt: str("2026-07-09T00:00:00Z"),
				ReopenCount:     1,
				ReopenedAt:      str("2026-07-09T00:00:00Z"),
				// resolved_at is cleared: the issue is not done any more.
			},
		},
		{
			name: "multiple reopens keep the newest",
			changelog: func(n map[string]string) []ChangeEntry {
				return []ChangeEntry{
					statusChange("2026-07-01T00:00:00Z", "1", "5", n),
					statusChange("2026-07-02T00:00:00Z", "5", "3", n),
					statusChange("2026-07-03T00:00:00Z", "3", "5", n),
					statusChange("2026-07-04T00:00:00Z", "5", "1", n),
					statusChange("2026-07-05T00:00:00Z", "1", "5", n),
				}
			},
			currentCategory: "done",
			want: Derived{
				StatusChangedAt: str("2026-07-05T00:00:00Z"),
				ResolvedAt:      str("2026-07-05T00:00:00Z"),
				ReopenCount:     2,
				ReopenedAt:      str("2026-07-04T00:00:00Z"),
			},
		},
		{
			name: "entries out of order are sorted by time",
			changelog: func(n map[string]string) []ChangeEntry {
				return []ChangeEntry{
					statusChange("2026-07-09T00:00:00Z", "5", "3", n),
					statusChange("2026-07-05T00:00:00Z", "3", "5", n),
				}
			},
			currentCategory: "inprogress",
			want: Derived{
				StatusChangedAt: str("2026-07-09T00:00:00Z"),
				ReopenCount:     1,
				ReopenedAt:      str("2026-07-09T00:00:00Z"),
			},
		},
		{
			name: "an unmapped status counts as not done",
			changelog: func(n map[string]string) []ChangeEntry {
				return []ChangeEntry{
					statusChange("2026-07-05T00:00:00Z", "3", "9", n),
					statusChange("2026-07-06T00:00:00Z", "9", "5", n),
					statusChange("2026-07-07T00:00:00Z", "5", "9", n),
				}
			},
			currentCategory: "inprogress",
			want: Derived{
				StatusChangedAt: str("2026-07-07T00:00:00Z"),
				ReopenCount:     1, // only 5 -> 9; nothing into or out of 9 counts otherwise
				ReopenedAt:      str("2026-07-07T00:00:00Z"),
			},
		},
		{
			name: "assignee change is tracked separately",
			changelog: func(n map[string]string) []ChangeEntry {
				return []ChangeEntry{
					{At: "2026-07-01T00:00:00Z", Field: "assignee", ToValue: "Ada"},
					statusChange("2026-07-02T00:00:00Z", "1", "3", n),
					{At: "2026-07-03T00:00:00Z", Field: "assignee", FromValue: "Ada", ToValue: "Grace"},
					{At: "2026-07-04T00:00:00Z", Field: "priority", FromValue: "Low", ToValue: "High"},
				}
			},
			currentCategory: "inprogress",
			want: Derived{
				StatusChangedAt:   str("2026-07-02T00:00:00Z"),
				AssigneeChangedAt: str("2026-07-03T00:00:00Z"),
			},
		},
	}

	for _, c := range cases {
		for _, site := range []struct {
			label string
			names map[string]string
		}{{"english", englishNames}, {"korean", koreanNames}} {
			t.Run(c.name+"/"+site.label, func(t *testing.T) {
				got := Derive(DeriveInput{
					Changelog:       c.changelog(site.names),
					Categories:      categories,
					CurrentCategory: c.currentCategory,
				})
				assertDerived(t, got, c.want)
			})
		}
	}
}

func TestDeriveCountsAndPriorityRank(t *testing.T) {
	priorities := []string{"Highest", "High", "Medium", "Low", "Lowest"}
	for _, c := range []struct {
		priority string
		want     int
	}{
		{"Highest", 1},
		{"Medium", 3},
		{"Lowest", 5},
		{"", 0},
		{"Not On This Site", 0},
	} {
		got := Derive(DeriveInput{Priority: c.priority, Priorities: priorities,
			Comments: []Comment{{ID: "1"}, {ID: "2"}, {ID: "3"}, {ID: "4"}}})
		if got.PriorityRank != c.want {
			t.Errorf("priority %q rank = %d, want %d", c.priority, got.PriorityRank, c.want)
		}
		if got.CommentCount != 4 {
			t.Errorf("comment_count = %d, want 4", got.CommentCount)
		}
	}
}

func assertDerived(t *testing.T, got, want Derived) {
	t.Helper()
	eq := func(name string, g, w *string) {
		switch {
		case g == nil && w == nil:
		case g == nil || w == nil:
			t.Errorf("%s = %v, want %v", name, deref(g), deref(w))
		case *g != *w:
			t.Errorf("%s = %q, want %q", name, *g, *w)
		}
	}
	eq("status_changed_at", got.StatusChangedAt, want.StatusChangedAt)
	eq("resolved_at", got.ResolvedAt, want.ResolvedAt)
	eq("reopened_at", got.ReopenedAt, want.ReopenedAt)
	eq("assignee_changed_at", got.AssigneeChangedAt, want.AssigneeChangedAt)
	if got.ReopenCount != want.ReopenCount {
		t.Errorf("reopen_count = %d, want %d", got.ReopenCount, want.ReopenCount)
	}
}

func str(s string) *string { return &s }

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestDeriveReopenReason(t *testing.T) {
	reopen := []ChangeEntry{
		statusChange("2026-07-05T00:00:00Z", "1", "5", englishNames),
		statusChange("2026-07-10T00:00:00Z", "5", "3", englishNames),
	}
	comments := []Comment{
		{ID: "c1", BodyText: "before the reopen", CreatedAt: "2026-07-06T00:00:00Z"},
		{ID: "c2", BodyText: "this is why it came back", CreatedAt: "2026-07-10T01:00:00Z"},
		{ID: "c3", BodyText: "a later comment", CreatedAt: "2026-07-11T00:00:00Z"},
	}
	got := Derive(DeriveInput{Changelog: reopen, Categories: categories,
		CurrentCategory: "inprogress", Comments: comments})
	if got.ReopenReason != "this is why it came back" {
		t.Fatalf("reopen_reason = %q", got.ReopenReason)
	}

	// No comment after the reopen -> empty, never a pre-reopen comment.
	got = Derive(DeriveInput{Changelog: reopen, Categories: categories,
		CurrentCategory: "inprogress", Comments: comments[:1]})
	if got.ReopenReason != "" {
		t.Fatalf("reopen_reason without post-reopen comment = %q", got.ReopenReason)
	}

	// Never reopened -> empty even with comments.
	got = Derive(DeriveInput{Categories: categories, CurrentCategory: "new", Comments: comments})
	if got.ReopenReason != "" {
		t.Fatalf("reopen_reason without reopen = %q", got.ReopenReason)
	}
}

func TestDeriveReopenReasonTruncatesOnRuneBoundary(t *testing.T) {
	long := ""
	for len(long) < 1100 {
		long += "가나다라마바사아자차" // 3 bytes per rune
	}
	got := Derive(DeriveInput{
		Changelog: []ChangeEntry{
			statusChange("2026-07-05T00:00:00Z", "1", "5", englishNames),
			statusChange("2026-07-10T00:00:00Z", "5", "3", englishNames),
		},
		Categories: categories, CurrentCategory: "inprogress",
		Comments: []Comment{{ID: "c", BodyText: long, CreatedAt: "2026-07-10T01:00:00Z"}},
	})
	if len(got.ReopenReason) == 0 || len(got.ReopenReason) > 1000 {
		t.Fatalf("truncated length = %d", len(got.ReopenReason))
	}
	for i, r := range got.ReopenReason {
		if r == '�' {
			t.Fatalf("invalid rune at byte %d — split mid-sequence", i)
		}
	}
}

// TestDeriveReopenCountsInProgressToNew pins the GDK-1499 rule extension: a
// workflow whose resolved states sit in the inprogress category sends work
// back with an inprogress→new move ('QA testing → Reopened' on the measured
// site), and that move is a reopen too — on the production mirror behind
// GDK-1499, 59% of real reopens were such rows and read reopen_count = 0
// under the done-only rule. Every case keys on categories only, the rule the
// file header states.
//
//	in progress → new         → reopen            (FAIL-first: was 0)
//	in progress → in progress → no reopen         (sideways is not back)
//	in progress → done        → no reopen         (forward)
//	new → …                   → no reopen         (nothing to reopen from)
//	in progress → unknown id  → no reopen         (unknown never invents)
//	done → unknown id         → reopen            (the unchanged axis, pinned)
func TestDeriveReopenCountsInProgressToNew(t *testing.T) {
	cats := map[string]string{"1": "new", "3": "inprogress", "4": "inprogress", "5": "done"} // "9" absent
	sc := func(at, from, to string) ChangeEntry {
		return ChangeEntry{At: at, Field: "status", FromID: from, ToID: to}
	}
	cases := []struct {
		name string
		log  []ChangeEntry
		want int
	}{
		{"in progress to new is a reopen", []ChangeEntry{
			sc("2026-07-01T00:00:00Z", "1", "3"),
			sc("2026-07-02T00:00:00Z", "3", "4"), // into QA testing (inprogress)
			sc("2026-07-03T00:00:00Z", "4", "1"), // QA testing → Reopened
		}, 1},
		{"in progress to in progress is not", []ChangeEntry{
			sc("2026-07-01T00:00:00Z", "3", "4"),
			sc("2026-07-02T00:00:00Z", "4", "3"),
		}, 0},
		{"in progress to done is not", []ChangeEntry{
			sc("2026-07-01T00:00:00Z", "4", "5"),
		}, 0},
		{"new is never a reopen source", []ChangeEntry{
			sc("2026-07-01T00:00:00Z", "1", "4"),
		}, 0},
		{"unknown target never invents a reopen", []ChangeEntry{
			sc("2026-07-01T00:00:00Z", "4", "9"),
		}, 0},
		{"done to unknown still is", []ChangeEntry{
			sc("2026-07-01T00:00:00Z", "5", "9"),
		}, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Derive(DeriveInput{Changelog: c.log, Categories: cats, CurrentCategory: "new"})
			if got.ReopenCount != c.want {
				t.Fatalf("reopen_count = %d, want %d", got.ReopenCount, c.want)
			}
			if c.want > 0 && got.ReopenedAt == nil {
				t.Fatalf("reopen_count = %d but reopened_at is nil", got.ReopenCount)
			}
		})
	}
}

// The clone displays the outward phrase ("clones <origin>"), so the origin
// sits behind the OUTWARD link. Inward ("is cloned by") marks the origin
// itself and must derive nothing (GDK-1214; inverted before it).
func TestDeriveClonedFrom(t *testing.T) {
	links := []Link{
		{Type: "Blocks", Direction: "inward", TargetKey: "NMA-1"},
		{Type: "Cloners", Direction: "outward", TargetKey: "NMS-42"},
	}
	if got := Derive(DeriveInput{Links: links}); got.ClonedFrom != "NMS-42" {
		t.Fatalf("cloned_from = %q", got.ClonedFrom)
	}
	// Inward clone links ("is cloned by X") sit on the origin, not the clone.
	inOnly := []Link{{Type: "Cloners", Direction: "inward", TargetKey: "NMS-42"}}
	if got := Derive(DeriveInput{Links: inOnly}); got.ClonedFrom != "" {
		t.Fatalf("the origin derived a cloned_from: %q", got.ClonedFrom)
	}
}

// TestMigrateV40RecomputesClonedFrom seeds a v39 mirror whose cloned_from was
// derived from the inward Cloners link (the pre-GDK-1214 inversion: the value
// sat on the origin, the clone had none) and asserts v40 moves it to the
// clone, straight from the links rows the mirror already holds.
func TestMigrateV40RecomputesClonedFrom(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 39; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			raw.Close()
			t.Fatalf("migration %d: %v", i+1, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 39`); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO sources (id, kind) VALUES ('jira', 'jira')`); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	insert := func(id, key, clonedFrom string) {
		t.Helper()
		itemID := "jira:" + id
		if _, err := raw.Exec(`
			INSERT INTO items (id, source_id, kind, external_id, key, title, created_at, updated_at, synced_at)
			VALUES (?, 'jira', 'issue', ?, ?, ?, '2026-01-01', '2026-01-02', '2026-01-02')`,
			itemID, id, key, key); err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`
			INSERT INTO issues (item_id, key, project_key, priority_rank, reopen_count, comment_count, raw, cloned_from)
			VALUES (?, ?, 'NMB', 0, 0, 0, '{}', ?)`,
			itemID, key, clonedFrom); err != nil {
			t.Fatal(err)
		}
	}
	// NMB-1 is the origin (inward "is cloned by"), NMB-2 the clone (outward
	// "clones NMB-1") — the inverted derive had stamped the origin.
	insert("1", "NMB-1", "NMB-2")
	insert("2", "NMB-2", "")
	if _, err := raw.Exec(`
		INSERT INTO links (item_id, type, direction, target_key) VALUES
		('jira:1', 'Cloners', 'inward',  'NMB-2'),
		('jira:2', 'Cloners', 'outward', 'NMB-1')`); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	raw.Close()

	db, err := Open(path)
	if err != nil {
		t.Fatalf("migrate to v40: %v", err)
	}
	defer db.Close()
	got := map[string]string{}
	rows, err := db.sql.QueryContext(context.Background(), `SELECT key, cloned_from FROM issues ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, c string
		if err := rows.Scan(&k, &c); err != nil {
			t.Fatal(err)
		}
		got[k] = c
	}
	if got["NMB-1"] != "" || got["NMB-2"] != "NMB-1" {
		t.Fatalf("cloned_from after v40 = %v, want origin empty and clone → NMB-1", got)
	}
}

// TestDeriveBornInProgress pins the 2026-09-07 started_at rule for issues
// created straight into an in-progress status — no transition INTO progress
// exists, so before this rule started_at was NULL (or, with a later
// re-entry, pinned to that re-entry). Contract ↔ assertion:
//
//	no entries, current in progress, history known → created_at     (FAIL-first: was nil)
//	oldest entry leaves in progress (→ done)        → created_at,    (FAIL-first: was nil;
//	    and cycle_hours spans creation → done                         cycle was nil too)
//	in progress → review → in progress (re-entry)   → created_at     (FAIL-first: was the re-entry)
//	oldest entry leaves NEW (the ordinary path)     → the transition (unchanged)
//	no entries, current NEW                         → nil            (unchanged)
//	NoHistory (Linear), current in progress         → nil            (the guard: no guessing)
func TestDeriveBornInProgress(t *testing.T) {
	cats := map[string]string{"1": "new", "3": "inprogress", "4": "inprogress", "5": "done"}
	created := "2026-07-01T00:00:00.000Z"
	sc := func(at, from, to string) ChangeEntry {
		return ChangeEntry{At: at, Field: "status", FromID: from, ToID: to}
	}
	cases := []struct {
		name      string
		in        DeriveInput
		wantStart *string
		wantCycle bool
	}{
		{"no entries, in progress", DeriveInput{CreatedAt: created, Categories: cats, CurrentCategory: "inprogress"}, str(created), false},
		{"born in progress, then done", DeriveInput{CreatedAt: created, Categories: cats, CurrentCategory: "done",
			Changelog: []ChangeEntry{sc("2026-07-03T00:00:00.000Z", "3", "5")}}, str(created), true},
		{"re-entry does not move the start", DeriveInput{CreatedAt: created, Categories: cats, CurrentCategory: "inprogress",
			Changelog: []ChangeEntry{sc("2026-07-02T00:00:00.000Z", "3", "4"), sc("2026-07-04T00:00:00.000Z", "4", "3")}}, str(created), false},
		{"ordinary path from new", DeriveInput{CreatedAt: created, Categories: cats, CurrentCategory: "inprogress",
			Changelog: []ChangeEntry{sc("2026-07-02T00:00:00.000Z", "1", "3")}}, str("2026-07-02T00:00:00.000Z"), false},
		{"no entries, new", DeriveInput{CreatedAt: created, Categories: cats, CurrentCategory: "new"}, nil, false},
		{"no history origin: no guess", DeriveInput{CreatedAt: created, Categories: cats, CurrentCategory: "inprogress", NoHistory: true}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Derive(c.in)
			switch {
			case got.StartedAt == nil && c.wantStart == nil:
			case got.StartedAt == nil || c.wantStart == nil || *got.StartedAt != *c.wantStart:
				t.Fatalf("started_at = %v, want %v", deref(got.StartedAt), deref(c.wantStart))
			}
			if (got.CycleHours != nil) != c.wantCycle {
				t.Fatalf("cycle_hours present = %v, want %v", got.CycleHours != nil, c.wantCycle)
			}
			if c.wantCycle && *got.CycleHours != 48 {
				t.Fatalf("cycle_hours = %v, want 48 (creation to done)", *got.CycleHours)
			}
		})
	}
}

// TestDeriveFlowHints pins the NoHistory hint rule (Linear): the issue's own
// startedAt / completedAt stamps fill started_at and resolved_at only under
// NoHistory, never touch the timeline columns, and the undone-resolution and
// positive-span guards still run after them.
//
//	hints, done now                        → both filled, cycle spans them (FAIL-first: all NULL)
//	hints, in progress now (undone)        → resolved/cycle nulled by the guard, start kept
//	NoHistory, no hints                    → the honest NULL (unchanged)
//	hints, NoHistory false, real changelog → Derived identical to no hints (hints ignored)
//	non-positive span                      → cycle stays NULL, stamps set
func TestDeriveFlowHints(t *testing.T) {
	cats := map[string]string{"1": "new", "3": "inprogress", "5": "done"}
	start := "2026-07-01T08:00:00.000Z"
	done := "2026-07-02T08:00:00.000Z"

	// Completed Linear issue: both hints land, cycle_hours spans them, and no
	// timeline column was invented from a stamp.
	got := Derive(DeriveInput{NoHistory: true, Categories: cats, CurrentCategory: "done",
		StartedAtHint: start, ResolvedAtHint: done})
	if deref(got.StartedAt) != start || got.StartedAt == nil {
		t.Fatalf("started_at = %v, want the StartedAtHint", deref(got.StartedAt))
	}
	if deref(got.ResolvedAt) != done || got.ResolvedAt == nil {
		t.Fatalf("resolved_at = %v, want the ResolvedAtHint", deref(got.ResolvedAt))
	}
	if got.CycleHours == nil || *got.CycleHours != 24 {
		t.Fatalf("cycle_hours = %v, want 24", derefFloat(got.CycleHours))
	}
	if got.StatusChangedAt != nil || got.ReopenCount != 0 || got.ReopenedAt != nil || got.ReopenReason != "" {
		t.Fatalf("hints fabricated timeline columns: %+v", got)
	}

	// Completed then reopened (not done now): the undone-resolution guard
	// still runs after the hint — resolved_at/cycle_hours nulled, start kept.
	got = Derive(DeriveInput{NoHistory: true, Categories: cats, CurrentCategory: "inprogress",
		StartedAtHint: start, ResolvedAtHint: done})
	if deref(got.StartedAt) != start || got.StartedAt == nil {
		t.Fatalf("started_at = %v, want the hint kept", deref(got.StartedAt))
	}
	if got.ResolvedAt != nil || got.CycleHours != nil {
		t.Fatalf("undone resolution survived: resolved=%v cycle=%v", deref(got.ResolvedAt), derefFloat(got.CycleHours))
	}

	// NoHistory without hints stays the honest NULL — the guard case that
	// predates the hints must not regress.
	got = Derive(DeriveInput{NoHistory: true, Categories: cats, CurrentCategory: "inprogress"})
	if got.StartedAt != nil || got.ResolvedAt != nil || got.CycleHours != nil {
		t.Fatalf("no-hint NoHistory derived flow columns: %+v", got)
	}

	// Hints on an origin WITH history are ignored: over a real changelog the
	// Derived output is identical with and without them.
	changelog := []ChangeEntry{
		{At: "2026-07-01T00:00:00.000Z", Field: "status", FromID: "1", ToID: "3"},
		{At: "2026-07-05T00:00:00.000Z", Field: "status", FromID: "3", ToID: "5"},
	}
	with := Derive(DeriveInput{Categories: cats, CurrentCategory: "done", Changelog: changelog,
		StartedAtHint: "1999-01-01T00:00:00.000Z", ResolvedAtHint: "1999-02-01T00:00:00.000Z"})
	without := Derive(DeriveInput{Categories: cats, CurrentCategory: "done", Changelog: changelog})
	if !reflect.DeepEqual(with, without) {
		t.Fatalf("hints changed a changelog derive:\nwith:    %+v\nwithout: %+v", with, without)
	}

	// A non-positive span is not a cycle, stamps or not.
	got = Derive(DeriveInput{NoHistory: true, Categories: cats, CurrentCategory: "done",
		StartedAtHint: start, ResolvedAtHint: start})
	if got.StartedAt == nil || got.ResolvedAt == nil {
		t.Fatalf("stamps missing: %+v", got)
	}
	if got.CycleHours != nil {
		t.Fatalf("zero-span cycle_hours = %v, want NULL", derefFloat(got.CycleHours))
	}
}

func derefFloat(f *float64) string {
	if f == nil {
		return "<nil>"
	}
	return strconv.FormatFloat(*f, 'g', -1, 64)
}

// TestDeriveCarryover — the sprint history reaches the mirror in two shapes
// and one rule has to read both (GDK-1694). Jira Cloud keeps the whole
// membership as a growing comma list; the built-in tracker states the single
// sprint moved into. Counting ids that are new to the issue answers both the
// same way, refuses to count a removal, and refuses to count a re-add of a
// sprint the issue already visited.
//
// FAIL-first: red before the "sprint" case existed (every want was nil).
func TestDeriveCarryover(t *testing.T) {
	cl := func(pairs ...[2]string) []ChangeEntry {
		out := make([]ChangeEntry, 0, len(pairs))
		for i, p := range pairs {
			out = append(out, ChangeEntry{
				Field: "sprint",
				At:    fmt.Sprintf("2026-09-0%dT00:00:00Z", i+1),
				ToID:  p[0], FromID: p[1],
			})
		}
		return out
	}
	ptr := func(n int) *int { return &n }
	id := func(n int64) *int64 { return &n }
	at := func(s string) *string { return &s }

	for _, c := range []struct {
		name       string
		in         DeriveInput
		wantCount  *int
		wantFirst  *int64
		wantFirstA *string
	}{
		{
			name:      "never in a sprint",
			in:        DeriveInput{},
			wantCount: ptr(0),
		},
		{
			name:       "one sprint, never carried",
			in:         DeriveInput{Changelog: cl([2]string{"12", ""})},
			wantCount:  ptr(0),
			wantFirst:  id(12),
			wantFirstA: at("2026-09-01T00:00:00Z"),
		},
		{
			name: "Jira Cloud: the membership list grows",
			in: DeriveInput{Changelog: cl(
				[2]string{"12", ""},
				[2]string{"12, 13", "12"},
				[2]string{"12, 13, 14", "12, 13"},
			)},
			wantCount:  ptr(2),
			wantFirst:  id(12),
			wantFirstA: at("2026-09-01T00:00:00Z"),
		},
		{
			name: "built-in tracker: one id at a time",
			in: DeriveInput{Changelog: cl(
				[2]string{"12", ""},
				[2]string{"13", "12"},
				[2]string{"14", "13"},
			)},
			wantCount:  ptr(2),
			wantFirst:  id(12),
			wantFirstA: at("2026-09-01T00:00:00Z"),
		},
		{
			name: "a removal is not a carry-over",
			in: DeriveInput{Changelog: cl(
				[2]string{"12, 13", ""},
				[2]string{"12", "12, 13"},
			)},
			wantCount:  ptr(1),
			wantFirst:  id(12),
			wantFirstA: at("2026-09-01T00:00:00Z"),
		},
		{
			name: "re-added to a sprint it already visited counts once",
			in: DeriveInput{Changelog: cl(
				[2]string{"12", ""},
				[2]string{"13", "12"},
				[2]string{"12", "13"},
			)},
			wantCount:  ptr(1),
			wantFirst:  id(12),
			wantFirstA: at("2026-09-01T00:00:00Z"),
		},
		{
			name: "cleared to the backlog: an empty to is no sprint",
			in: DeriveInput{Changelog: cl(
				[2]string{"12", ""},
				[2]string{"", "12"},
			)},
			wantCount:  ptr(0),
			wantFirst:  id(12),
			wantFirstA: at("2026-09-01T00:00:00Z"),
		},
		{
			name: "an origin with no changelog reads NULL, not zero",
			in:   DeriveInput{NoHistory: true},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := Derive(c.in)
			if !eqIntPtr(d.CarryoverCount, c.wantCount) {
				t.Errorf("carryover_count = %v, want %v", fmtIntPtr(d.CarryoverCount), fmtIntPtr(c.wantCount))
			}
			if !eqInt64Ptr(d.FirstSprintID, c.wantFirst) {
				t.Errorf("first_sprint_id = %v, want %v", d.FirstSprintID, c.wantFirst)
			}
			if !eqStrPtr(d.FirstSprintAt, c.wantFirstA) {
				t.Errorf("first_sprint_at = %v, want %v", d.FirstSprintAt, c.wantFirstA)
			}
		})
	}
}

// bornInSprintIssues are the ways an issue can have been created with its
// sprint already set, on an origin that writes no row for that (GDK-2184):
// the first sprint row leaves it, or there is no sprint row at all and it is
// still there.
var bornInSprintIssues = []struct {
	n         string
	sprint    int64
	from, to  string // the one sprint row, "" "" for none
	carryover int64
	first     int64 // 0 is NULL
}{
	{n: "1", sprint: 13, from: "12", to: "12, 13", carryover: 1, first: 12}, // Jira's growing list
	{n: "2", sprint: 13, from: "12", to: "13", carryover: 1, first: 12},
	{n: "3", from: "12", to: "", carryover: 0, first: 12},
	{n: "4", sprint: 12, carryover: 0, first: 12},
	{n: "5", carryover: 0},
}

func seedBornInSprint(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	if err := db.UpsertSource(ctx, Source{ID: "jira", Kind: "jira", BaseURL: "https://example.invalid"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range bornInSprintIssues {
		rec := newBundle("NMB-"+c.n, "born "+c.n, "Task", "")
		rec.Item.CreatedAt = "2026-03-02T00:00:00.000Z"
		if c.sprint != 0 {
			id := c.sprint
			rec.Issue.SprintID = &id
		}
		if c.from != "" || c.to != "" {
			rec.Changelog = []ChangeEntry{{ID: "s" + c.n, At: "2026-03-15T00:00:00.000Z",
				Field: "sprint", FromID: c.from, ToID: c.to}}
		}
		if _, err := db.UpsertIssues(ctx, Batch{Categories: fixtureCategories, Records: []IssueRecord{rec}}); err != nil {
			t.Fatal(err)
		}
	}
}

func checkBornInSprint(t *testing.T, db *DB) {
	t.Helper()
	for _, c := range bornInSprintIssues {
		var carry, first sql.NullInt64
		var at sql.NullString
		if err := db.sql.QueryRow(`SELECT carryover_count, first_sprint_id, first_sprint_at FROM issues WHERE key = ?`,
			"NMB-"+c.n).Scan(&carry, &first, &at); err != nil {
			t.Fatal(err)
		}
		if !carry.Valid || carry.Int64 != c.carryover {
			t.Errorf("NMB-%s (%q to %q) carryover_count = %v, want %d", c.n, c.from, c.to, carry, c.carryover)
		}
		wantAt := ""
		if c.first != 0 {
			wantAt = "2026-03-02T00:00:00.000Z"
		}
		if first.Int64 != c.first || first.Valid != (c.first != 0) || at.String != wantAt {
			t.Errorf("NMB-%s (%q to %q) first sprint = %v at %q, want %d at %q",
				c.n, c.from, c.to, first, at.String, c.first, wantAt)
		}
	}
}

func TestUpsertDerivesTheSprintAnIssueWasBornIn(t *testing.T) {
	db := openTemp(t)
	seedBornInSprint(t, db)
	checkBornInSprint(t, db)
}

// TestBackfillCarryoverSeesTheBirthSprint runs the backfill over rows the
// older rule wrote: the columns a sync would write, without a fetch.
func TestBackfillCarryoverSeesTheBirthSprint(t *testing.T) {
	db := openTemp(t)
	seedBornInSprint(t, db)
	if err := db.write(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE issues_raw SET carryover_count = 0, first_sprint_id = NULL, first_sprint_at = NULL`); err != nil {
			return err
		}
		return backfillCarryover(tx)
	}); err != nil {
		t.Fatal(err)
	}
	checkBornInSprint(t, db)
}

func eqIntPtr(a, b *int) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
func eqInt64Ptr(a, b *int64) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
func eqStrPtr(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
func fmtIntPtr(p *int) string {
	if p == nil {
		return "nil"
	}
	return strconv.Itoa(*p)
}
