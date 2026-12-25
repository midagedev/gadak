package main

import (
	"database/sql"
	"errors"
	"github.com/midagedev/gadak/internal/freshness"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/fields"
)

// sqlDemoHome copies examples/demo.db into a throwaway GADAK_HOME, the same
// fixture pattern as TestDoctorDemoDBCounts.
func sqlDemoHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	config.SetProfile("")
	src := filepath.Join("..", "..", "examples", "demo.db")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read demo.db: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "gadak.db"), raw, 0o600); err != nil {
		t.Fatalf("copy demo.db: %v", err)
	}
}

func TestSQLNoHeaderOmitsTSVHeader(t *testing.T) {
	sqlDemoHome(t)
	out, err := capture(t, func() error {
		return cmdSQL([]string{"--no-header", "select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql --no-header: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatalf("empty stdout: %q", out)
	}
	if lines[0] == "key" {
		t.Fatalf("first row is the header, want an issue key: %q", out)
	}
	if !fields.IsIssueKey(lines[0]) {
		t.Fatalf("first row %q is not an issue key", lines[0])
	}
	if len(lines) != 3 {
		t.Fatalf("want 3 data rows, got %d: %q", len(lines), out)
	}
}

func TestSQLDefaultKeepsTSVHeader(t *testing.T) {
	sqlDemoHome(t)
	out, err := capture(t, func() error {
		return cmdSQL([]string{"select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql default: %v\n%s", err, out)
	}
	first, _, _ := strings.Cut(out, "\n")
	if first != "key" {
		t.Fatalf("default first row must stay the header, got %q", first)
	}
}

func TestSQLJSONNoHeaderIsNoop(t *testing.T) {
	sqlDemoHome(t)
	plain, err := capture(t, func() error {
		return cmdSQL([]string{"--json", "select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql --json: %v\n%s", err, plain)
	}
	with, err := capture(t, func() error {
		return cmdSQL([]string{"--json", "--no-header", "select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql --json --no-header: %v\n%s", err, with)
	}
	if with != plain {
		t.Fatalf("--json --no-header must match --json\n--json:\n%s\n--json --no-header:\n%s", plain, with)
	}
}

func TestSQLNoHeaderOmitsCSVHeader(t *testing.T) {
	sqlDemoHome(t)
	out, err := capture(t, func() error {
		return cmdSQL([]string{"--csv", "--no-header", "select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql --csv --no-header: %v\n%s", err, out)
	}
	first, _, _ := strings.Cut(out, "\n")
	if first == "key" {
		t.Fatalf("csv first row is the header, want an issue key: %q", out)
	}
	if !fields.IsIssueKey(first) {
		t.Fatalf("csv first row %q is not an issue key", first)
	}
}

func TestSQLUnknownFlagIsUsageError(t *testing.T) {
	sqlDemoHome(t)
	out, err := capture(t, func() error {
		return cmdSQL([]string{"--pretty", "select key from issues limit 1"})
	})
	if err == nil {
		t.Fatalf("unknown flag --pretty must be a usage error, got nil err and stdout %q", out)
	}
	if !strings.Contains(err.Error(), "--pretty") {
		t.Fatalf("usage error must echo --pretty, got %v", err)
	}
	if !strings.Contains(err.Error(), `run "gadak sql --help"`) {
		t.Fatalf("want usageError help pointer, got %v", err)
	}
	// GDK-2030: like every other verb, the refusal lists what is accepted.
	if !strings.Contains(err.Error(), "accepted: --json, --csv, --no-header") {
		t.Fatalf("unknown flag must list the accepted flags, got %v", err)
	}
	var u *unknownFlagErr
	if !errors.As(err, &u) || exitStatus(err) != 2 {
		t.Fatalf("want *unknownFlagErr (exit 2), got %T exit %d", err, exitStatus(err))
	}
}

func TestSQLFormatFlagHintsOutputFlag(t *testing.T) {
	sqlDemoHome(t)
	for flagVal, want := range map[string]string{"json": "--json", "csv": "--csv"} {
		_, err := capture(t, func() error {
			return cmdSQL([]string{"select 1", "--format", flagVal})
		})
		if err == nil || !strings.Contains(err.Error(), "did you mean "+want+"?") {
			t.Errorf("--format %s: want did-you-mean %s, got %v", flagVal, want, err)
		}
	}
}

func TestSQLQuotedCommentQueryStillRuns(t *testing.T) {
	sqlDemoHome(t)
	out, err := capture(t, func() error {
		return cmdSQL([]string{"-- comment\nselect key from issues limit 1"})
	})
	if err != nil {
		t.Fatalf("quoted SQL starting with -- comment: %v\n%s", err, out)
	}
	first, _, _ := strings.Cut(out, "\n")
	if first != "key" {
		t.Fatalf("want header, got %q\n%s", first, out)
	}
}

// setSourcesSyncedAt rewrites every source's synced_at in the test-home
// mirror so warnIfStale's hour arithmetic (agent.go: staleAfter, synced_at
// parsed as RFC3339, last_error empty in demo.db) is deterministic whatever
// demo.db's fixture vintage is. warnIfStale keys on the oldest row across
// sync_state (GDK-598), so bumping only jira would leave confluence stale.
func setSourcesSyncedAt(t *testing.T, at time.Time) {
	t.Helper()
	path, err := config.DBPath()
	if err != nil {
		t.Fatalf("db path: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open mirror writable: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE sources SET synced_at = ?`, at.UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("set synced_at: %v", err)
	}
}

func setOneSourceSyncedAt(t *testing.T, id string, at time.Time) {
	t.Helper()
	execOnMirror(t, `UPDATE sources SET synced_at = ? WHERE id = ?`, at.UTC().Format(time.RFC3339), id)
}

func execOnMirror(t *testing.T, query string, args ...any) {
	t.Helper()
	path, err := config.DBPath()
	if err != nil {
		t.Fatalf("db path: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open mirror writable: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("mirror exec %q: %v", query, err)
	}
}

func TestSQLWarnsOnStaleMirror(t *testing.T) {
	sqlDemoHome(t)
	setSourcesSyncedAt(t, time.Now().Add(-2*time.Hour))
	staleOut, staleErr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql on stale mirror: %v\n%s", err, staleOut)
	}
	lines := strings.Split(strings.TrimSuffix(staleErr, "\n"), "\n")
	// GDK-810 (2026-08-24): the age warning names the oldest source
	// (demo.db tie-break: ORDER BY source_id → confluence) instead of
	// "mirror last synced". GDK-598's `sync --if-stale 1h` teaching stays.
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "warning: confluence last synced") {
		t.Fatalf("stale mirror must warn exactly once naming the oldest source, got %q", staleErr)
	}
	if !strings.Contains(lines[0], "gadak sync --if-stale 1h") {
		t.Fatalf("stale warning must recommend `gadak sync --if-stale 1h`, got %q", staleErr)
	}
	if !strings.Contains(lines[0], "synced_at ") {
		t.Fatalf("stale warning must echo the stored synced_at, got %q", staleErr)
	}

	setSourcesSyncedAt(t, time.Now())
	freshOut, freshErr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql on fresh mirror: %v\n%s", err, freshOut)
	}
	if freshErr != "" {
		t.Fatalf("fresh mirror must stay quiet on stderr, got %q", freshErr)
	}
	if freshOut != staleOut {
		t.Fatalf("stdout must be identical stale vs fresh\nstale:\n%s\nfresh:\n%s", staleOut, freshOut)
	}
	first, _, _ := strings.Cut(freshOut, "\n")
	if first != "key" {
		t.Fatalf("first stdout row must stay the header, got %q", first)
	}
	if !fields.IsIssueKey(strings.Split(strings.TrimSuffix(freshOut, "\n"), "\n")[1]) {
		t.Fatalf("stdout must still carry data rows, got %q", freshOut)
	}
}

// GDK-810 FAIL-first: warnIfStale used to say "mirror last synced" from the
// oldest sources.synced_at, so a stale confluence row next to a fresh jira
// watermark read as "the whole mirror is 154h behind". The warning must name
// the stale source and echo its stored synced_at so `gadak status` can
// corroborate the same string.
func TestSQLWarnsNamesOldestSource(t *testing.T) {
	sqlDemoHome(t)
	fresh := time.Now().UTC().Truncate(time.Second)
	stale := fresh.Add(-2 * time.Hour)
	staleRaw := stale.Format(time.RFC3339)
	setSourcesSyncedAt(t, fresh)
	setOneSourceSyncedAt(t, "confluence", stale)

	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 1"})
	})
	if err != nil {
		t.Fatalf("sql with stale confluence: %v\n%s", err, out)
	}
	if strings.Contains(stderr, "mirror last synced") {
		t.Fatalf("warning must name the source, not the whole mirror, got %q", stderr)
	}
	if !strings.Contains(stderr, "confluence last synced") {
		t.Fatalf("warning must name confluence, got %q", stderr)
	}
	if !strings.Contains(stderr, "synced_at "+staleRaw) {
		t.Fatalf("warning must echo confluence synced_at %s, got %q", staleRaw, stderr)
	}
	if !strings.Contains(stderr, "gadak sync --if-stale 1h") {
		t.Fatalf("GDK-598 teaching must stay, got %q", stderr)
	}
	if strings.Count(stderr, "\n") != 1 {
		t.Fatalf("stale warning must be one stderr line, got %q", stderr)
	}
	if strings.Contains(out, "warning:") {
		t.Fatalf("warning leaked to stdout: %q", out)
	}
}

// TestFormatSourceIDStripsControlAndClips moved to
// internal/freshness/freshness_test.go with the sanitizer it pins (GDK-599:
// formatSourceID now lives there as FormatSourceID, single-owned beside the
// judgment, so the MCP result notice interpolates through the same guard).

// GDK-810 손상: unparseable synced_at is skipped (same as empty), so a
// corrupt confluence row next to a fresh jira must not crash and must not
// claim the mirror never synced.
func TestSQLSkipsUnparseableSyncedAt(t *testing.T) {
	sqlDemoHome(t)
	setSourcesSyncedAt(t, time.Now())
	execOnMirror(t, `UPDATE sources SET synced_at = ? WHERE id = ?`, "not-a-clock", "confluence")

	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 1"})
	})
	if err != nil {
		t.Fatalf("sql with corrupt confluence synced_at: %v\n%s", err, out)
	}
	if strings.Contains(stderr, "never finished a sync") {
		t.Fatalf("unparseable sibling must not take the never-synced branch, got %q", stderr)
	}
	if strings.Contains(stderr, "last synced") {
		t.Fatalf("fresh jira must keep the warning quiet, got %q", stderr)
	}
	if strings.Contains(out, "warning:") {
		t.Fatalf("warning leaked to stdout: %q", out)
	}
}

// GDK-810 손상: a leftover sync_state row whose sources join is missing
// (LEFT JOIN → NULL synced_at) is the same skip as empty. Fresh jira wins.
func TestSQLMissingSourcesRowDoesNotPoisonFresh(t *testing.T) {
	sqlDemoHome(t)
	setSourcesSyncedAt(t, time.Now())
	execOnMirror(t, `DELETE FROM sources WHERE id = 'confluence'`)

	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 1"})
	})
	if err != nil {
		t.Fatalf("sql with missing confluence sources row: %v\n%s", err, out)
	}
	if strings.Contains(stderr, "never finished a sync") {
		t.Fatalf("missing sources row must not take the never-synced branch, got %q", stderr)
	}
	if strings.Contains(stderr, "last synced") {
		t.Fatalf("fresh jira must keep the warning quiet, got %q", stderr)
	}
}

// GDK-810 악의: a planted source_id with a newline and a very long name
// must stay on one stderr line and still teach --if-stale 1h.
func TestSQLStaleWarningSanitizesSourceID(t *testing.T) {
	sqlDemoHome(t)
	setSourcesSyncedAt(t, time.Now())
	evil := "jira\n" + strings.Repeat("W", 200)
	stale := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	execOnMirror(t, `INSERT INTO sources (id, kind, synced_at) VALUES (?, 'jira', ?)`,
		evil, stale.Format(time.RFC3339))
	execOnMirror(t, `INSERT INTO sync_state (source_id, last_error, schema_version, version)
		VALUES (?, NULL, 0, 0)`, evil)

	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 1"})
	})
	if err != nil {
		t.Fatalf("sql with evil source_id: %v\n%s", err, out)
	}
	if strings.Count(stderr, "\n") != 1 {
		t.Fatalf("evil source_id must not wrap the warning, got %q", stderr)
	}
	if !strings.Contains(stderr, "gadak sync --if-stale 1h") {
		t.Fatalf("GDK-598 teaching must stay, got %q", stderr)
	}
	if strings.Contains(stderr, strings.Repeat("W", 50)) {
		t.Fatalf("long source_id must be clipped, got %q", stderr)
	}
	if !strings.Contains(stderr, "synced_at "+stale.Format(time.RFC3339)) {
		t.Fatalf("warning must still echo stored synced_at, got %q", stderr)
	}
}

// GDK-810: sql warning and status text quote the same sources.synced_at
// string for the named source.
func TestSQLStaleWarningMatchesStatusSyncedAt(t *testing.T) {
	sqlDemoHome(t)
	fresh := time.Now().UTC().Truncate(time.Second)
	stale := fresh.Add(-4 * time.Hour)
	staleRaw := stale.Format(time.RFC3339)
	setSourcesSyncedAt(t, fresh)
	setOneSourceSyncedAt(t, "confluence", stale)

	_, sqlErr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 1"})
	})
	if err != nil {
		t.Fatalf("sql: %v", err)
	}
	statusOut, err := capture(t, func() error { return cmdStatus(nil) })
	if err != nil {
		t.Fatalf("status: %v\n%s", err, statusOut)
	}
	if !strings.Contains(sqlErr, "confluence last synced") {
		t.Fatalf("sql warning must name confluence, got %q", sqlErr)
	}
	if !strings.Contains(sqlErr, "synced_at "+staleRaw) {
		t.Fatalf("sql warning missing synced_at %s: %q", staleRaw, sqlErr)
	}
	if !strings.Contains(statusOut, "confluence.synced_at") {
		t.Fatalf("status text must print confluence.synced_at, got %q", statusOut)
	}
	if !strings.Contains(statusOut, staleRaw) {
		t.Fatalf("status text must print the same synced_at %s, got %q", staleRaw, statusOut)
	}
}

// TestSQLWarnsOnLinearLastError is GDK-598 FAIL-first: warnIfStale used to
// query only source_id='jira', so a Linear-only last_error never warned.
func TestSQLWarnsOnLinearLastError(t *testing.T) {
	sqlDemoHome(t)
	setSourcesSyncedAt(t, time.Now())
	path, err := config.DBPath()
	if err != nil {
		t.Fatalf("db path: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open mirror: %v", err)
	}
	if _, err := db.Exec(`UPDATE sync_state SET last_error = NULL WHERE source_id = 'jira'`); err != nil {
		db.Close()
		t.Fatalf("clear jira last_error: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sources (id, kind) VALUES ('linear', 'linear')
		ON CONFLICT(id) DO UPDATE SET kind = excluded.kind`); err != nil {
		db.Close()
		t.Fatalf("plant linear source: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sync_state (source_id, last_error, schema_version, version)
		VALUES ('linear', 'planted linear fail', 0, 0)
		ON CONFLICT(source_id) DO UPDATE SET last_error = excluded.last_error`); err != nil {
		db.Close()
		t.Fatalf("plant linear last_error: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql with linear last_error: %v\n%s", err, out)
	}
	if !strings.Contains(stderr, "last sync failed (linear): planted linear fail") {
		t.Fatalf("linear last_error must warn on stderr, got %q", stderr)
	}
	if strings.Contains(out, "warning:") {
		t.Fatalf("warning leaked to stdout: %q", out)
	}
	first, _, _ := strings.Cut(out, "\n")
	if first != "key" {
		t.Fatalf("stdout must stay the TSV header, got %q", first)
	}
}

func TestSQLWarnsOnJiraLastErrorNamesSource(t *testing.T) {
	sqlDemoHome(t)
	setSourcesSyncedAt(t, time.Now())
	path, err := config.DBPath()
	if err != nil {
		t.Fatalf("db path: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open mirror: %v", err)
	}
	if _, err := db.Exec(`UPDATE sync_state SET last_error = ? WHERE source_id = 'jira'`, "planted jira fail"); err != nil {
		db.Close()
		t.Fatalf("plant jira last_error: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql with jira last_error: %v\n%s", err, out)
	}
	if !strings.Contains(stderr, "last sync failed (jira): planted jira fail") {
		t.Fatalf("jira last_error must still warn (with source), got %q", stderr)
	}
	if strings.Contains(out, "warning:") {
		t.Fatalf("warning leaked to stdout: %q", out)
	}
}

// GDK-654 FAIL-first: an empty leftover jira sync_state row used to make
// warnIfStale claim the mirror had never finished a sync while Linear had.
func TestSQLDoesNotWarnNeverSyncedWhenLinearIsFresh(t *testing.T) {
	sqlDemoHome(t)
	path, err := config.DBPath()
	if err != nil {
		t.Fatalf("db path: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open mirror: %v", err)
	}
	if _, err := db.Exec(`UPDATE sources SET synced_at = NULL WHERE id = 'jira'`); err != nil {
		db.Close()
		t.Fatalf("clear jira synced_at: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sources (id, kind, synced_at) VALUES ('linear', 'linear', ?)
		ON CONFLICT(id) DO UPDATE SET kind = excluded.kind, synced_at = excluded.synced_at`,
		time.Now().UTC().Format(time.RFC3339)); err != nil {
		db.Close()
		t.Fatalf("plant linear source: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sync_state (source_id, last_error, schema_version, version)
		VALUES ('linear', NULL, 0, 0)
		ON CONFLICT(source_id) DO UPDATE SET last_error = NULL`); err != nil {
		db.Close()
		t.Fatalf("plant linear sync_state: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues limit 3"})
	})
	if err != nil {
		t.Fatalf("sql with fresh linear: %v\n%s", err, out)
	}
	if strings.Contains(stderr, "never finished a sync") {
		t.Fatalf("empty jira synced_at must not poison a fresh Linear source, got %q", stderr)
	}
	if strings.Contains(out, "warning:") {
		t.Fatalf("warning leaked to stdout: %q", out)
	}
}

func TestSQLDisplayNameZeroRowHint(t *testing.T) {
	sqlDemoHome(t)
	// demo.db has English "In Progress" rows, so the 0-row case uses the
	// same display-name column with a key that cannot match (GDK-553).
	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues where status = 'In Progress' and key = 'NO-SUCH'"})
	})
	if err != nil {
		t.Fatalf("sql: %v\n%s", err, out)
	}
	if !strings.Contains(stderr, "zero rows with a display-name filter") {
		t.Fatalf("0-row status= filter must print the display-name hint on stderr, got %q", stderr)
	}
	for _, col := range []string{"status_category", "priority_rank", "issue_type_id"} {
		if !strings.Contains(stderr, col) {
			t.Fatalf("hint must point at %s, got %q", col, stderr)
		}
	}

	_, safeErr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues where status_category = 'nonexistent'"})
	})
	if err != nil {
		t.Fatalf("sql safe filter: %v", err)
	}
	if strings.Contains(safeErr, "display-name") {
		t.Fatalf("status_category filter must not warn, got %q", safeErr)
	}
}

// GDK-255: agents copy issue_key from JSON into SQL; issues_full has key.
// The suggestion is on the error (stderr via main), never on stdout.
func TestSQLDidYouMeanIssueKey(t *testing.T) {
	sqlDemoHome(t)
	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select issue_key from issues_full limit 1"})
	})
	if err == nil {
		t.Fatalf("want no such column, got stdout %q", out)
	}
	msg := err.Error()
	if !strings.Contains(msg, "no such column") {
		t.Fatalf("want original sqlite error, got %v", err)
	}
	if !strings.Contains(msg, `did you mean "key"`) {
		t.Fatalf("want did you mean \"key\", got %v (stderr %q)", err, stderr)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("stdout must stay empty (gadak sql stdout is a contract), got %q", out)
	}
}

func TestSQLDidYouMeanOmitsDistant(t *testing.T) {
	sqlDemoHome(t)
	_, _, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select zzqx from issues_full limit 1"})
	})
	if err == nil {
		t.Fatal("want no such column")
	}
	if strings.Contains(err.Error(), "did you mean") {
		t.Fatalf("distant name must not suggest, got %v", err)
	}
}

// TestSQLZeroRowScopeHintNamesWorkspace — GDK-1612. "(0 rows)" has two causes
// that need opposite next moves: nothing matched, or this workspace never
// mirrors that project at all. The incident: `gadak --workspace work sql "…
// WHERE item_id='jira:124963'"` was read as a sync defect while that workspace
// holds a single other project. A 0-row query naming an issue key the mirror's
// project scope does not cover now gets one stderr line saying which workspace
// was read and what it holds; stdout (the TSV/JSON contract) stays untouched.
func TestSQLZeroRowScopeHintNamesWorkspace(t *testing.T) {
	mirror(t, "https://unused.example.com")

	out, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues where key = 'D1-8228'"})
	})
	if err != nil {
		t.Fatalf("sql: %v\n%s", err, out)
	}
	if !strings.Contains(stderr, "D1-8228") {
		t.Fatalf("0-row foreign-key query must name the key, got stderr %q", stderr)
	}
	if !strings.Contains(stderr, `"default"`) || !strings.Contains(stderr, "NMB") {
		t.Fatalf("hint must name the workspace read and what it holds, got %q", stderr)
	}
	if strings.Contains(out, "workspace") {
		t.Fatalf("hint must stay off stdout (sql stdout is a contract), got %q", out)
	}

	// Control: a key from a mirrored project that simply does not exist is
	// key-territory ("check the key"), not scope-territory.
	_, ctl, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select key from issues where key = 'NMB-404'"})
	})
	if err != nil {
		t.Fatalf("sql control: %v", err)
	}
	if strings.Contains(ctl, "outside this workspace") {
		t.Fatalf("mirrored-project key must not claim a scope miss, got %q", ctl)
	}
}

// TestSQLZeroRowScopeHintCoversItemIDs — the incident's own query keyed by
// item id, not issue key: agents copy `item_id` out of JSON payloads. Same
// verdict, same one line.
func TestSQLZeroRowScopeHintCoversItemIDs(t *testing.T) {
	mirror(t, "https://unused.example.com")

	_, stderr, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select id from items where id = 'jira:424242'"})
	})
	if err != nil {
		t.Fatalf("sql: %v", err)
	}
	if !strings.Contains(stderr, "jira:424242") || !strings.Contains(stderr, "NMB") {
		t.Fatalf("foreign item id must name the id and the workspace's scope, got %q", stderr)
	}

	// Control: the id is present; a filter that still returns 0 rows is the
	// query's business, not a scope miss.
	_, ctl, err := captureBoth(t, func() error {
		return cmdSQL([]string{"select id from items where id = 'jira:1001' and kind = 'page'"})
	})
	if err != nil {
		t.Fatalf("sql control: %v", err)
	}
	if strings.Contains(ctl, "outside this workspace") {
		t.Fatalf("present item id must not claim a scope miss, got %q", ctl)
	}
}

// GDK-2049: a rejected credential is not fixed by `sync --if-stale`; the
// failed-sync warning names the moves that work, and other errors keep the
// plain line byte for byte.
func TestSyncFailedWarningRejectedCredential(t *testing.T) {
	wiki := freshness.Report{State: freshness.StateSyncFailed, SourceID: "confluence",
		LastError: "GET /rest/api/content/1: confluence: credential rejected (403 Forbidden)"}
	got := syncFailedWarning(wiki)
	for _, want := range []string{"credential rejected (403 Forbidden)", "gadak init", "gadak config set wiki.enabled false"} {
		if !strings.Contains(got, want) {
			t.Errorf("wiki rejected: missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "sync --if-stale") {
		t.Errorf("must not teach sync --if-stale for a rejected credential: %q", got)
	}
	jira := freshness.Report{State: freshness.StateSyncFailed, SourceID: "jira", LastError: "jira: credential rejected (401)"}
	if got := syncFailedWarning(jira); !strings.Contains(got, "gadak init") || strings.Contains(got, "wiki.enabled") {
		t.Errorf("jira rejected: want init only, got %q", got)
	}
	plain := freshness.Report{State: freshness.StateSyncFailed, SourceID: "jira", LastError: "planted jira fail"}
	if got, want := syncFailedWarning(plain), "last sync failed (jira): planted jira fail"; got != want {
		t.Errorf("plain error changed: %q", got)
	}
}

// GDK-2179, GDK-2191: the driver runs every statement in the string and hands
// back the last one's rows, and an ATTACH among them opens any other file.
func TestSQLRunsOneReadingStatement(t *testing.T) {
	builtInTrackerHome(t)
	made := filepath.Join(t.TempDir(), "made.db")
	for q, want := range map[string]string{
		`select count(*) from issues; select 2`:                    "one statement at a time",
		`ATTACH '` + made + `' AS other; CREATE TABLE other.t (x)`: "one statement at a time",
		`ATTACH '` + made + `' AS other`:                           "not ATTACH",
		`VACUUM INTO '` + made + `'`:                               "not VACUUM",
		`PRAGMA journal_mode = DELETE`:                             "with a value",
	} {
		for name, run := range map[string]func() error{
			"sql":          func() error { return cmdSQL([]string{q}) },
			"recipes save": func() error { return cmdRecipes([]string{"save", "bad", "-m", q}) },
		} {
			out, err := capture(t, run)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %s\n printed %q, error %v; want a refusal with %q", name, q, out, err, want)
			}
		}
	}
	if _, err := os.Stat(made); err == nil {
		t.Error("a read-only command created a file")
	}
	for q, want := range map[string]string{
		`select group_concat(summary, '; ') as s from (select summary from issues order by key);`: "backup one; backup two",
		`PRAGMA table_info(sprints)`:                  "name",
		`EXPLAIN QUERY PLAN SELECT * FROM issues`:     "detail",
		`select count(*) as visits from local.visits`: "visits",
	} {
		out, err := capture(t, func() error { return cmdSQL([]string{q}) })
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("%s: %v\n%s", q, err, out)
		}
	}
}

// GDK-2176: two sessions on one machine, each asking what is its own. The
// answer used to be the work of whoever had run the last command that opens
// the store.
func TestMyOpenAnswersForTheSessionThatAsks(t *testing.T) {
	builtInTrackerHome(t)
	const one, two = "STD-1", "STD-2"
	path, err := config.DBPath()
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE issues_raw SET assignee_id = CASE key WHEN 'STD-1' THEN 'grok:one' ELSE 'grok:two' END;
		UPDATE local.me SET actor_slug = 'grok:one'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for _, c := range []struct{ actor, want string }{
		{"grok:one|Grok one", one}, {"grok:two|Grok two", two}, {"grok:one|Grok one", one}, {"grok:none|Nobody", ""},
	} {
		t.Setenv("GADAK_ACTOR", c.actor)
		out, err := capture(t, func() error { return cmdSQL([]string{"--no-header", "select key from my_open"}) })
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(out); got != c.want {
			t.Errorf("%s: my_open = %q, want %q", c.actor, got, c.want)
		}
	}
}
