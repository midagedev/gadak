package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// APIUsageDelta is a non-negative increment to accumulate into one UTC day.
// Numbers only — this package must not import jira (layering).
type APIUsageDelta struct {
	Requests        int64
	Throttled       int64
	ServerErrors    int64
	Retries         int64
	WaitMS          int64
	LastThrottledAt string // RFC3339 UTC, empty if unknown this flush
}

// APIUsageDay is one row of daily accumulated outbound API volume.
type APIUsageDay struct {
	Day             string  `json:"day"`
	Requests        int64   `json:"requests"`
	Throttled       int64   `json:"throttled"`
	ServerErrors    int64   `json:"server_errors"`
	Retries         int64   `json:"retries"`
	WaitMS          int64   `json:"wait_ms"`
	LastThrottledAt *string `json:"last_throttled_at,omitempty"`
}

// AddAPIUsage UPSERTs delta into the given UTC day (YYYY-MM-DD), adding to any
// existing counters. last_throttled_at keeps the latest non-empty timestamp.
// Writes go to local.api_usage (GDK-1906): the mirror-side table is a frozen
// copy-leftover, and this is the data `rm gadak.db` must not delete.
func (db *DB) AddAPIUsage(ctx context.Context, day string, u APIUsageDelta) error {
	if day == "" {
		return fmt.Errorf("store: api_usage day is required")
	}
	return db.write(ctx, func(tx *sql.Tx) error {
		var last any
		if u.LastThrottledAt != "" {
			last = u.LastThrottledAt
		}
		_, err := tx.Exec(`
			INSERT INTO local.api_usage (day, requests, throttled, server_errors, retries, wait_ms, last_throttled_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(day) DO UPDATE SET
				requests = local.api_usage.requests + excluded.requests,
				throttled = local.api_usage.throttled + excluded.throttled,
				server_errors = local.api_usage.server_errors + excluded.server_errors,
				retries = local.api_usage.retries + excluded.retries,
				wait_ms = local.api_usage.wait_ms + excluded.wait_ms,
				last_throttled_at = CASE
					WHEN excluded.last_throttled_at IS NULL OR excluded.last_throttled_at = ''
						THEN local.api_usage.last_throttled_at
					WHEN local.api_usage.last_throttled_at IS NULL OR local.api_usage.last_throttled_at = ''
						THEN excluded.last_throttled_at
					WHEN excluded.last_throttled_at > local.api_usage.last_throttled_at
						THEN excluded.last_throttled_at
					ELSE local.api_usage.last_throttled_at
				END`,
			day, u.Requests, u.Throttled, u.ServerErrors, u.Retries, u.WaitMS, last)
		return err
	})
}

// APIUsage returns up to the most recent days rows, newest day first.
// days <= 0 means all rows. Reads local.api_usage (GDK-1906) — never the
// mirror-side frozen leftover, which an unprefixed name would resolve to.
func (db *DB) APIUsage(ctx context.Context, days int) ([]APIUsageDay, error) {
	q := `SELECT day, requests, throttled, server_errors, retries, wait_ms, last_throttled_at
		FROM local.api_usage ORDER BY day DESC`
	var args []any
	if days > 0 {
		q += ` LIMIT ?`
		args = append(args, days)
	}
	rows, err := db.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []APIUsageDay
	for rows.Next() {
		var d APIUsageDay
		var last sql.NullString
		if err := rows.Scan(&d.Day, &d.Requests, &d.Throttled, &d.ServerErrors,
			&d.Retries, &d.WaitMS, &last); err != nil {
			return nil, err
		}
		if last.Valid && last.String != "" {
			s := last.String
			d.LastThrottledAt = &s
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// APIUsageSummary is the shape status --json and GET settings/ runtime expose:
// today's row plus a 7-day rollup of our outbound call volume.
type APIUsageSummary struct {
	Today     APIUsageDay `json:"today"`
	Last7Days APIUsageSum `json:"last_7_days"`
}

// APIUsageSum is a multi-day total (no day key).
type APIUsageSum struct {
	Requests        int64   `json:"requests"`
	Throttled       int64   `json:"throttled"`
	ServerErrors    int64   `json:"server_errors"`
	Retries         int64   `json:"retries"`
	WaitMS          int64   `json:"wait_ms"`
	LastThrottledAt *string `json:"last_throttled_at,omitempty"`
}

// APIUsageSummary builds today + last 7 days from local.db. Missing days are
// zeros. last_throttled_at on the rollup is the latest timestamp in the window.
func (db *DB) APIUsageSummary(ctx context.Context) (APIUsageSummary, error) {
	today := time.Now().UTC().Format("2006-01-02")
	out := APIUsageSummary{
		Today: APIUsageDay{Day: today},
	}
	days, err := db.APIUsage(ctx, 7)
	if err != nil {
		return out, err
	}
	var latest string
	for _, d := range days {
		out.Last7Days.Requests += d.Requests
		out.Last7Days.Throttled += d.Throttled
		out.Last7Days.ServerErrors += d.ServerErrors
		out.Last7Days.Retries += d.Retries
		out.Last7Days.WaitMS += d.WaitMS
		if d.Day == today {
			out.Today = d
		}
		if d.LastThrottledAt != nil && *d.LastThrottledAt != "" {
			if latest == "" || *d.LastThrottledAt > latest {
				latest = *d.LastThrottledAt
			}
		}
	}
	if latest != "" {
		out.Last7Days.LastThrottledAt = &latest
	}
	return out, nil
}

// TableCount returns SELECT COUNT(*) for a fixed known table name used by
// status and doctor. Only whitelisted table names are accepted.
func (db *DB) TableCount(ctx context.Context, table string) (int, error) {
	switch table {
	case "issues", "comments", "items", "pages", "spaces":
	default:
		return 0, fmt.Errorf("store: unknown table %q", table)
	}
	var n int
	err := db.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n)
	return n, err
}

// IssueCommentCount returns SUM(issues.comment_count): the comment figure the
// settings runtime shows, which counts issue comments only. It is deliberately
// not TableCount(ctx, "comments") — page comments share the comments table
// (upsertPageRecord rewrites them through the same insertComment helper), so
// the raw table count would mix wiki comments into an issue figure and move
// the number the settings UI has always shown (GDK-610).
func (db *DB) IssueCommentCount(ctx context.Context) (int, error) {
	var n int
	err := db.sql.QueryRowContext(ctx, "SELECT COALESCE(SUM(comment_count), 0) FROM issues_raw").Scan(&n)
	return n, err
}

// PageCommentCount returns the wiki-page share of the comments table: comment
// rows whose item is kind "page". It is the counterpart of IssueCommentCount —
// the two split what TableCount(ctx, "comments") mixes, so status can label
// each figure by meaning instead of one "comments" row that disagrees with
// the settings runtime on every mirror with wiki comments (GDK-628).
func (db *DB) PageCommentCount(ctx context.Context) (int, error) {
	var n int
	err := db.sql.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM comments c JOIN items i ON i.id = c.item_id
		WHERE i.kind = 'page'`).Scan(&n)
	return n, err
}

// DistinctCount returns COUNT(DISTINCT col) for a fixed known table.column
// used by doctor. Empty/NULL values are excluded.
func (db *DB) DistinctCount(ctx context.Context, table, column string) (int, error) {
	switch table + "." + column {
	case "issues.project_key", "issues.status_category", "pages.space_key":
	default:
		return 0, fmt.Errorf("store: unknown %s.%s", table, column)
	}
	var n int
	// Identifiers are whitelisted above; values never enter the SQL string.
	q := "SELECT COUNT(DISTINCT " + column + ") FROM " + table +
		" WHERE " + column + " IS NOT NULL AND " + column + " != ''"
	err := db.sql.QueryRowContext(ctx, q).Scan(&n)
	return n, err
}

// CountAttachmentsOfSize counts the mirrored attachments whose recorded size
// is exactly size. It exists for one question a workspace on the built-in
// origin has to be able to answer without opening every issue: how many
// attachments may have been cut off by the old 8 MiB upload cap (GDK-1615).
// Count only, no names — doctor's document is paste-safe, and the names come
// from a `gadak sql` one-liner the line itself prints.
func (db *DB) CountAttachmentsOfSize(ctx context.Context, size int64) (int, error) {
	var n int
	err := db.sql.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM attachments WHERE size = ?`, size).Scan(&n)
	return n, err
}

// CountAttachments is how many attachment rows the mirror holds. doctor pairs
// it with the byte cache's own count so one line says whether this
// workspace's attachment bytes are local yet (GDK-1616).
func (db *DB) CountAttachments(ctx context.Context) (int, error) {
	var n int
	err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachments`).Scan(&n)
	return n, err
}

// CountDevLinks is how many development-panel rows the mirror holds, and
// over how many issues. doctor pairs it with config.MirrorsDevLinks so an
// empty table reads as "not synced" rather than "really zero" (GDK-1496):
// on a connected Cloud workspace the fetch is off by default, and the two
// states were indistinguishable from SQL alone.
func (db *DB) CountDevLinks(ctx context.Context) (rows, issues int, err error) {
	err = db.sql.QueryRowContext(ctx,
		`SELECT COUNT(*), COUNT(DISTINCT item_id) FROM dev_links`).Scan(&rows, &issues)
	return rows, issues, err
}
