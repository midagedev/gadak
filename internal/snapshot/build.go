package snapshot

import (
	"database/sql"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/store"
)

// migratedCopy migrates a scratch copy of the source and hands back its path.
// The source may sit at an older schema, and a raw read would silently drop
// everything a later migration derives — the v15 demo fixture regenerated
// without this lost every item_refs row, and with them the issue↔document
// cross-links (GDK-114). The caller's file is never touched.
func migratedCopy(path string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "gadak-snap-src-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	tmp := filepath.Join(dir, "src.db")
	raw, err := os.ReadFile(path)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		cleanup()
		return "", nil, err
	}
	sdb, err := store.Open(tmp)
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("migrate source copy: %w", err)
	}
	if err := sdb.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return tmp, cleanup, nil
}

func buildInto(tmp string, opts Options) (rotationStats, error) {
	var rot rotationStats
	// Fresh schema via the same migration path as a live mirror — opened as
	// an artifact (GDK-1934): tmp sits in the output directory, where a
	// stray local.db must not be adopted and no local.db may be sired.
	sdb, err := store.OpenArtifact(tmp)
	if err != nil {
		return rot, err
	}
	schemaVer := sdb.SchemaVersion()
	if err := sdb.Close(); err != nil {
		return rot, err
	}

	srcPath, srcCleanup, err := migratedCopy(opts.From)
	if err != nil {
		return rot, err
	}
	defer srcCleanup()
	src, err := openSQLite(srcPath, true)
	if err != nil {
		return rot, fmt.Errorf("open source: %w", err)
	}
	defer src.Close()

	dst, err := openArtifactSQLite(tmp, false)
	if err != nil {
		return rot, err
	}
	defer dst.Close()

	// Prefer a single-file output.
	if _, err := dst.Exec(`PRAGMA journal_mode=DELETE`); err != nil {
		return rot, err
	}
	if _, err := dst.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		return rot, err
	}

	tx, err := dst.Begin()
	if err != nil {
		return rot, err
	}
	defer tx.Rollback()

	if err := copySources(src, tx, opts.Now); err != nil {
		return rot, err
	}

	// Spaces are source metadata (no personal/credential payload beyond names).
	// Copy before pages so joins in readers always resolve when the source had them.
	if err := copySpaces(src, tx); err != nil {
		return rot, err
	}

	// The link-type catalog rides along for the same reason: open_blockers
	// resolves its vocabulary through it, so a snapshot of a localized site
	// (blocking type named 차단) keeps answering "what is blocked" instead of
	// silently counting nothing under the 'Blocks' fallback.
	if err := copyLinkTypes(src, tx); err != nil {
		return rot, err
	}

	issues, err := loadIssues(src)
	if err != nil {
		return rot, err
	}

	// Stable order: created_at, then key.
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].createdAt != issues[j].createdAt {
			return issues[i].createdAt < issues[j].createdAt
		}
		return issues[i].key < issues[j].key
	})

	children, err := loadChildren(src)
	if err != nil {
		return rot, err
	}

	// Item ids present in the destination (originals + pages). Used for links
	// and item_refs so clones never dangle and orphan refs are dropped.
	keptIDs := map[string]bool{}

	// Expand to scale target by cycling originals. Empty source → no issues.
	planned, rotated := planIssues(issues, opts.Scale)
	rot = rotated
	applySpread(planned, opts.Spread, opts.Now, opts.Seed, children)

	// Key allocator for clones.
	nextNum := maxKeyNums(issues)

	for _, p := range planned {
		itemID := p.src.itemID
		key := p.src.key
		if p.cloneSeq > 0 {
			itemID = fmt.Sprintf("snap:clone:%d", p.cloneSeq)
			key = nextKey(p.src.projectKey, p.src.key, nextNum)
		} else {
			keptIDs[itemID] = true
		}
		if err := insertIssueBundle(tx, p, itemID, key, children); err != nil {
			return rot, fmt.Errorf("write %s: %w", key, err)
		}
	}

	// Original links only (clone links skipped — avoids dangling target_keys).
	if err := copyOriginalLinks(src, tx, planned); err != nil {
		return rot, err
	}

	// Dev-panel rows (GDK-1755): same originals-only rule as links — a PR is
	// attached to the issue it closes, not to the snapshot's copies of it.
	if err := copyDevLinks(src, tx, planned); err != nil {
		return rot, err
	}

	// Boards and sprints ride along like link_types; a fixture whose source
	// never had any can ask for a derived set (GDK-1656).
	if err := copyAgile(src, tx); err != nil {
		return rot, err
	}
	if opts.DeriveSprints {
		if err := deriveSprints(tx, opts.Now); err != nil {
			return rot, fmt.Errorf("derive sprints: %w", err)
		}
	}
	// The sprint on an issue is a fact; how it got there is the history the
	// carry-over columns read, and a derived sprint set has none until this
	// runs (GDK-1694). Unconditional so a snapshot that carried real sprints
	// gets the same treatment: it is a no-op when there are no sprints, and
	// it replaces only rows in its own `sprint:` id namespace.
	if err := deriveSprintHistory(tx); err != nil {
		return rot, fmt.Errorf("derive sprint history: %w", err)
	}
	// …and the columns that read it, through store's own rule so the fixture
	// and a synced mirror cannot disagree about what a carry-over is.
	if err := store.BackfillCarryoverTx(tx); err != nil {
		return rot, fmt.Errorf("derive carry-over: %w", err)
	}
	// The flagged/blocked columns read the changelog the same way (GDK-1449);
	// a source with no `flagged` rows answers an honest 0/NULL through the
	// same nil-vs-0 rule carry-over uses.
	if err := store.BackfillBlockedTx(tx); err != nil {
		return rot, fmt.Errorf("derive blocked: %w", err)
	}
	// BackfillFlow leaves this one alone, and the spread has moved the rows it
	// is read from. An issue with no assignee row keeps its mapped stamp.
	if _, err := tx.Exec(`
		UPDATE issues_raw SET assignee_changed_at = c.at
		FROM (SELECT item_id, MAX(at) AS at FROM changelog WHERE field = 'assignee' GROUP BY item_id) c
		WHERE c.item_id = issues_raw.item_id`); err != nil {
		return rot, fmt.Errorf("derive assignee_changed_at: %w", err)
	}

	// status_catalog is a sync artifact no snapshot ever carried, and retro
	// resolves the changelog through it — see deriveStatusCatalog (GDK-1680).
	// Unconditional: a snapshot with issues always has the statuses to derive
	// it from, and an empty table is never the right answer.
	if err := deriveStatusCatalog(tx); err != nil {
		return rot, fmt.Errorf("derive status catalog: %w", err)
	}

	// Documents: kind=page items + pages projection + their comments.
	// No scale/clone (scale is an issue-volume tool), but a requested spread
	// covers them too: pages and their comments ride the same window the
	// issues do, so one timeline interleaves both kinds.
	pages, err := loadPages(src)
	if err != nil {
		return rot, err
	}
	sort.SliceStable(pages, func(i, j int) bool {
		if pages[i].createdAt != pages[j].createdAt {
			return pages[i].createdAt < pages[j].createdAt
		}
		return pages[i].key < pages[j].key
	})
	applyPageSpread(pages, opts.Spread, opts.Now, opts.Seed, children)
	for _, p := range pages {
		keptIDs[p.itemID] = true
		if err := insertPageBundle(tx, p, children); err != nil {
			return rot, fmt.Errorf("write page %s: %w", p.key, err)
		}
	}

	// Cross-refs only for items that actually landed (originals + all pages).
	if err := copyItemRefs(src, tx, keptIDs); err != nil {
		return rot, err
	}

	if err := writeSyncState(tx, src, schemaVer); err != nil {
		return rot, err
	}
	if err := tx.Commit(); err != nil {
		return rot, err
	}
	// Ensure no WAL leftovers for a clean rename.
	_, _ = dst.Exec(`PRAGMA journal_mode=DELETE`)
	return rot, nil
}

func copySources(src *sql.DB, tx *sql.Tx, now time.Time) error {
	rows, err := src.Query(`SELECT id, kind, base_url, synced_at FROM sources`)
	if err != nil {
		return err
	}
	defer rows.Close()
	nowStr := formatTime(now)
	for rows.Next() {
		var id, kind string
		var base, synced sql.NullString
		if err := rows.Scan(&id, &kind, &base, &synced); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO sources (id, kind, base_url, synced_at) VALUES (?,?,?,?)`,
			id, kind, nullStr(base), nowStr,
		); err != nil {
			return err
		}
	}
	return rows.Err()
}

func writeSyncState(tx *sql.Tx, src *sql.DB, schemaVer int) error {
	// One clean row per source that exists (or a single jira placeholder).
	rows, err := src.Query(`SELECT id FROM sources`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		ids = []string{"jira"}
	}
	for _, id := range ids {
		if _, err := tx.Exec(`
			INSERT INTO sync_state (
				source_id, watermark, version, last_full_sync_at, last_error,
				schema_version, first_sync_at, sync_count, last_notified_at
			) VALUES (?, NULL, 1, NULL, NULL, ?, NULL, 0, NULL)
			ON CONFLICT(source_id) DO UPDATE SET
				watermark = NULL, version = 1, last_full_sync_at = NULL,
				last_error = NULL, schema_version = excluded.schema_version,
				first_sync_at = NULL, sync_count = 0, last_notified_at = NULL`,
			id, schemaVer,
		); err != nil {
			return err
		}
	}
	return nil
}

func loadIssues(src *sql.DB) ([]issueRow, error) {
	itemCols, err := columnNames(src, "items")
	if err != nil {
		return nil, err
	}
	issueCols, err := columnNames(src, "issues_raw")
	if err != nil {
		return nil, err
	}
	// Since schema 57 the two documents live beside the row and the issues
	// view answers them; an older source still has them in issues_raw.
	viewCols, err := columnNames(src, "issues")
	if err != nil {
		return nil, err
	}
	for _, c := range []string{"description_adf", "raw"} {
		if !slices.Contains(issueCols, c) && slices.Contains(viewCols, c) {
			issueCols = append(issueCols, c)
		}
	}

	// Join items ↔ issues on item_id = id.
	q := fmt.Sprintf(`
		SELECT %s, %s
		FROM issues i
		JOIN items it ON it.id = i.item_id`,
		qualify(itemCols, "it", "it_"),
		qualify(issueCols, "i", "i_"),
	)
	rows, err := src.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	allCols := make([]string, 0, len(itemCols)+len(issueCols))
	for _, c := range itemCols {
		allCols = append(allCols, "it_"+c)
	}
	for _, c := range issueCols {
		allCols = append(allCols, "i_"+c)
	}

	var out []issueRow
	for rows.Next() {
		vals, err := scanMap(rows, allCols)
		if err != nil {
			return nil, err
		}
		item := map[string]any{}
		issue := map[string]any{}
		for _, c := range itemCols {
			item[c] = vals["it_"+c]
		}
		for _, c := range issueCols {
			issue[c] = vals["i_"+c]
		}
		ir := issueRow{
			itemID:     asString(item["id"]),
			key:        asString(issue["key"]),
			projectKey: asString(issue["project_key"]),
			createdAt:  asString(issue["created_at"]),
			updatedAt:  asString(issue["updated_at"]),
			itemCols:   item,
			issueCols:  issue,
		}
		if ir.createdAt == "" {
			ir.createdAt = asString(item["created_at"])
		}
		if ir.updatedAt == "" {
			ir.updatedAt = asString(item["updated_at"])
		}
		out = append(out, ir)
	}
	return out, rows.Err()
}

func loadChildren(src *sql.DB) (children, error) {
	var c children
	var err error
	c.comments, err = loadTableMaps(src, "comments")
	if err != nil {
		return c, err
	}
	c.attachments, err = loadTableMaps(src, "attachments")
	if err != nil {
		return c, err
	}
	c.changelog, err = loadTableMaps(src, "changelog")
	if err != nil {
		return c, err
	}
	c.commentsBy = groupBy(c.comments, "item_id")
	c.attachmentsBy = groupBy(c.attachments, "item_id")
	c.changelogBy = groupBy(c.changelog, "item_id")
	return c, nil
}

func loadPages(src *sql.DB) ([]pageRow, error) {
	ok, err := tableExists(src, "pages")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	itemCols, err := columnNames(src, "items")
	if err != nil {
		return nil, err
	}
	pageCols, err := columnNames(src, "pages")
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf(`
		SELECT %s, %s
		FROM pages p
		JOIN items it ON it.id = p.item_id`,
		qualify(itemCols, "it", "it_"),
		qualify(pageCols, "p", "p_"),
	)
	rows, err := src.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	allCols := make([]string, 0, len(itemCols)+len(pageCols))
	for _, c := range itemCols {
		allCols = append(allCols, "it_"+c)
	}
	for _, c := range pageCols {
		allCols = append(allCols, "p_"+c)
	}

	var out []pageRow
	for rows.Next() {
		vals, err := scanMap(rows, allCols)
		if err != nil {
			return nil, err
		}
		item := map[string]any{}
		page := map[string]any{}
		for _, c := range itemCols {
			item[c] = vals["it_"+c]
		}
		for _, c := range pageCols {
			page[c] = vals["p_"+c]
		}
		pr := pageRow{
			itemID:    asString(item["id"]),
			key:       asString(item["key"]),
			createdAt: asString(item["created_at"]),
			itemCols:  item,
			pageCols:  page,
		}
		out = append(out, pr)
	}
	return out, rows.Err()
}

func insertPageBundle(tx *sql.Tx, p pageRow, ch children) error {
	item := maps.Clone(p.itemCols)
	page := maps.Clone(p.pageCols)
	itemID := p.itemID

	// Destination may have columns the source lacks (body_adf, labels, excerpt).
	if _, ok := page["body_adf"]; !ok {
		page["body_adf"] = ""
	}
	if _, ok := page["labels"]; !ok {
		page["labels"] = "[]"
	}
	if _, ok := page["excerpt"]; !ok {
		page["excerpt"] = ""
	}
	if _, ok := page["parent_id"]; !ok {
		page["parent_id"] = ""
	}
	if _, ok := page["status"]; !ok {
		page["status"] = "current"
	}
	if page["version"] == nil {
		page["version"] = 1
	}

	// Planned stamps from applyPageSpread; a page that rode no
	// spread keeps its source timestamps.
	if p.useMap {
		item["created_at"] = p.itemCreatedAt
		item["updated_at"] = p.itemUpdatedAt
		item["synced_at"] = p.itemSyncedAt
	}

	if err := insertRow(tx, "items", itemColumns, item); err != nil {
		return err
	}
	if err := insertRow(tx, "pages_raw", pageColumns, page); err != nil {
		return err
	}
	if err := insertRow(tx, "page_bodies", pageBodyColumns, page); err != nil {
		return err
	}

	// Page comments live on the shared comments table (same as issues).
	comms := ch.commentsBy[itemID]
	for i, row := range comms {
		row = maps.Clone(row)
		row["item_id"] = itemID
		if p.useMap {
			if asString(row["created_at"]) != "" && i < len(p.events.commentNew) && p.events.commentNew[i] != "" {
				row["created_at"] = p.events.commentNew[i]
			}
			if asString(row["updated_at"]) != "" && i < len(p.events.commentUpd) && p.events.commentUpd[i] != "" {
				row["updated_at"] = p.events.commentUpd[i]
			}
		}
		if err := insertRow(tx, "comments", commentColumns, row); err != nil {
			return err
		}
	}
	// Attachments metadata (no file bytes) — same policy as issue path.
	for i, row := range ch.attachmentsBy[itemID] {
		row = maps.Clone(row)
		row["item_id"] = itemID
		if p.useMap && asString(row["created_at"]) != "" && i < len(p.events.attachments) && p.events.attachments[i] != "" {
			row["created_at"] = p.events.attachments[i]
		}
		if err := insertRow(tx, "attachments", attachmentColumns, row); err != nil {
			return err
		}
	}

	// FTS — same contentless delete+insert path (and cjk_bigram / labels /
	// script_runs columns) as issues / store.writeFTS. Labels come from the page
	// projection's stored JSON (defaulted above for pre-labels sources).
	var rowid int64
	if err := tx.QueryRow(`SELECT rowid FROM items WHERE id = ?`, itemID).Scan(&rowid); err != nil {
		return err
	}
	bodies := make([]string, 0, len(comms))
	for _, row := range comms {
		if bt := asString(row["body_text"]); bt != "" {
			bodies = append(bodies, bt)
		}
	}
	title := asString(item["title"])
	body := asString(item["body_text"])
	comments := strings.Join(bodies, "\n")
	labels := store.FTSLabelsText(asString(page["labels"]))
	if _, err := tx.Exec(`DELETE FROM items_fts WHERE rowid = ?`, rowid); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT INTO items_fts (rowid, title, labels, body_text, comments_text, cjk_bigram, script_runs) VALUES (?,?,?,?,?,?,?)`,
		rowid, title, labels, body, comments, store.FTSCJKBigramColumn(title, labels, body, comments),
		store.FTSScriptRunsColumn(title, labels, body, comments),
	); err != nil {
		return err
	}
	return nil
}

func copySpaces(src *sql.DB, tx *sql.Tx) error {
	ok, err := tableExists(src, "spaces")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	// Map-based like pages: the source may predate later columns (homepage_id
	// is v17), and asString turns an absent key into ''.
	maps, err := loadTableMaps(src, "spaces")
	if err != nil {
		return err
	}
	for _, m := range maps {
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO spaces (source_id, key, name, kind, homepage_id) VALUES (?,?,?,?,?)`,
			asString(m["source_id"]), asString(m["key"]), asString(m["name"]),
			asString(m["kind"]), asString(m["homepage_id"]),
		); err != nil {
			return err
		}
	}
	return nil
}

// copyLinkTypes copies the origin's issue-link-type catalog (v43) — origin
// reference data like spaces, and the vocabulary open_blockers resolves
// through. Without it a snapshot of a localized site falls back to the
// literal 'Blocks' and counts nothing.
func copyLinkTypes(src *sql.DB, tx *sql.Tx) error {
	ok, err := tableExists(src, "link_types")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	rows, err := src.Query(`
		SELECT source_id, id, name, inward, outward FROM link_types
		ORDER BY source_id, id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sourceID, id, name, inward, outward string
		if err := rows.Scan(&sourceID, &id, &name, &inward, &outward); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO link_types (source_id, id, name, inward, outward) VALUES (?,?,?,?,?)`,
			sourceID, id, name, inward, outward,
		); err != nil {
			return err
		}
	}
	return rows.Err()
}

func copyItemRefs(src *sql.DB, tx *sql.Tx, keptIDs map[string]bool) error {
	ok, err := tableExists(src, "item_refs")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	rows, err := src.Query(`
		SELECT item_id, target_kind, target_key, via FROM item_refs
		ORDER BY item_id, target_kind, target_key`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var itemID, targetKind, targetKey, via string
		if err := rows.Scan(&itemID, &targetKind, &targetKey, &via); err != nil {
			return err
		}
		if !keptIDs[itemID] {
			continue
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO item_refs (item_id, target_kind, target_key, via) VALUES (?,?,?,?)`,
			itemID, targetKind, targetKey, via,
		); err != nil {
			return err
		}
	}
	return rows.Err()
}

// copyDevLinks carries the development-panel rows (dev_links, GDK-497) the
// way copyOriginalLinks carries issue links: originals only, verbatim. Until
// GDK-1755 the snapshot dropped the table entirely, so a source that carried
// PRs still produced a fixture where server.ListLinkedPRs had nothing to map
// — the committed demo.db measured 0 rows while the e2e copy got its single
// 'open' row injected by serve.sh at serve time (GDK-590), leaving the
// merged/declined chip classes unexercised everywhere.
func copyDevLinks(src *sql.DB, tx *sql.Tx, planned []plannedIssue) error {
	ok, err := tableExists(src, "dev_links")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	// Only original (non-clone) item ids keep their dev panel.
	origIDs := map[string]bool{}
	for _, p := range planned {
		if p.cloneSeq == 0 {
			origIDs[p.src.itemID] = true
		}
	}
	rows, err := src.Query(`
		SELECT item_id, kind, external_id, url, title, status,
		       updated_at, author, actor, actor_name, branch, environment
		FROM dev_links
		ORDER BY item_id, url`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var itemID, kind, externalID, url, title, status string
		var updatedAt, author, actor, actorName, branch, environment string
		if err := rows.Scan(&itemID, &kind, &externalID, &url, &title, &status,
			&updatedAt, &author, &actor, &actorName, &branch, &environment); err != nil {
			return err
		}
		if !origIDs[itemID] {
			continue
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO dev_links
			   (item_id, kind, external_id, url, title, status,
			    updated_at, author, actor, actor_name, branch, environment)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			itemID, kind, externalID, url, title, status,
			updatedAt, author, actor, actorName, branch, environment,
		); err != nil {
			return err
		}
	}
	return rows.Err()
}

func tableExists(db *sql.DB, name string) (bool, error) {
	var n int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type IN ('table', 'view') AND name = ?`, name,
	).Scan(&n)
	return n > 0, err
}

func insertIssueBundle(tx *sql.Tx, p plannedIssue, itemID, key string, ch children) error {
	item := maps.Clone(p.src.itemCols)
	issue := maps.Clone(p.src.issueCols)

	item["id"] = itemID
	item["key"] = key
	issue["item_id"] = itemID
	issue["key"] = key

	if p.useMap {
		item["created_at"] = p.itemCreatedAt
		item["updated_at"] = p.itemUpdatedAt
		item["synced_at"] = p.itemSyncedAt
		issue["created_at"] = p.createdAt
		issue["updated_at"] = p.updatedAt
		if p.statusChangedAt != "" {
			issue["status_changed_at"] = p.statusChangedAt
		} else if asString(issue["status_changed_at"]) != "" {
			issue["status_changed_at"] = mapOrEven(asString(issue["status_changed_at"]), &p, 0, 1)
		}
		if p.resolvedAt != "" {
			issue["resolved_at"] = p.resolvedAt
		} else if asString(issue["resolved_at"]) != "" {
			issue["resolved_at"] = mapOrEven(asString(issue["resolved_at"]), &p, 0, 1)
		}
		if p.reopenedAt != "" {
			issue["reopened_at"] = p.reopenedAt
		} else if asString(issue["reopened_at"]) != "" {
			issue["reopened_at"] = mapOrEven(asString(issue["reopened_at"]), &p, 0, 1)
		}
		if p.assigneeChangedAt != "" {
			issue["assignee_changed_at"] = p.assigneeChangedAt
		} else if asString(issue["assignee_changed_at"]) != "" {
			issue["assignee_changed_at"] = mapOrEven(asString(issue["assignee_changed_at"]), &p, 0, 1)
		}
	}

	// GDK-1558: clones carry a rotated assignee and priority so a slice
	// narrowed to one pair is not one title repeated. Both bags come from the
	// source's own values (internal/snapshot/clone.go, assigneePool /
	// priorityPool); originals get nil here and keep what they had. Status,
	// resolution, reporter, labels, comments and changelog stay the source's —
	// only these six columns move.
	if a := p.rotAssignee; a != nil {
		issue["assignee"] = a.name.value()
		issue["assignee_id"] = a.id.value()
		issue["assignee_email"] = a.email.value()
	}
	if pr := p.rotPriority; pr != nil {
		issue["priority"] = pr.name.value()
		issue["priority_id"] = pr.id.value()
		issue["priority_rank"] = pr.rank
	}

	// Every issue row the snapshot writes — original or clone — passes here,
	// so this is the one place the id-less priority can be closed (GDK-1492 /
	// GDK-1524).
	derivePriorityID(issue)

	// Destination may have columns the source lacks (reopen_reason, cloned_from).
	if _, ok := issue["reopen_reason"]; !ok {
		issue["reopen_reason"] = ""
	}
	if _, ok := issue["cloned_from"]; !ok {
		issue["cloned_from"] = ""
	}

	if err := insertRow(tx, "items", itemColumns, item); err != nil {
		return err
	}
	if err := insertRow(tx, "issues_raw", issueColumns, issue); err != nil {
		return err
	}
	if err := insertRow(tx, "issue_bodies", issueBodyColumns, issue); err != nil {
		return err
	}

	// Children.
	srcID := p.src.itemID
	if err := cloneChildRows(tx, ch.commentsBy[srcID], p, itemID, "c", "comments", commentColumns, map[string][]string{
		"created_at": p.events.commentNew,
		"updated_at": p.events.commentUpd,
	}); err != nil {
		return err
	}
	if err := cloneChildRows(tx, ch.attachmentsBy[srcID], p, itemID, "a", "attachments", attachmentColumns, map[string][]string{
		"created_at": p.events.attachments,
	}); err != nil {
		return err
	}
	if err := cloneChildRows(tx, ch.changelogBy[srcID], p, itemID, "h", "changelog", changelogColumns, map[string][]string{
		"at": p.events.changelog,
	}); err != nil {
		return err
	}

	// FTS — same contentless delete+insert path (and cjk_bigram / labels /
	// script_runs columns) as store.writeFTS. Labels ride the issue row (clones
	// keep the source's — GDK-1558 rotates six columns, labels not among them).
	var rowid int64
	if err := tx.QueryRow(`SELECT rowid FROM items WHERE id = ?`, itemID).Scan(&rowid); err != nil {
		return err
	}
	bodies := make([]string, 0, len(ch.commentsBy[srcID]))
	for _, row := range ch.commentsBy[srcID] {
		if bt := asString(row["body_text"]); bt != "" {
			bodies = append(bodies, bt)
		}
	}
	title := asString(item["title"])
	body := asString(item["body_text"])
	comments := strings.Join(bodies, "\n")
	labels := store.FTSLabelsText(asString(issue["labels"]))
	if _, err := tx.Exec(`DELETE FROM items_fts WHERE rowid = ?`, rowid); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT INTO items_fts (rowid, title, labels, body_text, comments_text, cjk_bigram, script_runs) VALUES (?,?,?,?,?,?,?)`,
		rowid, title, labels, body, comments, store.FTSCJKBigramColumn(title, labels, body, comments),
		store.FTSScriptRunsColumn(title, labels, body, comments),
	); err != nil {
		return err
	}
	return nil
}

func copyOriginalLinks(src *sql.DB, tx *sql.Tx, planned []plannedIssue) error {
	// Only original (non-clone) item ids keep links.
	origIDs := map[string]bool{}
	for _, p := range planned {
		if p.cloneSeq == 0 {
			origIDs[p.src.itemID] = true
		}
	}
	rows, err := src.Query(`
		SELECT item_id, type, direction, target_key FROM links
		ORDER BY item_id, type, direction, target_key`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var itemID, typ, dir, target string
		if err := rows.Scan(&itemID, &typ, &dir, &target); err != nil {
			return err
		}
		if !origIDs[itemID] {
			continue
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO links (item_id, type, direction, target_key) VALUES (?,?,?,?)`,
			itemID, typ, dir, target,
		); err != nil {
			return err
		}
	}
	return rows.Err()
}

// derivePriorityID fills priority_id from priority_rank when the source row
// carries a priority name and a rank but no id (GDK-1492 / GDK-1524).
//
// `make demo-fixture` is circular — the snapshot's source is the committed
// fixture — so a column nothing ever wrote could not heal itself: all 534 rows
// of examples/demo.db carried a name and a rank with priority_id ”. That made
// the fixture the one mirror where a surface keyed by id (the phone's priority
// sheet, the web filter's id path) had nothing to match, while CLAUDE.md
// forbids falling back to the display name.
//
// The rank is the id, which is exactly the contract `gadak migrate` derives
// for the same id-less mirror (internal/migrate/migrate.go derivePriorityIDs,
// GDK-1491): numeric id order is rank order by construction, so the catalog
// cannot disagree with the rows. A source that already carries ids is left
// alone — its ids are the origin's and guessing over them would be worse than
// the gap this closes. An unranked or unprioritised row keeps its empty id,
// which is the honest answer rather than a fabricated rank.
func derivePriorityID(issue map[string]any) {
	if asString(issue["priority_id"]) != "" || asString(issue["priority"]) == "" {
		return
	}
	rank := parseRank(issue["priority_rank"])
	if rank <= 0 {
		return
	}
	issue["priority_id"] = strconv.Itoa(rank)
}

// Destination column lists (current schema).
var (
	itemColumns = []string{
		"id", "source_id", "kind", "external_id", "key", "title", "body_text",
		"author", "author_id", "url", "created_at", "updated_at", "synced_at",
	}
	issueColumns = []string{
		"item_id", "key", "project_key", "issue_type", "issue_type_id",
		"status", "status_id", "status_category", "priority", "priority_id", "priority_rank",
		"assignee", "assignee_id", "assignee_email", "reporter", "reporter_id", "reporter_email",
		"parent_key", "labels", "components", "fix_versions", "affects_versions",
		"environment_text", "duedate", "resolution", "created_at", "updated_at",
		"status_changed_at", "resolved_at", "reopen_count", "reopened_at",
		"assignee_changed_at", "comment_count", "custom",
		"reopen_reason", "cloned_from", "hierarchy_level", "epic_key",
	}
	// The documents live beside their rows since schema 57.
	issueBodyColumns = []string{"item_id", "description_adf", "raw"}
	pageColumns      = []string{
		"item_id", "space_key", "parent_id", "version", "status",
		"labels", "excerpt",
	}
	pageBodyColumns = []string{"item_id", "body_adf"}
	commentColumns  = []string{
		"id", "item_id", "external_id", "author", "author_id",
		"body_adf", "body_text", "created_at", "updated_at",
		// parent_id is the wiki thread shape. Absent from this list it meant
		// a regenerated fixture's comments came out parentless while the
		// source knew the thread (GDK-1911); NULL stays "parent unknown",
		// which insertRow gives a source row that carries nothing.
		"parent_id",
	}
	attachmentColumns = []string{
		"id", "item_id", "external_id", "filename", "mime_type", "size", "author", "created_at",
	}
	changelogColumns = []string{
		"id", "item_id", "at", "author", "field", "from_value", "from_id", "to_value", "to_id",
	}
)

// notNullDefaults is the value a NOT NULL destination column takes when the
// source row supplied nothing for it — SQLite would reject the INSERT
// otherwise. Looked up per (table, column) inside insertRow's loop; every
// other column keeps nil.
var notNullDefaults = map[string]map[string]any{
	"issues_raw": {
		"priority_rank": 0, "reopen_count": 0, "comment_count": 0,
		"reopen_reason": "", "cloned_from": "", "priority_id": "",
	},
	"pages_raw": {
		"version": 1, "parent_id": "", "status": "current",
		"labels": "[]", "excerpt": "",
	},
	"page_bodies": {"body_adf": ""},
}

// cloneChildRows copies one child table's rows onto a planned issue. Every
// row is cloned before the first edit (the shared source cache stays
// pristine), a clone gets its rewritten id — tag is the per-table marker the
// three loops used to spell inline (c comments, a attachments, h changelog)
// — the new item_id lands, and, only when the plan remaps the timeline,
// each timestamp column named in stamps shifts onto the planned event, when
// both the source row and the event carry a value.
func cloneChildRows(tx *sql.Tx, rows []map[string]any, p plannedIssue, itemID, tag, table string, cols []string, stamps map[string][]string) error {
	for i, row := range rows {
		row = maps.Clone(row)
		if p.cloneSeq > 0 {
			row["id"] = fmt.Sprintf("snap:clone:%d:%s:%v", p.cloneSeq, tag, row["id"])
		}
		row["item_id"] = itemID
		if p.useMap {
			for field, events := range stamps {
				if asString(row[field]) != "" && i < len(events) && events[i] != "" {
					row[field] = events[i]
				}
			}
		}
		if err := insertRow(tx, table, cols, row); err != nil {
			return err
		}
	}
	return nil
}

func insertRow(tx *sql.Tx, table string, cols []string, data map[string]any) error {
	vals := make([]any, len(cols))
	ph := make([]string, len(cols))
	for i, c := range cols {
		ph[i] = "?"
		v, ok := data[c]
		if !ok || v == nil {
			vals[i] = notNullDefaults[table][c]
			continue
		}
		switch x := v.(type) {
		case string:
			if x == "" && (c == "labels" || c == "components" || c == "fix_versions" || c == "affects_versions") {
				vals[i] = "[]"
			} else if x == "" && c == "custom" {
				vals[i] = "{}"
			} else {
				vals[i] = v
			}
		default:
			vals[i] = v
		}
	}
	q := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`,
		table, strings.Join(cols, ","), strings.Join(ph, ","))
	_, err := tx.Exec(q, vals...)
	return err
}

func columnNames(db *sql.DB, table string) ([]string, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func qualify(cols []string, table, prefix string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = fmt.Sprintf(`%s."%s" AS "%s%s"`, table, c, prefix, c)
	}
	return strings.Join(parts, ", ")
}

func scanMap(rows *sql.Rows, cols []string) (map[string]any, error) {
	raw := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range raw {
		ptrs[i] = &raw[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, err
	}
	m := make(map[string]any, len(cols))
	for i, c := range cols {
		m[c] = normalize(raw[i])
	}
	return m, nil
}

func loadTableMaps(db *sql.DB, table string) ([]map[string]any, error) {
	cols, err := columnNames(db, table)
	if err != nil {
		return nil, err
	}
	// Stable order so clone/spread child placement is deterministic.
	order := "rowid"
	if slices.Contains(cols, "id") {
		order = `"id"`
	}
	q := fmt.Sprintf(`SELECT %s FROM %s ORDER BY %s`, strings.Join(quoteIdents(cols), ","), table, order)
	rows, err := db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		m, err := scanMap(rows, cols)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func groupBy(rows []map[string]any, key string) map[string][]map[string]any {
	m := map[string][]map[string]any{}
	for _, r := range rows {
		k := asString(r[key])
		m[k] = append(m[k], r)
	}
	return m
}

func normalize(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case []byte:
		return string(x)
	default:
		return x
	}
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	default:
		return fmt.Sprint(x)
	}
}

func nullStr(ns sql.NullString) any {
	if !ns.Valid {
		return nil
	}
	return ns.String
}
