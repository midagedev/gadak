package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/midagedev/gadak/internal/config"
)

// GDK-2191: mode=ro covers the files the connection has open, not the ones a
// statement opens. The classifier refuses such a statement; this is the layer
// below it, for the one it does not recognize.
func TestQueryConnOpensNoOtherFile(t *testing.T) {
	db := openTemp(t)
	ro, err := db.ReadOnly(config.WhoAmI{})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	ctx := context.Background()
	conn, err := QueryConn(ctx, ro)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	made := filepath.Join(t.TempDir(), "made.db")
	for _, stmt := range []string{
		"ATTACH '" + made + "' AS other",
		"SELECT 1; ATTACH '" + made + "' AS other; CREATE TABLE other.t (x)",
		"VACUUM INTO '" + made + "'",
		"DETACH local; ATTACH '" + made + "' AS local",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err == nil {
			t.Errorf("%s: ran", stmt)
		}
		if _, err := os.Stat(made); err == nil {
			t.Fatalf("%s: created a file", stmt)
		}
	}
	ro2, err := db.ReadOnly(config.WhoAmI{})
	if err != nil {
		t.Fatal(err)
	}
	defer ro2.Close()
	conn2, err := QueryConn(ctx, ro2)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	var n int
	if err := conn2.QueryRowContext(ctx, `SELECT count(*) FROM local.visits`).Scan(&n); err != nil {
		t.Errorf("local.db is part of the workspace and must stay readable: %v", err)
	}
}

// groupQuery comes from the settings and from a shared team file, and WITH can
// introduce a DELETE.
func TestGroupQueryCannotWrite(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	if _, err := db.sql.Exec(`INSERT INTO local.favorites (key, created_at) VALUES ('NMB-1', '')`); err != nil {
		t.Fatal(err)
	}
	_, err := db.GroupQueryHits(ctx, config.WhoAmI{}, `WITH x AS (SELECT 1) DELETE FROM local.favorites RETURNING key, 'g'`)
	if err == nil {
		t.Error("a groupQuery that deletes ran without an error")
	}
	var n int
	if err := db.sql.QueryRow(`SELECT count(*) FROM local.favorites`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d rows left (%v), want 1", n, err)
	}
}
