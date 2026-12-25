package store

import (
	"context"
	"path/filepath"
	"testing"

	"golang.org/x/text/unicode/norm"
)

// TestMigrateV59HealsWhatNoSyncWould: a 0.25 cache indexed decomposed Hangul as
// it came (GDK-2187) and never saw the sprint an issue was created in
// (GDK-2184). An unchanged page is not written again by any sync, so the
// migration has to put both right.
func TestMigrateV59HealsWhatNoSyncWould(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gadak.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	seedBornInSprint(t, db)
	title := norm.NFD.String("간편결제 화면")
	if _, err := db.UpsertPages(context.Background(), []PageRecord{{
		Item: Item{ID: "confluence:1", SourceID: "jira", ExternalID: "1", Key: "100", Title: title,
			CreatedAt: "2026-07-01T00:00:00.000Z", UpdatedAt: "2026-07-01T00:00:00.000Z"},
		Page: Page{SpaceKey: "ENG"},
	}}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`UPDATE issues_raw SET carryover_count = 0, first_sprint_id = NULL, first_sprint_at = NULL`,
		`DELETE FROM items_fts WHERE rowid = (SELECT rowid FROM items WHERE key = '100')`,
		`ALTER TABLE sync_state DROP COLUMN refetch_keys`,
		`ALTER TABLE sync_state DROP COLUMN reconcile_changed_fetched`,
		`PRAGMA user_version = 58`,
	} {
		if _, err := db.sql.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	// What the older build wrote: the text as it came, no bigrams for it.
	if _, err := db.sql.Exec(`INSERT INTO items_fts (rowid, title, labels, body_text, comments_text, cjk_bigram, script_runs)
		SELECT rowid, title, '', '', '', '', '' FROM items WHERE key = '100'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkBornInSprint(t, db)
	var hits int
	if err := db.sql.QueryRow(`SELECT count(*) FROM items_fts WHERE items_fts MATCH ?`,
		`cjk_bigram:"결제"`).Scan(&hits); err != nil || hits != 1 {
		t.Errorf("결제 finds %d pages (%v), want the decomposed title", hits, err)
	}
}
