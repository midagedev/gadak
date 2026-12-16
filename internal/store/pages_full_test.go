package store

import "testing"

// TestPagesFullReadsAPageByTitle (GDK-2082): the query an agent writes first —
// id, title, date, space from one relation — runs on the demo mirror, and
// every page is in it exactly once.
func TestPagesFullReadsAPageByTitle(t *testing.T) {
	db := openDemoRO(t)
	var pages, full int
	if err := db.sql.QueryRow(`SELECT (SELECT COUNT(*) FROM pages), (SELECT COUNT(*) FROM pages_full)`).Scan(&pages, &full); err != nil {
		t.Fatal(err)
	}
	if pages == 0 || full != pages {
		t.Fatalf("pages_full holds %d rows for %d pages", full, pages)
	}
	var id, key, title, space, updated, item string
	if err := db.sql.QueryRow(`SELECT id, key, title, space_key, updated_at, item_id FROM pages_full
		WHERE title LIKE '%Research%' ORDER BY updated_at DESC LIMIT 1`).Scan(&id, &key, &title, &space, &updated, &item); err != nil {
		t.Fatal(err)
	}
	if id == "" || id != key || id == item || title == "" || space == "" || updated == "" {
		t.Fatalf("row = id %q key %q title %q space %q updated %q item %q", id, key, title, space, updated, item)
	}
}
