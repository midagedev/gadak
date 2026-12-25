package main

// gadak retro — contract ↔ assertion map. Each clause of the delegation spec
// names its test here (or the package that owns it), two assertions minimum:
// the happy path and the violation or boundary beside it.
//
//	C1 table and --json agree on demo.db, byte-identical
//	   after the move to internal/retro (plus the keys
//	   object)                               → TestRetroDemoDBTableAndJSONAgree
//	C2 every count equals its key set's
//	   length                                → internal/retro TestRetroCountsEqualKeyLengths
//	   (and per-bucket in JSON here)
//	C3 --open reuses the views open --keys path → TestRetroOpenCell +
//	   views_test.go TestViewsOpenKeysJSON (unchanged and green)
//	C4 no display-name keying                 → internal/retro TestRetroSourceKeysNeverOnDisplayName
//	C5 definitions every run, no second
//	   person in the output                   → TestRetroDefinitionsAndGrammar
//	C6 --since validation, --json shape,
//	   unknown flag is a usage error          → TestRetroSinceValidation (+ shape in C1)
//	C7 a V6 local.db migrates to 7             → internal/store TestLocalV6MigratesToV7KeepsOldRows
//	C8 help and usage cover retro              → help_test.go TestHelpCoversAllCommands,
//	                                            TestUsageListsEveryCommand

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/retro"
)

// retroRows are the row names of the table and the keys of one JSON bucket,
// in print order. Nine since the flow round (2026-09-07): wip age max beside
// p85, cycle p50/p85 after closed.
var retroRows = []string{
	"sessions", "resume (median)", "wip age p85", "wip age max",
	"in progress", "closed", "cycle p50", "cycle p85", "mismatch",
}

// retroSeedCatalog fills status_catalog the way a sync does, from the issues
// rows themselves. The shipped demo fixture carries zero rows; the closed and
// dual-method tests need the mapping.
func retroSeedCatalog(t *testing.T) {
	t.Helper()
	path := filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT OR IGNORE INTO status_catalog (source_id, status_id, category)
		SELECT DISTINCT it.source_id, i.status_id, i.status_category
		FROM issues i JOIN items it ON it.id = i.item_id
		WHERE i.status_id IS NOT NULL AND i.status_id <> ''`); err != nil {
		t.Fatalf("seed status_catalog: %v", err)
	}
}

// retroOpenRO is a read-only handle on the fixture mirror for hand SQL.
func retroOpenRO(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db")
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// retroFixtureNow is the instant the demo fixture was generated at — its
// newest updated_at, the same anchor internal/snapshot's fixtureNow reads.
func retroFixtureNow(t *testing.T) time.Time {
	t.Helper()
	var s string
	if err := retroOpenRO(t).QueryRow(`SELECT MAX(updated_at) FROM issues_raw`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse(config.ISOMilli, s)
	if err != nil {
		t.Fatalf("fixture max updated_at %q: %v", s, err)
	}
	return now.UTC()
}

// retroJSON runs gadak retro --json and decodes the document.
func retroJSON(t *testing.T, args []string) (buckets []map[string]any, defs map[string]string) {
	t.Helper()
	out, err := capture(t, func() error { return cmdRetro(args) })
	if err != nil {
		t.Fatalf("retro %v: %v\n%s", args, err, out)
	}
	var doc struct {
		Buckets     []map[string]any  `json:"buckets"`
		Definitions map[string]string `json:"definitions"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("retro --json decode: %v\n%s", err, out)
	}
	if len(doc.Buckets) == 0 {
		t.Fatalf("no buckets in --json output:\n%s", out)
	}
	return doc.Buckets, doc.Definitions
}

// retroTable runs the text table.
func retroTable(t *testing.T, args []string) string {
	t.Helper()
	out, err := capture(t, func() error { return cmdRetro(args) })
	if err != nil {
		t.Fatalf("retro %v: %v\n%s", args, err, out)
	}
	return out
}

func TestRetroDemoDBTableAndJSONAgree(t *testing.T) {
	sqlDemoHome(t)

	table := retroTable(t, []string{})
	jsonBuckets, jsonDefs := retroJSON(t, []string{"--json"})

	lines := strings.Split(strings.TrimSuffix(table, "\n"), "\n")
	defIdx := -1
	for i, l := range lines {
		if l == "definitions:" {
			defIdx = i
		}
	}
	if defIdx < 0 {
		t.Fatalf("table has no definitions footer:\n%s", table)
	}
	grid := make([][]string, 0, defIdx)
	for _, l := range lines[:defIdx] {
		grid = append(grid, regexp.MustCompile(`\s{2,}`).Split(strings.TrimRight(l, " "), -1))
	}
	if len(grid) != 1+len(retroRows) {
		t.Fatalf("want header + %d metric rows, got %d rows:\n%s", len(retroRows), len(grid), table)
	}

	header := grid[0]
	if header[0] != "metric" || header[len(header)-1] != "change" {
		t.Fatalf("header must start with metric and end with change: %v", header)
	}
	if got := len(header) - 2; got != len(jsonBuckets) {
		t.Fatalf("table has %d bucket columns, JSON has %d buckets", got, len(jsonBuckets))
	}
	// The last bucket is the current partial week: 09-01..now.
	if !strings.HasSuffix(header[len(header)-2], "..now") {
		t.Fatalf("last bucket column should end in ..now: %v", header)
	}
	// Row order is part of the contract.
	for i, name := range retroRows {
		if grid[i+1][0] != name {
			t.Fatalf("row %d is %q, want %q", i+1, grid[i+1][0], name)
		}
	}
	// Every bucket starts on a Monday, local time.
	for _, b := range jsonBuckets {
		from, ok := b["from"].(string)
		if !ok {
			t.Fatalf("bucket from missing: %v", b)
		}
		ts, err := time.Parse(time.RFC3339, from)
		if err != nil {
			t.Fatalf("bucket from %q is not RFC3339: %v", from, err)
		}
		if ts.Weekday() != time.Monday {
			t.Fatalf("bucket from %s is a %s, want Monday", from, ts.Weekday())
		}
	}
	// JSON bucket shape: from/to/partial + the nine rows + the keys object,
	// and the eight material lists beside them (internal/retro/materials.go).
	// The count is asserted so a field added on one surface and forgotten on
	// the other is caught here rather than by the web reading a null.
	first := jsonBuckets[0]
	materialKeys := []string{"events", "surprises", "closed_by_type", "closed_by_epic",
		"unplanned", "cycle_points", "seen_not_moved", "moved_not_seen"}
	// mismatch_comments rides the same census: an array always present —
	// empty, never null — so a reader iterates without a nil check, like the
	// material lists. One entry per counted mismatch comment, each naming the
	// issue key, the matched word and the stamp (GDK-1943).
	materialKeys = append(materialKeys, "mismatch_comments")
	// events_truncated is omitempty: present only on a bucket past the cap,
	// which the demo fixture is not, so it is dropped before the count rather
	// than making this assertion depend on how busy the fixture is.
	delete(first, "events_truncated")
	if want := 13 + len(materialKeys); len(first) != want {
		t.Fatalf("bucket object has %d keys, want %d: %v", len(first), want, first)
	}
	for _, name := range append(append([]string{"from", "to", "partial", "keys"}, retroRows...), materialKeys...) {
		if _, ok := first[name]; !ok {
			t.Fatalf("bucket object lacks key %q: %v", name, first)
		}
	}
	keysObj, ok := first["keys"].(map[string]any)
	if !ok {
		t.Fatalf("keys is not an object: %v", first["keys"])
	}
	for _, name := range []string{"closed", "in progress", "mismatch", "cycle"} {
		if _, ok := keysObj[name].([]any); !ok {
			t.Fatalf("keys object lacks array %q: %v", name, keysObj)
		}
	}

	// Cell-by-cell: the table and the JSON document are the same numbers,
	// and every count is the length of its key array (C2 over the wire).
	resumeSuffix := regexp.MustCompile(` \([0-9]+ of [0-9]+\)$`)
	rowByName := map[string][]string{}
	for _, row := range grid[1:] {
		rowByName[row[0]] = row
	}
	for bi, b := range jsonBuckets {
		cell := func(row string) string { return rowByName[row][bi+1] }
		num := func(key string) (float64, bool) {
			v, ok := b[key].(float64)
			return v, ok
		}
		if v, ok := num("sessions"); !ok || cell("sessions") != strconv.Itoa(int(v)) {
			t.Fatalf("bucket %d sessions: table %q vs JSON %v", bi, cell("sessions"), b["sessions"])
		}
		if v, ok := num("mismatch"); !ok || cell("mismatch") != strconv.Itoa(int(v)) {
			t.Fatalf("bucket %d mismatch: table %q vs JSON %v", bi, cell("mismatch"), b["mismatch"])
		}
		resumeCell := resumeSuffix.ReplaceAllString(cell("resume (median)"), "")
		if v, ok := num("resume (median)"); ok && resumeCell != retro.FormatSeconds(v) ||
			!ok && resumeCell != "—" {
			t.Fatalf("bucket %d resume: table %q vs JSON %v", bi, resumeCell, b["resume (median)"])
		}
		if v, ok := num("wip age p85"); ok && cell("wip age p85") != retro.FormatDays(v) ||
			!ok && cell("wip age p85") != "—" {
			t.Fatalf("bucket %d wip: table %q vs JSON %v", bi, cell("wip age p85"), b["wip age p85"])
		}
		// wip age max and the cycle pair print through the same formatter
		// as p85 — days, or hours/minutes under a day (GDK-1683).
		// FAIL-first (2026-09-07): before the rows existed the table lacked
		// them and this loop indexed a nil row.
		for _, row := range []string{"wip age max", "cycle p50", "cycle p85"} {
			c := cell(row)
			if v, ok := num(row); ok && c != retro.FormatDays(v) || !ok && c != "—" {
				t.Fatalf("bucket %d %s: table %q vs JSON %v", bi, row, c, b[row])
			}
		}
		for _, row := range []string{"in progress", "closed"} {
			c := cell(row)
			if v, ok := num(row); ok && c != strconv.Itoa(int(v)) || !ok && c != "—" {
				t.Fatalf("bucket %d %s: table %q vs JSON %v", bi, row, c, b[row])
			}
		}
		keys := b["keys"].(map[string]any)
		keyLen := func(name string) int { return len(keys[name].([]any)) }
		if v, ok := num("closed"); ok && keyLen("closed") != int(v) && keyLen("closed") != retro.MaxJSONKeys {
			t.Fatalf("bucket %d closed = %d, %d keys", bi, int(v), keyLen("closed"))
		}
		if v, ok := num("in progress"); ok && keyLen("in progress") != int(v) && keyLen("in progress") != retro.MaxJSONKeys {
			t.Fatalf("bucket %d in progress = %d, %d keys", bi, int(v), keyLen("in progress"))
		}
		if v, ok := num("mismatch"); !ok || keyLen("mismatch") != int(v) && keyLen("mismatch") != retro.MaxJSONKeys {
			t.Fatalf("bucket %d mismatch = %d, %d keys", bi, int(v), keyLen("mismatch"))
		}
		// cycle: no count field — the keys array IS the sample list, so the
		// values exist exactly when it is non-empty.
		_, p50 := b["cycle p50"].(float64)
		if p50 != (keyLen("cycle") > 0) {
			t.Fatalf("bucket %d: cycle p50 present=%v with %d cycle keys", bi, p50, keyLen("cycle"))
		}
	}

	// The footer defines every row, every run (C5), with the same strings the
	// JSON document carries.
	footer := lines[defIdx+1:]
	for _, name := range retroRows {
		found := false
		for _, l := range footer {
			if strings.HasPrefix(l, name+": ") {
				found = true
				if jsonDefs[name] != strings.TrimPrefix(l, name+": ") {
					t.Fatalf("definition of %q differs between table and JSON", name)
				}
			}
		}
		if !found {
			t.Fatalf("definitions footer lacks a line for %q:\n%s", name, table)
		}
	}
}

func TestRetroClosedAndWipMatchHandSQL(t *testing.T) {
	sqlDemoHome(t)
	retroSeedCatalog(t)

	// One clock for both sides. retro reads retroNow(); the wip-age hand
	// query below binds the same instant. With julianday('now') on the SQL
	// side the two readings were milliseconds apart, and whenever the p85
	// age sat within that gap of an x.x5 day boundary round(days, 1) landed
	// on different tenths — FAIL-first is CI run 34172962018 on 52c28d35
	// ("retro 79.5, RECIPES hand SQL 79.4"), a docs-only commit (GDK-1594).
	// Millisecond truncation because ISOMilli is what SQLite gets to parse.
	//
	// And that clock is the fixture's, not the wall's: the 8w window below
	// must reach the fixture's closures, and examples/demo.db stopped moving
	// at its own generation instant. Anchored on time.Now() the window slid
	// past the last resolved_at and the test went red with no commit
	// touching it (GDK-2078; the class is GDK-1881).
	fixedNow := retroFixtureNow(t)
	retroNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { retroNow = time.Now })

	// The hand queries of docs/RECIPES.md ## Retro, kept character for
	// character beside the retro implementation that must agree with them.
	const handClosedSQL = `select count(distinct c.item_id) as closed
from changelog c
join items it on it.id = c.item_id
join status_catalog done
  on done.source_id = it.source_id and done.status_id = c.to_id
 and done.category = 'done'
left join status_catalog prev
  on prev.source_id = it.source_id and prev.status_id = c.from_id
 and prev.category = 'done'
where c.field = 'status'
  and c.at >= ?
  and c.at <  ?
  and prev.status_id is null`
	// RECIPES.md says julianday('now'); the test binds the pinned instant in
	// its place, which is the only difference from the doc's text.
	const handWipSQL = `with ages as (
  select julianday(?) - julianday(coalesce(status_changed_at, started_at, updated_at)) as days
  from issues_full
  where status_category = 'inprogress'
)
select round(days, 1) as wip_age_p85
from ages
order by days
limit 1 offset ((85 * (select count(*) from ages) + 99) / 100 - 1)`
	// The cycle p85 hand query of the same section, with the week bounds as
	// parameters (the doc pins a literal finished week; the shape is the
	// same). reopen_count = 0 is the sample rule — see the footer.
	const handCycleSQL = `with cycles as (
  select cycle_hours / 24.0 as days
  from issues
  where resolved_at >= ?
    and resolved_at <  ?
    and cycle_hours is not null
    and reopen_count = 0
)
select round(days, 1) as cycle_p85_days, (select count(*) from cycles) as samples
from cycles
order by days
limit 1 offset ((85 * (select count(*) from cycles) + 99) / 100 - 1)`

	buckets, _ := retroJSON(t, []string{"--since", "8w", "--json"})
	if len(buckets) < 2 {
		t.Fatalf("8w should reach more than one bucket, got %d", len(buckets))
	}
	db := retroOpenRO(t)
	cycleWeeks := 0
	for bi, b := range buckets {
		from, err := time.Parse(time.RFC3339, b["from"].(string))
		if err != nil {
			t.Fatalf("bucket %d from: %v", bi, err)
		}
		to, err := time.Parse(time.RFC3339, b["to"].(string))
		if err != nil {
			t.Fatalf("bucket %d to: %v", bi, err)
		}
		// Week edges are local midnight; the mirror stores UTC, so the hand
		// query states the bound in UTC ISOMilli.
		var hand int
		if err := db.QueryRow(handClosedSQL,
			from.UTC().Format(config.ISOMilli), to.UTC().Format(config.ISOMilli)).Scan(&hand); err != nil {
			t.Fatalf("bucket %d hand closed query: %v", bi, err)
		}
		got, ok := b["closed"].(float64)
		if !ok {
			t.Fatalf("bucket %d closed is null in JSON, hand SQL says %d", bi, hand)
		}
		if int(got) != hand {
			t.Fatalf("bucket %d closed: retro %d, RECIPES hand SQL %d", bi, int(got), hand)
		}

		// Cycle p85 against the hand query, count first: a zero-sample week
		// returns no row at all (an empty CTE has nothing to OFFSET into),
		// and there the JSON cell is null with no keys. FAIL-first
		// (2026-09-07): before the cycle rows existed this block had nothing
		// to read.
		var handDays sql.NullFloat64
		var samples int
		if err := db.QueryRow(handCycleSQL,
			from.UTC().Format(config.ISOMilli), to.UTC().Format(config.ISOMilli)).
			Scan(&handDays, &samples); err == sql.ErrNoRows {
			samples = 0
		} else if err != nil {
			t.Fatalf("bucket %d hand cycle query: %v", bi, err)
		}
		keys := b["keys"].(map[string]any)
		keyLen := len(keys["cycle"].([]any))
		if samples == 0 {
			if _, ok := b["cycle p85"].(float64); ok || keyLen != 0 {
				t.Fatalf("bucket %d: hand SQL found no cycle samples but p85=%v with %d keys",
					bi, b["cycle p85"], keyLen)
			}
			continue
		}
		cycleWeeks++
		gotCycle, ok := b["cycle p85"].(float64)
		if !ok {
			t.Fatalf("bucket %d: hand SQL found %d cycle samples, JSON cell is null", bi, samples)
		}
		if keyLen != samples && keyLen != retro.MaxJSONKeys {
			t.Fatalf("bucket %d: %d cycle samples, %d keys", bi, samples, keyLen)
		}
		// Same comparison policy as the wip axis below: tolerance to the
		// hand SQL's round(days, 1), not equality of re-rounded strings.
		// The old form cut both sides to a tenth with different tie-breaks
		// — Go's %.1f on roundDays' 3dp answer against SQLite's round(x, 1)
		// — and a p85 sitting on an x.x5 boundary split the strings while
		// the values agreed to the doc's own rounding width (GDK-1642;
		// wip's recorded incident: retro 78.3500 vs hand 78.4000). No
		// natural cycle red exists yet — the cycle day count is fixed by
		// resolved_at−started_at, so it only moves on a fixture regen —
		// but the mechanics are measured: 975 of 200,000 adversarial
		// near-boundary values split the old strings, 0 of 200,000 exceed
		// this tolerance. See TestRetroCycleAgreementIgnoresRoundingTiebreaks.
		if math.Abs(gotCycle-handDays.Float64) > 0.05+1e-9 {
			t.Fatalf("bucket %d cycle p85: retro %.4f, RECIPES hand SQL %.4f", bi, gotCycle, handDays.Float64)
		}
	}
	if cycleWeeks == 0 {
		t.Fatal("no bucket in an 8w window carries cycle samples; the hand-cycle comparison is vacuous on this fixture")
	}
	// Current week wip age p85 against the hand query, one decimal.
	var handWip sql.NullFloat64
	if err := db.QueryRow(handWipSQL, fixedNow.Format(config.ISOMilli)).Scan(&handWip); err != nil || !handWip.Valid {
		t.Fatalf("hand wip query: %v valid=%v", err, handWip.Valid)
	}
	last := buckets[len(buckets)-1]
	gotWip, ok := last["wip age p85"].(float64)
	if !ok {
		t.Fatalf("current bucket wip age p85 is null in JSON: %v", last)
	}
	// Agreement to within half a tenth of a day, not equality of the
	// rounded strings. Both sides compute the same quantity from the same
	// pinned instant, but through different float paths — Go's arithmetic
	// and SQLite's julianday() — so a p85 age sitting on an x.x5 boundary
	// rounds to different tenths while the values agree to nine decimals.
	// The demo fixture ages every day, so that boundary is crossed on some
	// dates and not others: pinning the clock (above) removed the skew but
	// not the boundary. Twice red on commits that could not have caused it
	// — CI run 34172962018 on 52c28d35, a docs-only commit, and CI run
	// 34225385207 on 0e9519b2, which changed only Jira REST paths.
	// Tolerance is the contract the doc actually states; string equality
	// was a proxy for it that fails only at rounding boundaries (GDK-1642).
	//
	// The bound is inclusive, and that is the whole of it: the hand query is
	// RECIPES.md's text, which ends in `round(days, 1)`, so its answer is a
	// tenth and the largest honest gap to an unrounded value is exactly 0.05
	// — reached whenever the p85 age lands on an x.x5. An exclusive `>= 0.05`
	// therefore called the doc's own rounding a disagreement: measured
	// 2026-09-09 on a regenerated fixture, retro 78.3500 against the hand
	// query's round-to-78.4000, the same number twice. The epsilon is for the
	// float path (Go arithmetic vs SQLite julianday), which is nine decimals
	// wide, not five.
	if math.Abs(gotWip-handWip.Float64) > 0.05+1e-9 {
		t.Fatalf("wip age p85: retro %.4f, RECIPES hand SQL %.4f", gotWip, handWip.Float64)
	}
}

// TestRetroCycleAgreementIgnoresRoundingTiebreaks pins why the cycle-p85
// comparison above is a tolerance and not equality of one-decimal strings
// (GDK-1642): the two float paths round ties differently. The value below is
// a measured split — 94.749799999999993361 days is the first of 975 in
// 200,000 adversarial near-boundary values whose two representations
// disagree as strings. retro's roundDays lands on 94.75, which Go prints as
// "94.8"; the hand SQL's SQLite round(x, 1) answers 94.7. Same quantity,
// gap exactly the doc's own rounding width — the string form called that a
// disagreement; the tolerance correctly does not. The cycle axis has no
// recorded natural red (its day count is fixed by resolved_at−started_at,
// unlike wip which ages daily), so this pin is the axis' FAIL-first: the
// pre-fix expression run on this exact pair fails, which is the incident
// wip already had for real.
func TestRetroCycleAgreementIgnoresRoundingTiebreaks(t *testing.T) {
	const raw = 94.749799999999993361
	roundDays := math.Round(raw*1000) / 1000 // internal/retro roundDays
	if roundDays != 94.75 {
		t.Fatalf("pin drifted: roundDays(%v) = %v, want 94.75 — re-measure the pair", raw, roundDays)
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hand float64
	if err := db.QueryRow("SELECT round(?, 1)", raw).Scan(&hand); err != nil {
		t.Fatal(err)
	}
	if hand != 94.7 {
		t.Fatalf("pin drifted: SQLite round(%v, 1) = %v, want 94.7 — re-measure the pair", raw, hand)
	}
	// The divergence this test exists for: the two one-decimal strings of
	// the same quantity differ. If this ever stops holding, Go's %.1f or
	// the driver's SQLite changed tie behavior and the pin above is stale.
	if fmt.Sprintf("%.1f", roundDays) == fmt.Sprintf("%.1f", hand) {
		t.Fatalf("pin drifted: %.1f and %.1f now agree at the tie — re-measure the pair", roundDays, hand)
	}
	// And the comparison policy the bucket loop uses does not.
	if math.Abs(roundDays-hand) > 0.05+1e-9 {
		t.Fatalf("tolerance must accept the doc's own rounding width: |%.17g−%.17g| = %.17g", roundDays, hand, math.Abs(roundDays-hand))
	}
}

func TestRetroDefinitionsAndGrammar(t *testing.T) {
	sqlDemoHome(t)
	table := retroTable(t, []string{"--since", "8w"})

	// C5 second person: the instrument speaks about the work, never to a person.
	second := regexp.MustCompile(`(?i)\b(you|your)\b`)
	if loc := second.FindString(table); loc != "" {
		t.Fatalf("table output contains %q: %s", loc, table)
	}
	if !strings.Contains(table, "definitions:") {
		t.Fatalf("definitions footer missing:\n%s", table)
	}
	// Every row name carries a definition, printed under the numbers.
	for _, name := range retroRows {
		if !strings.Contains(table, name+": ") {
			t.Fatalf("definition for %q missing from the footer:\n%s", name, table)
		}
	}
	// The heuristic row says it is one, in the footer, every run. The
	// wording follows the rule: since the guards landed (2026-09-06) the
	// match is a standing-alone done word with negations and quotes
	// excluded, not plain containment, and a reader deciding whether to
	// trust the count needs the footer to say so.
	//
	// Assertion edit, 2026-09-07 recency guard round: the definition gained
	// a staleness clause ("only comments newer than the issue's last status
	// change count"), so the sentence no longer ends at "excluded" and the
	// pinned substring drops its closing paren. Derivation: the footer must
	// state every guard the count applies (G7), and recency is now one of
	// them. FAIL-first against the pre-change source: this edited assertion
	// fails there — "only comments newer than" appears in no footer the old
	// Definitions() could print, and the old paren-terminated form is what
	// the previous assertion pinned.
	if !strings.Contains(table, "(heuristic: ") || !strings.Contains(table, "negations and quoted text excluded") ||
		!strings.Contains(table, "only comments newer than the issue's last status change count)") {
		t.Fatalf("mismatch heuristic footer missing:\n%s", table)
	}
}

func TestRetroSinceValidation(t *testing.T) {
	valid := map[string]time.Duration{
		"1d":   24 * time.Hour,
		"14d":  14 * 24 * time.Hour,
		"1w":   7 * 24 * time.Hour,
		"52w":  364 * 24 * time.Hour,
		"365d": 365 * 24 * time.Hour,
		" 8w ": 56 * 24 * time.Hour, // surrounding space is trimmed
	}
	for in, want := range valid {
		got, err := retro.ParseSince(in)
		if err != nil || got != want {
			t.Errorf("retro.ParseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"3x", "", "0d", "366d", "53w", "14", "d", "-1d", "1.5d", "w"} {
		if got, err := retro.ParseSince(in); err == nil {
			t.Errorf("retro.ParseSince(%q) = %v, want an error", in, got)
		}
	}

	sqlDemoHome(t)
	out, err := capture(t, func() error { return cmdRetro([]string{"--since", "3x"}) })
	if err == nil || !strings.Contains(err.Error(), `run "gadak retro --help" for examples`) {
		t.Fatalf("--since 3x should be a usage error pointing at --help, got %v (out %q)", err, out)
	}
	out, err = capture(t, func() error { return cmdRetro([]string{"--bogus"}) })
	if err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("--bogus should be an unknown-flag error, got %v (out %q)", err, out)
	}
	// A positional argument is refused too: retro reads the workspace, not args.
	out, err = capture(t, func() error { return cmdRetro([]string{"week"}) })
	if err == nil || !strings.Contains(err.Error(), retroUsageLine) {
		t.Fatalf("positional arg should hit the usage line, got %v (out %q)", err, out)
	}
}

// TestRetroSessionGapValidation — contract ↔ assertion map:
//
//	A1 ParseSessionGap accepts the valid set, trimmed input included
//	A2 every rejection names both bounds (5m and 24h), whichever wall it hit
//	A3 --session-gap 1m through the CLI is a usage error, same sentence
//	A4 --session-gap 45m runs and the footer prints the effective gap
//
// FAIL-first: before the flag existed the CLI died on the unknown flag; a
// compute with the guard missing would have counted 5m reads at the 30m
// split (see internal/retro TestRetroSessionGapParameter).
func TestRetroSessionGapValidation(t *testing.T) {
	valid := map[string]time.Duration{
		"30m":   30 * time.Minute,
		"90m":   90 * time.Minute,
		"1h30m": 90 * time.Minute, // two spellings, one duration
		"1h":    time.Hour,
		"5m":    5 * time.Minute,
		"24h":   24 * time.Hour,
		" 45m ": 45 * time.Minute, // surrounding space is trimmed
	}
	for in, want := range valid {
		got, err := retro.ParseSessionGap(in)
		if err != nil || got != want {
			t.Errorf("retro.ParseSessionGap(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"1m", "4m59s", "25h", "24h1s", "abc", "", "0m", "-30m", "1"} {
		got, err := retro.ParseSessionGap(in)
		if err == nil {
			t.Errorf("retro.ParseSessionGap(%q) = %v, want an error", in, got)
			continue
		}
		// A2 — both walls named, so the value says which one it hit.
		if !strings.Contains(err.Error(), "5m") || !strings.Contains(err.Error(), "24h") {
			t.Errorf("ParseSessionGap(%q) rejection must name 5m and 24h: %q", in, err.Error())
		}
	}

	sqlDemoHome(t)
	out, err := capture(t, func() error { return cmdRetro([]string{"--session-gap", "1m"}) })
	if err == nil || !strings.Contains(err.Error(), "bounded to 5m..24h") {
		t.Fatalf("--session-gap 1m should be a usage error naming the bounds, got %v (out %q)", err, out)
	}
	// A4 — the run succeeds and the definitions carry the told gap, not 30m.
	buckets, defs := retroJSON(t, []string{"--session-gap", "45m", "--json"})
	if !strings.Contains(defs["sessions"], "exceeds 45m") {
		t.Fatalf("--session-gap 45m definitions line: %q", defs["sessions"])
	}
	if len(buckets) == 0 {
		t.Fatal("retro --json returned no buckets")
	}
}

// TestRetroOpenCell is Part B: --open follows one cell to the issues behind
// it through the views open --keys path (C3). FAIL-first: before this round
// the flag did not exist and every subtest died on the unknown flag.
func TestRetroOpenCell(t *testing.T) {
	// GDK-1741: this test walks the real `views open --keys` tail, whose
	// last step is `open -a Gadak` / `open gadak://…` when no serve answers.
	// Left unstubbed it launched the installed desktop app from `go test`
	// and never closed it — a gadak-desktop with this test's temp
	// GADAK_HOME was found alive three days later, competing for the
	// one-shot focus hash with the recording rig. Its start time (2026-09-06
	// 21:19) dates the launch to this test's first revision (4210295f);
	// the tree of 2026-09-10 no longer launches — the guard is green here —
	// so this is the lock that turns the next such regression into a red
	// test instead of a GUI process nobody can see.
	forbidLaunches(t)
	t.Run("--week without --open is a usage error", func(t *testing.T) {
		out, err := capture(t, func() error { return cmdRetro([]string{"--week", "1"}) })
		if err == nil || !strings.Contains(err.Error(), "--week only applies to --open") {
			t.Fatalf("--week alone: %v (out %q)", err, out)
		}
	})
	t.Run("--no-open without --open is a usage error", func(t *testing.T) {
		out, err := capture(t, func() error { return cmdRetro([]string{"--no-open"}) })
		if err == nil || !strings.Contains(err.Error(), "--no-open only applies to --open") {
			t.Fatalf("--no-open alone: %v (out %q)", err, out)
		}
	})
	t.Run("--open value is validated naming the four cells", func(t *testing.T) {
		out, err := capture(t, func() error { return cmdRetro([]string{"--open", "bogus"}) })
		// The value list grew its fourth entry with the cycle rows
		// (2026-09-07); the full list is the assertion so a future fifth
		// cannot quietly shrink this error back down. The sprint membership
		// pair joined the cells (GDK-1846, 2026-09-16) and the pin moved with
		// the enum — the red run of the old pin against the new list is
		// scratch/t1846-cmd-pin-red.txt.
		if err == nil || !strings.Contains(err.Error(), "closed, in-progress, sprint-done, sprint-in-progress, mismatch, cycle") {
			t.Fatalf("--open bogus: %v (out %q)", err, out)
		}
	})
	t.Run("week out of range names the range", func(t *testing.T) {
		sqlDemoHome(t)
		out, err := capture(t, func() error { return cmdRetro([]string{"--open", "closed", "--week", "5"}) })
		// The range's top depends on the weekday the test runs on; the error
		// must name the range and the offending week, whatever the top is.
		if err == nil || !strings.Contains(err.Error(), "--week 5 is out of range 0..") {
			t.Fatalf("out of range: %v (out %q)", err, out)
		}
	})
	t.Run("--json --open prints the keys document only", func(t *testing.T) {
		sqlDemoHome(t)
		out, err := capture(t, func() error {
			return cmdRetro([]string{"--open", "in-progress", "--json"})
		})
		if err != nil {
			t.Fatalf("open --json: %v\n%s", err, out)
		}
		var doc struct {
			Metric string   `json:"metric"`
			Week   int      `json:"week"`
			Keys   []string `json:"keys"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("keys document decode: %v\n%s", err, out)
		}
		if doc.Metric != "in-progress" || doc.Week != 0 {
			t.Fatalf("metric/week = %q/%d, want in-progress/0\n%s", doc.Metric, doc.Week, out)
		}
		if len(doc.Keys) == 0 {
			t.Fatalf("current partial week has in-progress keys on the demo fixture:\n%s", out)
		}
		if strings.Contains(out, "hash") {
			t.Fatalf("--json --open must not open or print a hash:\n%s", out)
		}
	})
	t.Run("--json --open cycle follows the cycle cell to its samples", func(t *testing.T) {
		sqlDemoHome(t)
		// Ask the report which week carries cycle samples instead of pinning
		// a fixture fact: the v43 regeneration moves them with the snapshot
		// date (same posture as emptyMismatchWeek below). FAIL-first: before
		// the cycle cell existed --open cycle was a usage error.
		buckets, _ := retroJSON(t, []string{"--json"})
		week := -1
		for i := len(buckets) - 1; i >= 0; i-- {
			keys := buckets[i]["keys"].(map[string]any)
			if len(keys["cycle"].([]any)) > 0 {
				week = len(buckets) - 1 - i
				break
			}
		}
		if week < 0 {
			t.Skip("no week carries cycle samples on this fixture")
		}
		out, err := capture(t, func() error {
			return cmdRetro([]string{"--open", "cycle", "--week", strconv.Itoa(week), "--json"})
		})
		if err != nil {
			t.Fatalf("open cycle --json: %v\n%s", err, out)
		}
		var doc struct {
			Metric string   `json:"metric"`
			Week   int      `json:"week"`
			Keys   []string `json:"keys"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("keys document decode: %v\n%s", err, out)
		}
		if doc.Metric != "cycle" || doc.Week != week || len(doc.Keys) == 0 {
			t.Fatalf("metric/week/keys = %q/%d/%d, want cycle/%d/non-empty\n%s",
				doc.Metric, doc.Week, len(doc.Keys), week, out)
		}
	})
	t.Run("--open --no-open writes the hash through the views open path", func(t *testing.T) {
		sqlDemoHome(t)
		out, err := capture(t, func() error {
			return cmdRetro([]string{"--open", "in-progress", "--week", "0", "--no-open"})
		})
		if err != nil {
			t.Fatalf("open --no-open: %v\n%s", err, out)
		}
		if !strings.Contains(out, "hash\t") {
			t.Fatalf("no hash line:\n%s", out)
		}
	})
	t.Run("empty cell says so on stderr and exits 0", func(t *testing.T) {
		sqlDemoHome(t)
		// Ask the report which mismatch cell is empty instead of asserting a
		// fact about the fixture's newest comment. The old premise — "the
		// fixture's comments end 2026-08-31, so week 0 never carries one" —
		// was both calendar-transient and incompatible with `make
		// demo-fixture`, which every schema migration runs: the v43
		// regeneration moved the newest comment into week 0 and turned this
		// green test red without a line of retro code changing. (2026-09-06,
		// r3-flow-layer review.)
		week := emptyMismatchWeek(t)
		stdout, stderr, err := captureBoth(t, func() error {
			return cmdRetro([]string{"--open", "mismatch", "--week", strconv.Itoa(week)})
		})
		if err != nil {
			t.Fatalf("empty cell must exit 0, got %v (out %q, err %q)", err, stdout, stderr)
		}
		if !strings.Contains(stderr, "retro: mismatch in week ") || !strings.Contains(stderr, "has no issues") {
			t.Fatalf("empty-cell stderr missing: %q (stdout %q)", stderr, stdout)
		}
		if stdout != "" {
			t.Fatalf("empty cell must open nothing and print nothing: %q", stdout)
		}
	})
}

// emptyMismatchWeek returns a week index whose mismatch bucket holds no keys,
// read from `retro --json` on whatever fixture is in the tree. Skips when
// every week carries one — that is a fixture worth knowing about, not a
// failure of the empty-cell behaviour under test.
func emptyMismatchWeek(t *testing.T) int {
	t.Helper()
	out, err := capture(t, func() error { return cmdRetro([]string{"--json"}) })
	if err != nil {
		t.Fatalf("retro --json: %v\n%s", err, out)
	}
	var doc struct {
		Buckets []struct {
			Keys map[string][]string `json:"keys"`
		} `json:"buckets"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("retro --json is not a document: %v\n%s", err, out)
	}
	// Same mapping cmdRetro uses: week 0 is the last bucket, 1 the one before.
	for i := len(doc.Buckets) - 1; i >= 0; i-- {
		if len(doc.Buckets[i].Keys["mismatch"]) == 0 {
			return len(doc.Buckets) - 1 - i
		}
	}
	t.Skip("every week in this fixture carries a mismatch; no empty cell to exercise")
	return 0
}

// The session gap's config default (retro.sessionGap) — contract ↔
// assertion (FAIL-first: before the config read existed the footer always
// printed 30m with the flag unset, so the 45m row failed):
//
//	C9 unset flag + retro.sessionGap=45m → footer "exceeds 45m"
//	   TestRetroSessionGapConfigDefault
//	C10 --session-gap 15m beats the config's 45m  → TestRetroSessionGapConfigDefault
//	C11 an invalid stored value is a usage error naming the config key
//	   TestRetroSessionGapConfigDefault
func TestRetroSessionGapConfigDefault(t *testing.T) {
	sqlDemoHome(t)
	cfg := &config.Config{Retro: &config.RetroConfig{SessionGap: "45m"}}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save config: %v", err)
	}

	out := retroTable(t, []string{})
	if !strings.Contains(out, "exceeds 45m") {
		t.Fatalf("config sessionGap=45m must reach the footer:\n%s", out)
	}

	// The flag, when given, still wins.
	out = retroTable(t, []string{"--session-gap", "15m"})
	if !strings.Contains(out, "exceeds 15m") {
		t.Fatalf("--session-gap 15m must beat the config:\n%s", out)
	}
	if strings.Contains(out, "exceeds 45m") {
		t.Fatalf("config value leaked past an explicit flag:\n%s", out)
	}

	// A bad stored value is refused with the config key named, not blamed
	// on the flag the user never passed.
	cfg.Retro = &config.RetroConfig{SessionGap: "banana"}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save config: %v", err)
	}
	_, err := capture(t, func() error { return cmdRetro([]string{}) })
	if err == nil || !strings.Contains(err.Error(), "retro.sessionGap") {
		t.Fatalf("bad stored gap must error naming the config key: %v", err)
	}
}

// TestRetroSectionsUnderTheTable — the CLI's half of the materials: the three
// text sections, the --explain paragraphs, and the summary line every run
// ends on. FAIL-first: against the pre-materials source the table ended at
// the definitions footer and none of these strings were printed.
func TestRetroSectionsUnderTheTable(t *testing.T) {
	sqlDemoHome(t)

	plain := retroTable(t, []string{})
	// The sections come after the definitions footer, so the table grid the
	// agreement test parses is untouched.
	defIdx := strings.Index(plain, "\ndefinitions:\n")
	if defIdx < 0 {
		t.Fatalf("no definitions footer:\n%s", plain)
	}
	for _, head := range []string{"\naging:\n", "\nsurprises:\n", "\nclosed by type:\n"} {
		i := strings.Index(plain, head)
		if i < 0 {
			t.Fatalf("no %q section:\n%s", strings.TrimSpace(head), plain)
		}
		if i < defIdx {
			t.Errorf("%q sits above the definitions footer; the grid must stay first", strings.TrimSpace(head))
		}
	}
	// The last line is the one-sentence summary, not a section heading.
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "closed ") && !strings.Contains(last, "nothing moved") {
		t.Errorf("last line is not the summary sentence: %q", last)
	}
	if strings.HasSuffix(last, ":") {
		t.Errorf("last line is a heading, not a sentence: %q", last)
	}

	// --explain adds a paragraph under each heading and changes nothing else.
	explained := retroTable(t, []string{"--explain"})
	for _, want := range []string{"What: every issue in progress right now",
		"Why: a retrospective that only reads the totals",
		"How to read: the groups sum to the closed row above"} {
		if !strings.Contains(explained, want) {
			t.Errorf("--explain does not print %q", want)
		}
	}
	if len(explained) <= len(plain) {
		t.Error("--explain printed no more than the plain run")
	}
	// Every line of the plain run still appears, in order: --explain adds,
	// it does not rewrite.
	rest := explained
	for _, l := range strings.Split(strings.TrimRight(plain, "\n"), "\n") {
		i := strings.Index(rest, l)
		if i < 0 {
			t.Fatalf("--explain dropped a line of the plain run: %q", l)
		}
		rest = rest[i+len(l):]
	}

	// --explain and --json choose two different outputs; asking for both is
	// a usage error rather than a silently ignored flag.
	if _, err := capture(t, func() error { return cmdRetro([]string{"--explain", "--json"}) }); err == nil ||
		!strings.Contains(err.Error(), "--explain writes the sections") {
		t.Errorf("--explain --json: %v", err)
	}
}

// TestRetroOpenMaterialLists — the five new --open names reach their key
// sets, and the one that is not per bucket says so instead of ignoring
// --week. FAIL-first: the names were rejected by the value validator.
func TestRetroOpenMaterialLists(t *testing.T) {
	sqlDemoHome(t)

	for _, metric := range []string{"unplanned", "surprises", "seen-not-moved", "moved-not-seen"} {
		out, err := capture(t, func() error {
			return cmdRetro([]string{"--open", metric, "--week", "1", "--json"})
		})
		if err != nil {
			t.Fatalf("--open %s: %v\n%s", metric, err, out)
		}
		// An empty list writes a stderr line and prints nothing, which is the
		// existing behaviour for an empty cell; a non-empty one is a keys
		// document naming the metric.
		if strings.TrimSpace(out) == "" {
			continue
		}
		var doc struct {
			Metric string   `json:"metric"`
			Keys   []string `json:"keys"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("--open %s: %v\n%s", metric, err, out)
		}
		if doc.Metric != metric || len(doc.Keys) == 0 {
			t.Errorf("--open %s document = %+v", metric, doc)
		}
	}

	// aging is measured at now, so it has no week and carries no week field.
	out, err := capture(t, func() error { return cmdRetro([]string{"--open", "aging", "--json"}) })
	if err != nil {
		t.Fatalf("--open aging: %v\n%s", err, out)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("--open aging: %v\n%s", err, out)
	}
	if doc["metric"] != "aging" {
		t.Errorf("--open aging document = %v", doc)
	}
	if _, ok := doc["week"]; ok {
		t.Error("--open aging must not carry a week: it is measured at now")
	}
	if keys, _ := doc["keys"].([]any); len(keys) == 0 {
		t.Error("--open aging returned no keys on a fixture with work in progress")
	}
	// --week beside it is refused rather than dropped.
	if _, err := capture(t, func() error {
		return cmdRetro([]string{"--open", "aging", "--week", "1", "--json"})
	}); err == nil || !strings.Contains(err.Error(), "is measured now") {
		t.Errorf("--open aging --week: %v", err)
	}
	// The value validator names every accepted list.
	_, err = capture(t, func() error { return cmdRetro([]string{"--open", "bogus"}) })
	if err == nil {
		t.Fatal("--open bogus was accepted")
	}
	for _, name := range []string{"aging", "unplanned", "surprises", "seen-not-moved", "moved-not-seen"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the --open error does not name %q: %v", name, err)
		}
	}
}
