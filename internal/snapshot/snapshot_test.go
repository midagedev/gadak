package snapshot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/store"
)

func TestParseWindow(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"90d", 90 * 24 * time.Hour},
		{"12w", 12 * 7 * 24 * time.Hour},
		{"720h", 720 * time.Hour},
		{"30m", 30 * time.Minute},
		{"", 0},
	}
	for _, tc := range cases {
		got, err := ParseWindow(tc.in)
		if err != nil {
			t.Fatalf("ParseWindow(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ParseWindow(%q)=%v want %v", tc.in, got, tc.want)
		}
	}
	if _, err := ParseWindow("-1d"); err == nil {
		t.Fatal("expected error for negative duration")
	}
	if _, err := ParseWindow("nope"); err == nil {
		t.Fatal("expected error for garbage")
	}
}

func TestPersonalDataDropped(t *testing.T) {
	src := seedSource(t, seedOpts{withPersonal: true})
	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	if _, err := Build(Options{From: src, Out: out, Seed: 1, Now: now}); err != nil {
		t.Fatal(err)
	}
	db := openRO(t, out)
	defer db.Close()
	// The v38-dropped personal tables are absent outright: schemaV38 removed
	// them from the mirror schema, and an artifact owns no local.db beside it
	// (GDK-1934) — the unqualified SELECTs this loop used to issue only
	// answered because the build sired an empty local.db next to the output
	// and name resolution fell through to it. Re-authored with the fix; the
	// old form passed pre-fix only through that sire.
	for _, table := range []string{"saved_views", "watches", "favorites", "feed_reads"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s exists in the artifact, want absent (personal state is not mirror schema)", table)
		}
	}
	var watermark, lastErr, firstSync sql.NullString
	var version, schema, syncCount int
	err := db.QueryRow(`
		SELECT watermark, version, last_error, schema_version, first_sync_at, sync_count
		FROM sync_state WHERE source_id = 'jira'`).
		Scan(&watermark, &version, &lastErr, &schema, &firstSync, &syncCount)
	if err != nil {
		t.Fatal(err)
	}
	if watermark.Valid && watermark.String != "" {
		t.Errorf("watermark = %q, want empty", watermark.String)
	}
	if lastErr.Valid && lastErr.String != "" {
		t.Errorf("last_error = %q, want empty", lastErr.String)
	}
	if firstSync.Valid && firstSync.String != "" {
		t.Errorf("first_sync_at = %q, want empty", firstSync.String)
	}
	if syncCount != 0 {
		t.Errorf("sync_count = %d, want 0", syncCount)
	}
	if version != 1 {
		t.Errorf("version = %d, want 1", version)
	}
	// The contract is "a snapshot is built at this binary's migration level",
	// not any particular number — pinning the literal made every new migration
	// edit this line. Ask the store what current is.
	fresh, err := store.Open(filepath.Join(t.TempDir(), "level.db"))
	if err != nil {
		t.Fatal(err)
	}
	wantSchema := fresh.SchemaVersion()
	_ = fresh.Close()
	if schema != wantSchema {
		t.Errorf("schema_version = %d, want %d (current migration level)", schema, wantSchema)
	}
	// Personal tables must not carry rows; deleted_items / enrichments also empty.
	// api_usage is this machine's own Jira call volume — operational data that
	// has no business travelling to whoever receives the snapshot.
	// source_queries is origin data (Jira saved filters) but per-source
	// personal in shape; the copy never carries it.
	for _, table := range []string{"deleted_items", "enrichments", "api_usage", "source_queries"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s count = %d, want 0", table, n)
		}
	}
}

// TestSnapshotSchemaNotDecidedBySiblingLocalDB is the GDK-1934 recurrence
// gate. Build writes <out>.tmp-<pid> into the output directory, and every
// driver connection touching that directory used to ATTACH whatever local.db
// sat there (attachLocalHook adopts any existing sibling); with a behind one
// in place — schema 7: saved_views present, api_usage absent — the
// copy-migration probes held the artifact one below this build's head, and a
// "successful" snapshot shipped short (user_version 52 where 53 was wanted).
//
// The stray must also survive the build untouched, and a build into a clean
// directory must not create a local.db beside its output — that is where the
// strays came from. The workspace side of the same mechanism — a mirror DOES
// attach its sibling local.db and DOES take the hold — is pinned where it
// lives: TestOpenWithRefuseForwardReopensMirrorItHeldBelowHead and
// TestCopyMigrationWaitsForLocal / TestAPIUsageCopyWaitsForLocal in
// internal/store. This test must not duplicate those.
func TestSnapshotSchemaNotDecidedBySiblingLocalDB(t *testing.T) {
	// This build's head, measured the way TestPersonalDataDropped measures it.
	fresh, err := store.Open(filepath.Join(t.TempDir(), "level.db"))
	if err != nil {
		t.Fatal(err)
	}
	want := fresh.SchemaVersion()
	_ = fresh.Close()

	src := seedSource(t, seedOpts{})
	outDir := t.TempDir()
	// A local.db one era behind: schema 7. The faithful V1..V7 walk is
	// localAt's, in internal/store (forward_migration_test.go); the probes
	// this fixture has to satisfy read local.sqlite_master table names only,
	// so the four tables the v26 copy writes into plus the version stamp
	// reproduce the shape without copying the DDL across packages. All four
	// matter: with only saved_views the v26 probe passes but the copy itself
	// fails on local.watches and the build errors — the field defect was
	// quieter, a build that succeeds one version short.
	behind := filepath.Join(outDir, "local.db")
	raw, err := sql.Open("sqlite", "file:"+behind)
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		`CREATE TABLE saved_views (
		  id TEXT PRIMARY KEY, name TEXT NOT NULL, config TEXT NOT NULL,
		  created_at TEXT, updated_at TEXT)`,
		`CREATE TABLE watches (key TEXT PRIMARY KEY, created_at TEXT)`,
		`CREATE TABLE favorites (key TEXT PRIMARY KEY, created_at TEXT)`,
		`CREATE TABLE feed_reads (event_id TEXT PRIMARY KEY, read_at TEXT NOT NULL)`,
	} {
		if _, err := raw.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// The field condition: a dev build leaves a behind local.db behind
	// (RefuseForward), which is what keeps the stray around for the next
	// snapshot to trip over — under MigrateForward, EnsureLocal would heal
	// it to head and hide the defect. Restored to the zero value: no test in
	// this package touches the process default (and none run in parallel),
	// so OpenOptions{} is what surrounds this test.
	store.SetDefaultOpenOptions(store.OpenOptions{ForwardMigration: store.RefuseForward, BuildVersion: "0.0.0-dev"})
	t.Cleanup(func() { store.SetDefaultOpenOptions(store.OpenOptions{}) })

	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	res, err := Build(Options{From: src, Out: filepath.Join(outDir, "probe.db"), Seed: 1, Now: now})
	if err != nil {
		t.Fatalf("Build with a behind local.db in the output directory: %v", err)
	}
	artifact := openRO(t, res.Path)
	defer artifact.Close()
	var got int
	if err := artifact.QueryRow(`PRAGMA user_version`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("artifact user_version = %d, want %d (this build's head): a local.db beside the output decided the snapshot's schema", got, want)
	}
	// The stray is adopted by nothing: same version it came in with.
	stray := openRO(t, behind)
	defer stray.Close()
	var uv int
	if err := stray.QueryRow(`PRAGMA user_version`).Scan(&uv); err != nil {
		t.Fatal(err)
	}
	if uv != 7 {
		t.Errorf("stray local.db user_version = %d, want 7 (the build must not migrate someone else's file)", uv)
	}

	// The other half of the defect: a build into a clean directory must not
	// create a local.db beside its output — that is the provenance of the
	// strays this gate opens with.
	clean := t.TempDir()
	if _, err := Build(Options{From: src, Out: filepath.Join(clean, "snap.db"), Seed: 1, Now: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(clean, "local.db")); err == nil {
		t.Error("snapshot build created a local.db beside its output; an artifact owns no sibling personal-history file")
	}
}

func TestContentPreserved(t *testing.T) {
	src := seedSource(t, seedOpts{})
	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	if _, err := Build(Options{From: src, Out: out, Seed: 1, Now: now}); err != nil {
		t.Fatal(err)
	}
	srcDB := openRO(t, src)
	defer srcDB.Close()
	dstDB := openRO(t, out)
	defer dstDB.Close()

	assertCount := func(db *sql.DB, q string, want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("%s → %d, want %d", q, n, want)
		}
	}
	assertCount(srcDB, `SELECT COUNT(*) FROM issues`, 2)
	assertCount(dstDB, `SELECT COUNT(*) FROM issues`, 2)
	assertCount(dstDB, `SELECT COUNT(*) FROM comments`, 1)
	assertCount(dstDB, `SELECT COUNT(*) FROM changelog`, 2)
	assertCount(dstDB, `SELECT COUNT(*) FROM links`, 2)

	var title, status string
	if err := dstDB.QueryRow(`
		SELECT summary, status FROM issues_full WHERE key = 'NMB-1'`).Scan(&title, &status); err != nil {
		t.Fatalf("issues_full: %v", err)
	}
	if title != "Idempotency retry drops key" {
		t.Errorf("title = %q", title)
	}
	if status != "In Progress" {
		t.Errorf("status = %q", status)
	}

	// FTS must find a known word from the body.
	var hit int
	err := dstDB.QueryRow(`
		SELECT COUNT(*) FROM items_fts f
		JOIN items it ON it.rowid = f.rowid
		WHERE items_fts MATCH 'idempotency'`).Scan(&hit)
	if err != nil {
		t.Fatalf("fts: %v", err)
	}
	if hit < 1 {
		t.Error("expected FTS hit for 'idempotency'")
	}
}

// TestCommentThreadParentSurvivesTheScrub pins GDK-1911: commentColumns is
// the scrubber's copy list, and parent_id was missing from it — a
// regenerated fixture's comments all came out parentless while the source
// knew the thread. NULL stays reserved for "parent unknown"; a parent the
// source states must arrive.
func TestCommentThreadParentSurvivesTheScrub(t *testing.T) {
	src := seedSource(t, seedOpts{withPages: true})
	sdb, err := openSQLite(src, false)
	if err != nil {
		t.Fatal(err)
	}
	threaded := []struct{ id, parent string }{
		{"jira:c-1", "jira:c-0"},
		{"confluence:c-1", "confluence:c-0"},
	}
	for _, up := range threaded {
		if _, err := sdb.Exec(`UPDATE comments SET parent_id = ? WHERE id = ?`, up.parent, up.id); err != nil {
			t.Fatalf("seed %s: %v", up.id, err)
		}
	}
	if _, err := sdb.Exec(`UPDATE comments SET visibility_type = 'role', visibility_value = 'Administrators', jsd_public = 0 WHERE id = 'jira:c-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := sdb.Exec(`UPDATE issues_raw SET security_level_id = '10100', security_level = 'Staff'`); err != nil {
		t.Fatal(err)
	}
	sdb.Close()

	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	res, err := Build(Options{From: src, Out: out, Seed: 1, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.RestrictedIssues != res.Issues || res.RestrictedComments != 1 {
		t.Errorf("reported %d restricted issues and %d comments, want %d and 1", res.RestrictedIssues, res.RestrictedComments, res.Issues)
	}
	db := openRO(t, out)
	defer db.Close()
	var restricted string
	if err := db.QueryRow(`SELECT COALESCE(group_concat(id), '') FROM comments
		WHERE visibility_type = 'role' AND visibility_value = 'Administrators' AND jsd_public = 0`).Scan(&restricted); err != nil {
		t.Fatal(err)
	}
	if restricted != "jira:c-1" {
		t.Errorf("restricted comments in the snapshot = %q, want jira:c-1: it reads as open to everybody", restricted)
	}
	var open int
	if err := db.QueryRow(`SELECT COUNT(*) FROM issues WHERE security_level_id IS NOT '10100' OR security_level IS NOT 'Staff'`).Scan(&open); err != nil || open != 0 {
		t.Errorf("%d issues lost their security level in the snapshot (%v)", open, err)
	}
	for _, want := range threaded {
		var parent sql.NullString
		if err := db.QueryRow(`SELECT parent_id FROM comments WHERE id = ?`, want.id).Scan(&parent); err != nil {
			t.Fatalf("read %s: %v", want.id, err)
		}
		if !parent.Valid || parent.String != want.parent {
			t.Errorf("%s parent_id = %q (valid=%v), want %q — the scrubber dropped the thread again",
				want.id, parent.String, parent.Valid, want.parent)
		}
	}
}

// TestDocumentsPreserved asserts wiki pages, spaces, item_refs, page items,
// page comments, and page FTS survive the snapshot pipeline (silent data loss
// otherwise: DOCS empty on a shared mirror).
func TestDocumentsPreserved(t *testing.T) {
	src := seedSource(t, seedOpts{withPages: true})
	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	if _, err := Build(Options{From: src, Out: out, Seed: 1, Now: now}); err != nil {
		t.Fatal(err)
	}
	dst := openRO(t, out)
	defer dst.Close()

	assertCount := func(q string, want int) {
		t.Helper()
		var n int
		if err := dst.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("%s → %d, want %d", q, n, want)
		}
	}

	// Issues still land.
	assertCount(`SELECT COUNT(*) FROM issues`, 2)
	// One space, two pages, one page→issue ref, one issue→page ref.
	assertCount(`SELECT COUNT(*) FROM spaces`, 1)
	assertCount(`SELECT COUNT(*) FROM pages`, 2)
	assertCount(`SELECT COUNT(*) FROM items WHERE kind = 'page'`, 2)
	assertCount(`SELECT COUNT(*) FROM item_refs`, 2)
	// Issue comment (1) + page comment (1).
	assertCount(`SELECT COUNT(*) FROM comments`, 2)
	assertCount(`SELECT COUNT(*) FROM comments c
		JOIN items it ON it.id = c.item_id WHERE it.kind = 'page'`, 1)

	// Page projection fields round-trip (body_adf is body content — same as issues).
	var spaceKey, bodyADF, excerpt, title string
	var version int
	err := dst.QueryRow(`
		SELECT p.space_key, p.version, p.body_adf, p.excerpt, it.title
		FROM pages p JOIN items it ON it.id = p.item_id
		WHERE it.key = '100'`).Scan(&spaceKey, &version, &bodyADF, &excerpt, &title)
	if err != nil {
		t.Fatalf("page 100: %v", err)
	}
	if spaceKey != "ENG" {
		t.Errorf("space_key = %q, want ENG", spaceKey)
	}
	if version != 3 {
		t.Errorf("version = %d, want 3", version)
	}
	if title != "Runbook: gateway timeout" {
		t.Errorf("title = %q", title)
	}
	if !strings.Contains(bodyADF, "runbookBody") {
		t.Errorf("body_adf missing expected text: %q", bodyADF)
	}
	if excerpt == "" {
		t.Error("excerpt empty")
	}

	// Space name join target.
	var spaceName string
	if err := dst.QueryRow(`SELECT name FROM spaces WHERE key = 'ENG'`).Scan(&spaceName); err != nil {
		t.Fatal(err)
	}
	if spaceName != "Engineering" {
		t.Errorf("space name = %q, want Engineering", spaceName)
	}

	// item_refs: page mentions issue; issue mentions page.
	var via string
	if err := dst.QueryRow(`
		SELECT via FROM item_refs
		WHERE item_id = 'confluence:100' AND target_kind = 'issue' AND target_key = 'NMB-1'`).
		Scan(&via); err != nil {
		t.Fatalf("page→issue ref: %v", err)
	}
	if via == "" {
		t.Error("via empty on page→issue ref")
	}
	if err := dst.QueryRow(`
		SELECT via FROM item_refs
		WHERE item_id = 'jira:10001' AND target_kind = 'page' AND target_key = '100'`).
		Scan(&via); err != nil {
		t.Fatalf("issue→page ref: %v", err)
	}

	// FTS indexes page body and page comment text.
	var hit int
	if err := dst.QueryRow(`
		SELECT COUNT(*) FROM items_fts f
		JOIN items it ON it.rowid = f.rowid
		WHERE it.kind = 'page' AND items_fts MATCH 'runbookBody'`).Scan(&hit); err != nil {
		t.Fatalf("page body fts: %v", err)
	}
	if hit < 1 {
		t.Error("expected FTS hit for page body word 'runbookBody'")
	}
	if err := dst.QueryRow(`
		SELECT COUNT(*) FROM items_fts f
		JOIN items it ON it.rowid = f.rowid
		WHERE it.kind = 'page' AND items_fts MATCH 'pagecomment'`).Scan(&hit); err != nil {
		t.Fatalf("page comment fts: %v", err)
	}
	if hit < 1 {
		t.Error("expected FTS hit for page comment word 'pagecomment'")
	}

	// Personal scrub still holds when documents are present. Same shape as
	// TestPersonalDataDropped post-GDK-1934: the v38-dropped four are absent
	// from the artifact's own schema (the old count queries answered through
	// the local.db the build used to sire beside its output), the rest must
	// carry no rows.
	for _, table := range []string{"saved_views", "watches", "favorites", "feed_reads"} {
		var n int
		if err := dst.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s exists in the artifact, want absent", table)
		}
	}
	for _, table := range []string{"deleted_items", "enrichments", "api_usage", "source_queries"} {
		var n int
		if err := dst.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s count = %d, want 0", table, n)
		}
	}
}

// TestCredentialInPageRejected covers the pages body_adf/excerpt path of the
// credential scan — a secret only in page content must refuse publish.
func TestCredentialInPageRejected(t *testing.T) {
	src := seedSource(t, seedOpts{withPages: true, withPageSecret: true})
	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	_, err := Build(Options{From: src, Out: out, Seed: 1, Now: now, Force: true})
	if err == nil {
		t.Fatal("expected credential error for page body")
	}
	if !strings.Contains(err.Error(), "credential-shaped") {
		t.Errorf("error = %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("output file exists after credential failure: %v", err)
	}
}

// The spread re-times the changelog, so a stamp carried from the source points
// at a moment nobody was assigned (GDK-2188).
func TestAssigneeChangedAtFollowsTheChangelog(t *testing.T) {
	out := filepath.Join(t.TempDir(), "snap.db")
	if _, err := Build(Options{From: seedSource(t, seedOpts{spreadish: true}), Out: out, Scale: 3, Spread: 90 * 24 * time.Hour,
		Seed: 1, Now: time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	db := openRO(t, out)
	defer db.Close()
	var assigned, drifted int
	if err := db.QueryRow(`
		SELECT COUNT(*), COALESCE(SUM(i.assignee_changed_at IS NOT c.at), 0)
		FROM issues i JOIN (SELECT item_id, MAX(at) AS at FROM changelog WHERE field = 'assignee' GROUP BY item_id) c
		  ON c.item_id = i.item_id`).Scan(&assigned, &drifted); err != nil {
		t.Fatal(err)
	}
	if assigned == 0 || drifted != 0 {
		t.Errorf("%d of %d issues carry an assignee_changed_at that is not their last assignment", drifted, assigned)
	}
}

func TestSpreadInvariants(t *testing.T) {
	src := seedSource(t, seedOpts{spreadish: true})
	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	window := 90 * 24 * time.Hour
	if _, err := Build(Options{From: src, Out: out, Spread: window, Seed: 1, Now: now}); err != nil {
		t.Fatal(err)
	}
	db := openRO(t, out)
	defer db.Close()

	type row struct {
		key, created, updated, statusCh, resolved, reopened, assigneeCh string
	}
	rows, err := db.Query(`
		SELECT key, created_at, updated_at,
			COALESCE(status_changed_at,''), COALESCE(resolved_at,''),
			COALESCE(reopened_at,''), COALESCE(assignee_changed_at,'')
		FROM issues ORDER BY created_at, key`)
	if err != nil {
		t.Fatal(err)
	}
	var issues []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.key, &r.created, &r.updated, &r.statusCh, &r.resolved, &r.reopened, &r.assigneeCh); err != nil {
			t.Fatal(err)
		}
		issues = append(issues, r)
	}
	rows.Close()
	if len(issues) < 2 {
		t.Fatalf("need ≥2 issues, got %d", len(issues))
	}

	// Order of keys by created must match source order (NMB-1 then NMB-2).
	if issues[0].key != "NMB-1" || issues[1].key != "NMB-2" {
		t.Errorf("created order keys = %s, %s", issues[0].key, issues[1].key)
	}

	for _, is := range issues {
		c, ok := parseTime(is.created)
		if !ok {
			t.Fatalf("bad created %q", is.created)
		}
		u, ok := parseTime(is.updated)
		if !ok {
			t.Fatalf("bad updated %q", is.updated)
		}
		if u.Before(c) {
			t.Errorf("%s: updated before created", is.key)
		}
		for _, label := range []struct {
			name, s string
		}{
			{"status_changed_at", is.statusCh},
			{"resolved_at", is.resolved},
			{"reopened_at", is.reopened},
			{"assignee_changed_at", is.assigneeCh},
		} {
			if label.s == "" {
				continue
			}
			tt, ok := parseTime(label.s)
			if !ok {
				t.Errorf("%s %s unparsable %q", is.key, label.name, label.s)
				continue
			}
			if tt.Before(c) || tt.After(u) {
				t.Errorf("%s %s %v outside [%v, %v]", is.key, label.name, tt, c, u)
			}
		}

		// Comments and changelog for this issue.
		itemID := ""
		if err := db.QueryRow(`SELECT item_id FROM issues WHERE key = ?`, is.key).Scan(&itemID); err != nil {
			t.Fatal(err)
		}
		crows, err := db.Query(`SELECT created_at, updated_at FROM comments WHERE item_id = ?`, itemID)
		if err != nil {
			t.Fatal(err)
		}
		for crows.Next() {
			var ca, ua string
			if err := crows.Scan(&ca, &ua); err != nil {
				t.Fatal(err)
			}
			for _, s := range []string{ca, ua} {
				tt, ok := parseTime(s)
				if !ok {
					continue
				}
				if tt.Before(c) || tt.After(u) {
					t.Errorf("%s comment %v outside issue span", is.key, tt)
				}
			}
		}
		crows.Close()
		hrows, err := db.Query(`SELECT at FROM changelog WHERE item_id = ?`, itemID)
		if err != nil {
			t.Fatal(err)
		}
		for hrows.Next() {
			var at string
			if err := hrows.Scan(&at); err != nil {
				t.Fatal(err)
			}
			tt, ok := parseTime(at)
			if !ok {
				continue
			}
			if tt.Before(c) || tt.After(u) {
				t.Errorf("%s changelog %v outside issue span", is.key, tt)
			}
		}
		hrows.Close()
	}

	// Span of created_at should cover most of the window.
	c0, _ := parseTime(issues[0].created)
	cN, _ := parseTime(issues[len(issues)-1].created)
	span := cN.Sub(c0)
	if span < window*8/10 {
		t.Errorf("created span %v too small for window %v", span, window)
	}
	// Min created near now-window, max near now.
	start := now.Add(-window)
	if c0.Before(start.Add(-time.Minute)) || c0.After(start.Add(time.Hour)) {
		// even spacing puts first at exactly start
		if !c0.Equal(start) {
			t.Errorf("min created %v, want near %v", c0, start)
		}
	}
	if cN.Before(now.Add(-time.Hour)) || cN.After(now.Add(time.Minute)) {
		if !cN.Equal(now) {
			t.Errorf("max created %v, want near %v", cN, now)
		}
	}
}

// TestPageSpreadInvariants closes GDK-1731 at the Build level: pages and
// their comments ride the same --spread window the issues do. The source
// carries the two pathologies the committed fixture shipped with — a page
// whose updated_at sits before its created_at, and a comment stamp the ISO
// parser cannot read — and the assertions are the invariants the placement
// owes on every kind, not just issues: created ≤ updated, every comment
// inside its own item's span, no comment edited before it was written.
func TestPageSpreadInvariants(t *testing.T) {
	src := seedSource(t, seedOpts{withPages: true, spreadish: true})

	// Pathologies straight into the source (Build migrates a scratch copy,
	// so this file is the test's to corrupt): the runbook page's updated_at
	// moved an hour before its created_at, and its comment's created_at
	// rewritten into the space-separated shape the 2026-09-09 measurement
	// found on the fixture ('2026-09-09 09:04:06' — not ISO, parseTime
	// rejects it). FAIL-first: with pages kept as source, this test's
	// inverted-stamp and outside-span assertions fire on exactly these rows.
	raw, err := sql.Open("sqlite", "file:"+src+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE items SET updated_at = '2025-12-31T23:00:00.000Z'
		WHERE id = 'confluence:100'`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE comments SET created_at = '2026-09-09 09:04:06'
		WHERE id = 'confluence:c-1'`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	window := 90 * 24 * time.Hour
	if _, err := Build(Options{From: src, Out: out, Spread: window, Seed: 1, Now: now}); err != nil {
		t.Fatal(err)
	}
	db := openRO(t, out)
	defer db.Close()

	// Every item of every kind: parsable stamps, created ≤ updated.
	rows, err := db.Query(`SELECT kind, key, created_at, updated_at FROM items ORDER BY created_at, key`)
	if err != nil {
		t.Fatal(err)
	}
	var pages int
	for rows.Next() {
		var kind, key, created, updated string
		if err := rows.Scan(&kind, &key, &created, &updated); err != nil {
			t.Fatal(err)
		}
		c, okC := parseTime(created)
		u, okU := parseTime(updated)
		if !okC || !okU {
			t.Errorf("%s %s: unparsable stamps created=%q updated=%q", kind, key, created, updated)
			continue
		}
		if u.Before(c) {
			t.Errorf("%s %s: updated_at %v before created_at %v", kind, key, u, c)
		}
		if kind == "page" {
			pages++
		}
	}
	rows.Close()
	if pages != 2 {
		t.Fatalf("pages in snapshot = %d, want 2", pages)
	}

	// Source order survives the window: the runbook (source-created first)
	// still precedes the architecture page.
	var k1, k2 string
	if err := db.QueryRow(`SELECT key FROM items WHERE kind = 'page' ORDER BY created_at, key LIMIT 1`).Scan(&k1); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT key FROM items WHERE kind = 'page' ORDER BY created_at DESC, key DESC LIMIT 1`).Scan(&k2); err != nil {
		t.Fatal(err)
	}
	if k1 != "100" || k2 != "200" {
		t.Errorf("page order after spread = %s, %s; want 100 then 200", k1, k2)
	}

	// Every comment of every kind sits inside its own item's span, and no
	// comment was edited before it was written. The space-separated source
	// stamp must come back normalized: place() rides unparsable rows on the
	// first beat, which is a formatted destination instant.
	crows, err := db.Query(`
		SELECT i.kind, i.key, c.created_at, c.updated_at
		FROM comments c JOIN items i ON i.id = c.item_id`)
	if err != nil {
		t.Fatal(err)
	}
	var pageComments int
	for crows.Next() {
		var kind, key, created, updated string
		if err := crows.Scan(&kind, &key, &created, &updated); err != nil {
			t.Fatal(err)
		}
		cC, okC := parseTime(created)
		cU, okU := parseTime(updated)
		if !okC || !okU {
			t.Errorf("%s %s: comment stamps unparsable after spread: %q / %q", kind, key, created, updated)
			continue
		}
		if cU.Before(cC) {
			t.Errorf("%s %s: comment updated %v before created %v", kind, key, cU, cC)
		}
		var iC, iU time.Time
		var sC, sU string
		if err := db.QueryRow(`SELECT created_at, updated_at FROM items WHERE key = ? AND kind = ?`, key, kind).Scan(&sC, &sU); err != nil {
			t.Fatal(err)
		}
		iC, _ = parseTime(sC)
		iU, _ = parseTime(sU)
		if cC.Before(iC) || cC.After(iU) {
			t.Errorf("%s %s: comment created %v outside item span [%v, %v]", kind, key, cC, iC, iU)
		}
		if cU.Before(iC) || cU.After(iU) {
			t.Errorf("%s %s: comment updated %v outside item span [%v, %v]", kind, key, cU, iC, iU)
		}
		if kind == "page" {
			pageComments++
		}
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		t.Fatal(err)
	}
	if pageComments == 0 {
		t.Fatal("no page comments in snapshot; the span assertion measured nothing")
	}
}

// TestPageSpreadWithoutIssues pins the wiki-only property: applySpread bails
// out when nothing was planned, so a documents-only source gets its window
// only because applyPageSpread stands on its own.
func TestPageSpreadWithoutIssues(t *testing.T) {
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	window := 90 * 24 * time.Hour
	pages := make([]pageRow, 3)
	for i := range pages {
		pages[i] = pageRow{
			itemID:    fmt.Sprintf("confluence:%d", i+1),
			key:       fmt.Sprintf("%d", i+1),
			createdAt: formatTime(now.Add(-time.Duration(i+1) * time.Hour)),
			itemCols:  map[string]any{"updated_at": formatTime(now.Add(-time.Duration(i) * time.Hour))},
		}
	}
	ch := children{commentsBy: map[string][]map[string]any{
		"confluence:1": {
			{"created_at": "2026-09-09 09:04:06", "updated_at": formatTime(now.Add(-30 * time.Minute))},
		},
	}}

	applyPageSpread(pages, window, now, 1, ch)

	prev := now.Add(-window)
	for i, p := range pages {
		if !p.useMap {
			t.Fatalf("page %d not planned", i)
		}
		c, okC := parseTime(p.itemCreatedAt)
		u, okU := parseTime(p.itemUpdatedAt)
		if !okC || !okU {
			t.Fatalf("page %d: unparsable planned stamps %q %q", i, p.itemCreatedAt, p.itemUpdatedAt)
		}
		if u.Before(c) {
			t.Errorf("page %d: updated %v before created %v", i, u, c)
		}
		if c.Before(prev) {
			t.Errorf("page %d created %v breaks the even order (previous %v)", i, c, prev)
		}
		prev = c
		if p.itemSyncedAt != formatTime(now) {
			t.Errorf("page %d synced_at = %q, want now", i, p.itemSyncedAt)
		}
	}
	// The unparsable comment stamp rides the first beat and comes back a
	// formatted instant inside the page's span.
	p0 := pages[0]
	if len(p0.events.commentNew) != 1 {
		t.Fatalf("page 1 comment placements = %d, want 1", len(p0.events.commentNew))
	}
	cC, ok := parseTime(p0.events.commentNew[0])
	if !ok {
		t.Fatalf("unparsable source stamp was not normalized: %q", p0.events.commentNew[0])
	}
	cU, _ := parseTime(p0.events.commentUpd[0])
	lo, _ := parseTime(p0.itemCreatedAt)
	hi, _ := parseTime(p0.itemUpdatedAt)
	if cC.Before(lo) || cC.After(hi) {
		t.Errorf("comment created %v outside page span [%v, %v]", cC, lo, hi)
	}
	if cU.Before(cC) {
		t.Errorf("comment updated %v before created %v", cU, cC)
	}
}

func TestDeterminism(t *testing.T) {
	src := seedSource(t, seedOpts{spreadish: true})
	dir := t.TempDir()
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	opts := Options{From: src, Spread: 30 * 24 * time.Hour, Scale: 5, Seed: 42, Now: now, DeriveSprints: true}
	out1 := filepath.Join(dir, "a.db")
	out2 := filepath.Join(dir, "b.db")
	opts.Out = out1
	if _, err := Build(opts); err != nil {
		t.Fatal(err)
	}
	opts.Out = out2
	if _, err := Build(opts); err != nil {
		t.Fatal(err)
	}
	h1 := logicalHash(t, out1)
	h2 := logicalHash(t, out2)
	if h1 != h2 {
		t.Errorf("logical hashes differ:\n  %s\n  %s", h1, h2)
	}
	db := openRO(t, out1)
	defer db.Close()
	var last string
	if err := db.QueryRow(`SELECT MAX(synced_at) FROM items`).Scan(&last); err != nil || last != formatTime(now) {
		t.Errorf("last synced_at = %q (%v), want the build clock %q", last, err, formatTime(now))
	}
}

func TestScale(t *testing.T) {
	src := seedSource(t, seedOpts{})
	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	if _, err := Build(Options{From: src, Out: out, Scale: 7, Seed: 1, Now: now}); err != nil {
		t.Fatal(err)
	}
	db := openRO(t, out)
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM issues`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 7 {
		t.Fatalf("issues = %d, want 7", n)
	}
	var dup int
	if err := db.QueryRow(`
		SELECT COUNT(*) FROM (
			SELECT key FROM items GROUP BY key HAVING COUNT(*) > 1
		)`).Scan(&dup); err != nil {
		t.Fatal(err)
	}
	if dup != 0 {
		t.Errorf("duplicate items.key groups: %d", dup)
	}
	if err := db.QueryRow(`
		SELECT COUNT(*) FROM (
			SELECT key FROM issues GROUP BY key HAVING COUNT(*) > 1
		)`).Scan(&dup); err != nil {
		t.Fatal(err)
	}
	if dup != 0 {
		t.Errorf("duplicate issues.key groups: %d", dup)
	}
	// No orphan children.
	for _, q := range []string{
		`SELECT COUNT(*) FROM comments c LEFT JOIN items i ON i.id = c.item_id WHERE i.id IS NULL`,
		`SELECT COUNT(*) FROM changelog c LEFT JOIN items i ON i.id = c.item_id WHERE i.id IS NULL`,
		`SELECT COUNT(*) FROM attachments a LEFT JOIN items i ON i.id = a.item_id WHERE i.id IS NULL`,
		`SELECT COUNT(*) FROM links l LEFT JOIN items i ON i.id = l.item_id WHERE i.id IS NULL`,
	} {
		var orphans int
		if err := db.QueryRow(q).Scan(&orphans); err != nil {
			t.Fatal(err)
		}
		if orphans != 0 {
			t.Errorf("orphans for %s: %d", q, orphans)
		}
	}
}

// TestScaleClonesMixSlices is the gate for GDK-1558. A clone keeps its
// source's title, body, comments, status and changelog, so if it also kept the
// source's assignee and priority then a slice narrowed to one (assignee,
// priority) pair — which is what the "My issues" view is — held one title
// repeated once per clone. Measured on the shipped 20k snapshot before the
// fix: the (Dana Whitfield, Highest, inprogress) cell was 37 rows and one
// distinct summary.
//
// The rotation that breaks that up must not flatten the source's shape while
// doing it: a flat cycle through the pools gives every value an equal share,
// which turned the demo's Medium-heavy priority menu near-uniform. So this
// asserts both halves — cells mix sources, AND the output histogram is the
// source's.
func TestScaleClonesMixSlices(t *testing.T) {
	src := seedSource(t, seedOpts{facetMix: true})
	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	// 8 sources, 56 clones — a whole number of rounds (7 per source), which is
	// what makes the expected share drift exactly zero rather than merely
	// small. The 1.0pp tolerance below is therefore slack, not a fudge: a
	// rotation that ignores the weights lands ~28pp out (measured on this
	// seed against the flat-cycle version).
	const scale = 64
	const tolerancePP = 1.0
	if _, err := Build(Options{From: src, Out: out, Scale: scale, Seed: 1, Now: now}); err != nil {
		t.Fatal(err)
	}

	type facets struct{ assignee, assigneeID, assigneeEmail, priority, priorityID, rank string }
	type row struct {
		id, title string
		clone     bool
		f         facets
	}
	read := func(path string) []row {
		db := openRO(t, path)
		defer db.Close()
		// A NULL and an empty string must not read alike: "unassigned" is NULL
		// in issues_raw.assignee, and a rotation that turned it into the empty
		// string would break every `assignee IS NULL` filter without moving a
		// single count.
		rows, err := db.Query(`
			SELECT it.id, it.title,
			       CASE WHEN ir.assignee       IS NULL THEN '<null>' ELSE ir.assignee       END,
			       CASE WHEN ir.assignee_id    IS NULL THEN '<null>' ELSE ir.assignee_id    END,
			       CASE WHEN ir.assignee_email IS NULL THEN '<null>' ELSE ir.assignee_email END,
			       CASE WHEN ir.priority       IS NULL THEN '<null>' ELSE ir.priority       END,
			       CASE WHEN ir.priority_id    IS NULL THEN '<null>' ELSE ir.priority_id    END,
			       CAST(ir.priority_rank AS TEXT)
			FROM issues_raw ir JOIN items it ON it.id = ir.item_id
			ORDER BY it.id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.title, &r.f.assignee, &r.f.assigneeID, &r.f.assigneeEmail,
				&r.f.priority, &r.f.priorityID, &r.f.rank); err != nil {
				t.Fatal(err)
			}
			r.clone = strings.HasPrefix(r.id, "snap:clone:")
			out = append(out, r)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	srcRows := read(src)
	if len(srcRows) < 3 {
		t.Fatalf("seed has %d issues; the mixing assertion needs at least 3", len(srcRows))
	}
	srcFacet := map[string]facets{} // title → its source bag
	people := map[facets]int{}      // assignee bag → source rows carrying it
	prios := map[facets]int{}       // priority bag → source rows carrying it
	assigneeOnly := func(f facets) facets {
		return facets{assignee: f.assignee, assigneeID: f.assigneeID, assigneeEmail: f.assigneeEmail}
	}
	priorityOnly := func(f facets) facets {
		return facets{priority: f.priority, priorityID: f.priorityID, rank: f.rank}
	}
	for _, r := range srcRows {
		if _, dup := srcFacet[r.title]; dup {
			t.Fatalf("seed title %q is not unique; the gate keys sources by title", r.title)
		}
		srcFacet[r.title] = r.f
		people[assigneeOnly(r.f)]++
		prios[priorityOnly(r.f)]++
	}
	if len(people) < 2 || len(prios) < 2 {
		t.Fatalf("seed pools too small to rotate: %d assignees, %d priorities", len(people), len(prios))
	}

	got := read(out)
	if len(got) != scale {
		t.Fatalf("output has %d issues, want %d", len(got), scale)
	}

	outPeople := map[facets]int{}
	outPrios := map[facets]int{}
	cells := map[[2]string]map[string]bool{} // (assignee, priority) → distinct source titles
	cellRows := map[[2]string]int{}
	originals := 0
	for _, r := range got {
		want, known := srcFacet[r.title]
		if !known {
			t.Fatalf("output title %q is not one of the source's — clones must not invent titles", r.title)
		}
		// (c) Originals are never rotated.
		if !r.clone {
			originals++
			if r.f != want {
				t.Errorf("original %s (%s): facets %+v, want the source's %+v", r.id, r.title, r.f, want)
			}
		}
		// (d) Nothing invented: every bag came out of the source's pools.
		if people[assigneeOnly(r.f)] == 0 {
			t.Errorf("%s: assignee %q/%q/%q is not in the source's pool", r.title, r.f.assignee, r.f.assigneeID, r.f.assigneeEmail)
		}
		if prios[priorityOnly(r.f)] == 0 {
			t.Errorf("%s: priority %q/%q/%q is not in the source's pool", r.title, r.f.priority, r.f.priorityID, r.f.rank)
		}
		outPeople[assigneeOnly(r.f)]++
		outPrios[priorityOnly(r.f)]++
		cell := [2]string{r.f.assignee, r.f.priority}
		if cells[cell] == nil {
			cells[cell] = map[string]bool{}
		}
		cells[cell][r.title] = true
		cellRows[cell]++
	}
	if originals != len(srcRows) {
		t.Errorf("output holds %d originals, want %d", originals, len(srcRows))
	}

	// (a) No cell of any size worth looking at is one source repeated.
	for cell, titles := range cells {
		rows := cellRows[cell]
		if rows < 4 {
			continue
		}
		want := min(rows, 3)
		if len(titles) < want {
			t.Errorf("cell assignee=%q priority=%q: %d rows but only %d distinct source(s), want >= %d",
				cell[0], cell[1], rows, len(titles), want)
		}
	}

	// (b) The output keeps the source's shape.
	checkShares := func(what string, srcCount, outCount map[facets]int, label func(facets) string) {
		for bag, n := range srcCount {
			srcShare := float64(n) / float64(len(srcRows)) * 100
			outShare := float64(outCount[bag]) / float64(len(got)) * 100
			if drift := outShare - srcShare; drift > tolerancePP || drift < -tolerancePP {
				t.Errorf("%s %s: source %.2f%%, output %.2f%% (drift %+.2fpp, tolerance ±%.1fpp)",
					what, label(bag), srcShare, outShare, drift, tolerancePP)
			}
		}
	}
	checkShares("assignee", people, outPeople, func(f facets) string { return f.assignee })
	checkShares("priority", prios, outPrios, func(f facets) string { return f.priority })

	// The symptom itself: the narrow slice the flagship clip opens on.
	one := srcFacet["Idempotency retry drops key"]
	db := openRO(t, out)
	defer db.Close()
	var distinct, total int
	if err := db.QueryRow(`
		SELECT COUNT(DISTINCT it.title), COUNT(*)
		FROM issues_raw ir JOIN items it ON it.id = ir.item_id
		WHERE ir.assignee = ? AND ir.priority = ?`, one.assignee, one.priority).Scan(&distinct, &total); err != nil {
		t.Fatal(err)
	}
	if distinct < 2 {
		t.Errorf("slice assignee=%q priority=%q: %d rows but %d distinct title(s) — the slice is one issue repeated",
			one.assignee, one.priority, total, distinct)
	}
}

func TestCredentialRejected(t *testing.T) {
	src := seedSource(t, seedOpts{withSecret: true})
	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	_, err := Build(Options{From: src, Out: out, Seed: 1, Now: now, Force: true})
	if err == nil {
		t.Fatal("expected credential error")
	}
	if !strings.Contains(err.Error(), "credential-shaped") {
		t.Errorf("error = %v", err)
	}
	// Must not leave the output path or a tmp sibling.
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("output file exists after credential failure: %v", err)
	}
	matches, _ := filepath.Glob(out + ".tmp-*")
	if len(matches) > 0 {
		t.Errorf("temp files left behind: %v", matches)
	}
}

func TestForceOverwrite(t *testing.T) {
	src := seedSource(t, seedOpts{})
	out := filepath.Join(t.TempDir(), "snap.db")
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	if _, err := Build(Options{From: src, Out: out, Seed: 1, Now: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(Options{From: src, Out: out, Seed: 1, Now: now}); err == nil {
		t.Fatal("expected refuse without --force")
	}
	if _, err := Build(Options{From: src, Out: out, Seed: 1, Now: now, Force: true}); err != nil {
		t.Fatal(err)
	}
}

// --- fixtures ----------------------------------------------------------------

type seedOpts struct {
	withPersonal   bool
	withSecret     bool
	withPageSecret bool
	withPages      bool
	spreadish      bool
	// facetMix (GDK-1558) grows the seed from 2 issues to 8 with a deliberately
	// lopsided facet histogram — assignee NULL×4 / Ada×3 / Bo×1, priority
	// High×1 / Medium×5 / Low×2 — because the two-issue seed cannot express
	// what the clone rotation has to preserve: three or more sources per cell,
	// and a shape that a flat cycle visibly flattens. Off by default, so every
	// other test still sees the original two issues.
	facetMix bool
}

func seedSource(t *testing.T, o seedOpts) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "src.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSource(context.Background(), store.Source{
		ID: "jira", Kind: "jira", BaseURL: "https://example.invalid",
	}); err != nil {
		t.Fatal(err)
	}
	if o.withPages {
		if err := db.UpsertSource(context.Background(), store.Source{
			ID: "confluence", Kind: "confluence", BaseURL: "https://example.invalid/wiki",
		}); err != nil {
			t.Fatal(err)
		}
	}

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1c := base
	t1u := base.Add(48 * time.Hour)
	t2c := base.Add(24 * time.Hour)
	t2u := base.Add(72 * time.Hour)
	if o.spreadish {
		// Tight cluster so spreading is meaningful.
		t1c = base
		t1u = base.Add(2 * time.Hour)
		t2c = base.Add(10 * time.Minute)
		t2u = base.Add(3 * time.Hour)
	}
	fmtT := func(tm time.Time) string {
		return tm.UTC().Format(config.ISOMilli)
	}
	body := "The idempotency key is dropped when the gateway times out."
	if o.withSecret {
		body = "token ATATT" + strings.Repeat("A", 30) + " should never ship"
	}
	emptyADF := json.RawMessage(`{"type":"doc","version":1,"content":[]}`)
	batch := store.Batch{
		Categories: map[string]string{"1": "new", "3": "inprogress", "5": "done"},
		Priorities: []string{"Highest", "High", "Medium", "Low"},
		Force:      true,
		Records: []store.IssueRecord{
			{
				Item: store.Item{
					ID: "jira:10001", SourceID: "jira", Kind: "issue", ExternalID: "10001",
					Key: "NMB-1", Title: "Idempotency retry drops key", BodyText: body,
					Author: "Reporter", AuthorID: "acc-r",
					URL:       "https://example.invalid/browse/NMB-1",
					CreatedAt: fmtT(t1c), UpdatedAt: fmtT(t1u),
				},
				Issue: store.Issue{
					ProjectKey: "NMB", IssueType: "Bug", IssueTypeID: "10004",
					Status: "In Progress", StatusID: "3", StatusCategory: "inprogress",
					// GDK-1492: the seed carries priority ids so this gate
					// measures the clone rotation and not the id-less-source
					// case that derivePriorityID now fills in. The id is the
					// rank in Batch.Priorities order (Highest 1 … Low 4), which
					// is the contract migrate and the snapshot both use.
					Priority: "High", PriorityID: "2", Assignee: "Ada", AssigneeID: "acc-ada",
					AssigneeEmail: "ada@example.invalid",
					Reporter:      "Reporter", ReporterID: "acc-r",
					DescriptionADF: emptyADF,
				},
				Comments: []store.Comment{{
					ID: "jira:c-1", ExternalID: "c-1", Author: "Ada", AuthorID: "acc-ada",
					BodyADF: emptyADF, BodyText: "Reproduced with sandbox gateway.",
					CreatedAt: fmtT(t1c.Add(time.Hour)), UpdatedAt: fmtT(t1c.Add(time.Hour)),
				}},
				Changelog: []store.ChangeEntry{
					{ID: "jira:h-1", At: fmtT(t1c.Add(30 * time.Minute)), Author: "Ada",
						Field: "status", FromValue: "To Do", FromID: "1", ToValue: "In Progress", ToID: "3"},
					{ID: "jira:h-2", At: fmtT(t1c.Add(90 * time.Minute)), Author: "Ada",
						Field: "assignee", ToValue: "Ada", ToID: "acc-ada"},
				},
				Links: []store.Link{
					{Type: "Blocks", Direction: "outward", TargetKey: "NMB-2"},
				},
			},
			{
				Item: store.Item{
					ID: "jira:10002", SourceID: "jira", Kind: "issue", ExternalID: "10002",
					Key: "NMB-2", Title: "Timeout budget too generous", BodyText: "Cut to 5s.",
					Author: "Reporter", AuthorID: "acc-r",
					CreatedAt: fmtT(t2c), UpdatedAt: fmtT(t2u),
				},
				Issue: store.Issue{
					ProjectKey: "NMB", IssueType: "Task", IssueTypeID: "10002",
					Status: "To Do", StatusID: "1", StatusCategory: "new",
					Priority: "Medium", PriorityID: "3", Reporter: "Reporter", ReporterID: "acc-r",
					DescriptionADF: emptyADF,
				},
				Links: []store.Link{
					{Type: "Blocks", Direction: "inward", TargetKey: "NMB-1"},
				},
			},
		},
	}
	if o.facetMix {
		// Six more issues, distinct titles, so the source carries the
		// histogram documented on seedOpts.facetMix. NMB-3 and NMB-4 share
		// (Ada, Medium) — two sources in one cell is the shape the shipped
		// fixture had and the rotation has to break up.
		// priorityID is the rank in Batch.Priorities order (Highest 1 … Low 4).
		extra := []struct {
			key, title, assignee, assigneeID, priority, priorityID string
		}{
			{"NMB-3", "Retry storm on the payout worker", "Ada", "acc-ada", "Medium", "3"},
			{"NMB-4", "Webhook signature check is case sensitive", "Ada", "acc-ada", "Medium", "3"},
			{"NMB-5", "Ledger export drops the final page", "", "", "Medium", "3"},
			{"NMB-6", "Stale cursor after a partial sync", "", "", "Medium", "3"},
			{"NMB-7", "Audit log omits the actor on bulk edits", "", "", "Low", "4"},
			{"NMB-8", "Settings page loses focus on save", "Bo", "acc-bo", "Low", "4"},
		}
		for i, e := range extra {
			created := base.Add(time.Duration(48+i*6) * time.Hour)
			rec := store.IssueRecord{
				Item: store.Item{
					ID: fmt.Sprintf("jira:1000%d", i+3), SourceID: "jira", Kind: "issue",
					ExternalID: fmt.Sprintf("1000%d", i+3),
					Key:        e.key, Title: e.title, BodyText: "Seeded for facet rotation.",
					Author: "Reporter", AuthorID: "acc-r",
					CreatedAt: fmtT(created), UpdatedAt: fmtT(created.Add(time.Hour)),
				},
				Issue: store.Issue{
					ProjectKey: "NMB", IssueType: "Task", IssueTypeID: "10002",
					Status: "To Do", StatusID: "1", StatusCategory: "new",
					Priority: e.priority, PriorityID: e.priorityID,
					Assignee: e.assignee, AssigneeID: e.assigneeID,
					Reporter: "Reporter", ReporterID: "acc-r",
					DescriptionADF: emptyADF,
				},
			}
			if e.assignee != "" {
				rec.Issue.AssigneeEmail = strings.ToLower(e.assignee) + "@example.invalid"
			}
			batch.Records = append(batch.Records, rec)
		}
	}

	if _, err := db.UpsertIssues(context.Background(), batch); err != nil {
		t.Fatal(err)
	}

	if o.withPages {
		if err := db.UpsertSpaces(context.Background(), "confluence", []store.SpaceRow{
			{Key: "ENG", Name: "Engineering", Kind: "global"},
		}); err != nil {
			t.Fatal(err)
		}
		pageBody := "runbookBody covers gateway timeout and NMB-1 recovery."
		pageADF := json.RawMessage(`{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"runbookBody covers gateway timeout and NMB-1 recovery."}]}]}`)
		if o.withPageSecret {
			// ATATT-shaped token only in page ADF so issue path stays clean.
			tok := "ATATT" + strings.Repeat("B", 30)
			pageBody = "secret " + tok + " in page"
			pageADF = json.RawMessage(`{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"secret ` + tok + ` in page"}]}]}`)
		}
		cmADF := json.RawMessage(`{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"pagecomment confirms"}]}]}`)
		if _, err := db.UpsertPages(context.Background(), []store.PageRecord{
			{
				Item: store.Item{
					ID: "confluence:100", SourceID: "confluence", Kind: "page", ExternalID: "100",
					Key: "100", Title: "Runbook: gateway timeout", BodyText: pageBody,
					Author: "Dana", AuthorID: "acc-dana",
					URL:       "https://example.invalid/wiki/spaces/ENG/pages/100",
					CreatedAt: fmtT(t1c), UpdatedAt: fmtT(t1u),
				},
				Page: store.Page{
					SpaceKey: "ENG", ParentID: "", Version: 3, Status: "current",
					Labels:  []string{"runbook"},
					BodyADF: pageADF,
				},
				Comments: []store.Comment{{
					ID: "confluence:c-1", ExternalID: "pc-1", Author: "Lee", AuthorID: "acc-lee",
					BodyADF: cmADF, BodyText: "pagecomment confirms the steps.",
					CreatedAt: fmtT(t1c.Add(2 * time.Hour)), UpdatedAt: fmtT(t1c.Add(2 * time.Hour)),
				}},
			},
			{
				Item: store.Item{
					ID: "confluence:200", SourceID: "confluence", Kind: "page", ExternalID: "200",
					Key: "200", Title: "Architecture overview", BodyText: "platform topology",
					Author: "Pat", AuthorID: "acc-pat",
					URL:       "https://example.invalid/wiki/spaces/ENG/pages/200",
					CreatedAt: fmtT(t2c), UpdatedAt: fmtT(t2u),
				},
				Page: store.Page{
					SpaceKey: "ENG", ParentID: "100", Version: 1, Status: "current",
					BodyADF: emptyADF,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		// Explicit issue→page ref (UpsertIssues may or may not extract from body).
		// Page→issue refs are written by UpsertPages from ADF/body text (NMB-1).
		rawRefs, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawRefs.Exec(`
			INSERT OR IGNORE INTO item_refs (item_id, target_kind, target_key, via)
			VALUES ('jira:10001', 'page', '100', 'body')`); err != nil {
			rawRefs.Close()
			t.Fatal(err)
		}
		rawRefs.Close()
	}

	if err := db.RecordSync(context.Background(), "jira", store.SyncResult{
		Watermark: "2026-06-01T00:00:00.000Z",
		FullSync:  true,
	}); err != nil {
		t.Fatal(err)
	}
	// Inject personal rows and a last_error via raw SQL (store API is partial).
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	if o.withPersonal {
		for _, q := range []string{
			`INSERT INTO saved_views (id, name, config, created_at) VALUES ('v1','Mine','{}','2026-01-01T00:00:00.000Z')`,
			`INSERT INTO watches (key, created_at) VALUES ('NMB-1','2026-01-01T00:00:00.000Z')`,
			`INSERT INTO favorites (key, created_at) VALUES ('NMB-2','2026-01-01T00:00:00.000Z')`,
			`INSERT INTO feed_reads (event_id, read_at) VALUES ('e1','2026-01-01T00:00:00.000Z')`,
			`INSERT INTO source_queries (id, source_id, external_id, name, query_text, config, favourite, updated_at)
			 VALUES ('jira:1','jira','1','Open in NMA','project = NMA','{}',1,'2026-01-01T00:00:00.000Z')`,
		} {
			if _, err := raw.Exec(q); err != nil {
				raw.Close()
				t.Fatal(err)
			}
		}
	}
	if _, err := raw.Exec(`UPDATE sync_state SET last_error = 'boom', first_sync_at = '2026-01-01T00:00:00.000Z', sync_count = 9`); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	raw.Close()
	db.Close()
	return path
}

func openRO(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// logicalHash dumps copy-target tables in sorted order and hashes the text.
func logicalHash(t *testing.T, path string) string {
	t.Helper()
	db := openRO(t, path)
	defer db.Close()
	tables := []string{
		"sources", "items", "issues", "pages", "spaces", "item_refs",
		"comments", "attachments", "changelog", "links", "sync_state",
	}
	h := sha256.New()
	for _, table := range tables {
		cols, err := columnNames(db, table)
		if err != nil {
			t.Fatal(err)
		}
		// Stable order: all columns sorted by primary-ish keys.
		order := strings.Join(quoteIdents(cols), ",")
		q := fmt.Sprintf(`SELECT %s FROM %s ORDER BY %s`, order, table, order)
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(h, "#%s\n", table)
		for rows.Next() {
			raw := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range raw {
				ptrs[i] = &raw[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			parts := make([]string, len(cols))
			for i, v := range raw {
				parts[i] = fmt.Sprintf("%v", normalize(v))
			}
			fmt.Fprintln(h, strings.Join(parts, "\t"))
		}
		rows.Close()
	}
	// Also hash FTS content via join for search fidelity.
	rows, err := db.Query(`
		SELECT it.key, f.title, f.body_text, f.comments_text
		FROM items_fts f JOIN items it ON it.rowid = f.rowid
		ORDER BY it.key`)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(h, "#items_fts")
	for rows.Next() {
		var k string
		var title, body, ctext sql.NullString
		if err := rows.Scan(&k, &title, &body, &ctext); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		fmt.Fprintf(h, "%s\t%s\t%s\t%s\n", k, title.String, body.String, ctext.String)
	}
	rows.Close()
	return hex.EncodeToString(h.Sum(nil))
}

func TestInsertRowNotNullDefaults(t *testing.T) {
	// GDK-1241: notNullDefaults is the only thing between a source row that
	// has nothing for a NOT NULL column and a rejected INSERT. The scratch
	// tables below carry exactly the NOT NULL columns the destination schema
	// gives no SQLite default — an entry missing from the map fails the
	// constraint, not a later count.
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema := map[string]string{
		"issues_raw": `CREATE TABLE issues_raw (
			priority_rank INTEGER NOT NULL, reopen_count INTEGER NOT NULL,
			comment_count INTEGER NOT NULL, reopen_reason TEXT NOT NULL,
			cloned_from TEXT NOT NULL, priority_id TEXT NOT NULL)`,
		// Since schema 57 the page row and its document are two tables.
		"pages_raw": `CREATE TABLE pages_raw (
			version INTEGER NOT NULL, parent_id TEXT NOT NULL,
			status TEXT NOT NULL,
			labels TEXT NOT NULL, excerpt TEXT NOT NULL)`,
		"page_bodies": `CREATE TABLE page_bodies (body_adf TEXT NOT NULL)`,
	}
	want := map[string]map[string]any{
		"issues_raw": {
			"priority_rank": 0, "reopen_count": 0, "comment_count": 0,
			"reopen_reason": "", "cloned_from": "", "priority_id": "",
		},
		"pages_raw": {
			"version": 1, "parent_id": "", "status": "current",
			"labels": "[]", "excerpt": "",
		},
		"page_bodies": {"body_adf": ""},
	}
	for table, ddl := range schema {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		var cols []string
		for c := range want[table] {
			cols = append(cols, c)
		}
		sort.Strings(cols)
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := insertRow(tx, table, cols, map[string]any{}); err != nil {
			tx.Rollback()
			t.Fatalf("%s: empty source row rejected: %v", table, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		for c, w := range want[table] {
			var got sql.NullString
			q := fmt.Sprintf(`SELECT CAST(%s AS TEXT) FROM %s`, c, table)
			if err := db.QueryRow(q).Scan(&got); err != nil {
				t.Fatalf("%s.%s: %v", table, c, err)
			}
			switch w := w.(type) {
			case string:
				if got.String != w {
					t.Errorf("%s.%s = %q, want %q", table, c, got.String, w)
				}
			default:
				if got.String != fmt.Sprint(w) {
					t.Errorf("%s.%s = %q, want %v", table, c, got.String, w)
				}
			}
		}
	}
}

// GDK-1680: status_catalog is a sync artifact, so nothing in the snapshot
// pipeline ever wrote it and the committed fixture shipped with zero rows.
// `gadak retro` resolves changelog status ids through that table, so on the
// demo fixture `closed` was a dash in every week and `in progress` and the
// wip-age rows had a value only for the current one — the retro screen showed
// nothing true about the only mirror most people ever open. The catalog is now
// derived from the statuses the destination's own issues carry.
func TestSnapshotDerivesStatusCatalog(t *testing.T) {
	src := seedSource(t, seedOpts{})
	out := filepath.Join(t.TempDir(), "snap.db")
	if _, err := Build(Options{From: src, Out: out, Seed: 1, Now: time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	dstDB := openRO(t, out)
	defer dstDB.Close()

	// Every (status_id, category) an issue holds is in the catalog, keyed the
	// way retro reads it: by the item's source, never by display name.
	rows, err := dstDB.Query(`
		SELECT DISTINCT it.source_id, i.status_id, i.status_category
		FROM issues_raw i JOIN items it ON it.id = i.item_id
		WHERE i.status_id != '' AND i.status_category != ''`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var source, id, cat string
		if err := rows.Scan(&source, &id, &cat); err != nil {
			t.Fatal(err)
		}
		seen++
		var got string
		if err := dstDB.QueryRow(
			`SELECT category FROM status_catalog WHERE source_id = ? AND status_id = ?`, source, id,
		).Scan(&got); err != nil {
			t.Fatalf("status_catalog has no row for %s/%s (category %s): %v", source, id, cat, err)
		}
		if got != cat {
			t.Errorf("status_catalog[%s/%s] = %q, want the issues row's %q", source, id, got, cat)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("the seed carries no status ids — this test would pass vacuously")
	}
}
