package store

import (
	"context"
	"database/sql"
	"fmt"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// QueryConn takes a connection from ro, an OpenReadOnly handle, for SQL that
// gadak did not write: a dashboard, a recipe, `gadak sql`, an agent's query.
// mode=ro protects the files that are open already; a statement could still
// ATTACH another file read-write, or VACUUM INTO a new one (GDK-2191). With
// the limit at zero SQLite refuses both. local.db is attached before this, by
// the open itself, and stays.
func QueryConn(ctx context.Context, ro *sql.DB) (*sql.Conn, error) {
	conn, err := ro.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_ATTACHED, 0); err != nil {
		conn.Close()
		return nil, fmt.Errorf("store: limit attached databases: %w", err)
	}
	return conn, nil
}
