package storetest

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/midagedev/gadak/internal/store"
)

// everything is each table's and index's DDL with the row count of the tables,
// for the mirror and its local.db.
func everything(t *testing.T, db *store.DB) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, schema := range []string{"main", "local"} {
		rows, err := db.Query(`SELECT type, name, COALESCE(sql, '') FROM ` + schema + `.sqlite_master`)
		if err != nil {
			t.Fatal(err)
		}
		var tables []string
		for rows.Next() {
			var kind, name, ddl string
			if err := rows.Scan(&kind, &name, &ddl); err != nil {
				t.Fatal(err)
			}
			got[schema+" "+kind+" "+name] = ddl
			if kind == "table" {
				tables = append(tables, name)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		var version string
		if err := db.QueryRow(`PRAGMA ` + schema + `.user_version`).Scan(&version); err != nil {
			t.Fatal(err)
		}
		got[schema+" user_version"] = version
		for _, name := range tables {
			var count string
			if err := db.QueryRow(`SELECT count(*) FROM ` + schema + `."` + name + `"`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			got[schema+" rows of "+name] = count
		}
	}
	return got
}

// A copy has to be what store.Open makes, or tests would pass on a mirror that
// nobody has.
func TestACopyIsWhatOpenMakes(t *testing.T) {
	direct, err := store.Open(filepath.Join(t.TempDir(), "mirror.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	want := everything(t, direct)
	if len(want) < 50 {
		t.Fatalf("only %d things to compare", len(want))
	}
	for range 2 {
		copied, err := Open(filepath.Join(t.TempDir(), "mirror.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer copied.Close()
		if got := everything(t, copied); !reflect.DeepEqual(got, want) {
			t.Errorf("the copy has %d things and store.Open's has %d, or they differ:\n%v\n%v", len(got), len(want), got, want)
		}
	}
}

func TestAFileThatIsThereStays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mirror.db")
	if err := os.WriteFile(path, []byte("not a database, and long enough to be looked at as one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(path); err == nil {
		db.Close()
		t.Fatal("it was replaced")
	}
}
