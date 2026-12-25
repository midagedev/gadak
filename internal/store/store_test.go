package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// documentedColumns is the column list of every table in
// specs/000-product/data-model.md, in document order, plus the issues_full
// view (agent contract). The schema is a public contract, so a diff here is
// a contract break, not a test to relax.
var documentedColumns = map[string][]string{
	"sources": {"id", "kind", "base_url", "synced_at"},
	"items": {"id", "source_id", "kind", "external_id", "key", "title", "body_text",
		"author", "author_id", "url", "created_at", "updated_at", "synced_at"},
	// issues_raw is the physical Jira projection — internal, writes only.
	"issues_raw": {"item_id", "key", "project_key", "issue_type", "issue_type_id",
		"status", "status_id", "status_category", "priority", "priority_rank",
		"assignee", "assignee_id", "assignee_email", "reporter", "reporter_id", "reporter_email", "parent_key",
		"labels", "components", "fix_versions", "affects_versions", "environment_text",
		"duedate", "resolution", "created_at", "updated_at",
		"status_changed_at", "resolved_at", "reopen_count", "reopened_at",
		"assignee_changed_at", "comment_count", "custom",
		"reopen_reason", "cloned_from", "hierarchy_level", "epic_key", "priority_id", "resolution_id",
		"sprint_id", "sprint_name", "sprint_state", "fix_version_ids",
		"security_level_id", "security_level",
		"started_at", "cycle_hours", "last_activity_at", "open_blockers",
		"carryover_count", "first_sprint_id", "first_sprint_at",
		"blocked_hours", "blocked_since"},
	// issues is the agent view since schemaV41 (GDK-1258): summary +
	// issues_raw.* + description_text (items.body_text). issues_full is its
	// compatibility alias — one of the three 0.x promises.
	"issues": {"summary", "item_id", "key", "project_key", "issue_type", "issue_type_id",
		"status", "status_id", "status_category", "priority", "priority_rank",
		"assignee", "assignee_id", "assignee_email", "reporter", "reporter_id", "reporter_email", "parent_key",
		"labels", "components", "fix_versions", "affects_versions", "environment_text",
		"duedate", "resolution", "created_at", "updated_at",
		"status_changed_at", "resolved_at", "reopen_count", "reopened_at",
		"assignee_changed_at", "comment_count", "description_adf", "custom", "raw",
		"reopen_reason", "cloned_from", "hierarchy_level", "epic_key", "priority_id", "resolution_id",
		"sprint_id", "sprint_name", "sprint_state", "fix_version_ids",
		"security_level_id", "security_level",
		"started_at", "cycle_hours", "last_activity_at", "open_blockers",
		"carryover_count", "first_sprint_id", "first_sprint_at",
		"blocked_hours", "blocked_since",
		"description_text"},
	"issues_full": {"summary", "item_id", "key", "project_key", "issue_type", "issue_type_id",
		"status", "status_id", "status_category", "priority", "priority_rank",
		"assignee", "assignee_id", "assignee_email", "reporter", "reporter_id", "reporter_email", "parent_key",
		"labels", "components", "fix_versions", "affects_versions", "environment_text",
		"duedate", "resolution", "created_at", "updated_at",
		"status_changed_at", "resolved_at", "reopen_count", "reopened_at",
		"assignee_changed_at", "comment_count", "description_adf", "custom", "raw",
		"reopen_reason", "cloned_from", "hierarchy_level", "epic_key", "priority_id", "resolution_id",
		"sprint_id", "sprint_name", "sprint_state", "fix_version_ids",
		"security_level_id", "security_level",
		"started_at", "cycle_hours", "last_activity_at", "open_blockers",
		"carryover_count", "first_sprint_id", "first_sprint_at",
		"blocked_hours", "blocked_since",
		"description_text"},
	"versions": {"id", "project_key", "name", "released", "archived", "release_date"},
	"comments": {"id", "item_id", "external_id", "author", "author_id",
		"body_adf", "body_text", "created_at", "updated_at",
		"visibility_type", "visibility_value", "jsd_public", "parent_id"},
	"attachments":    {"id", "item_id", "external_id", "filename", "mime_type", "size", "author", "created_at", "author_id", "url"},
	"changelog":      {"id", "item_id", "at", "author", "field", "from_value", "from_id", "to_value", "to_id", "author_id"},
	"links":          {"item_id", "type", "direction", "target_key"},
	"item_refs":      {"item_id", "target_kind", "target_key", "via"},
	"pages":          {"item_id", "space_key", "parent_id", "version", "status", "body_adf", "labels", "excerpt"},
	"spaces":         {"source_id", "key", "name", "kind", "homepage_id", "watermark"},
	"items_fts":      {"title", "labels", "body_text", "comments_text", "cjk_bigram", "script_runs"},
	"deleted_items":  {"key", "source_id", "deleted_at"},
	"saved_views":    {"id", "name", "config", "created_at", "updated_at"},
	"source_queries": {"id", "source_id", "external_id", "name", "query_text", "config", "favourite", "owner", "applied", "unsupported", "updated_at"},
	"watches":        {"key", "created_at"},
	"favorites":      {"key", "created_at"},
	"sync_state": {"source_id", "watermark", "version", "last_full_sync_at", "last_error", "schema_version",
		"first_sync_at", "sync_count", "last_notified_at", "locale",
		"scope_hash", "reconcile_at", "reconcile_upstream_keys", "reconcile_missing_fetched",
		"reconcile_gone_deleted", "fill_resume", "refetch_keys", "reconcile_changed_fetched"},
	"enrichments": {"key", "kind", "payload", "source", "updated_at"},
	"feed_reads":  {"event_id", "read_at"},
	"api_usage":   {"day", "requests", "throttled", "server_errors", "retries", "wait_ms", "last_throttled_at"},
	// GDK-1785: the two tables that shipped without a doc row until the
	// every-table gate below pinned them. Columns documented in
	// specs/000-product/data-model.md, in doc order.
	"sync_progress": {"source_id", "first", "started_at", "updated_at", "fetched", "total"},
	"remote_links":  {"item_id", "id", "global_id", "relationship", "url", "title", "summary"},
}

func TestSchemaMatchesDataModel(t *testing.T) {
	db := openTemp(t)
	for table, want := range documentedColumns {
		rows, err := db.sql.QueryContext(context.Background(), "PRAGMA table_info("+table+")")
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		var got []string
		for rows.Next() {
			var cid int
			var name, typ string
			var notnull int
			var dflt *string
			var pk int
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
				rows.Close()
				t.Fatalf("%s: %v", table, err)
			}
			got = append(got, name)
		}
		rows.Close()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s columns\n got: %v\nwant: %v", table, got, want)
		}
	}
}

// TestEveryLiveTableIsDocumented (GDK-1785): schema.go's own contract is "a
// schema change is a new entry at the end plus a documented row in
// specs/000-product/data-model.md", but nothing compared the two sides —
// schemaV47's sync_progress and schemaV42's remote_links both shipped
// without a doc row, and neither documentedColumns above nor doc-checks
// noticed, because both only check tables someone remembered to list. This
// walks sqlite_master on a fully-migrated mirror (main and local schemas)
// and requires every live table to appear in the doc; the reverse direction
// keeps a `## `table“ heading from outliving the table it names.
func TestEveryLiveTableIsDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../specs/000-product/data-model.md")
	if err != nil {
		t.Fatal(err)
	}
	db := openTemp(t)

	// Live relations: tables and views in both schemas. SQLite's own
	// bookkeeping (sqlite_sequence) and the fts5 shadow tables are skipped;
	// the items_fts virtual table itself is documented and stays in.
	var live []string
	for _, q := range []string{
		`SELECT name FROM sqlite_master WHERE type IN ('table', 'view')`,
		`SELECT name FROM local.sqlite_master WHERE type = 'table'`,
	} {
		rows, err := db.sql.QueryContext(context.Background(), q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			if strings.HasPrefix(n, "sqlite_") || strings.HasPrefix(n, "items_fts_") {
				continue
			}
			live = append(live, n)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		rows.Close()
	}
	sort.Strings(live)
	if len(live) < 30 {
		t.Fatalf("walked only %d live relations — the enumeration broke", len(live))
	}

	// Direction 1 — every live table is in the doc, spelled `name` or (for
	// local.db tables) `local.name`. Backticks on both sides, so a short
	// name cannot match inside a longer one (`links` never hits
	// `dev_links`).
	var missing []string
	for _, n := range live {
		if strings.Contains(string(doc), "`"+n+"`") || strings.Contains(string(doc), "`local."+n+"`") {
			continue
		}
		missing = append(missing, n)
	}
	if len(missing) > 0 {
		t.Errorf("live tables with no row in specs/000-product/data-model.md (GDK-1785): %v", missing)
	}

	// Direction 2 — every `## `name`` heading names a live relation, so a
	// dropped or renamed table cannot keep its section.
	heading := regexp.MustCompile("(?m)^## `([a-z_][a-z0-9_]*)`")
	var stale []string
	for _, m := range heading.FindAllStringSubmatch(string(doc), -1) {
		found := false
		for _, n := range live {
			if n == m[1] {
				found = true
				break
			}
		}
		if !found {
			stale = append(stale, m[1])
		}
	}
	if len(stale) > 0 {
		t.Errorf("doc headings naming no live table: %v", stale)
	}
}

func TestMigrateForwardIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := db.SchemaVersion(); got != len(migrations) {
		t.Fatalf("schema version %d, want %d", got, len(migrations))
	}
	// A source row exists so the schema_version mirror has something to update.
	if err := db.UpsertSource(context.Background(), Source{ID: "jira", Kind: "jira", BaseURL: "https://example.invalid"}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordSync(context.Background(), "jira", SyncResult{Watermark: "2026-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Reopening an already-migrated database applies nothing and loses nothing.
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := db.SyncState(context.Background(), "jira")
	if err != nil {
		t.Fatal(err)
	}
	if st.Watermark != "2026-01-01T00:00:00Z" {
		t.Errorf("watermark %q survived migration as %q", "2026-01-01T00:00:00Z", st.Watermark)
	}
	if st.SchemaVersion != len(migrations) {
		t.Errorf("sync_state.schema_version %d, want %d", st.SchemaVersion, len(migrations))
	}
}

func TestOpenRefusesNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	if _, err := Open(path); err == nil {
		t.Fatal("opened a database written by a newer gadak")
	} else if !strings.Contains(err.Error(), "newer") {
		t.Fatalf("error should say the schema is newer, got: %v", err)
	}
	// GDK-1786: the refusal must leave the newer file's stamp exactly as it
	// found it. A refusal that stamped the file back to this build's level
	// would turn the newer build's next open into a silent downgrade — same
	// invariant the RefuseForward tests pin on the other side (GDK-1687).
	if got := userVersion(t, path); got != 99 {
		t.Fatalf("user_version = %d after a refused open, want 99 — the refusal must not touch the file", got)
	}
}

func TestPragmas(t *testing.T) {
	db := openTemp(t)
	for _, c := range []struct{ pragma, want string }{
		{"journal_mode", "wal"},
		{"busy_timeout", "5000"},
		{"foreign_keys", "1"},
		{"synchronous", "1"}, // NORMAL
	} {
		var got string
		if err := db.sql.QueryRowContext(context.Background(), "PRAGMA "+c.pragma).Scan(&got); err != nil {
			t.Fatalf("%s: %v", c.pragma, err)
		}
		if got != c.want {
			t.Errorf("%s = %s, want %s", c.pragma, got, c.want)
		}
	}
}

// A reader must not wait on a writer: agents query this file with sqlite3 while
// `gadak sync --watch` is writing to it.
func TestWALReaderNotBlockedByWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	writer := openTemp(t, path)
	seed(t, writer)

	tx, err := writer.sql.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Takes the write lock and holds it for the rest of the test.
	if _, err := tx.Exec(`INSERT INTO items (id, source_id, kind, key, updated_at)
		VALUES ('jira:999', 'jira', 'issue', 'NMB-999', '2026-08-04T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	done := make(chan error, 1)
	go func() {
		_, err := reader.IssueLites(context.Background())
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("read during open write transaction: %v", err)
		}
	case <-time.After(2 * time.Second):
		// busy_timeout is 5s, so a blocked reader hangs here rather than erroring.
		t.Fatal("reader blocked by an open write transaction")
	}
}

// The documented example queries moved to docs/DERIVE.md and are executed
// from there by TestDocumentedExampleQueries (docsql_test.go). The hand-copied
// list that used to live here was the GDK-89 gap: the doc claimed to be locked
// while the test ran a stale copy.

func TestIssuesFullView(t *testing.T) {
	db := openTemp(t)
	seed(t, db)
	var key, summary string
	err := db.sql.QueryRowContext(context.Background(), `SELECT key, summary FROM issues_full WHERE key = 'NMB-1'`).Scan(&key, &summary)
	if err != nil {
		t.Fatal(err)
	}
	if summary == "" {
		t.Fatal("issues_full.summary empty — view must expose items.title")
	}
	if summary != "Duplicate charges on card retry" {
		t.Errorf("summary %q", summary)
	}
	// No join required: agents get the title from one table-shaped path.
	rows, err := db.sql.QueryContext(context.Background(), `SELECT key, summary FROM issues_full WHERE status_category != 'done' LIMIT 5`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	if n == 0 {
		t.Fatal("issues_full returned no open issues")
	}
}

func TestSyncCountAndFirstSyncAt(t *testing.T) {
	db := openTemp(t)
	if err := db.UpsertSource(context.Background(), Source{ID: "jira", Kind: "jira", BaseURL: "https://example.invalid"}); err != nil {
		t.Fatal(err)
	}
	// Failed sync must not bump.
	if err := db.RecordSync(context.Background(), "jira", SyncResult{Err: fmt.Errorf("network down")}); err != nil {
		t.Fatal(err)
	}
	st, err := db.SyncState(context.Background(), "jira")
	if err != nil {
		t.Fatal(err)
	}
	if st.SyncCount != 0 || st.FirstSyncAt != nil {
		t.Fatalf("failed sync advanced counters: count=%d first=%v", st.SyncCount, st.FirstSyncAt)
	}
	if err := db.RecordSync(context.Background(), "jira", SyncResult{Watermark: "2026-08-01T00:00:00Z", FullSync: true}); err != nil {
		t.Fatal(err)
	}
	st, _ = db.SyncState(context.Background(), "jira")
	if st.SyncCount != 1 || st.FirstSyncAt == nil {
		t.Fatalf("first success: count=%d first=%v", st.SyncCount, st.FirstSyncAt)
	}
	first := *st.FirstSyncAt
	if err := db.RecordSync(context.Background(), "jira", SyncResult{Watermark: "2026-08-02T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	st, _ = db.SyncState(context.Background(), "jira")
	if st.SyncCount != 2 {
		t.Errorf("sync_count %d, want 2", st.SyncCount)
	}
	if st.FirstSyncAt == nil || *st.FirstSyncAt != first {
		t.Errorf("first_sync_at changed: %v → %v", first, st.FirstSyncAt)
	}
}

func TestIssueSyncStatePrefersLinearWhenJiraIdle(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	if err := db.UpsertSource(ctx, Source{ID: "linear", Kind: "linear", BaseURL: "https://linear.app"}); err != nil {
		t.Fatal(err)
	}
	const wm = "2026-08-22T12:00:00.000Z"
	if err := db.RecordSync(ctx, "linear", SyncResult{Watermark: wm}); err != nil {
		t.Fatal(err)
	}
	ss, err := db.IssueSyncState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ss.Watermark != wm || ss.SyncCount < 1 {
		t.Fatalf("IssueSyncState = %+v, want Linear watermark %q", ss, wm)
	}
	if err := db.UpsertSource(ctx, Source{ID: "jira", Kind: "jira"}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordSync(ctx, "jira", SyncResult{Watermark: "2026-01-01T00:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	ss, err = db.IssueSyncState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ss.Watermark != "2026-01-01T00:00:00.000Z" {
		t.Fatalf("dual-source IssueSyncState = %q, want the Jira row", ss.Watermark)
	}
}

func TestLastNotifiedAtIndependentOfFeedReads(t *testing.T) {
	db := openTemp(t)
	if err := db.SetLastNotifiedAt(context.Background(), "jira", "2026-08-04T12:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	st, err := db.SyncState(context.Background(), "jira")
	if err != nil {
		t.Fatal(err)
	}
	if st.LastNotifiedAt == nil || *st.LastNotifiedAt != "2026-08-04T12:00:00.000Z" {
		t.Errorf("last_notified_at %v", st.LastNotifiedAt)
	}
	var n int
	if err := db.sql.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM local.feed_reads`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("SetLastNotifiedAt must not touch feed_reads, got %d rows", n)
	}
}

// The '(unassigned)' COALESCE in the documented query only works if absent text
// is NULL rather than an empty string.
func TestAbsentTextIsNull(t *testing.T) {
	db := openTemp(t)
	seed(t, db)
	var who string
	if err := db.sql.QueryRowContext(context.Background(),
		`SELECT COALESCE(assignee, '(unassigned)') FROM issues WHERE key = 'NMB-3'`).Scan(&who); err != nil {
		t.Fatal(err)
	}
	if who != "(unassigned)" {
		t.Errorf("unassigned issue reported %q", who)
	}
}

func openTemp(t *testing.T, path ...string) *DB {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gadak.db")
	if len(path) > 0 {
		p = path[0]
	}
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// The first migration that has to apply to an already-shipped database: v1 was
// released before the plugin boundary existed.
func TestMigrateFromV1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(migrations[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO sources (id, kind) VALUES ('jira', 'jira'); PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	db, err := Open(path)
	if err != nil {
		t.Fatalf("migrating a v1 database: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if db.SchemaVersion() != len(migrations) {
		t.Errorf("schema version %d, want %d", db.SchemaVersion(), len(migrations))
	}
	var kind string
	if err := db.sql.QueryRowContext(context.Background(), `SELECT kind FROM sources WHERE id = 'jira'`).Scan(&kind); err != nil {
		t.Errorf("v1 row did not survive the migration: %v", err)
	}

	// A plugin writes with raw SQL; the store only reads.
	if _, err := db.sql.ExecContext(context.Background(), `
		INSERT INTO enrichments (key, kind, payload, source, updated_at)
		VALUES ('NMB-1', 'deploy', '{"state":"prod"}', 'gh-plugin', '2026-08-04T00:00:00Z'),
		       ('NMB-1', 'prs', '[{"number":7}]', 'gh-plugin', '2026-08-04T00:00:00Z'),
		       ('NMB-2', 'deploy', '{"state":"merged"}', 'gh-plugin', '2026-08-04T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	byKind, err := db.EnrichmentsByKind(context.Background(), "deploy")
	if err != nil {
		t.Fatal(err)
	}
	if len(byKind) != 2 || string(byKind["NMB-1"]) != `{"state":"prod"}` {
		t.Errorf("EnrichmentsByKind = %v", byKind)
	}
	forKey, err := db.EnrichmentsFor(context.Background(), "NMB-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(forKey) != 2 || string(forKey["prs"]) != `[{"number":7}]` {
		t.Errorf("EnrichmentsFor = %v", forKey)
	}
	if empty, err := db.EnrichmentsByKind(context.Background(), "qa"); err != nil || len(empty) != 0 {
		t.Errorf("unknown kind = %v (%v)", empty, err)
	}
}

// fileMode is the permission bits of path, or fatals. Unix-focused tests use it
// to assert 0600/0700; Windows callers skip before reaching here.
func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestOpenSetsDBFileMode0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file permission bits are not meaningful on Windows")
	}
	path := filepath.Join(t.TempDir(), "gadak.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	if got := fileMode(t, path); got != 0o600 {
		t.Errorf("new DB mode = %04o, want 0600", got)
	}
	// WAL appears after journal_mode=WAL + first use; when present it must match.
	for _, suffix := range []string{"-wal", "-shm"} {
		p := path + suffix
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if got := fileMode(t, p); got != 0o600 {
			t.Errorf("%s mode = %04o, want 0600", filepath.Base(p), got)
		}
	}
}

func TestOpenTightensExistingDBMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file permission bits are not meaningful on Windows")
	}
	path := filepath.Join(t.TempDir(), "gadak.db")
	// Seed a world-readable DB the way SQLite historically left them.
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`PRAGMA user_version = 0`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := fileMode(t, path); got != 0o644 {
		t.Fatalf("setup: mode %04o, want 0644", got)
	}

	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	if got := fileMode(t, path); got != 0o600 {
		t.Errorf("after Open: mode = %04o, want 0600", got)
	}
}

func TestOpenCreatesDataDir0700(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file permission bits are not meaningful on Windows")
	}
	// Nested path so Open must create the data directory itself.
	dir := filepath.Join(t.TempDir(), "nested", "data")
	path := filepath.Join(dir, "gadak.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	if got := fileMode(t, dir); got != 0o700 {
		t.Errorf("data dir mode = %04o, want 0700", got)
	}
}

func TestOpenTightensExistingDataDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file permission bits are not meaningful on Windows")
	}
	dir := filepath.Join(t.TempDir(), "loose")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// MkdirAll mode is masked by umask; force world-readable for the migration case.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := fileMode(t, dir); got != 0o755 {
		t.Fatalf("setup: dir mode %04o, want 0755", got)
	}

	path := filepath.Join(dir, "gadak.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	if got := fileMode(t, dir); got != 0o700 {
		t.Errorf("after Open: dir mode = %04o, want 0700", got)
	}
}

func TestOpenLeavesOwnerLockedDataDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file permission bits are not meaningful on Windows")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if got := fileMode(t, dir); got != 0o555 {
		t.Fatalf("setup: dir mode %04o, want 0555", got)
	}

	path := filepath.Join(dir, "gadak.db")
	db, err := Open(path)
	if db != nil {
		db.Close()
	}
	_ = err
	if got := fileMode(t, dir); got != 0o555 {
		t.Errorf("after Open: dir mode = %04o, want 0555 (owner-locked dir must stay locked)", got)
	}
}

// A mirror written by a newer gadak must come back as a recognisable
// condition, not a string: the app and the CLI are versioned separately, so
// one build's read locks the other out of that workspace, and every surface
// has to be able to say that nothing was lost (GDK-498).
func TestOpenRefusesNewerMirrorWithRecoverableError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	applied := db.SchemaVersion()
	db.Close()

	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	future := applied + 2
	if _, err := raw.Exec(fmt.Sprintf("PRAGMA user_version = %d", future)); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err == nil {
		reopened.Close()
		t.Fatal("Open accepted a mirror from a newer gadak")
	}
	var tooNew *SchemaTooNewError
	if !errors.As(err, &tooNew) {
		t.Fatalf("refusal must be typed so callers can recognise it, got %T: %v", err, err)
	}
	if tooNew.Have != future || tooNew.Supported != applied {
		t.Fatalf("versions: have=%d supported=%d, want have=%d supported=%d",
			tooNew.Have, tooNew.Supported, future, applied)
	}
	msg := err.Error()
	// The recovery is cheap and non-destructive; the old message named neither.
	for _, want := range []string{"cache", "gadak sync", path} {
		if !strings.Contains(msg, want) {
			t.Fatalf("refusal must name the recovery (%q missing): %s", want, msg)
		}
	}
}
