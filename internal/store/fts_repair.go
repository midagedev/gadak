package store

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// normalizeFTSDDL puts a CREATE statement into the form compared against the
// live schema: SQLite stores in sqlite_master what was executed (minus the
// trailing semicolon), and external writers format freely, so case and
// whitespace runs are ignored while every token must match.
func normalizeFTSDDL(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), ";"))), " ")
}

const ftsShapeSQL = `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'items_fts'`

// ftsShapeCurrent reports whether items_fts has the DDL this build writes to.
func ftsShapeCurrent(row *sql.Row) (bool, error) {
	var live sql.NullString
	if err := row.Scan(&live); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return live.Valid && normalizeFTSDDL(live.String) == normalizeFTSDDL(itemsFTSCreate), nil
}

// repairItemsFTS closes GDK-112: a database can carry an items_fts whose DDL
// is not the shape this binary writes — the published demo copy is stripped
// of contentless_delete=1 for Datasette Lite portability (GDK-101; the strip
// is publish-side since GDK-1756, tools/hosted-demo), and any other
// externally-produced copy can differ the same way. Writes then die on the
// DELETE half of writeFTS ("cannot DELETE from contentless fts5 table") at
// the first changed issue of a sync, with nothing at Open time pointing at
// the cause.
//
// The index is a disposable cache over items/comments (the mirror contract),
// so the fix is to compare live DDL against itemsFTSCreate — the same
// statement schemaV1 creates the table with — and rebuild from the source
// tables when they disagree. The check is one sqlite_master row read on the
// happy path; rebuilding only ever runs on a diverged database.
func (db *DB) repairItemsFTS(ctx context.Context) error {
	if ok, err := ftsShapeCurrent(db.sql.QueryRowContext(ctx, ftsShapeSQL)); err != nil || ok {
		return err
	}
	rows, err := db.rebuildItemsFTS(ctx)
	if err != nil {
		return err
	}
	log.Printf("store: %s: rebuilt items_fts (%d rows): DDL did not match this build's schema", db.path, rows)
	return nil
}

// rebuildItemsFTS drops and recreates items_fts with the canonical DDL and
// reloads it with the same content writeFTS produces: title, labels, body_text,
// the item's comments joined by newlines in insertion order (rowid order —
// comments are replaced wholesale, so rowids follow insert order), the CJK
// bigram column and the CJK-adjacent script_runs column. SQL cannot emit
// overlapping 2-grams, so rows are walked
// in Go (insertFTSBatch); the walk pages by items.rowid so a large mirror
// rebuilds without holding every body in memory. The comment concatenation
// still mirrors scripts/scrub-demo-db.py's rebuild_fts, verified against
// this shape by MATCH-count probes.
func (db *DB) rebuildItemsFTS(ctx context.Context) (int64, error) {
	var rows int64
	err := db.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DROP TABLE IF EXISTS items_fts`); err != nil {
			return err
		}
		if _, err := tx.Exec(itemsFTSCreate); err != nil {
			return err
		}
		const batch = 500
		var after int64
		for {
			n, last, err := insertFTSBatch(ctx, tx, after, batch)
			if err != nil {
				return err
			}
			rows += int64(n)
			if n < batch {
				return nil
			}
			after = last
		}
	})
	return rows, err
}

// insertFTSBatch indexes up to batch items with rowid > after. Returns the
// rows written and the highest rowid seen, the caller's next page cursor.
func insertFTSBatch(ctx context.Context, tx *sql.Tx, after int64, batch int) (n int, last int64, err error) {
	loaded, err := ftsSourceBatch(ctx, tx, after, batch)
	if err != nil {
		return 0, 0, err
	}
	ins, err := tx.PrepareContext(ctx, FTSInsertSQL)
	if err != nil {
		return 0, 0, err
	}
	defer ins.Close()
	for _, r := range loaded {
		if _, err := ins.Exec(FTSRow(r.rowid, r.title, r.labelsJSON, r.body, r.comments)...); err != nil {
			return n, last, err
		}
		n++
		last = r.rowid
	}
	return n, last, nil
}

// ftsSource is one item's indexed text, as writeFTS takes it.
type ftsSource struct {
	rowid                 int64
	title, body, comments string
	labelsJSON            string
}

// ftsSourceBatch reads up to batch items with rowid > after, in rowid order.
// Labels come from whichever projection the item has: issues_raw or pages; an
// item is exactly one of the two, so the COALESCE picks it.
func ftsSourceBatch(ctx context.Context, tx *sql.Tx, after int64, batch int) ([]ftsSource, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT i.rowid, COALESCE(i.title, ''), COALESCE(i.body_text, ''),
		       COALESCE((SELECT group_concat(body_text, char(10))
		                 FROM (SELECT body_text FROM comments
		                       WHERE item_id = i.id AND body_text <> ''
		                       ORDER BY rowid)), ''),
		       COALESCE(ir.labels, p.labels, '[]')
		FROM items i
		LEFT JOIN issues_raw ir ON ir.item_id = i.id
		LEFT JOIN pages p ON p.item_id = i.id
		WHERE i.rowid > ?
		ORDER BY i.rowid
		LIMIT ?`, after, batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var loaded []ftsSource
	for rows.Next() {
		var r ftsSource
		if err := rows.Scan(&r.rowid, &r.title, &r.body, &r.comments, &r.labelsJSON); err != nil {
			return nil, err
		}
		loaded = append(loaded, r)
	}
	return loaded, rows.Err()
}

// reindexDecomposed is the v59 step for GDK-2187: text that arrived decomposed
// (Hangul from a macOS file name) was indexed as it came, and no search in NFC
// finds it. A changed issue is indexed anew by its next sync, but an unchanged
// wiki page never is. An index of another shape is left to repairItemsFTS,
// which rebuilds it whole.
func reindexDecomposed(ctx context.Context, tx *sql.Tx) error {
	if ok, err := ftsShapeCurrent(tx.QueryRowContext(ctx, ftsShapeSQL)); err != nil || !ok {
		return err
	}
	const batch = 500
	var after int64
	for {
		loaded, err := ftsSourceBatch(ctx, tx, after, batch)
		if err != nil {
			return err
		}
		for _, r := range loaded {
			after = r.rowid
			if norm.NFC.IsNormalString(r.title) && norm.NFC.IsNormalString(r.body) &&
				norm.NFC.IsNormalString(r.comments) && norm.NFC.IsNormalString(FTSLabelsText(r.labelsJSON)) {
				continue
			}
			if err := writeFTS(tx, r.rowid, r.title, r.body, r.comments, r.labelsJSON); err != nil {
				return err
			}
		}
		if len(loaded) < batch {
			return nil
		}
	}
}
