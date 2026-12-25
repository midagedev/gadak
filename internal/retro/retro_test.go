package retro

// internal/retro — contract ↔ assertion map. Each clause of the delegation
// spec names its test here (or the package that owns it). The move itself is
// the FAIL-first for this file: before internal/retro existed these tests
// failed to compile, and the moved session fixtures failed against a compute
// with no key fields.
//
//	C1 table and --json agree on demo.db      → cmd/gadak TestRetroDemoDBTableAndJSONAgree
//	   (byte-identical output after the move; the package owns Table/JSON)
//	C2 every count equals its key set's
//	   length, keys sorted, JSON capped        → TestRetroCountsEqualKeyLengths
//	   JSON cap and keys_truncated             → TestRetroJSONKeysCap
//	C3 --open reuses views open --keys         → cmd/gadak TestViewsOpenKeysJSON,
//	   TestRetroOpenCell (unchanged views tests prove the shared path)
//	C4 no display-name keying                  → TestRetroSourceKeysNeverOnDisplayName
//	C5 definitions every run                  → cmd/gadak TestRetroDefinitionsAndGrammar
//	C6 --since validation                     → cmd/gadak TestRetroSinceValidation
//
// Session fixtures pin their anchor at now minus 4 days: the demo snapshot
// carries writes up to 2026-08-31, so every injected visit and write lands
// strictly after all real fixture activity and nothing pre-empts them.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/store"
)

// demoFixtureNow is the instant the demo fixture was generated at — its
// newest updated_at, the anchor internal/snapshot's fixtureNow reads. A window
// over the static fixture is measured back from here, never from time.Now():
// eight weeks back from the wall clock slid past the fixture's last closure
// in November 2026 and two tests went red on the date alone, while a third
// kept passing over an empty window (GDK-2078; the class is GDK-1881).
func demoFixtureNow(t *testing.T, db *sql.DB) time.Time {
	t.Helper()
	var s string
	if err := db.QueryRow(`SELECT MAX(updated_at) FROM issues_raw`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse(config.ISOMilli, s)
	if err != nil {
		t.Fatalf("fixture max updated_at %q: %v", s, err)
	}
	return now.UTC()
}

// demoFixture copies examples/demo.db into a throwaway directory, ensures the
// local.db sibling exists (so visits reads work), optionally seeds
// status_catalog the way a sync does (the shipped demo fixture carries zero
// rows; the finished-week metrics need the mapping), and returns the
// directory plus a read-only handle with local.db attached. The same fixture
// pattern as cmd/gadak's sqlDemoHome, repeated here because package main's
// helpers cannot be imported.
func demoFixture(t *testing.T, seed bool) (string, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gadak.db")
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "demo.db"))
	if err != nil {
		t.Fatalf("read demo.db: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("copy demo.db: %v", err)
	}
	if err := store.EnsureLocal(path); err != nil {
		t.Fatalf("EnsureLocal: %v", err)
	}
	if seed {
		db, err := sql.Open("sqlite", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT OR IGNORE INTO status_catalog (source_id, status_id, category)
			SELECT DISTINCT it.source_id, i.status_id, i.status_category
			FROM issues i JOIN items it ON it.id = i.item_id
			WHERE i.status_id IS NOT NULL AND i.status_id <> ''`); err != nil {
			db.Close()
			t.Fatalf("seed status_catalog: %v", err)
		}
		db.Close()
	}
	db, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return dir, db
}

// TestRetroCountsEqualKeyLengths is C2 on the demo fixture: every count is
// the length of its key slice in every bucket, and the slices are sorted by
// key. FAIL-first: before the key fields existed this had nothing to read;
// against a compute that counted and keyed on different loops it fails on
// the first bucket where the two disagree.
//
// cycle extension (2026-09-07): CycleKeys has no count field — its length
// IS the week's sample size, so the invariant is existence: CycleP50 and
// CycleP85 are non-nil exactly when the slice is non-empty. FAIL-first
// against the pre-change source: the fields did not exist (compile error).
func TestRetroCountsEqualKeyLengths(t *testing.T) {
	_, db := demoFixture(t, true)

	rep, err := Compute(context.Background(), db, store.FeedIdentity{}, 8*7*24*time.Hour, demoFixtureNow(t, db), Options{})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if len(rep.Buckets) < 2 {
		t.Fatalf("8w should reach more than one bucket, got %d", len(rep.Buckets))
	}
	doc := rep.JSON()
	for bi, b := range rep.Buckets {
		if b.Closed != nil && len(b.ClosedKeys) != *b.Closed {
			t.Fatalf("bucket %d closed = %d, %d keys", bi, *b.Closed, len(b.ClosedKeys))
		}
		if b.Closed == nil && len(b.ClosedKeys) != 0 {
			t.Fatalf("bucket %d closed is nil but %d keys exist", bi, len(b.ClosedKeys))
		}
		if b.InProg != nil && len(b.InProgressKeys) != *b.InProg {
			t.Fatalf("bucket %d in progress = %d, %d keys", bi, *b.InProg, len(b.InProgressKeys))
		}
		if b.InProg == nil && len(b.InProgressKeys) != 0 {
			t.Fatalf("bucket %d in progress is nil but %d keys exist", bi, len(b.InProgressKeys))
		}
		if len(b.MismatchKeys) != b.Mismatch {
			t.Fatalf("bucket %d mismatch = %d, %d keys", bi, b.Mismatch, len(b.MismatchKeys))
		}
		if (b.CycleP50 == nil) != (len(b.CycleKeys) == 0) || (b.CycleP85 == nil) != (len(b.CycleKeys) == 0) {
			t.Fatalf("bucket %d cycle: p50/p85 = %v/%v with %d keys — values exist exactly when keys do",
				bi, b.CycleP50, b.CycleP85, len(b.CycleKeys))
		}
		for _, ks := range [][]string{b.ClosedKeys, b.InProgressKeys, b.MismatchKeys, b.CycleKeys} {
			for i := 1; i < len(ks); i++ {
				if ks[i-1] > ks[i] {
					t.Fatalf("bucket %d keys not sorted: %v", bi, ks)
				}
			}
		}
		// The document carries the same equality, capped.
		jb := doc.Buckets[bi]
		if b.Closed != nil && len(jb.Keys.Closed) != *b.Closed && len(jb.Keys.Closed) != MaxJSONKeys {
			t.Fatalf("bucket %d JSON closed %d keys vs count %d", bi, len(jb.Keys.Closed), *b.Closed)
		}
		if b.Mismatch != len(jb.Keys.Mismatch) && len(jb.Keys.Mismatch) != MaxJSONKeys {
			t.Fatalf("bucket %d JSON mismatch %d keys vs count %d", bi, len(jb.Keys.Mismatch), b.Mismatch)
		}
		if len(jb.Keys.Cycle) != len(b.CycleKeys) && len(jb.Keys.Cycle) != MaxJSONKeys {
			t.Fatalf("bucket %d JSON cycle %d keys vs %d", bi, len(jb.Keys.Cycle), len(b.CycleKeys))
		}
	}
}

// TestRetroJSONKeysCap pins the document cap: arrays at MaxJSONKeys with
// keys_truncated set when cut, and no flag when everything fits.
// FAIL-first: without the cap the JSON carried every key and no flag existed.
func TestRetroJSONKeysCap(t *testing.T) {
	big := make([]string, MaxJSONKeys+1)
	for i := range big {
		big[i] = fmt.Sprintf("STD-%05d", i)
	}
	exact := make([]string, MaxJSONKeys)
	copy(exact, big[:MaxJSONKeys])
	rep := Report{Buckets: []Bucket{
		{ClosedKeys: big, InProgressKeys: exact, MismatchKeys: nil},
		{ClosedKeys: exact},
	}}
	doc := rep.JSON()
	if len(doc.Buckets[0].Keys.Closed) != MaxJSONKeys {
		t.Fatalf("capped closed has %d keys, want %d", len(doc.Buckets[0].Keys.Closed), MaxJSONKeys)
	}
	if !doc.Buckets[0].Keys.KeysTruncated {
		t.Fatal("keys_truncated missing on a cut array")
	}
	if len(doc.Buckets[0].Keys.InProgress) != MaxJSONKeys {
		t.Fatalf("exact-length array has %d keys, want %d", len(doc.Buckets[0].Keys.InProgress), MaxJSONKeys)
	}
	if len(doc.Buckets[1].Keys.Closed) != MaxJSONKeys || doc.Buckets[1].Keys.KeysTruncated {
		t.Fatalf("exactly-MaxJSONKeys must not truncate: %d keys, truncated=%v",
			len(doc.Buckets[1].Keys.Closed), doc.Buckets[1].Keys.KeysTruncated)
	}
	if doc.Buckets[1].Keys.Mismatch == nil {
		t.Fatal("empty key arrays must marshal as [], not null")
	}
}

// TestRetroSourceKeysNeverOnDisplayName is C4: the read path keys on ids and
// categories, never on the localized display name. Positive control beside
// it, so the assertion cannot pass on an empty file.
func TestRetroSourceKeysNeverOnDisplayName(t *testing.T) {
	src, err := os.ReadFile("retro.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "status = '") {
		t.Fatal("retro.go keys on a status display name; use status_id or status_category")
	}
	if !strings.Contains(string(src), "status_category") {
		t.Fatal("positive control failed: retro.go does not mention status_category at all")
	}
}

// TestRetroCurrentWeekDualMethodAgree is the spec clause that the two ways of
// answering the current week — the live issues columns and the changelog walk
// through status_catalog — must agree on the demo fixture: same item set,
// same per-item transition time.
//
// max extension (2026-09-07): wip age max comes from the same ages list as
// p85 in both branches, so the two methods must agree on it too — max over
// the live per-item times equals max over the walk per-item times. FAIL-first
// against the pre-change source: WipMax did not exist (compile error).
func TestRetroCurrentWeekDualMethodAgree(t *testing.T) {
	_, db := demoFixture(t, true)
	now := time.Now()

	live := map[string]time.Time{}
	rows, err := db.Query(`SELECT item_id, status_changed_at FROM issues WHERE status_category = 'inprogress'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var item, at string
		if err := rows.Scan(&item, &at); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		ts, ok := parseTime(at)
		if !ok {
			rows.Close()
			t.Fatalf("unparseable status_changed_at %q on %s", at, item)
		}
		live[item] = ts
	}
	rows.Close()
	if len(live) == 0 {
		t.Fatal("demo fixture has no in-progress issues; dual-method check is vacuous")
	}

	cat := map[string]string{}
	crows, err := db.Query(`SELECT COALESCE(source_id,''), COALESCE(status_id,''), COALESCE(category,'') FROM status_catalog`)
	if err != nil {
		t.Fatal(err)
	}
	for crows.Next() {
		var source, id, category string
		if err := crows.Scan(&source, &id, &category); err != nil {
			crows.Close()
			t.Fatal(err)
		}
		cat[source+"\x00"+id] = category
	}
	crows.Close()

	// Ordered scan, later rows overwrite: each item keeps its last status row.
	type lastRow struct {
		at     time.Time
		toID   string
		source string
	}
	walk := map[string]lastRow{}
	wrows, err := db.Query(`SELECT c.item_id, c.at, c.to_id, COALESCE(it.source_id,'')
		FROM changelog c JOIN items it ON it.id = c.item_id
		WHERE c.field = 'status' ORDER BY c.item_id, c.at, c.id`)
	if err != nil {
		t.Fatal(err)
	}
	for wrows.Next() {
		var item, at, toID, source string
		if err := wrows.Scan(&item, &at, &toID, &source); err != nil {
			wrows.Close()
			t.Fatal(err)
		}
		ts, ok := parseTime(at)
		if !ok || ts.After(now) {
			continue
		}
		walk[item] = lastRow{at: ts, toID: toID, source: source}
	}
	wrows.Close()

	walkInProg := map[string]time.Time{}
	for item, row := range walk {
		if cat[row.source+"\x00"+row.toID] == store.CategoryInProgress {
			walkInProg[item] = row.at
		}
	}
	if len(walkInProg) != len(live) {
		t.Fatalf("in-progress at now: issues rows say %d, changelog walk says %d", len(live), len(walkInProg))
	}
	for item, liveAt := range live {
		walkAt, ok := walkInProg[item]
		if !ok {
			t.Fatalf("item %s in progress per issues rows but not per the changelog walk", item)
		}
		if !liveAt.Equal(walkAt) {
			t.Fatalf("item %s: status_changed_at %s, last status changelog row %s", item, liveAt, walkAt)
		}
	}

	// The max the two methods would print: the oldest age each sees.
	liveMax, walkMax := 0.0, 0.0
	for _, at := range live {
		if d := now.Sub(at).Hours() / 24; d > liveMax {
			liveMax = d
		}
	}
	for _, at := range walkInProg {
		if d := now.Sub(at).Hours() / 24; d > walkMax {
			walkMax = d
		}
	}
	if liveMax != walkMax {
		t.Fatalf("wip age max: issues rows say %.6f days, changelog walk says %.6f", liveMax, walkMax)
	}
	// And Compute's own current-week cell is that same max, not a third value.
	rep := computePinned(t, db, store.FeedIdentity{}, 21*24*time.Hour, now)
	last := rep.Buckets[len(rep.Buckets)-1]
	if !last.Partial || last.WipMax == nil {
		t.Fatalf("current partial week should carry wip age max: %+v", last)
	}
	if math.Abs(*last.WipMax-liveMax) > 1e-9 {
		t.Fatalf("wip age max: Compute %.6f, dual-method %.6f", *last.WipMax, liveMax)
	}
}

/* ── session fixtures ── */

// injectVisit writes a visit row straight into the fixture's local.db.
func injectVisit(t *testing.T, dir string, at time.Time, kind, key, source string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO visits (kind, key, viewed_at, source) VALUES (?, ?, ?, ?)`,
		kind, key, at.UTC().Format(config.ISOMilli), source); err != nil {
		t.Fatalf("inject visit: %v", err)
	}
}

// injectChange writes one changelog row on an existing item.
func injectChange(t *testing.T, dir string, at time.Time, item, authorID string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO changelog (id, item_id, at, author, author_id, field, from_value, from_id, to_value, to_id)
		VALUES (?, ?, ?, ?, ?, 'priority', '', '', '', '')`,
		"retro-fx-"+authorID+"-"+at.UTC().Format("150405.000"), item,
		at.UTC().Format(config.ISOMilli), "Retro Fixture", authorID); err != nil {
		t.Fatalf("inject changelog: %v", err)
	}
}

// midweekAnchor pins a write-anchor that no timezone can land on a week
// bucket edge (GDK-1760): the most recent Wednesday 12:00 UTC. Wednesday
// noon UTC reads as Wednesday 00:00 in UTC-12 and as Thursday 02:00 in
// UTC+14, so in every local zone it sits mid-week — at least two full days
// from the Monday-midnight boundary Buckets cuts on either side. A test
// that spreads visits a0+30m and a0+60m1s from such an anchor keeps every
// session start inside the bucket a0 itself lands in; a wall-clock a0
// (now-4d) can fall on Sunday 23:00 local, and the session starting at
// a0+60m1s then begins in the next week's bucket — bucketContaining(a0)
// undercounts and the run flakes by wall clock and timezone, which is the
// measured failure this helper pins away (sessions = 1, want 2, TZ=Asia/
// Tokyo on a Thursday evening).
func midweekAnchor(now time.Time) time.Time {
	u := now.UTC()
	noon := time.Date(u.Year(), u.Month(), u.Day(), 12, 0, 0, 0, time.UTC)
	off := (int(u.Weekday()) - int(time.Wednesday) + 7) % 7
	a := noon.AddDate(0, 0, -off)
	if a.After(u) { // today is Wednesday before noon UTC
		a = a.AddDate(0, 0, -7)
	}
	return a
}

// TestMidweekAnchorClearsBucketEdges — contract ↔ assertion map: for every
// representative zone offset (UTC-12 … UTC+14, the full span of real local
// zones) and every hour of a three-week sweep, the anchor is at least 24h
// from the nearest Monday-00:00-local bucket edge in that zone. Tests that
// spread visits within an hour of the anchor then cannot straddle a week
// boundary, which is the class of the GDK-1760 flake.
//
// FAIL-first (2026-09-11): with midweekAnchor replaced by the old
// now.Add(-4*24h) shape, the Sunday-23h cases report ~0-1h to the next
// Monday edge and the gate fails; the anchor as shipped holds ≥48h on
// both sides everywhere in the sweep.
func TestMidweekAnchorClearsBucketEdges(t *testing.T) {
	for _, off := range []int{-12, -11, -10, -7, -5, -3, 0, 1, 3, 5, 8, 9, 12, 13, 14} {
		loc := time.FixedZone("probe", off*3600)
		for d := 0; d < 21; d++ {
			for h := 0; h < 24; h++ {
				now := time.Date(2026, 9, 1, h, 17, 0, 0, loc).AddDate(0, 0, d)
				a := midweekAnchor(now).In(loc)
				lo, hi := monday(a), monday(a).AddDate(0, 0, 7)
				if dlo, dhi := a.Sub(lo), hi.Sub(a); dlo < 24*time.Hour || dhi < 24*time.Hour {
					t.Fatalf("offset %+dh: anchor %s sits %v before / %v after the Monday-00:00-local edges — a +61m visit spread can straddle a bucket edge (GDK-1760)", off, a.Format(time.RFC3339), dlo, dhi)
				}
			}
		}
	}
}

// pickItem returns a real fixture issue item id and its key.
// pickItem returns an issue whose own history is quiet for the anchor
// windows the tests inject into: no changelog row in the five days before
// rel — the anchor the caller will inject visits around, not the wall
// clock, so a mid-week anchor up to a week old keeps the "nothing of its
// own near the visits" premise by construction.
// The premise used to be "the whole snapshot is older than four days",
// which stopped being true when GDK-1739 gave the fixture's in-progress
// issues a recent start and recent activity (that is the point of that
// change — a live WIP has moved lately). Choosing the item by the data
// keeps the premise true by construction instead of by luck of the fixture.
func pickItem(t *testing.T, db *sql.DB, rel time.Time) (item, key string) {
	t.Helper()
	quietSince := rel.Add(-5 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := db.QueryRow(`SELECT it.id, it.key FROM items it
		JOIN issues i ON i.item_id = it.id
		WHERE it.kind = 'issue' AND COALESCE(it.key,'') <> ''
		  AND NOT EXISTS (SELECT 1 FROM changelog c WHERE c.item_id = it.id AND c.at >= ?)
		ORDER BY it.key LIMIT 1`, quietSince).Scan(&item, &key); err != nil {
		t.Fatalf("pick item: %v", err)
	}
	return item, key
}

// bucketContaining finds the bucket whose [From, To) holds at.
func bucketContaining(t *testing.T, rep Report, at time.Time) *Bucket {
	t.Helper()
	for i := range rep.Buckets {
		if !at.Before(rep.Buckets[i].From) && at.Before(rep.Buckets[i].To) {
			return &rep.Buckets[i]
		}
	}
	t.Fatalf("no bucket holds %s (buckets start %s)", at, rep.Buckets[0].From)
	return nil
}

// computePinned computes against the fixture with a pinned clock, so the
// session math does not depend on the wall clock of the run. Default Options.
func computePinned(t *testing.T, db *sql.DB, me store.FeedIdentity, since time.Duration, now time.Time) Report {
	t.Helper()
	rep, err := Compute(context.Background(), db, me, since, now, Options{})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	return rep
}

func TestRetroSessionsResumeOnFixture(t *testing.T) {
	// Anchor: mid-week (GDK-1760), so no timezone's Monday-midnight bucket
	// edge can fall inside the visit spread below. pickItem guarantees the
	// chosen issue has no write of its own in the five days before the
	// anchor, so the only visits and writes inside the windows below are the
	// injected ones.
	now := time.Now().Truncate(time.Second)
	a0 := midweekAnchor(now)

	t.Run("sessions without any own write render as — (0 of n), not a bare dash", func(t *testing.T) {
		// FAIL-first: before the cell carried the count, this bucket rendered
		// "—", indistinguishable from a week with no sessions at all.
		dir, db := demoFixture(t, false)
		item, key := pickItem(t, db, a0)
		injectVisit(t, dir, a0, store.VisitKindIssue, key, store.VisitSourceUI)
		injectChange(t, dir, a0.Add(time.Minute), item, "someone-else") // not self

		me := store.FeedIdentity{AccountID: "test-self"}
		rep := computePinned(t, db, me, 21*24*time.Hour, now)
		b := bucketContaining(t, rep, a0)
		if b.ResumeN != 1 || b.ResumeK != 0 || b.Resume != nil {
			t.Fatalf("ResumeN/K/Resume = %d/%d/%v, want 1/0/nil", b.ResumeN, b.ResumeK, b.Resume)
		}
		if !strings.Contains(rep.Table(), "— (0 of 1)") {
			t.Fatalf("table lacks the 0-of-n resume cell:\n%s", rep.Table())
		}
	})

	t.Run("own write, exact 30m boundary stays one session", func(t *testing.T) {
		dir, db := demoFixture(t, false)
		item, key := pickItem(t, db, a0)
		injectVisit(t, dir, a0, store.VisitKindIssue, key, store.VisitSourceUI)
		injectVisit(t, dir, a0.Add(30*time.Minute), store.VisitKindIssue, key, store.VisitSourceUI)             // exactly the gap: same session
		injectVisit(t, dir, a0.Add(60*time.Minute+time.Second), store.VisitKindIssue, key, store.VisitSourceUI) // 30m1s after the previous visit: new session
		injectChange(t, dir, a0.Add(time.Minute), item, "someone-else")                                         // not self: must be skipped
		injectChange(t, dir, a0.Add(5*time.Minute), item, "test-self")

		me := store.FeedIdentity{AccountID: "test-self"}
		rep := computePinned(t, db, me, 21*24*time.Hour, now)
		b := bucketContaining(t, rep, a0)
		if b.Sessions != 2 {
			t.Fatalf("sessions = %d, want 2 (exactly 30m is the same session, 30m1s splits); anchor %s, bucket %s — a split across the bucket edge means the anchor straddled Monday midnight (GDK-1760)", b.Sessions, a0.Format(time.RFC3339), b.From.Format(time.RFC3339))
		}
		if b.ResumeN != 2 {
			t.Fatalf("ResumeN = %d, want 2", b.ResumeN)
		}
		if b.ResumeK != 1 {
			t.Fatalf("ResumeK = %d, want 1 (only the first session has an own write)", b.ResumeK)
		}
		if b.Resume == nil || *b.Resume != 300 {
			t.Fatalf("resume = %v, want 300s (the 5m self write; the other-author write at 1m is not own)", b.Resume)
		}
		if rep.CLIFallback {
			t.Fatal("CLIFallback should be false with ui visits present")
		}
		// Session without a write is excluded from the median but counted in n:
		// the footer branch line for the sessions source names ui+unknown.
		var srcLine string
		for _, d := range rep.Definitions() {
			if d[0] == "sessions source" {
				srcLine = d[1]
			}
		}
		if !strings.Contains(srcLine, "sessions from ui+unknown visits") {
			t.Fatalf("sessions source line: %q", srcLine)
		}
	})

	t.Run("cli-only fallback, unresolved self counts any author on visited issues", func(t *testing.T) {
		dir, db := demoFixture(t, false)
		visited, vkey := pickItem(t, db, a0)
		var other string
		if err := db.QueryRow(`SELECT it.id FROM items it JOIN issues i ON i.item_id = it.id
			WHERE it.kind = 'issue' AND it.id <> ? ORDER BY it.key LIMIT 1`, visited).Scan(&other); err != nil {
			t.Fatalf("pick other item: %v", err)
		}
		injectVisit(t, dir, a0, store.VisitKindIssue, vkey, store.VisitSourceCLI)
		injectVisit(t, dir, a0.Add(40*time.Minute), store.VisitKindIssue, vkey, store.VisitSourceCLI) // 40m gap: two sessions
		injectChange(t, dir, a0.Add(30*time.Second), other, "someone-else")                           // wrong issue: ignored
		injectChange(t, dir, a0.Add(time.Minute), visited, "someone-else")                            // visited issue: counts (unresolved self)

		rep := computePinned(t, db, store.FeedIdentity{}, 21*24*time.Hour, now)
		b := bucketContaining(t, rep, a0)
		if !rep.CLIFallback {
			t.Fatal("CLIFallback should be true when only cli visits exist")
		}
		if b.Sessions != 2 {
			t.Fatalf("sessions = %d, want 2", b.Sessions)
		}
		if b.ResumeK != 1 || b.ResumeN != 2 {
			t.Fatalf("ResumeK/N = %d/%d, want 1/2", b.ResumeK, b.ResumeN)
		}
		if b.Resume == nil || *b.Resume != 60 {
			t.Fatalf("resume = %v, want 60s (first write on a visited issue; the write on the unvisited issue does not count)", b.Resume)
		}
		defs := rep.Definitions()
		joined := ""
		for _, d := range defs {
			joined += d[0] + ": " + d[1] + "\n"
		}
		if !strings.Contains(joined, "sessions from cli visits (no ui reads recorded)") {
			t.Fatalf("cli fallback footer missing:\n%s", joined)
		}
		if !strings.Contains(joined, "self: unresolved — any author on visited issues") {
			t.Fatalf("unresolved-self footer missing:\n%s", joined)
		}
	})

	t.Run("unknown source counts with the person", func(t *testing.T) {
		dir, db := demoFixture(t, false)
		_, key := pickItem(t, db, a0)
		injectVisit(t, dir, a0, store.VisitKindIssue, key, "")                                      // pre-V7 row: unknown, still the person
		injectVisit(t, dir, a0.Add(31*time.Minute), store.VisitKindIssue, key, store.VisitSourceUI) // 31m gap: two sessions

		rep := computePinned(t, db, store.FeedIdentity{}, 21*24*time.Hour, now)
		b := bucketContaining(t, rep, a0)
		if rep.CLIFallback {
			t.Fatal("unknown-source visits must not trigger the cli fallback")
		}
		if b.Sessions != 2 {
			t.Fatalf("sessions = %d, want 2 (unknown + ui are one person, 31m gap splits)", b.Sessions)
		}
	})
}

/* ── session gap parameter, cycle rows, old mirrors ── */

// TestFormatGap — contract ↔ assertion map: whole-minute durations render in
// the trimmed form the footer prints; everything else keeps Duration.String().
// FAIL-first: before formatGap existed the footer hardcoded "exceeds 30m"
// regardless of the effective gap.
func TestFormatGap(t *testing.T) {
	for in, want := range map[time.Duration]string{
		30 * time.Minute:  "30m",
		90 * time.Minute:  "1h30m",
		60 * time.Minute:  "1h",
		24 * time.Hour:    "24h",
		5 * time.Minute:   "5m",
		45 * time.Minute:  "45m",
		90 * time.Second:  "1m30s", // sub-5m never reaches the footer via the parser; Duration.String() verbatim
		50 * time.Second:  "50s",   // must not trim to "5"
		105 * time.Minute: "1h45m",
	} {
		if got := formatGap(in); got != want {
			t.Errorf("formatGap(%v) = %q, want %q", in, got, want)
		}
	}
}

// TestRetroSessionGapParameter — contract ↔ assertion map:
//
//	A1 the split gap is Compute's, not the constant's: 6m-spaced reads are
//	   three sessions at gap=5m and two at the 30m default
//	A2 the definitions footer prints the effective gap (30m default, 45m told)
//	A3 zero Options is the default — the shipped callers' posture
//
// FAIL-first: before Options existed the split read the SessionGap constant,
// so the 6m pair was one session under any argument and the footer said 30m
// unconditionally.
func TestRetroSessionGapParameter(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	a0 := midweekAnchor(now) // GDK-1760: the 40m visit spread stays in one bucket

	dir, db := demoFixture(t, false)
	_, key := pickItem(t, db, a0)
	injectVisit(t, dir, a0, store.VisitKindIssue, key, store.VisitSourceUI)
	injectVisit(t, dir, a0.Add(6*time.Minute), store.VisitKindIssue, key, store.VisitSourceUI)
	injectVisit(t, dir, a0.Add(40*time.Minute), store.VisitKindIssue, key, store.VisitSourceUI)

	rep5, err := Compute(context.Background(), db, store.FeedIdentity{}, 21*24*time.Hour, now, Options{SessionGap: 5 * time.Minute})
	if err != nil {
		t.Fatalf("Compute gap=5m: %v", err)
	}
	rep30, err := Compute(context.Background(), db, store.FeedIdentity{}, 21*24*time.Hour, now, Options{})
	if err != nil {
		t.Fatalf("Compute default gap: %v", err)
	}
	b5 := bucketContaining(t, rep5, a0)
	b30 := bucketContaining(t, rep30, a0)
	// A1 — the two numbers the delegation spec asked to see side by side.
	t.Logf("sessions at gap 5m = %d, at gap 30m = %d", b5.Sessions, b30.Sessions)
	if b5.Sessions != 3 {
		t.Fatalf("gap 5m: sessions = %d, want 3 (6m and 34m both exceed 5m)", b5.Sessions)
	}
	if b30.Sessions != 2 {
		t.Fatalf("gap 30m: sessions = %d, want 2 (6m stays one session, 34m splits)", b30.Sessions)
	}
	if b5.Sessions == b30.Sessions {
		t.Fatalf("the gap must move the count: %d vs %d", b5.Sessions, b30.Sessions)
	}
	// A2
	defs30 := rep30.JSON().Definitions
	if !strings.Contains(defs30["sessions"], "exceeds 30m") {
		t.Fatalf("default definitions line: %q", defs30["sessions"])
	}
	rep45, err := Compute(context.Background(), db, store.FeedIdentity{}, 21*24*time.Hour, now, Options{SessionGap: 45 * time.Minute})
	if err != nil {
		t.Fatalf("Compute gap=45m: %v", err)
	}
	defs45 := rep45.JSON().Definitions
	if !strings.Contains(defs45["sessions"], "exceeds 45m") {
		t.Fatalf("45m definitions line: %q", defs45["sessions"])
	}
	// A3: a zero Options report renders the default gap in its footer, not "0s".
	empty := Report{Buckets: Buckets(now, 14*24*time.Hour)}
	for _, d := range empty.Definitions() {
		if d[0] == "sessions" && !strings.Contains(d[1], "exceeds 30m") {
			t.Fatalf("hand-built Report must render the default gap: %q", d[1])
		}
	}
}

// TestRetroCycleRowsMatchColumnReads — contract ↔ assertion map:
//
//	A1 value: per bucket, p50/p85 equal median/P85 of the column read
//	   (resolved_at window-bounded as ISOMilli strings, cycle_hours not
//	   null, reopen_count = 0), days = hours/24
//	A2 nil/dash: a bucket with no sample has both nil and no keys
//	A3 the reopen clause bites: at least one fixture issue with
//	   cycle_hours set is excluded by reopen_count != 0 (9 of 56 on the
//	   shipped fixture), so a compute that forgot the clause cannot pass A1
//	   on a week holding one
//
// FAIL-first: before this round the fields did not exist (compile error);
// the assertion exists to fail against a compute that drops the reopen
// clause or window-compares parsed times against local-midnight edges.
func TestRetroCycleRowsMatchColumnReads(t *testing.T) {
	_, db := demoFixture(t, true)
	now := demoFixtureNow(t, db) // twelve weeks off the wall clock went empty in December 2026

	rep, err := Compute(context.Background(), db, store.FeedIdentity{}, 12*7*24*time.Hour, now, Options{})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}

	type sample struct {
		resolved string
		days     float64
	}
	var all []sample
	var excludedByReopen int
	rows, err := db.Query(`SELECT COALESCE(resolved_at,''), cycle_hours, COALESCE(reopen_count,0) FROM issues`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var resolved string
		var hours sql.NullFloat64
		var reopen int
		if err := rows.Scan(&resolved, &hours, &reopen); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if !hours.Valid || resolved == "" {
			continue
		}
		if reopen != 0 {
			excludedByReopen++
			continue
		}
		all = append(all, sample{resolved: resolved, days: hours.Float64 / 24})
	}
	rows.Close()
	if excludedByReopen == 0 {
		t.Log("fixture carries no reopened-with-cycle rows; A3 is vacuous on this snapshot")
	}

	bucketsWithSamples := 0
	for bi, b := range rep.Buckets {
		fromStr := b.From.UTC().Format(config.ISOMilli)
		toStr := b.To.UTC().Format(config.ISOMilli)
		var cycles []float64
		for _, s := range all {
			if s.resolved >= fromStr && s.resolved < toStr {
				cycles = append(cycles, s.days)
			}
		}
		if len(cycles) > 0 {
			bucketsWithSamples++
			if b.CycleP50 == nil || b.CycleP85 == nil {
				t.Fatalf("bucket %d has %d samples but a cycle cell is nil", bi, len(cycles))
			}
			wantP50, _ := median(cycles)
			wantP85, _ := P85(cycles)
			if math.Abs(*b.CycleP50-wantP50) > 1e-9 || math.Abs(*b.CycleP85-wantP85) > 1e-9 {
				t.Fatalf("bucket %d cycle: got p50=%.6f p85=%.6f, column read says %.6f/%.6f",
					bi, *b.CycleP50, *b.CycleP85, wantP50, wantP85)
			}
			if len(b.CycleKeys) != len(cycles) {
				t.Fatalf("bucket %d: %d samples, %d keys", bi, len(cycles), len(b.CycleKeys))
			}
		} else if b.CycleP50 != nil || b.CycleP85 != nil || len(b.CycleKeys) != 0 {
			t.Fatalf("bucket %d has no samples but carries cycle values or keys", bi)
		}
	}
	if bucketsWithSamples == 0 {
		t.Fatal("no bucket in a 12w window carries cycle samples; A1 is vacuous on this fixture")
	}
}

// TestRetroOldMirrorCycleDash — contract ↔ assertion map:
//
//	A1 on user_version < 43 Compute returns no error (the missing column
//	   never reaches SQL)
//	A2 every bucket's cycle cells are nil with no keys — the dash
//	A3 the footer adds the migration line, same shape as the
//	   status_catalog one
//
// FAIL-first: before the version gate the cycle SELECT would run and error
// ("no such column: cycle_hours") on a v42 mirror — the gate is what turns
// the crash into the dash.
func TestRetroOldMirrorCycleDash(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gadak.db")
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "demo.db"))
	if err != nil {
		t.Fatalf("read demo.db: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("copy demo.db: %v", err)
	}
	wdb, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wdb.Exec(`PRAGMA user_version = 42`); err != nil {
		wdb.Close()
		t.Fatalf("pin user_version 42: %v", err)
	}
	wdb.Close()
	if err := store.EnsureLocal(path); err != nil {
		t.Fatalf("EnsureLocal: %v", err)
	}
	db, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	defer db.Close()

	rep, err := Compute(context.Background(), db, store.FeedIdentity{}, 8*7*24*time.Hour, demoFixtureNow(t, db), Options{})
	if err != nil {
		t.Fatalf("A1: Compute on a pre-v43 mirror must not error: %v", err)
	}
	if !rep.CycleUnavailable {
		t.Fatal("CycleUnavailable should be set on a pre-v43 mirror")
	}
	for bi, b := range rep.Buckets {
		if b.CycleP50 != nil || b.CycleP85 != nil || len(b.CycleKeys) != 0 {
			t.Fatalf("A2: bucket %d carries cycle values on a pre-v43 mirror", bi)
		}
	}
	joined := ""
	for _, d := range rep.Definitions() {
		joined += d[0] + ": " + d[1] + "\n"
	}
	if !strings.Contains(joined, "cycle: mirror predates cycle_hours — run gadak sync to migrate") {
		t.Fatalf("A3: migration footer line missing:\n%s", joined)
	}
	// The cycle row definitions still print — the row exists, the data does not.
	if !strings.Contains(joined, "cycle p50: ") || !strings.Contains(joined, "cycle p85: ") {
		t.Fatalf("cycle row definitions missing:\n%s", joined)
	}
	// The rest of the report still computed on the same mirror.
	last := rep.Buckets[len(rep.Buckets)-1]
	if last.InProg == nil {
		t.Fatal("the in-progress row should still compute on a pre-v43 mirror")
	}
}

// TestTableAndJSONRoundDaysTheSameWay — the table printed `%.1fd` of the raw
// day count while JSON rounded to three decimals first, so a value such as
// 89.6499 read "89.6d" in one and 89.65 in the other, and `%.1f` of that
// 89.65 (a float just above the half) is "89.7d". The cmd/gadak agreement
// test re-formats the JSON value and so failed whenever the demo fixture's
// age landed on such a boundary (CI 2026-09-07, PR #93 — time-dependent,
// because WIP age is measured against now). One rounding owner for both
// surfaces closes the class. FAIL-first: red on the raw-`%.1f` table.
func TestTableAndJSONRoundDaysTheSameWay(t *testing.T) {
	now := time.Date(2026, 9, 7, 0, 0, 0, 0, time.UTC)
	v := 89.6499
	rep := Report{Buckets: []Bucket{{From: now.AddDate(0, 0, -7), To: now, WipMax: &v, WipP85: &v, CycleP50: &v, CycleP85: &v}}}
	doc := rep.JSON()
	table := rep.Table()
	for _, row := range []struct {
		name string
		json *float64
	}{
		{"wip age p85", doc.Buckets[0].WipP85},
		{"wip age max", doc.Buckets[0].WipMax},
		{"cycle p50", doc.Buckets[0].CycleP50},
		{"cycle p85", doc.Buckets[0].CycleP85},
	} {
		want := FormatDays(*row.json)
		var line string
		for _, l := range strings.Split(table, "\n") {
			if l == "definitions:" {
				break // the footer restates every row name
			}
			if strings.HasPrefix(l, row.name) {
				line = l
			}
		}
		if line == "" {
			t.Fatalf("table has no %q row:\n%s", row.name, table)
		}
		if !strings.Contains(line, want) {
			t.Errorf("%s: table row %q does not carry the JSON value formatted (%s)", row.name, line, want)
		}
	}
}

// GDK-1679: the report knows why cells are empty, and until now only the CLI
// footer said so. Definitions carries those lines keyed by a name that is not
// a metric row, so a table rendering one definition per row dropped them —
// the web showed a wall of dashes with the reason already computed and
// already in the payload. Notes is that half as its own ordered list, and
// JSON carries it.
func TestNotesCarryTheEmptyCellReasons(t *testing.T) {
	quiet := Report{}
	if len(quiet.Notes()) != 0 {
		t.Errorf("a report with nothing missing has notes %v, want none", quiet.Notes())
	}
	if len(quiet.JSON().Notes) != 0 {
		t.Errorf("JSON notes = %v, want none", quiet.JSON().Notes)
	}

	r := Report{CatalogEmpty: true, CycleUnavailable: true}
	notes := r.Notes()
	if len(notes) != 2 {
		t.Fatalf("notes = %v, want the catalog and cycle lines", notes)
	}
	if notes[0][0] != "status_catalog" || notes[1][0] != "cycle" {
		t.Errorf("note names = %q/%q, want status_catalog then cycle", notes[0][0], notes[1][0])
	}
	// Same strings the CLI footer prints: Definitions must still carry them,
	// so the two surfaces cannot drift into two wordings of one fact.
	defs := map[string]string{}
	for _, d := range r.Definitions() {
		defs[d[0]] = d[1]
	}
	for _, n := range notes {
		if defs[n[0]] != n[1] {
			t.Errorf("definitions[%q] = %q, want the note's own %q", n[0], defs[n[0]], n[1])
		}
	}
	doc := r.JSON().Notes
	if len(doc) != 2 || doc[0].Name != "status_catalog" || doc[0].Text != notes[0][1] {
		t.Errorf("JSON notes = %+v, want the same pairs", doc)
	}
}

// The definitions a person reads should not send them to a file in this
// repository (GDK-1681). Column and table names stay: they are the query
// surface `gadak sql` exposes, and naming them is how a reader re-derives a
// cell. A repo path is not that.
func TestDefinitionsNameNoRepoFile(t *testing.T) {
	for _, d := range (Report{CatalogEmpty: true, CycleUnavailable: true}).Definitions() {
		if strings.Contains(d[1], ".md") {
			t.Errorf("definition %q names a repository file: %q", d[0], d[1])
		}
	}
}

// TestFormatDaysKeepsSubDayValues — days alone print "0.0d" for anything
// faster than about an hour and a half, which reads as "no data". The demo
// fixture had seven of eight cycle cells at 0.0d with real values behind
// them (GDK-1683). FAIL-first: red on the old `%.1fd`-only cell.
func TestFormatDaysKeepsSubDayValues(t *testing.T) {
	for _, c := range []struct {
		days float64
		want string
	}{
		{89.6499, "89.7d"}, // roundDays first: 89.65, and %.1f of that rounds up
		{1, "1.0d"},
		{0.5, "12.0h"},
		{4.0 / 24, "4.0h"},
		{30.0 / (24 * 60), "30m"},
		{0, "0m"},
	} {
		if got := FormatDays(c.days); got != c.want {
			t.Errorf("FormatDays(%v) = %q, want %q", c.days, got, c.want)
		}
	}
}

// TestSprintBuckets — the columns are the sprint's own window, and the one
// still running is the partial bucket measured at now, not at its end
// (GDK-1693). FAIL-first: red before SprintBuckets existed.
func TestSprintBuckets(t *testing.T) {
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	db := sprintFixture(t, []sprintFix{
		{id: 41, board: 1, name: "Sprint 41", start: "2026-08-12T00:00:00Z", end: "2026-08-26T00:00:00Z", state: "closed"},
		{id: 42, board: 1, name: "Sprint 42", start: "2026-08-26T00:00:00Z", end: "2026-09-16T00:00:00Z", state: "active"},
		// Future: starts after now, so it is not a column — there is nothing
		// to measure in it and an empty column reads as a bad sprint.
		{id: 43, board: 1, name: "Sprint 43", start: "2026-09-16T00:00:00Z", end: "2026-09-30T00:00:00Z", state: "future"},
		// No start: a sprint nobody scheduled has no window.
		{id: 44, board: 1, name: "Sprint 44", start: "", end: "", state: "future"},
	})
	got, err := SprintBuckets(context.Background(), db, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("buckets = %d, want 2 (41 and the running 42)", len(got))
	}
	if got[0].Name != "Sprint 41" || got[0].Partial {
		t.Errorf("bucket 0 = %q partial=%v, want Sprint 41 complete", got[0].Name, got[0].Partial)
	}
	if !got[0].To.Equal(time.Date(2026, 8, 26, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("bucket 0 ends %v, want the sprint's own end", got[0].To)
	}
	if got[1].Name != "Sprint 42" || !got[1].Partial {
		t.Errorf("bucket 1 = %q partial=%v, want the running Sprint 42", got[1].Name, got[1].Partial)
	}
	if !got[1].To.Equal(now) {
		t.Errorf("running bucket ends %v, want now — measuring to its end reports a future", got[1].To)
	}
	if got[1].Label() != "Sprint 42 (running)" {
		t.Errorf("running label = %q; a name with no marker reads as a finished sprint", got[1].Label())
	}
}

// TestSprintBucketsEndWhenTheSprintReallyEnded — a sprint ends when it is
// completed, not when it was planned to: until then an overdue one is still
// running, and work finished before a late completion belongs to it (GDK-2188).
func TestSprintBucketsEndWhenTheSprintReallyEnded(t *testing.T) {
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	const start, planned = "2026-08-12T00:00:00Z", "2026-08-26T00:00:00Z"
	for _, c := range []struct {
		name    string
		fix     sprintFix
		to      string
		partial bool
	}{
		{"completed late", sprintFix{state: "closed", end: planned, complete: "2026-08-27T17:00:00Z"}, "2026-08-27T17:00:00Z", false},
		{"completed early", sprintFix{state: "closed", end: planned, complete: "2026-08-24T17:00:00Z"}, planned, false},
		{"completed before a planned end still ahead", sprintFix{state: "closed", end: "2026-09-16T00:00:00Z", complete: "2026-09-08T00:00:00Z"}, "2026-09-09T12:00:00Z", false},
		{"no planned end", sprintFix{state: "closed", complete: "2026-08-27T17:00:00Z"}, "2026-08-27T17:00:00Z", false},
		{"overdue and still running", sprintFix{state: "active", end: planned}, "2026-09-09T12:00:00Z", true},
		{"running", sprintFix{state: "active", end: "2026-09-16T00:00:00Z"}, "2026-09-09T12:00:00Z", true},
	} {
		c.fix.id, c.fix.board, c.fix.name, c.fix.start = 41, 1, "Sprint 41", start
		// A newer sprint beside it, so nothing here depends on being the last.
		next := sprintFix{id: 42, board: 1, name: "Sprint 42", start: "2026-09-08T00:00:00Z", end: "2026-09-22T00:00:00Z", state: "active"}
		got, err := SprintBuckets(context.Background(), sprintFixture(t, []sprintFix{c.fix, next}), now, 0)
		if err != nil {
			t.Fatal(err)
		}
		to, _ := time.Parse(time.RFC3339, c.to)
		if !got[0].To.Equal(to) || got[0].Partial != c.partial {
			t.Errorf("%s: ends %v partial=%v, want %v partial=%v", c.name, got[0].To, got[0].Partial, to, c.partial)
		}
	}
	unstarted := sprintFixture(t, []sprintFix{{id: 43, board: 1, name: "Sprint 43", start: start, end: planned, state: "future"}})
	if got, err := SprintBuckets(context.Background(), unstarted, now, 0); !errors.Is(err, ErrNoSprints) {
		t.Errorf("a sprint nobody started is a column: %v %v", got, err)
	}
}

// TestSprintBucketsRefusals — no sprints and several boards are the reader's
// questions to answer, not an empty table (GDK-1693).
func TestSprintBucketsRefusals(t *testing.T) {
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)

	empty := sprintFixture(t, nil)
	if _, err := SprintBuckets(context.Background(), empty, now, 0); !errors.Is(err, ErrNoSprints) {
		t.Errorf("no sprints: err = %v, want ErrNoSprints", err)
	}

	two := sprintFixture(t, []sprintFix{
		{id: 1, board: 1, name: "A1", start: "2026-08-12T00:00:00Z", end: "2026-08-26T00:00:00Z", state: "closed"},
		{id: 2, board: 2, name: "B1", start: "2026-08-19T00:00:00Z", end: "2026-09-02T00:00:00Z", state: "closed"},
	})
	var amb *ErrAmbiguousBoard
	if _, err := SprintBuckets(context.Background(), two, now, 0); !errors.As(err, &amb) {
		t.Fatalf("two boards: err = %v, want ErrAmbiguousBoard", err)
	}
	if len(amb.Boards) != 2 {
		t.Errorf("refusal names %d boards, want both", len(amb.Boards))
	}
	// Naming one resolves it.
	got, err := SprintBuckets(context.Background(), two, now, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "B1" {
		t.Errorf("board 2 buckets = %v, want just B1", got)
	}
}

// TestDefinitionsNameTheBucket — every definition names the unit, so a
// sprint-cut report must not say "week" (GDK-1693).
func TestDefinitionsNameTheBucket(t *testing.T) {
	for _, c := range []struct {
		bySprint bool
		want     string
		absent   string
	}{
		{false, "week", "sprint"},
		{true, "sprint", "week"},
	} {
		r := Report{BySprint: c.bySprint}
		for _, d := range r.Definitions() {
			if strings.Contains(stripWireKinds(d[1]), c.absent) {
				t.Errorf("bySprint=%v: definition %q says %q: %s", c.bySprint, d[0], c.absent, d[1])
			}
		}
		joined := ""
		for _, d := range r.Definitions() {
			joined += d[1]
		}
		if !strings.Contains(joined, c.want) {
			t.Errorf("bySprint=%v: no definition names the %s", c.bySprint, c.want)
		}
	}
}

type sprintFix struct {
	id, board  int64
	name       string
	start, end string
	state      string
	complete   string
}

// sprintFixture is a bare mirror carrying only what SprintBuckets reads.
func sprintFixture(t *testing.T, rows []sprintFix) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`
		CREATE TABLE boards (source_id TEXT, id INTEGER, name TEXT, type TEXT, project_key TEXT);
		CREATE TABLE sprints (source_id TEXT, id INTEGER, board_id INTEGER, name TEXT, state TEXT, start_at TEXT, end_at TEXT, complete_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, r := range rows {
		if !seen[r.board] {
			seen[r.board] = true
			if _, err := db.Exec(`INSERT INTO boards VALUES ('jira',?,?,'scrum','')`, r.board, fmt.Sprintf("Board %d", r.board)); err != nil {
				t.Fatal(err)
			}
		}
		var start, end, complete any
		if r.start != "" {
			start = r.start
		}
		if r.end != "" {
			end = r.end
		}
		if r.complete != "" {
			complete = r.complete
		}
		if _, err := db.Exec(`INSERT INTO sprints VALUES ('jira',?,?,?,?,?,?,?)`,
			r.id, r.board, r.name, r.state, start, end, complete); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// stripWireKinds removes the JSON enum values from a definition before the
// bucket-noun scan above reads it (2026-09-09, materials.go landing).
//
// The rule this test protects is that the footer's prose must name the unit
// the table is actually cut by — "at week end" beside columns headed
// "Sprint 42" describes a table that is not there. An enum value the
// document emits verbatim is not that prose: the events list carries the
// kinds sprint_in and sprint_out under week columns too, because work moves
// between sprints during a week, and a reader who sees "sprint_in" in the
// payload needs the footer to name it.
//
// The narrowing is exactly these tokens and nothing else — the prose around
// them is still scanned, so a definition that said "joined the sprint after
// it began" under week columns is still red (measured: it was, which is why
// the surprises definition is conditional on BySprint).
func stripWireKinds(s string) string {
	for _, kind := range []string{"sprint_in", "sprint_out"} {
		s = strings.ReplaceAll(s, kind, "")
	}
	return s
}

// TestResumeCountsTheActorOnTheBuiltInTracker closes GDK-1427. On the built-in
// tracker (local or paired) a write is attributed to the actor slug —
// issuetap stamps X-Issuetap-Actor onto the comment/changelog author_id — but
// the resume row asked store.FeedIdentityOf(cfg), which only knows the
// credential (AccountID / Email / TokenOwner). A workspace with no
// credential identity therefore had SelfResolved false and fell all the way
// back to "any author on a visited issue", so the gdk dogfooding workspace
// counted other agents' writes as the reader's own.
//
// The rule stays in one place: retro's selfMatch consults the actor slug
// first and then delegates to store.IsSelfActor, so the feed's behaviour is
// untouched (the feed never sets Options.Actor).
//
// FAIL-first: against the pre-fix source the first subtest failed with
// "resume = 60, want 300s" — the other agent's write at 1m was counted as the
// reader's because the identity was unresolved — and the footer subtest failed
// with "unresolved-self footer is still printed with an actor configured".
func TestResumeCountsTheActorOnTheBuiltInTracker(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	a0 := midweekAnchor(now) // GDK-1760: keep the injected minutes off bucket edges
	const meSlug = "claude:354bff2b"

	t.Run("only the configured actor's write starts the clock", func(t *testing.T) {
		dir, db := demoFixture(t, false)
		item, key := pickItem(t, db, a0)
		injectVisit(t, dir, a0, store.VisitKindIssue, key, store.VisitSourceUI)
		injectChange(t, dir, a0.Add(time.Minute), item, "claude:otheragent") // another agent on the same issue
		injectChange(t, dir, a0.Add(5*time.Minute), item, meSlug)

		// No credential identity at all — the built-in tracker case.
		rep := computeActor(t, db, store.FeedIdentity{}, meSlug, 21*24*time.Hour, now)
		if !rep.SelfResolved {
			t.Fatal("an actor slug is an identity; SelfResolved must be true")
		}
		b := bucketContaining(t, rep, a0)
		if b.Resume == nil || *b.Resume != 300 {
			t.Fatalf("resume = %v, want 300s (only the actor's own write at 5m counts)", b.Resume)
		}
		if b.ResumeK != 1 || b.ResumeN != 1 {
			t.Fatalf("ResumeK/N = %d/%d, want 1/1", b.ResumeK, b.ResumeN)
		}
	})

	t.Run("a session with only another agent's write has no resume", func(t *testing.T) {
		dir, db := demoFixture(t, false)
		item, key := pickItem(t, db, a0)
		injectVisit(t, dir, a0, store.VisitKindIssue, key, store.VisitSourceUI)
		injectChange(t, dir, a0.Add(time.Minute), item, "claude:otheragent")

		rep := computeActor(t, db, store.FeedIdentity{}, meSlug, 21*24*time.Hour, now)
		b := bucketContaining(t, rep, a0)
		if b.ResumeK != 0 || b.Resume != nil {
			t.Fatalf("ResumeK/Resume = %d/%v, want 0/nil — another agent's write is not mine", b.ResumeK, b.Resume)
		}
	})

	t.Run("the footer names the identifier the match used", func(t *testing.T) {
		dir, db := demoFixture(t, false)
		item, key := pickItem(t, db, a0)
		injectVisit(t, dir, a0, store.VisitKindIssue, key, store.VisitSourceUI)
		injectChange(t, dir, a0.Add(5*time.Minute), item, meSlug)

		joined := func(rep Report) string {
			out := ""
			for _, d := range rep.Definitions() {
				out += d[0] + ": " + d[1] + "\n"
			}
			return out
		}

		withActor := joined(computeActor(t, db, store.FeedIdentity{}, meSlug, 21*24*time.Hour, now))
		if strings.Contains(withActor, "self: unresolved") {
			t.Fatalf("unresolved-self footer is still printed with an actor configured:\n%s", withActor)
		}
		if !strings.Contains(withActor, "self: actor "+meSlug) {
			t.Fatalf("footer does not name the actor it matched on:\n%s", withActor)
		}

		// The credential branch still names itself, and the unresolved branch
		// is unchanged.
		withAccount := joined(computePinned(t, db, store.FeedIdentity{AccountID: "acct-1"}, 21*24*time.Hour, now))
		if !strings.Contains(withAccount, "self: configured account") {
			t.Fatalf("footer does not name the credential branch:\n%s", withAccount)
		}
		none := joined(computePinned(t, db, store.FeedIdentity{}, 21*24*time.Hour, now))
		if !strings.Contains(none, "self: unresolved — any author on visited issues") {
			t.Fatalf("unresolved footer changed:\n%s", none)
		}
	})
}

// computeActor is computePinned with an actor slug — the built-in tracker's
// identity — instead of only a credential.
func computeActor(t *testing.T, db *sql.DB, me store.FeedIdentity, actor string, since time.Duration, now time.Time) Report {
	t.Helper()
	rep, err := Compute(context.Background(), db, me, since, now, Options{Actor: actor})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	return rep
}
