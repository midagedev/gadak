package store

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// rewindToV56 puts a head mirror back into the shape a 0.24 file holds: the
// documents inside issues_raw and pages, pages a table, the views built with
// i.*. Migrations 26 and 53 write into the attached local.db, so a raw
// replay cannot stop at 56 (the same reason tombstone_scope_test rewinds).
// The re-added columns land at the end of the row rather than in the
// middle; schemaV57 reads them by name.
func rewindToV56(t *testing.T, path string) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		// The identity views read issues_full; Open puts them back.
		`DROP VIEW IF EXISTS temp.my_open`, `DROP VIEW IF EXISTS temp.handed_off`, `DROP VIEW IF EXISTS temp.pages_full`,
		`DROP VIEW issues_full`, `DROP VIEW issues`, `DROP VIEW pages`,
		`ALTER TABLE pages_raw RENAME TO pages`,
		`ALTER TABLE issues_raw ADD COLUMN description_adf TEXT`,
		`ALTER TABLE issues_raw ADD COLUMN raw TEXT`,
		`ALTER TABLE pages ADD COLUMN body_adf TEXT NOT NULL DEFAULT ''`,
		`UPDATE issues_raw SET (description_adf, raw) =
		   (SELECT b.description_adf, b.raw FROM issue_bodies b WHERE b.item_id = issues_raw.item_id)`,
		`UPDATE pages SET body_adf = COALESCE(
		   (SELECT b.body_adf FROM page_bodies b WHERE b.item_id = pages.item_id), '')`,
		`DROP TABLE issue_bodies`, `DROP TABLE page_bodies`,
		`CREATE VIEW issues AS
		   SELECT it.title AS summary, i.*, COALESCE(it.body_text, '') AS description_text
		   FROM issues_raw i JOIN items it ON it.id = i.item_id`,
		`CREATE VIEW issues_full AS SELECT * FROM issues`,
		`ALTER TABLE sync_state DROP COLUMN fill_resume`,               // v58
		`ALTER TABLE sync_state DROP COLUMN refetch_keys`,              // v59
		`ALTER TABLE sync_state DROP COLUMN reconcile_changed_fetched`, // v59
		`PRAGMA user_version = 56`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("rewind to v56: %s: %v", stmt, err)
		}
	}
	return raw
}

// The column names and order the three read surfaces had at schema 56.
// `issues_full` + the RECIPES queries are one of the three things 0.x
// promises, and `SELECT *` output is positional: v57 must not move a column.
var (
	v56IssuesColumns = strings.Split("summary, item_id, key, project_key, issue_type, issue_type_id, status, status_id, status_category, priority, priority_rank, assignee, assignee_id, assignee_email, reporter, reporter_id, reporter_email, parent_key, labels, components, fix_versions, affects_versions, environment_text, duedate, resolution, created_at, updated_at, status_changed_at, resolved_at, reopen_count, reopened_at, assignee_changed_at, comment_count, description_adf, custom, raw, reopen_reason, cloned_from, hierarchy_level, epic_key, priority_id, resolution_id, sprint_id, sprint_name, sprint_state, fix_version_ids, security_level_id, security_level, started_at, cycle_hours, last_activity_at, open_blockers, carryover_count, first_sprint_id, first_sprint_at, blocked_hours, blocked_since, description_text", ", ")
	v56PagesColumns  = strings.Split("item_id, space_key, parent_id, version, status, body_adf, labels, excerpt", ", ")
)

func columnsInOrder(t *testing.T, db *DB, name string) []string {
	t.Helper()
	rows, err := db.sql.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, name)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func TestSchemaV57MovesTheDocumentsAndKeepsTheReadSurface(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	head, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	head.Close()

	const (
		adf     = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"설명 — body"}]}]}`
		payload = `{"id":"10001","fields":{"summary":"x","customfield_1":"값"}}`
		pageADF = `{"type":"doc","content":[{"type":"text","text":"page body ✓"}]}`
	)
	raw := rewindToV56(t, path)
	for _, stmt := range []string{
		`INSERT INTO sources (id, kind) VALUES ('jira','jira'), ('confluence','confluence')`,
		`INSERT INTO items (id, source_id, kind, external_id, key, title, body_text, created_at, updated_at, synced_at) VALUES
		   ('jira:1','jira','issue','1','NMB-1','First','plain','2026-01-01','2026-01-02','2026-01-02'),
		   ('jira:2','jira','issue','2','NMB-2','No documents','','2026-01-01','2026-01-02','2026-01-02'),
		   ('confluence:7','confluence','page','7','7','Page','text','2026-01-01','2026-01-02','2026-01-02')`,
		`INSERT INTO issues_raw (item_id, key, project_key, status_category, priority_rank, reopen_count, comment_count, epic_key, description_adf, raw)
		   VALUES ('jira:1','NMB-1','NMB','new',2,0,0,'NMB-9','` + adf + `','` + payload + `'),
		          ('jira:2','NMB-2','NMB','done',0,0,0,NULL,NULL,NULL),
		          ('jira:orphan','NMB-404','NMB','new',0,0,0,NULL,'{}','{}')`,
		`INSERT INTO pages (item_id, space_key, parent_id, version, status, labels, excerpt, body_adf)
		   VALUES ('confluence:7','ENG','',3,'current','["howto"]','page body','` + pageADF + `'),
		          ('confluence:orphan','ENG','',1,'current','[]','','{}')`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("seed: %s: %v", stmt, err)
		}
	}
	raw.Close()

	db, err := Open(path)
	if err != nil {
		t.Fatalf("open across v57: %v", err)
	}
	defer db.Close()
	if db.SchemaVersion() < 57 {
		t.Fatalf("schema version = %d, want >= 57", db.SchemaVersion())
	}

	// The documents arrive byte for byte, through the same names as before.
	var gotADF, gotRaw sql.NullString
	var epic string
	if err := db.sql.QueryRow(`SELECT description_adf, raw, epic_key FROM issues_full WHERE key = 'NMB-1'`).Scan(&gotADF, &gotRaw, &epic); err != nil {
		t.Fatal(err)
	}
	if gotADF.String != adf || gotRaw.String != payload || epic != "NMB-9" {
		t.Fatalf("NMB-1 after v57:\n adf %q\n raw %q\n epic %q", gotADF.String, gotRaw.String, epic)
	}
	if err := db.sql.QueryRow(`SELECT description_adf, raw FROM issues WHERE key = 'NMB-2'`).Scan(&gotADF, &gotRaw); err != nil {
		t.Fatal(err)
	}
	if gotADF.Valid || gotRaw.Valid {
		t.Fatalf("NMB-2 had no documents; after v57 adf=%v raw=%v, want NULL (absent stays absent)", gotADF, gotRaw)
	}
	var body string
	if err := db.sql.QueryRow(`SELECT body_adf FROM pages WHERE item_id = 'confluence:7'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if body != pageADF {
		t.Fatalf("page body after v57 = %q, want %q", body, pageADF)
	}

	// An orphan projection row (no items row) must not fail the copy: with
	// foreign keys on, one such row would lock the mirror out of every open.
	var n int
	if err := db.sql.QueryRow(`SELECT count(*) FROM issue_bodies WHERE item_id = 'jira:orphan'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("orphan issue body rows = %d (err %v), want 0", n, err)
	}

	// Positional read surface: names and order as at schema 56.
	for name, want := range map[string][]string{"issues": v56IssuesColumns, "issues_full": v56IssuesColumns, "pages": v56PagesColumns} {
		if got := columnsInOrder(t, db, name); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s columns moved\n got: %v\nwant: %v", name, got, want)
		}
	}
	// And the scanned rows no longer carry the documents.
	for table, gone := range map[string][]string{"issues_raw": {"raw", "description_adf"}, "pages_raw": {"body_adf"}} {
		cols := strings.Join(columnsInOrder(t, db, table), ",")
		for _, c := range gone {
			if strings.Contains(","+cols+",", ","+c+",") {
				t.Errorf("%s still carries %s", table, c)
			}
		}
	}

	// Deleting the item removes its documents (ON DELETE CASCADE).
	if _, err := db.sql.Exec(`DELETE FROM items WHERE id IN ('jira:1', 'confluence:7')`); err != nil {
		t.Fatal(err)
	}
	if err := db.sql.QueryRow(`SELECT (SELECT count(*) FROM issue_bodies) + (SELECT count(*) FROM page_bodies WHERE item_id = 'confluence:7')`).Scan(&n); err != nil || n != 1 {
		// jira:2's row (NULL documents) is the one that stays.
		t.Fatalf("document rows left after deleting their items = %d (err %v), want 1", n, err)
	}
}

// The point of schemaV57 is that a read which does not ask for a document
// never touches the table that holds it — plain lists, aggregates, the
// identity views, and the search recipe's LEFT JOIN onto issues and pages,
// where a view built on a join would be materialised whole.
func TestListReadsNeverTouchTheDocumentTables(t *testing.T) {
	db := openLinksTestDB(t)
	plan := func(q string) string {
		t.Helper()
		rows, err := db.sql.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		defer rows.Close()
		var b strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			b.WriteString(detail + "\n")
		}
		return b.String()
	}
	for name, q := range map[string]string{
		"issueLiteSelect":    issueLiteSelect + ` ORDER BY it.updated_at DESC`,
		"issues list":        `SELECT key, summary, status, epic_key, sprint_name, last_activity_at FROM issues WHERE status_category != 'done' ORDER BY priority_rank`,
		"issues_full list":   `SELECT key, summary, custom, description_text FROM issues_full WHERE epic_key = 'NMB-1'`,
		"my_open":            `SELECT key, status, priority, summary FROM my_open ORDER BY priority_rank`,
		"handed_off":         `SELECT key, status, assignee, summary FROM handed_off`,
		"aggregate":          `SELECT status_category, count(*) FROM issues_full GROUP BY 1`,
		"pages list":         `SELECT p.item_id, p.space_key, p.labels, p.excerpt FROM pages p JOIN items it ON it.id = p.item_id`,
		"search recipe":      `SELECT it.kind, COALESCE(i.key, it.key) AS ref, it.title, p.space_key FROM items_fts f JOIN items it ON it.rowid = f.rowid LEFT JOIN issues i ON i.item_id = it.id LEFT JOIN pages p ON p.item_id = it.id WHERE items_fts MATCH 'webhook' LIMIT 20`,
		"changelog by issue": `SELECT c.at, c.field, i.key FROM changelog c JOIN issues i ON i.item_id = c.item_id ORDER BY c.at DESC LIMIT 50`,
	} {
		if p := plan(q); touchesDocuments(p) {
			t.Errorf("%s reads a document table it did not ask for:\n%s", name, p)
		}
	}
	// The control: a read that does ask for a document goes there.
	if p := plan(`SELECT raw FROM issues WHERE key = 'NMB-1'`); !touchesDocuments(p) {
		t.Errorf("control: selecting raw does not read issue_bodies — the assertion above proves nothing:\n%s", p)
	}
	if p := plan(`SELECT body_adf FROM pages WHERE item_id = 'confluence:7'`); !touchesDocuments(p) {
		t.Errorf("control: selecting body_adf does not read page_bodies:\n%s", p)
	}
}

// touchesDocuments reads a query plan for a visit to a document table. The
// plan names a table by its alias, and both views alias theirs `b` (no query
// in the test uses that alias for anything else).
func touchesDocuments(plan string) bool {
	for _, line := range strings.Split(plan, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "SEARCH" || f[0] == "SCAN") && f[1] == "b" {
			return true
		}
	}
	return false
}

// The rewrite refuses before it writes anything when the volume cannot hold
// it: running out of space halfway rolls back cleanly and then fails the same
// way on every later open, with nothing saying why.
func TestRewriteRefusesAShortVolumeBeforeWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	// A sparse file: the size is what planRewrite reads, not the blocks.
	if err := f.Truncate(rewriteNoticeBytes + 1<<20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	db := &DB{path: path}
	defer func(orig func(string) (uint64, bool)) { volumeFree = orig }(volumeFree)

	volumeFree = func(string) (uint64, bool) { return 100 << 20, true }
	rewrite, err := db.planRewrite(56, 57)
	if err == nil || rewrite {
		t.Fatalf("100 MB free for a 257 MB cache: rewrite=%v err=%v, want a refusal", rewrite, err)
	}
	for _, want := range []string{"100.0 MB", "385.5 MB", path} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not name %q: %v", want, err)
		}
	}

	volumeFree = func(string) (uint64, bool) { return 10 << 30, true }
	if rewrite, err := db.planRewrite(56, 57); err != nil || !rewrite {
		t.Fatalf("10 GB free: rewrite=%v err=%v, want to go ahead", rewrite, err)
	}
	// A volume that will not say is not a refusal.
	volumeFree = func(string) (uint64, bool) { return 0, false }
	if rewrite, err := db.planRewrite(56, 57); err != nil || !rewrite {
		t.Fatalf("unknown free space: rewrite=%v err=%v, want to go ahead", rewrite, err)
	}
	// Not this migration, or a new file: nothing to plan.
	for _, c := range [][2]int{{57, 58}, {0, 57}, {40, 56}} {
		if rewrite, err := db.planRewrite(c[0], c[1]); err != nil || rewrite {
			t.Errorf("planRewrite(%d, %d) = %v, %v; want false, nil", c[0], c[1], rewrite, err)
		}
	}
}

// items_fts joins items on the implicit rowid, and items has no INTEGER
// PRIMARY KEY. SQLite's documentation allows VACUUM to renumber such rowids;
// in practice it copies them. The rewrite is the first VACUUM gadak runs on a
// mirror, so this pins the practice: rowids with gaps survive compaction, and
// a text search still lands on the item it indexed.
func TestCompactingKeepsTheSearchIndexAttached(t *testing.T) {
	db := openLinksTestDB(t)
	ctx := context.Background()
	if err := db.UpsertSource(ctx, Source{ID: "jira", Kind: "jira"}); err != nil {
		t.Fatal(err)
	}
	insert := func(from, to int) {
		t.Helper()
		for i := from; i <= to; i++ {
			id := "jira:" + strconv.Itoa(i)
			if _, err := db.sql.Exec(`INSERT INTO items (id, source_id, kind, key, title, updated_at) VALUES (?, 'jira', 'issue', ?, ?, '2026-01-01T00:00:00.000Z')`,
				id, "NMB-"+strconv.Itoa(i), "title"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.sql.Exec(`INSERT INTO items_fts (rowid, title, labels, body_text, comments_text, cjk_bigram, script_runs)
				SELECT rowid, 'needle'||?, '', '', '', '', '' FROM items WHERE id = ?`, i, id); err != nil {
				t.Fatalf("index item %d: %v", i, err)
			}
		}
	}
	insert(1, 60)
	// Gaps: a renumbering VACUUM would close these and shift everything after.
	if _, err := db.sql.Exec(`DELETE FROM items_fts WHERE rowid IN (SELECT rowid FROM items WHERE CAST(substr(id, 6) AS INTEGER) % 3 = 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`DELETE FROM items WHERE CAST(substr(id, 6) AS INTEGER) % 3 = 0`); err != nil {
		t.Fatal(err)
	}
	insert(61, 90)

	// items_fts is contentless, so the index is read by what it matches:
	// every item's id and rowid, then every indexed rowid.
	snapshot := func() string {
		t.Helper()
		var b strings.Builder
		for _, q := range []string{
			`SELECT it.id || '@' || it.rowid FROM items it ORDER BY it.id`,
			`SELECT 'fts@' || rowid FROM items_fts WHERE items_fts MATCH 'needle*' ORDER BY rowid`,
		} {
			rows, err := db.sql.Query(q)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					t.Fatal(err)
				}
				b.WriteString(s + "\n")
			}
			rows.Close()
		}
		return b.String()
	}
	before := snapshot()
	if n := strings.Count(before, "fts@"); n != 70 || !strings.Contains(before, "jira:61@") {
		t.Fatalf("fixture is not what the test needs (%d indexed rows, want 70):\n%s", n, before)
	}
	db.compactAfterRewrite(ctx)
	if after := snapshot(); after != before {
		t.Fatalf("compaction moved rowids or detached the index\nbefore:\n%s\nafter:\n%s", before, after)
	}
	var hit string
	if err := db.sql.QueryRow(`SELECT it.id FROM items_fts f JOIN items it ON it.rowid = f.rowid WHERE items_fts MATCH 'needle77'`).Scan(&hit); err != nil || hit != "jira:77" {
		t.Fatalf("search after compaction found %q (err %v), want jira:77", hit, err)
	}
}

// Two processes opening one v56 file: one migrates, the other waits on the
// write lock. The waiter must find nothing to do — no second run of the
// migration ("table already exists"), no second compaction.
func TestTwoOpensAcrossTheRewriteMigrateAndCompactOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	head, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	head.Close()
	rewindToV56(t, path).Close()

	defer func(orig int64) { rewriteNoticeBytes = orig }(rewriteNoticeBytes)
	rewriteNoticeBytes = 0 // every existing file counts as a rewrite
	var logged bytes.Buffer
	var mu sync.Mutex
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return logged.Write(p)
	}))
	defer log.SetOutput(os.Stderr)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			db, err := Open(path)
			if err == nil {
				err = db.Close()
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("open %d: %v", i, err)
		}
	}
	mu.Lock()
	out := logged.String()
	mu.Unlock()
	if n := strings.Count(out, "reorganising the cache"); n != 1 {
		t.Errorf("%d rewrite notices, want exactly 1:\n%s", n, out)
	}
	if n := strings.Count(out, "cache reorganised"); n != 1 {
		t.Errorf("%d compactions, want exactly 1:\n%s", n, out)
	}
}

// The level a waiting open read before it got the lock can be out of date in
// both directions: nothing is replayed from it, and a file that a newer build
// has carried further meanwhile is not marked down to this build's level.
func TestMigrationGoesByTheLevelUnderTheLock(t *testing.T) {
	db := openTemp(t)
	head := len(migrations)
	for _, now := range []int{head, head + 1} {
		if _, err := db.sql.Exec("PRAGMA user_version = " + strconv.Itoa(now)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.migrateTx(context.Background(), head-1, head); err != nil {
			t.Fatalf("file at %d: %v", now, err)
		}
		if got := count(t, db, `PRAGMA user_version`); got != now {
			t.Errorf("file at %d is marked %d afterwards", now, got)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// RewritePending answers from the file header, before any open: true only
// for an existing mirror below the rewrite and large enough to notice.
func TestRewritePendingReadsTheHeaderWithoutOpening(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	if RewritePending(path) {
		t.Fatal("a missing file is pending")
	}
	head, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	head.Close()
	defer func(orig int64) { rewriteNoticeBytes = orig }(rewriteNoticeBytes)
	rewriteNoticeBytes = 0
	if RewritePending(path) {
		t.Fatal("a mirror already at head is pending")
	}
	rewindToV56(t, path).Close()
	if !RewritePending(path) {
		t.Fatal("a v56 mirror is not pending")
	}
	rewriteNoticeBytes = 1 << 40
	if RewritePending(path) {
		t.Fatal("a mirror too small to notice is pending")
	}
	rewriteNoticeBytes = 0
	junk := filepath.Join(t.TempDir(), "junk.db")
	if err := os.WriteFile(junk, bytes.Repeat([]byte("x"), 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if RewritePending(junk) {
		t.Fatal("a file that is not SQLite is pending")
	}
}

// A cache too small to announce is compacted too: without that a 249 MB file
// stayed at 495 MB, half of it empty.
func TestSmallCacheIsCompactedWithoutANotice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	head, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	head.Close()
	raw := rewindToV56(t, path)
	// Pages the rewrite has no use for, freed before it runs.
	for _, stmt := range []string{
		`CREATE TABLE filler (b BLOB)`,
		`INSERT INTO filler WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM c WHERE n < 200) SELECT zeroblob(8192) FROM c`,
		`DROP TABLE filler`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	if RewritePending(path) {
		t.Fatal("a small cache asks for a notice")
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var free int
	if err := db.QueryRow(`PRAGMA freelist_count`).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if free > 10 {
		t.Fatalf("%d free pages left in the file, want it compacted", free)
	}
}
