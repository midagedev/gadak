package sqlhint

import "testing"

func TestClassifySingleSelect(t *testing.T) {
	cases := []struct {
		q    string
		want SingleSelectVerdict
		kw   string
	}{
		{"SELECT 1", SingleSelectOK, ""},
		{"with x as (select 1) select * from x", SingleSelectOK, ""},
		{"-- comment\nSELECT 1", SingleSelectOK, ""},
		{"/* block */ SELECT 1", SingleSelectOK, ""},
		{"SELECT 1;", SingleSelectOK, ""},
		{"SELECT/*x*/1", SingleSelectOK, ""},
		{"", SingleSelectEmpty, ""},
		{"-- only a comment", SingleSelectEmpty, ""},
		{"SELECT 1; SELECT 2", SingleSelectMultiStatement, ""},
		{"INSERT INTO t VALUES (1)", SingleSelectOtherKeyword, "INSERT"},
		{"pragma table_info(issues)", SingleSelectOtherKeyword, "pragma"},
		{";", SingleSelectNoKeyword, ""},
		// A semicolon inside a string, a name or a comment ends nothing.
		{"SELECT group_concat(key, '; ') FROM issues", SingleSelectOK, ""},
		{"SELECT 'it''s; here'", SingleSelectOK, ""},
		{`SELECT 1 AS "a;b"`, SingleSelectOK, ""},
		{"SELECT 1 AS `a;b`", SingleSelectOK, ""},
		{"SELECT 1 AS [a;b]", SingleSelectOK, ""},
		{"SELECT 1 -- a; b\n", SingleSelectOK, ""},
		{"SELECT 1 /* a; b */", SingleSelectOK, ""},
		// Nothing hides one that does.
		{"SELECT '--'; ATTACH 'x' AS y", SingleSelectMultiStatement, ""},
		{"SELECT 1 AS [--]; ATTACH 'x' AS y", SingleSelectMultiStatement, ""},
		{"SELECT 1 AS `/*`; ATTACH 'x' AS y --*/", SingleSelectMultiStatement, ""},
		{"SELECT 1 AS [']; ATTACH 'x' AS y", SingleSelectMultiStatement, ""},
	}
	for _, c := range cases {
		got, kw := ClassifySingleSelect(c.q)
		if got != c.want || kw != c.kw {
			t.Errorf("ClassifySingleSelect(%q) = (%v, %q), want (%v, %q)", c.q, got, kw, c.want, c.kw)
		}
	}
}

func TestCheckRead(t *testing.T) {
	for _, q := range []string{
		"SELECT 1;",
		"WITH x AS (SELECT 1) SELECT * FROM x",
		"VALUES (1), (2)",
		"EXPLAIN SELECT 1",
		"explain query plan select * from issues",
		"PRAGMA table_info(issues)",
		"pragma local.table_info('visits');",
		"PRAGMA user_version",
		"PRAGMA integrity_check",
		"PRAGMA integrity_check(10)",
		"PRAGMA journal_mode",
	} {
		if err := CheckRead(q); err != nil {
			t.Errorf("%q refused: %v", q, err)
		}
	}
	for q, want := range map[string]string{
		"SELECT 1; SELECT 2":              "one statement at a time — this is several. Run each one by itself",
		"  -- nothing":                    "there is no SQL statement here",
		"ATTACH 'x.db' AS x":              "this is read-only: SELECT, WITH, VALUES, EXPLAIN and the PRAGMAs that report something — not ATTACH",
		"VACUUM INTO 'x.db'":              "this is read-only: SELECT, WITH, VALUES, EXPLAIN and the PRAGMAs that report something — not VACUUM",
		"explain attach 'x.db' as x":      "this is read-only: SELECT, WITH, VALUES, EXPLAIN and the PRAGMAs that report something — not attach",
		"PRAGMA journal_mode = DELETE":    "this is read-only: SELECT, WITH, VALUES, EXPLAIN and the PRAGMAs that report something — not PRAGMA journal_mode with a value",
		"PRAGMA journal_mode(DELETE)":     "this is read-only: SELECT, WITH, VALUES, EXPLAIN and the PRAGMAs that report something — not PRAGMA journal_mode with a value",
		"PRAGMA temp_store_directory":     "this is read-only: SELECT, WITH, VALUES, EXPLAIN and the PRAGMAs that report something — not PRAGMA temp_store_directory",
		"PRAGMA wal_checkpoint(TRUNCATE)": "this is read-only: SELECT, WITH, VALUES, EXPLAIN and the PRAGMAs that report something — not PRAGMA wal_checkpoint",
	} {
		err := CheckRead(q)
		if err == nil || err.Error() != want {
			t.Errorf("%q\n got %v\nwant %s", q, err, want)
		}
	}
}
