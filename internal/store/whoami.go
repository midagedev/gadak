package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/config"

	sqlite "modernc.org/sqlite"
)

// identityMatch is the "is this person me?" predicate, in SQL, once.
//
// It is the same rule web/src/lib/person-match.ts applies and for the same
// reason: id first because it never changes, then a case-insensitive email
// because a site that hides emails leaves one side blank, then the built-in
// tracker's actor slug — which is stamped into the id column, not an email.
// Empty on either side never matches: `” = ”` would make every no-credential
// workspace match every unassigned issue.
//
// %s is the issues_full column prefix for the role being tested (assignee /
// reporter). Kept as one string so a change to the rule cannot land on one
// role and miss the other.
const identityMatch = `(
    (m.account_id <> '' AND i.%[1]s_id = m.account_id)
 OR (m.email <> '' AND i.%[1]s_email <> '' AND lower(i.%[1]s_email) = lower(m.email))
 OR (m.actor_slug <> '' AND i.%[1]s_id = m.actor_slug)
)`

// identityViews are the two questions an agent should not have to hand-write
// a `:me` substitution for (GDK-1438).
//
// They are TEMP views over the TEMP table temp.me, because "me" is whoever
// asks: a person, or one of several agents, each with a connection of its
// own. They used to read local.me, one row that the last command to open the
// store had written, and answered everybody as that one (GDK-2176). A view
// stored in the mirror could not read temp.me in any case: SQLite lets only
// the temp schema refer to another database. They also cost nothing on a
// mirror that is never queried through them.
//
// my_open is "assigned to me and not finished": status_category, never a
// status display name, which localizes per account and silently returns zero
// rows. handed_off is the delegation ledger — reported by me, held by
// somebody else or nobody — the same delegatedBy() the web filters use.
//
// SELECT i.* keeps the views' columns exactly issues_full's, so everything
// RECIPES teaches about issues_full is true of these too.
var identityViews = []string{
	`CREATE TEMP VIEW IF NOT EXISTS my_open AS
SELECT i.* FROM issues_full i, temp.me m
WHERE i.status_category <> 'done' AND ` + fmtRole(identityMatch, "assignee"),

	`CREATE TEMP VIEW IF NOT EXISTS handed_off AS
SELECT i.* FROM issues_full i, temp.me m
WHERE ` + fmtRole(identityMatch, "reporter") + ` AND NOT ` + fmtRole(identityMatch, "assignee"),

	// pages_full is what issues_full is for issues: the wiki projection
	// joined onto its spine, so a page reads by title and date in one
	// relation (GDK-2082). id is the page id `gadak page get` takes, not
	// pages.item_id; key is the same value under the spine's name. It needs no identity; it lives here because a temp view
	// costs no migration, and a new schema version would lock an older
	// installed gadak out of the mirror for the sake of one join.
	`CREATE TEMP VIEW IF NOT EXISTS pages_full AS
SELECT it.key AS id, it.key, it.title, it.url, it.author, it.author_id,
       it.created_at, it.updated_at, it.body_text, p.*
FROM pages p JOIN items it ON it.id = p.item_id`,
}

// fmtRole substitutes the role prefix into identityMatch. A tiny helper
// rather than fmt.Sprintf at package level so the views stay `var` literals
// a reader can grep for whole.
func fmtRole(tmpl, role string) string {
	return strings.ReplaceAll(strings.ReplaceAll(tmpl, "%[1]s", role), "%s", role)
}

// dropIdentityViews / createIdentityViewsTx are migrate()'s pair. A temp
// view is re-validated whenever the schema it reads changes, so a connection
// that carries these views into a pending migration dies on the first
// `DROP VIEW issues_full` a migration performs (measured: migration 41,
// "error in view my_open: no such table: issues_full"). migrate() therefore
// takes them down for the duration and puts them back inside the same
// transaction — the same connection, which is what makes it airtight where a
// pool-level Exec would only be likely.
func dropIdentityViews(tx *sql.Tx) error {
	for _, name := range identityViewNames {
		if _, err := tx.Exec(`DROP VIEW IF EXISTS temp.` + name); err != nil {
			return err
		}
	}
	return nil
}

func createIdentityViewsTx(tx *sql.Tx) error {
	for _, stmt := range identityViews {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// identityViewNames is the same list as identityViews, for the drop side.
var identityViewNames = []string{"my_open", "handed_off", "pages_full"}

// identityDSNParam carries who asks from OpenReadOnlyAs to the connection
// hook, the one place that sees every connection of a pool. The driver and
// SQLite ignore a parameter they do not know, as with ArtifactDSNParam.
const identityDSNParam = "gadak_me"

func encodeIdentity(w config.WhoAmI) string {
	b, _ := json.Marshal(w) // three strings
	return identityDSNParam + "=" + url.QueryEscape(string(b))
}

// dsnIdentity reads it back. A DSN without one is a connection nobody asks
// "what is mine?" on, and the views match nothing there.
func dsnIdentity(dsn string) config.WhoAmI {
	var w config.WhoAmI
	_, query, _ := strings.Cut(dsn, "?")
	if q, err := url.ParseQuery(query); err == nil {
		_ = json.Unmarshal([]byte(q.Get(identityDSNParam)), &w)
	}
	return w
}

// setIdentity fills temp.me, the row the identity views match against. It has
// local.me's columns, because an unqualified "me" now means this one.
func setIdentity(conn sqlite.ExecQuerierContext, w config.WhoAmI) error {
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE TEMP TABLE IF NOT EXISTS me (id INTEGER PRIMARY KEY, account_id TEXT NOT NULL,
		 email TEXT NOT NULL, actor_slug TEXT NOT NULL, resolved_at TEXT NOT NULL)`,
		`DELETE FROM temp.me`,
	} {
		if _, err := conn.ExecContext(ctx, stmt, []driver.NamedValue{}); err != nil {
			return err
		}
	}
	_, err := conn.ExecContext(ctx, `INSERT INTO temp.me VALUES (1, ?, ?, ?, ?)`, []driver.NamedValue{
		{Ordinal: 1, Value: w.AccountID}, {Ordinal: 2, Value: w.Email}, {Ordinal: 3, Value: w.ActorSlug},
		{Ordinal: 4, Value: time.Now().UTC().Format(config.ISOMilli)},
	})
	return err
}

// createIdentityViews installs temp.me and the temp views on a freshly attached
// connection — but only on a mirror this build has finished migrating, for
// the reason dropIdentityViews explains. A connection opened onto a mirror
// that still needs migrating gets its views from migrate() instead.
//
// Failures are silent by design, exactly like the ATTACH they follow: a
// connection whose main database is not a mirror (a snapshot, a scratch db)
// must still be usable, and the only cost of a missing view is the error the
// query itself reports.
func createIdentityViews(conn sqlite.ExecQuerierContext, me config.WhoAmI) {
	// Before the check: migrate() puts the views back on this connection and
	// they need the table.
	if err := setIdentity(conn, me); err != nil {
		return
	}
	if !identityViewsSafe(conn) {
		return
	}
	for _, stmt := range identityViews {
		if _, err := conn.ExecContext(context.Background(), stmt, []driver.NamedValue{}); err != nil {
			return
		}
	}
}

// identityViewsSafe reports whether main is at a migration level that will
// not move under this connection. len(migrations) is the normal answer;
// personalStateCopyVersion-1 is migrate()'s documented resting level when
// local.db could not be read, and a mirror parked there is equally settled.
func identityViewsSafe(conn sqlite.ExecQuerierContext) bool {
	rows, err := conn.QueryContext(context.Background(), "PRAGMA user_version", []driver.NamedValue{})
	if err != nil {
		return false
	}
	defer rows.Close()
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil {
		return false
	}
	v, ok := dest[0].(int64)
	if !ok {
		return false
	}
	return int(v) == len(migrations) || int(v) == personalStateCopyVersion-1
}

// RecordWhoAmI writes this workspace's identity into local.me (GDK-1438), for
// queries and programs that read that table. It is the identity of the last
// command that opened the store; the views use the asking connection's own.
//
// An empty identity is still written — clearing a credential must clear the
// row too.
func (db *DB) RecordWhoAmI(w config.WhoAmI) error {
	_, err := db.sql.Exec(
		`UPDATE local.me SET account_id = ?, email = ?, actor_slug = ?, resolved_at = ? WHERE id = 1`,
		w.AccountID, w.Email, w.ActorSlug, time.Now().UTC().Format(config.ISOMilli),
	)
	return err
}

// WhoAmI reads back the recorded identity. Used by the CLI's status surface
// and by tests; a missing row (a local.db older than V8, or one this build
// could not migrate) answers the zero value rather than an error, the same
// bias every other local.db read has.
func (db *DB) WhoAmI() config.WhoAmI {
	var w config.WhoAmI
	err := db.sql.QueryRow(`SELECT account_id, email, actor_slug FROM local.me WHERE id = 1`).
		Scan(&w.AccountID, &w.Email, &w.ActorSlug)
	if err != nil && err != sql.ErrNoRows {
		return config.WhoAmI{}
	}
	return w
}
