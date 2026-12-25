package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
)

// UpsertSource records a connector instance. Credentials never come near it
// (Constitution Article 8).
func (db *DB) UpsertSource(ctx context.Context, s Source) error {
	return db.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO sources (id, kind, base_url) VALUES (?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET kind = excluded.kind, base_url = excluded.base_url`,
			s.ID, s.Kind, nz(s.BaseURL))
		return err
	})
}

// UpsertIssues writes one page of sync output in a single transaction and
// returns how many items it actually changed. Derived fields are recomputed from
// the batch's changelog, never carried over (contracts/sync.md invariant 5).
//
// An item whose updated_at is unchanged is skipped whole — children, FTS and the
// version counter included — unless Batch.Force is set. That is what makes an
// incremental re-run over the watermark overlap window a no-op.
func (db *DB) UpsertIssues(ctx context.Context, b Batch) (int, error) {
	if len(b.Records) == 0 {
		return 0, nil
	}
	changed := 0
	err := db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		// Reset per attempt: write() retries SQLITE_BUSY, which re-runs this
		// callback from the start, and a counter captured out here would count
		// the abandoned attempt's rows too (GDK-305).
		changed = 0
		// A batch with no Categories (a catalog fetch that failed mid-run)
		// must not write NULL flow columns: derive through the mirror's own
		// status_catalog cache, falling back to the issue-row reconstruction
		// — the same categoriesForSource rule the migration backfill uses.
		// The scoped copy keeps cacheStatusCatalog below persisting only
		// what a connector actually reported.
		derive := b
		if len(b.Categories) == 0 {
			cats, err := categoriesForSource(tx, b.Records[0].Item.SourceID)
			if err != nil {
				return nil, err
			}
			if cats == nil {
				cats = map[string]string{}
			}
			// The batch's own rows are catalog evidence too — the same
			// (status_id, status_category) pair the reconstruction reads,
			// available before the rows land. Without it, the first issue
			// of a status would derive NULLs while teaching the map.
			for _, r := range b.Records {
				if r.Issue.StatusID != "" && r.Issue.StatusCategory != "" {
					cats[r.Issue.StatusID] = r.Issue.StatusCategory
				}
			}
			derive.Categories = cats
		}
		sources := map[string]bool{}
		// Keys of issues outside this batch whose own link rows the batch
		// moved (GDK-1507). They must join the open_blockers recompute below:
		// a counterpart row deleted here is gone by then, so the "issues
		// holding an inward link at a batch key" clause can no longer find
		// the issue whose count it just invalidated.
		var linkTouched []string
		for _, r := range b.Records {
			u, err := upsertRecord(tx, derive, r)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", r.Item.Key, err)
			}
			linkTouched = append(linkTouched, u.linkTouched...)
			if u.changed {
				changed++
			}
			if u.wrote {
				// The version counter and the Force last_error clear key on
				// "the row was rewritten", not on "its content differs": a
				// full pass that only refills derived columns still moves
				// what an ETag holder is caching.
				sources[r.Item.SourceID] = true
			}
		}
		if b.Force {
			for id := range sources {
				// Write-through (SyncIssue Force) is a successful origin
				// round-trip that does not call RecordSync — a single issue
				// must not become the watermark (internal/sync/one.go).
				// Clearing last_error here is that path's counterpart of
				// RecordSync's "nil clears it" (GDK-453).
				if _, err := tx.Exec(`UPDATE sync_state SET last_error = NULL WHERE source_id = ?`, id); err != nil {
					return nil, err
				}
			}
		}
		// Parent chains can resolve only after later pages arrive. Recompute
		// epic_key for the batch plus children/grandchildren whose parent
		// chain this page may have completed (GDK-755). A full-table UPDATE
		// still runs once at the end of a full sync (RecomputeEpicKeys).
		batchKeys := make([]string, 0, len(b.Records))
		for _, r := range b.Records {
			if r.Item.Key != "" {
				batchKeys = append(batchKeys, r.Item.Key)
			}
		}
		sourceID := b.Records[0].Item.SourceID
		moved, err := recomputeParentChain(tx, sourceID, batchKeys, b.EpicsFromChildren)
		if err != nil {
			return nil, err
		}
		if err := cacheStatusCatalog(tx, b); err != nil {
			return nil, err
		}
		if err := cacheUserCatalog(tx, b); err != nil {
			return nil, err
		}
		if err := cacheLinkTypeCatalog(tx, b); err != nil {
			return nil, err
		}
		// Batch keys plus every issue holding an inward link at one of them:
		// a page that carries the blocker but not the blocked issue must
		// still move the blocked row's open_blockers (C4). The full sweep at
		// the end of a full sync (RecomputeOpenBlockers) covers the rest.
		unblocked, err := recomputeOpenBlockers(tx, sourceID, append(batchKeys, linkTouched...))
		if err != nil {
			return nil, err
		}
		return append(append(mapKeys(sources), moved...), unblocked...), nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

// epicKeySelect is the two-hop parent walk: parent if it is hierarchy_level
// 1, else grandparent, else NULL. Shared by the scoped UPDATE and the
// full-table sweep so the two paths cannot drift.
const epicKeySelect = `
			SELECT CASE
				WHEN p.hierarchy_level = 1 THEN p.key
				WHEN gp.hierarchy_level = 1 THEN gp.key
			END
			FROM issues_raw p
			LEFT JOIN issues_raw gp ON gp.key = p.parent_key
			WHERE p.key = issues_raw.parent_key
`

// recomputeEpicKeys sets issues.epic_key to the nearest hierarchy_level==1
// ancestor via parent_key (direct parent, else grandparent). NULL when none.
//
// keys, when non-empty, limits the UPDATE to those keys plus issues whose
// parent or grandparent is in that set — the reverse-arriving child and the
// children of a parent that just landed. An empty/nil keys recomputes the
// whole table: full-sync final pass (RecomputeEpicKeys) and the v11
// backfill shape in schema.go.
//
// It returns the sources whose rows moved (updateDerived).
func recomputeEpicKeys(tx *sql.Tx, keys []string) ([]string, error) {
	const update = `
		UPDATE issues_raw SET epic_key = (` + epicKeySelect + `)
		WHERE epic_key IS NOT (` + epicKeySelect + `)`
	if len(keys) == 0 {
		return updateDerived(tx, update+` RETURNING item_id`)
	}
	affected, err := affectedEpicKeys(tx, keys)
	if err != nil || len(affected) == 0 {
		return nil, err
	}
	payload, err := json.Marshal(affected)
	if err != nil {
		return nil, err
	}
	return updateDerived(tx, update+` AND key IN (SELECT value FROM json_each(?)) RETURNING item_id`, string(payload))
}

// affectedEpicKeys is the batch plus its children and grandchildren. The
// batch keys themselves come from json_each so a just-deleted epic still
// selects the rows that pointed at it.
func affectedEpicKeys(tx *sql.Tx, batchKeys []string) ([]string, error) {
	if len(batchKeys) == 0 {
		return nil, nil
	}
	payload, err := json.Marshal(batchKeys)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`
		WITH batch AS (SELECT value AS k FROM json_each(?))
		SELECT k FROM batch
		UNION
		SELECT key FROM issues WHERE parent_key IN (SELECT k FROM batch)
		UNION
		SELECT key FROM issues WHERE parent_key IN (
			SELECT key FROM issues WHERE parent_key IN (SELECT k FROM batch)
		)`, string(payload))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		if key != "" {
			out = append(out, key)
		}
	}
	return out, rows.Err()
}

// RecomputeEpicKeys rewrites issues.epic_key for the whole table. Full sync
// calls this once after every page has been upserted; per-batch upserts
// only recompute the batch and its parent-chain dependents (GDK-755).
func (db *DB) RecomputeEpicKeys(ctx context.Context) error {
	return db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		return recomputeEpicKeys(tx, nil)
	})
}

// cacheStatusCatalog persists the batch's id -> category map (the origin's
// status catalog, fetched by every sync pass) into status_catalog. Without
// it the map evaporates when Derive returns, and the changelog's bare status
// ids are resolvable only for statuses that are some issue's *current*
// status — a claimed-then-finished issue's in-progress id goes dark and its
// wait/progress spans compute as absent (GDK-591). Origin reference data,
// not time-in-status values: a wipe costs one re-sync. All records in a
// batch come from one source, so the first record's id scopes the rows.
func cacheStatusCatalog(tx *sql.Tx, b Batch) error {
	if len(b.Categories) == 0 || len(b.Records) == 0 {
		return nil
	}
	src := b.Records[0].Item.SourceID
	for id, cat := range b.Categories {
		if id == "" || cat == "" {
			continue
		}
		if _, err := tx.Exec(`
			INSERT INTO status_catalog (source_id, status_id, category) VALUES (?,?,?)
			ON CONFLICT(source_id, status_id) DO UPDATE SET category = excluded.category`,
			src, id, cat); err != nil {
			return err
		}
	}
	return nil
}

// cacheUserCatalog merges the records' collected accounts into the users
// table (GDK-590). It runs on every batch — including ones whose rows were
// skipped as unchanged — because the catalog is fed by payloads the change
// detector never sees (a comment's author rides on an unchanged issue's
// child fetch, and every batch re-reads the users the records mention).
// Merge, not replace: an account whose payload this time carries no name or
// account_type (a dev-panel actor, a trimmed listing) keeps what the catalog
// already knows. Empty account ids are skipped — there is nothing to key on.
func cacheUserCatalog(tx *sql.Tx, b Batch) error {
	for _, r := range b.Records {
		for _, u := range r.Users {
			if u.AccountID == "" {
				continue
			}
			if _, err := tx.Exec(`
				INSERT INTO users (source_id, account_id, name, email, account_type) VALUES (?,?,?,?,?)
				ON CONFLICT(source_id, account_id) DO UPDATE SET
				  name = CASE WHEN excluded.name != '' THEN excluded.name ELSE users.name END,
				  email = CASE WHEN excluded.email != '' THEN excluded.email ELSE users.email END,
				  account_type = CASE WHEN excluded.account_type != '' THEN excluded.account_type ELSE users.account_type END`,
				r.Item.SourceID, u.AccountID, u.Name, u.Email, u.AccountType); err != nil {
				return err
			}
		}
	}
	return nil
}

// upsertResult separates the two questions the caller has about one record.
// wrote says the row was rewritten — the version counter, the FTS index and
// every child list moved, so an ETag holder must be told. changed says the
// origin's row differs from what the mirror held, which is the number the
// sync line reports and the only one Force must not inflate (GDK-1457).
// Without Force the two are the same answer.
type upsertResult struct {
	wrote   bool
	changed bool
	// linkTouched are the far-end keys whose link rows this record moved
	// (GDK-1507); they join the caller's open_blockers recompute.
	linkTouched []string
}

func upsertRecord(tx *sql.Tx, b Batch, r IssueRecord) (upsertResult, error) {
	it := r.Item
	if it.ID == "" || it.SourceID == "" {
		return upsertResult{}, errors.New("item id and source_id are required")
	}
	if it.Kind == "" {
		it.Kind = "issue"
	}
	syncedAt := Now()

	// Force writes the row whatever the stamp says, which would otherwise
	// make the returned count read "every row changed" on a full pass — and
	// "N fetched, N changed" is not an answer, it is a restatement (GDK-1457).
	// So ask what the mirror held first and keep `changed` meaning what it has
	// always meant: the origin's row differs from the mirror's. The same
	// lookup answers whether the issue has moved to another key.
	stampMoved := true
	var prev, prevKey sql.NullString
	switch err := tx.QueryRow(`SELECT updated_at, key FROM items WHERE id = ?`, it.ID).Scan(&prev, &prevKey); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return upsertResult{}, err
	default:
		stampMoved = prev.Valid != (it.UpdatedAt != "") || prev.String != it.UpdatedAt
	}

	// The conditional DO UPDATE is the change detector: no RETURNING row means
	// the source reported no new `updated`, so nothing below needs to run.
	var rowid int64
	err := tx.QueryRow(`
		INSERT INTO items (id, source_id, kind, external_id, key, title, body_text,
		                   author, author_id, url, created_at, updated_at, synced_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			source_id = excluded.source_id, kind = excluded.kind,
			external_id = excluded.external_id, key = excluded.key,
			title = excluded.title, body_text = excluded.body_text,
			author = excluded.author, author_id = excluded.author_id,
			url = excluded.url, created_at = excluded.created_at,
			updated_at = excluded.updated_at, synced_at = excluded.synced_at
		WHERE ? OR excluded.updated_at IS NOT items.updated_at
		RETURNING rowid`,
		it.ID, it.SourceID, it.Kind, nz(it.ExternalID), nz(it.Key), nz(it.Title),
		nz(it.BodyText), nz(it.Author), nz(it.AuthorID), nz(it.URL),
		nz(it.CreatedAt), nz(it.UpdatedAt), syncedAt,
		b.Force,
	).Scan(&rowid)
	if errors.Is(err, sql.ErrNoRows) {
		return upsertResult{}, nil
	}
	if err != nil {
		return upsertResult{}, err
	}
	// Before anything below looks for this issue by its key.
	if err := moveIssueKey(tx, it.SourceID, prevKey.String, it.Key); err != nil {
		return upsertResult{}, err
	}

	d := Derive(DeriveInput{
		Changelog:       r.Changelog,
		Categories:      b.Categories,
		CurrentCategory: r.Issue.StatusCategory,
		CreatedAt:       it.CreatedAt,
		NoHistory:       b.NoHistory,
		Priority:        r.Issue.Priority,
		Priorities:      b.Priorities,
		Comments:        r.Comments,
		Links:           r.Links,
		UpdatedAt:       it.UpdatedAt,
		CurrentSprintID: r.Issue.SprintID,
		StartedAtHint:   r.StartedAtHint,
		ResolvedAtHint:  r.ResolvedAtHint,
	})

	is := r.Issue
	if _, err := tx.Exec(`DELETE FROM issues_raw WHERE item_id = ?`, it.ID); err != nil {
		return upsertResult{}, err
	}
	if _, err := tx.Exec(`
		INSERT INTO issues_raw (item_id, key, project_key, issue_type, issue_type_id,
			status, status_id, status_category, priority, priority_id, priority_rank,
			assignee, assignee_id, assignee_email, reporter, reporter_id, reporter_email, parent_key,
			labels, components, fix_versions, fix_version_ids, affects_versions, environment_text,
			duedate, resolution, resolution_id, created_at, updated_at,
			status_changed_at, resolved_at, reopen_count, reopened_at, reopen_reason,
			assignee_changed_at, comment_count, custom, cloned_from,
			hierarchy_level, sprint_id, sprint_name, sprint_state,
			security_level_id, security_level,
			started_at, cycle_hours, last_activity_at, open_blockers,
			carryover_count, first_sprint_id, first_sprint_at,
			blocked_hours, blocked_since)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		it.ID, it.Key, nz(is.ProjectKey), nz(is.IssueType), nz(is.IssueTypeID),
		nz(is.Status), nz(is.StatusID), nz(is.StatusCategory), nz(is.Priority), is.PriorityID, d.PriorityRank,
		nz(is.Assignee), nz(is.AssigneeID), nz(is.AssigneeEmail), nz(is.Reporter),
		nz(is.ReporterID), nz(is.ReporterEmail), nz(is.ParentKey),
		jsonArray(is.Labels), jsonArray(is.Components), jsonArray(is.FixVersions), jsonArray(is.FixVersionIDs),
		jsonArray(is.AffectsVersions), nz(is.EnvironmentText),
		nz(is.Duedate), nz(is.Resolution), is.ResolutionID, nz(it.CreatedAt), nz(it.UpdatedAt),
		d.StatusChangedAt, d.ResolvedAt, d.ReopenCount, d.ReopenedAt, d.ReopenReason,
		d.AssigneeChangedAt, d.CommentCount,
		jsonObject(is.Custom), d.ClonedFrom,
		is.HierarchyLevel, nzInt64(is.SprintID), nz(is.SprintName), nz(is.SprintState),
		nz(is.SecurityLevelID), nz(is.SecurityLevel),
		d.StartedAt, d.CycleHours, d.LastActivityAt, 0,
		d.CarryoverCount, d.FirstSprintID, d.FirstSprintAt,
		d.BlockedHours, d.BlockedSince,
	); err != nil {
		return upsertResult{}, err
	}
	// The two large documents live beside the row, not in it (schemaV57):
	// a scan of issues_raw must never walk through them.
	if _, err := tx.Exec(`
		INSERT INTO issue_bodies (item_id, description_adf, raw) VALUES (?,?,?)
		ON CONFLICT(item_id) DO UPDATE SET description_adf = excluded.description_adf, raw = excluded.raw`,
		it.ID, jsonRaw(is.DescriptionADF), jsonRaw(is.Raw),
	); err != nil {
		return upsertResult{}, err
	}

	// Child lists arrive complete, so replacing them is both correct and the
	// only way a removed comment or link leaves the mirror. dev_links is
	// skipped when the origin answer was not observed (GDK-536 / GDK-580):
	// a fetch error cannot construct DevLinksUpdate, so existing rows stay.
	// A dev_links answer enumerates pull requests only — it is built from
	// the summary's pullrequest count — so its rewrite touches the
	// pullrequest rows and leaves the deployment/build rows `gadak dev
	// deploy`/`dev build` wrote (GDK-592; their detail vocabulary is
	// uncaptured, so no origin answer can enumerate them yet).
	// Read before the replacement below wipes them: the rows this issue held
	// a moment ago are the evidence links.go needs to tell "the origin
	// removed this relationship" from "the far end simply never reported it"
	// (GDK-1507).
	oldLinks, err := storedLinks(tx, it.ID)
	if err != nil {
		return upsertResult{}, err
	}
	childTables := []string{"comments", "attachments", "changelog", "links"}
	if r.DevLinks != nil {
		if _, err := tx.Exec(`DELETE FROM dev_links WHERE item_id = ? AND kind = 'pullrequest'`, it.ID); err != nil {
			return upsertResult{}, err
		}
	}
	if r.RemoteLinks != nil {
		if _, err := tx.Exec(`DELETE FROM remote_links WHERE item_id = ?`, it.ID); err != nil {
			return upsertResult{}, err
		}
	}
	for _, t := range childTables {
		if _, err := tx.Exec(`DELETE FROM `+t+` WHERE item_id = ?`, it.ID); err != nil {
			return upsertResult{}, err
		}
	}
	bodies := make([]string, 0, len(r.Comments))
	for _, c := range r.Comments {
		if err := insertComment(tx, it.ID, c); err != nil {
			return upsertResult{}, err
		}
		if c.BodyText != "" {
			bodies = append(bodies, c.BodyText)
		}
	}
	for _, a := range r.Attachments {
		if err := insertAttachment(tx, it.ID, a); err != nil {
			return upsertResult{}, err
		}
	}
	for i, e := range r.Changelog {
		id := e.ID
		if id == "" {
			id = fmt.Sprintf("%s:%d", it.ID, i)
		}
		if _, err := tx.Exec(`
			INSERT INTO changelog (id, item_id, at, author, author_id, field, from_value, from_id, to_value, to_id)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			id, it.ID, nz(e.At), nz(e.Author), nz(e.AuthorID), nz(e.Field),
			nz(e.FromValue), nz(e.FromID), nz(e.ToValue), nz(e.ToID),
		); err != nil {
			return upsertResult{}, err
		}
	}
	if r.DevLinks != nil {
		if err := insertDevLinks(tx, it.ID, r.DevLinks.Links); err != nil {
			return upsertResult{}, err
		}
	}
	if r.RemoteLinks != nil {
		if err := insertRemoteLinks(tx, it.ID, r.RemoteLinks.Links); err != nil {
			return upsertResult{}, err
		}
	}
	for _, l := range r.Links {
		if _, err := tx.Exec(`
			INSERT OR IGNORE INTO links (item_id, type, direction, target_key) VALUES (?,?,?,?)`,
			it.ID, l.Type, l.Direction, l.TargetKey,
		); err != nil {
			return upsertResult{}, err
		}
	}
	// A link is stored on both ends, and the replacement above touched only
	// this one. links.go is the single owner of the far end (GDK-1507).
	linkTouched, err := reconcileLinkCounterparts(tx, it.SourceID, it.ID, it.Key, oldLinks, r.Links, r.LinksPartial)
	if err != nil {
		return upsertResult{}, err
	}

	if err := writeFTS(tx, rowid, it.Title, it.BodyText, strings.Join(bodies, "\n"), jsonArray(is.Labels)); err != nil {
		return upsertResult{}, err
	}

	// Text-derived page refs from raw ADF + flattened text (after comments written).
	commentBlobs := make([]string, 0, len(r.Comments)*2)
	for _, c := range r.Comments {
		if len(c.BodyADF) > 0 {
			commentBlobs = append(commentBlobs, string(c.BodyADF))
		}
		if c.BodyText != "" {
			commentBlobs = append(commentBlobs, c.BodyText)
		}
	}
	pageRefs := filterSelfRef(ExtractPageRefsFromIssue(string(is.DescriptionADF), it.BodyText, commentBlobs), it.Key)
	if err := replaceItemRefs(tx, it.ID, pageRefs); err != nil {
		return upsertResult{}, err
	}

	// An item that came back is no longer deleted.
	_, err = tx.Exec(`DELETE FROM deleted_items WHERE source_id = ? AND key = ?`, it.SourceID, it.Key)
	return upsertResult{wrote: true, changed: stampMoved, linkTouched: linkTouched}, err
}

// ReplaceProjectVersions upserts one project's version catalog and deletes
// rows for that project whose id is no longer in the catalog. The catalog is
// the origin; this table is a cache (GDK-532). An empty list clears the
// project. Rows with an empty id are skipped (no join key). Issues that name a
// renamed version get the new name in the same transaction.
func (db *DB) ReplaceProjectVersions(ctx context.Context, projectKey string, rows []VersionRow) error {
	if projectKey == "" {
		return nil
	}
	return db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		keep := make([]string, 0, len(rows))
		renamed := map[string]string{} // old name → new name
		for _, r := range rows {
			if r.ID == "" {
				continue
			}
			keep = append(keep, r.ID)
			var old string
			err := tx.QueryRow(`SELECT name FROM versions WHERE id = ? AND project_key = ?`, r.ID, projectKey).Scan(&old)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if old != "" && r.Name != "" && old != r.Name {
				renamed[old] = r.Name
			}
			if _, err := tx.Exec(`
				INSERT INTO versions (id, project_key, name, released, archived, release_date)
				VALUES (?,?,?,?,?,?)
				ON CONFLICT(id) DO UPDATE SET
					project_key = excluded.project_key,
					name = excluded.name,
					released = excluded.released,
					archived = excluded.archived,
					release_date = excluded.release_date`,
				r.ID, projectKey, r.Name, boolInt(r.Released), boolInt(r.Archived), nz(r.ReleaseDate),
			); err != nil {
				return nil, fmt.Errorf("version %s: %w", r.ID, err)
			}
		}
		if len(keep) == 0 {
			_, err := tx.Exec(`DELETE FROM versions WHERE project_key = ?`, projectKey)
			return nil, err
		}
		keepJSON, err := json.Marshal(keep)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM versions WHERE project_key = ? AND id NOT IN (SELECT value FROM json_each(?))`,
			projectKey, string(keepJSON)); err != nil {
			return nil, err
		}
		moved, err := refreshFixVersionNames(tx, projectKey)
		if err != nil {
			return nil, err
		}
		also, err := renameAffectsVersions(tx, projectKey, renamed)
		return append(moved, also...), err
	})
}

// UpsertSpaces writes wiki space rows (key → name/kind/homepage_id) for a
// source. Empty name/kind/homepage_id on conflict keeps the previous value so
// page-hit upserts (name only) do not wipe kind or homepage filled by a full
// space listing or per-space GET.
func (db *DB) UpsertSpaces(ctx context.Context, sourceID string, rows []SpaceRow) error {
	if sourceID == "" || len(rows) == 0 {
		return nil
	}
	return db.write(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			if r.Key == "" {
				continue
			}
			if _, err := tx.Exec(`
				INSERT INTO spaces (source_id, key, name, kind, homepage_id) VALUES (?,?,?,?,?)
				ON CONFLICT(source_id, key) DO UPDATE SET
					name = CASE WHEN excluded.name != '' THEN excluded.name ELSE spaces.name END,
					kind = CASE WHEN excluded.kind != '' THEN excluded.kind ELSE spaces.kind END,
					homepage_id = CASE WHEN excluded.homepage_id != '' THEN excluded.homepage_id ELSE spaces.homepage_id END`,
				sourceID, r.Key, r.Name, r.Kind, r.HomepageID,
			); err != nil {
				return fmt.Errorf("space %s: %w", r.Key, err)
			}
		}
		return nil
	})
}

// ConfluenceSpaceLastActivity answers, per space, the newest page update or
// comment the mirror holds — when the space last changed as far as this
// cache knows. A space with no page is absent. It is what the sync pass
// reads to tell a space that is being worked in from one nobody has touched
// in a week; the space watermark cannot say, since a chunk advances every
// member to its newest stamp.
func (db *DB) ConfluenceSpaceLastActivity(ctx context.Context, sourceID string) (map[string]string, error) {
	out := map[string]string{}
	rows, err := db.sql.QueryContext(ctx, `
		SELECT space_key, MAX(at) FROM (
			SELECT p.space_key AS space_key, it.updated_at AS at
			FROM pages p JOIN items it ON it.id = p.item_id
			WHERE it.source_id = ?1
			UNION ALL
			SELECT p.space_key, c.created_at
			FROM pages p JOIN items it ON it.id = p.item_id
			JOIN comments c ON c.item_id = p.item_id
			WHERE it.source_id = ?1
		) GROUP BY space_key`, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var at sql.NullString
		if err := rows.Scan(&key, &at); err != nil {
			return nil, err
		}
		out[key] = at.String
	}
	return out, rows.Err()
}

// ConfluenceSpaceWatermarks returns each space key's incremental floor for
// sourceID. A missing or NULL watermark is "". Callers treat empty as
// "not yet backfilled" and run a full fetch for that space.
func (db *DB) ConfluenceSpaceWatermarks(ctx context.Context, sourceID string) (map[string]string, error) {
	out := map[string]string{}
	if sourceID == "" {
		return out, nil
	}
	rows, err := db.sql.QueryContext(ctx, `SELECT key, watermark FROM spaces WHERE source_id = ?`, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var wm sql.NullString
		if err := rows.Scan(&key, &wm); err != nil {
			return nil, err
		}
		if wm.Valid {
			out[key] = wm.String
		} else {
			out[key] = ""
		}
	}
	return out, rows.Err()
}

// SetSpaceWatermark writes one space's incremental floor. An unknown key is
// inserted so a just-scoped space can be stamped after its first successful
// pass without a separate UpsertSpaces.
func (db *DB) SetSpaceWatermark(ctx context.Context, sourceID, key, watermark string) error {
	if sourceID == "" || key == "" {
		return nil
	}
	return db.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO spaces (source_id, key, name, kind, homepage_id, watermark)
			VALUES (?, ?, '', '', '', ?)
			ON CONFLICT(source_id, key) DO UPDATE SET watermark = excluded.watermark`,
			sourceID, key, nz(watermark))
		return err
	})
}

// PruneConfluenceSpaces deletes mirrored wiki pages (and their items, FTS
// rows, and cascaded children) whose space_key is not in keepKeys, then
// drops the matching spaces rows. keepKeys empty is a no-op so a zero-scope
// call cannot wipe the mirror. The returned count is the number of pages
// removed (space-row-only cleanup is not counted).
func (db *DB) PruneConfluenceSpaces(ctx context.Context, sourceID string, keepKeys []string) (int, error) {
	if sourceID == "" || len(keepKeys) == 0 {
		return 0, nil
	}
	keep := make(map[string]struct{}, len(keepKeys))
	args := []any{sourceID}
	for _, k := range keepKeys {
		if k == "" {
			continue
		}
		if _, ok := keep[k]; ok {
			continue
		}
		keep[k] = struct{}{}
		args = append(args, k)
	}
	if len(keep) == 0 {
		return 0, nil
	}
	qs := strings.Repeat("?,", len(keep)-1) + "?"
	rows, err := db.sql.QueryContext(ctx, `
		SELECT i.key FROM items i
		JOIN pages p ON p.item_id = i.id
		WHERE i.source_id = ? AND p.space_key NOT IN (`+qs+`)`, args...)
	if err != nil {
		return 0, err
	}
	var gone []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return 0, err
		}
		gone = append(gone, key)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	n, err := db.DeleteItems(ctx, sourceID, gone)
	if err != nil {
		return 0, err
	}
	err = db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		srows, err := tx.QueryContext(ctx, `SELECT key FROM spaces WHERE source_id = ?`, sourceID)
		if err != nil {
			return nil, err
		}
		var drop []string
		for srows.Next() {
			var key string
			if err := srows.Scan(&key); err != nil {
				srows.Close()
				return nil, err
			}
			if _, ok := keep[key]; !ok {
				drop = append(drop, key)
			}
		}
		if err := srows.Err(); err != nil {
			srows.Close()
			return nil, err
		}
		srows.Close()
		for _, key := range drop {
			if _, err := tx.Exec(`DELETE FROM spaces WHERE source_id = ? AND key = ?`, sourceID, key); err != nil {
				return nil, err
			}
		}
		if len(drop) == 0 || n > 0 {
			// DeleteItems already bumped version when pages were removed.
			return nil, nil
		}
		return []string{sourceID}, nil
	})
	if err != nil {
		return n, err
	}
	return n, nil
}

// UpsertPages writes document records in a single transaction and returns how
// many items it actually changed. A page whose stored body, meta and comments
// match the incoming record is skipped (no version bump). Comment-only edits
// still bump because comments are part of the compare — that is the comments-
// only trap the old always-rewrite path existed to close.
func (db *DB) UpsertPages(ctx context.Context, records []PageRecord) (int, error) {
	if len(records) == 0 {
		return 0, nil
	}
	changed := 0
	err := db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		// Reset per attempt: write() retries SQLITE_BUSY, which re-runs this
		// callback from the start, and a counter captured out here would count
		// the abandoned attempt's rows too (GDK-305).
		changed = 0
		// known project keys once per batch for bare-text issue-key filtering
		known, err := loadKnownProjectKeys(tx)
		if err != nil {
			return nil, err
		}
		sources := map[string]bool{}
		for _, r := range records {
			ok, err := upsertPageRecord(tx, r, known)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", r.Item.Key, err)
			}
			if ok {
				changed++
				sources[r.Item.SourceID] = true
			}
		}
		return mapKeys(sources), nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

func upsertPageRecord(tx *sql.Tx, r PageRecord, knownProjects map[string]bool) (bool, error) {
	it := r.Item
	if it.ID == "" || it.SourceID == "" {
		return false, errors.New("item id and source_id are required")
	}
	if it.Kind == "" {
		it.Kind = "page"
	}
	r.Item.Kind = it.Kind
	if pg := &r.Page; pg.Status == "" {
		pg.Status = "current"
	}
	if r.Page.Version <= 0 {
		r.Page.Version = 1
	}

	unchanged, err := pageRecordUnchanged(tx, r)
	if err != nil {
		return false, err
	}
	if unchanged {
		return false, nil
	}

	syncedAt := Now()

	var rowid int64
	err = tx.QueryRow(`
		INSERT INTO items (id, source_id, kind, external_id, key, title, body_text,
		                   author, author_id, url, created_at, updated_at, synced_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			source_id = excluded.source_id, kind = excluded.kind,
			external_id = excluded.external_id, key = excluded.key,
			title = excluded.title, body_text = excluded.body_text,
			author = excluded.author, author_id = excluded.author_id,
			url = excluded.url, created_at = excluded.created_at,
			updated_at = excluded.updated_at, synced_at = excluded.synced_at
		RETURNING rowid`,
		it.ID, it.SourceID, it.Kind, nz(it.ExternalID), nz(it.Key), nz(it.Title),
		nz(it.BodyText), nz(it.Author), nz(it.AuthorID), nz(it.URL),
		nz(it.CreatedAt), nz(it.UpdatedAt), syncedAt,
	).Scan(&rowid)
	if err != nil {
		return false, err
	}

	pg := r.Page
	if pg.Status == "" {
		pg.Status = "current"
	}
	if pg.Version <= 0 {
		pg.Version = 1
	}
	if _, err := tx.Exec(`DELETE FROM pages_raw WHERE item_id = ?`, it.ID); err != nil {
		return false, err
	}
	bodyADF := ""
	if len(pg.BodyADF) > 0 {
		bodyADF = string(pg.BodyADF)
	}
	excerpt := pageExcerptFromADF(bodyADF)
	if _, err := tx.Exec(`
		INSERT INTO pages_raw (item_id, space_key, parent_id, version, status, labels, excerpt)
		VALUES (?,?,?,?,?,?,?)`,
		// parent_id/space_key/status/excerpt are NOT NULL — empty string, never nil.
		// labels is a JSON array string ("[]" when absent), matching issues.labels.
		it.ID, pg.SpaceKey, pg.ParentID, pg.Version, pg.Status, jsonArray(pg.Labels), excerpt,
	); err != nil {
		return false, err
	}
	// The document lives beside the row (schemaV57), as issue bodies do.
	if _, err := tx.Exec(`
		INSERT INTO page_bodies (item_id, body_adf) VALUES (?,?)
		ON CONFLICT(item_id) DO UPDATE SET body_adf = excluded.body_adf`,
		it.ID, bodyADF,
	); err != nil {
		return false, err
	}

	if _, err := tx.Exec(`DELETE FROM comments WHERE item_id = ?`, it.ID); err != nil {
		return false, err
	}
	bodies := make([]string, 0, len(r.Comments))
	for _, c := range r.Comments {
		if err := insertComment(tx, it.ID, c); err != nil {
			return false, err
		}
		if c.BodyText != "" {
			bodies = append(bodies, c.BodyText)
		}
	}

	// Page attachments ride the shared table (GDK-1541): replaced wholesale
	// like comments, written by the same insertAttachment the issue path uses.
	if _, err := tx.Exec(`DELETE FROM attachments WHERE item_id = ?`, it.ID); err != nil {
		return false, err
	}
	for _, a := range r.Attachments {
		if err := insertAttachment(tx, it.ID, a); err != nil {
			return false, err
		}
	}

	if err := writeFTS(tx, rowid, it.Title, it.BodyText, strings.Join(bodies, "\n"), jsonArray(pg.Labels)); err != nil {
		return false, err
	}

	// Text-derived issue refs from ADF URLs + plain body (not comments).
	issueRefs := filterSelfRef(ExtractIssueRefsFromPage(bodyADF, it.BodyText, knownProjects), it.Key)
	if err := replaceItemRefs(tx, it.ID, issueRefs); err != nil {
		return false, err
	}

	_, err = tx.Exec(`DELETE FROM deleted_items WHERE source_id = ? AND key = ?`, it.SourceID, it.Key)
	return true, err
}

// pageRecordUnchanged reports whether the stored page (item + projection +
// comments + attachments) already matches r. Compared fields — keep this list
// in lockstep with the write below, or a silent skip will leave the client
// stale:
//
//	items: title, body_text, author, author_id, url, created_at, updated_at,
//	       external_id, key
//	pages: space_key, parent_id, version, status, body_adf, labels
//	comments: id, external_id, author, author_id, body_adf, body_text,
//	          created_at, updated_at, parent_id (order-independent, keyed by
//	          id; NULL does not compare equal to '' — an unknown parent must
//	          stay a mismatch or the backfill fetch would skip forever)
//	attachments: id, external_id, filename, mime_type, size, author,
//	             author_id, created_at, url (order-independent, keyed by id)
//
// excerpt is derived from body_adf and is not compared. synced_at is the
// write stamp and is not compared.
func pageRecordUnchanged(tx *sql.Tx, r PageRecord) (bool, error) {
	it := r.Item
	pg := r.Page
	var (
		title, body, author, authorID, url, created, updated string
		extID, key                                           string
		space, parent, status, adf, labels                   string
		version                                              int
	)
	err := tx.QueryRow(`
		SELECT COALESCE(it.title,''), COALESCE(it.body_text,''),
		       COALESCE(it.author,''), COALESCE(it.author_id,''), COALESCE(it.url,''),
		       COALESCE(it.created_at,''), COALESCE(it.updated_at,''),
		       COALESCE(it.external_id,''), COALESCE(it.key,''),
		       COALESCE(p.space_key,''), COALESCE(p.parent_id,''), p.version,
		       COALESCE(p.status,''), COALESCE(p.body_adf,''), COALESCE(p.labels,'[]')
		FROM items it JOIN pages p ON p.item_id = it.id
		WHERE it.id = ?`, it.ID).Scan(
		&title, &body, &author, &authorID, &url, &created, &updated,
		&extID, &key, &space, &parent, &version, &status, &adf, &labels,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	bodyADF := ""
	if len(pg.BodyADF) > 0 {
		bodyADF = string(pg.BodyADF)
	}
	if title != it.Title || body != it.BodyText ||
		author != it.Author || authorID != it.AuthorID || url != it.URL ||
		created != it.CreatedAt || updated != it.UpdatedAt ||
		extID != it.ExternalID || key != it.Key ||
		space != pg.SpaceKey || parent != pg.ParentID || version != pg.Version ||
		status != pg.Status || adf != bodyADF || labels != jsonArray(pg.Labels) {
		return false, nil
	}

	rows, err := tx.Query(`
		SELECT id, COALESCE(external_id,''), COALESCE(author,''), COALESCE(author_id,''),
		       COALESCE(body_adf,''), COALESCE(body_text,''),
		       COALESCE(created_at,''), COALESCE(updated_at,''), parent_id
		FROM comments WHERE item_id = ?`, it.ID)
	if err != nil {
		return false, err
	}
	type snap struct {
		id, ext, author, authorID, adf, body, created, updated string
		parent                                                 string
		parentNull                                             bool // NULL parent_id — unknown, not top-level
	}
	var have []snap
	for rows.Next() {
		var s snap
		var p sql.NullString
		if err := rows.Scan(&s.id, &s.ext, &s.author, &s.authorID, &s.adf, &s.body, &s.created, &s.updated, &p); err != nil {
			rows.Close()
			return false, err
		}
		s.parent, s.parentNull = p.String, !p.Valid
		have = append(have, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()

	want := make([]snap, 0, len(r.Comments))
	for _, c := range r.Comments {
		adf := ""
		if len(c.BodyADF) > 0 {
			adf = string(c.BodyADF)
		}
		var parent string
		if c.ParentID != nil {
			parent = *c.ParentID
		}
		want = append(want, snap{
			id: c.ID, ext: c.ExternalID, author: c.Author, authorID: c.AuthorID,
			adf: adf, body: c.BodyText, created: c.CreatedAt, updated: c.UpdatedAt,
			parent: parent, parentNull: c.ParentID == nil,
		})
	}
	if len(have) != len(want) {
		return false, nil
	}
	sort.Slice(have, func(i, j int) bool { return have[i].id < have[j].id })
	sort.Slice(want, func(i, j int) bool { return want[i].id < want[j].id })
	for i := range have {
		if have[i] != want[i] {
			return false, nil
		}
	}

	// Attachments, the same order-independent keyed comparison (GDK-1541).
	// The write below replaces the rows wholesale, so a mismatch that is
	// skipped here would leave the page's media nodes pointing at stale ids.
	rows, err = tx.Query(`
		SELECT id, COALESCE(external_id,''), COALESCE(filename,''), COALESCE(mime_type,''),
		       COALESCE(size,0), COALESCE(author,''), COALESCE(author_id,''),
		       COALESCE(created_at,''), COALESCE(url,'')
		FROM attachments WHERE item_id = ?`, it.ID)
	if err != nil {
		return false, err
	}
	type attSnap struct {
		id, ext, filename, mime        string
		size                           int64
		author, authorID, created, url string
	}
	var haveAtt []attSnap
	for rows.Next() {
		var s attSnap
		if err := rows.Scan(&s.id, &s.ext, &s.filename, &s.mime, &s.size,
			&s.author, &s.authorID, &s.created, &s.url); err != nil {
			rows.Close()
			return false, err
		}
		haveAtt = append(haveAtt, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()

	wantAtt := make([]attSnap, 0, len(r.Attachments))
	for _, a := range r.Attachments {
		wantAtt = append(wantAtt, attSnap{
			id: a.ID, ext: a.ExternalID, filename: a.Filename, mime: a.MimeType,
			size: a.Size, author: a.Author, authorID: a.AuthorID,
			created: a.CreatedAt, url: a.URL,
		})
	}
	if len(haveAtt) != len(wantAtt) {
		return false, nil
	}
	sort.Slice(haveAtt, func(i, j int) bool { return haveAtt[i].id < haveAtt[j].id })
	sort.Slice(wantAtt, func(i, j int) bool { return wantAtt[i].id < wantAtt[j].id })
	for i := range haveAtt {
		if haveAtt[i] != wantAtt[i] {
			return false, nil
		}
	}
	return true, nil
}

// writeFTS rebuilds one row of the contentless index. Contentless FTS5 has no
// update path, so delete-then-insert is the whole story. labels is the row's
// stored JSON label array (issues_raw.labels / pages.labels) — FTSLabelsText
// owns the column's text form. cjk_bigram (GDK-259) covers the CJK runs of
// all four text columns: it is what mid-compound Korean matches.
// script_runs (GDK-1978) covers the Latin/digit runs unicode61 swallows into
// an adjacent CJK token: it is what a left-glued NMB-110 matches.
func writeFTS(tx *sql.Tx, rowid int64, title, body, comments, labelsJSON string) error {
	if _, err := tx.Exec(`DELETE FROM items_fts WHERE rowid = ?`, rowid); err != nil {
		return err
	}
	_, err := tx.Exec(FTSInsertSQL, FTSRow(rowid, title, labelsJSON, body, comments)...)
	return err
}

// DeleteItems removes items whose keys have left the source's scope and records
// a tombstone so `delta` can report the deletion to a client that missed it.
func (db *DB) DeleteItems(ctx context.Context, sourceID string, keys []string) (int, error) {
	return db.deleteItems(ctx, sourceID, keys, nil)
}

// DeletePagesIfUnchanged removes pages only while they still match the
// pre-listing mirror snapshot. A concurrent page refresh or create must win
// over a reconcile whose origin listing predates that write.
func (db *DB) DeletePagesIfUnchanged(ctx context.Context, sourceID string, stamps map[string]PageStamp) (int, error) {
	keys := make([]string, 0, len(stamps))
	for key := range stamps {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return db.deleteItems(ctx, sourceID, keys, stamps)
}

func (db *DB) deleteItems(ctx context.Context, sourceID string, keys []string, guards map[string]PageStamp) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	deleted := 0
	at := Now()
	err := db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		// Reset per attempt: write() retries SQLITE_BUSY, which re-runs this
		// callback from the start, and a counter captured out here would count
		// the abandoned attempt's rows too (GDK-305).
		deleted = 0
		for _, key := range keys {
			var id string
			var rowid int64
			var err error
			if guards == nil {
				err = tx.QueryRow(`SELECT id, rowid FROM items WHERE source_id = ? AND key = ?`, sourceID, key).Scan(&id, &rowid)
			} else {
				var got PageStamp
				err = tx.QueryRow(`SELECT it.id, it.rowid, COALESCE(p.version, 0), COALESCE(it.updated_at, ''), COALESCE(it.synced_at, ''),
					COALESCE(p.parent_id, ''), COALESCE(p.labels, '')
					FROM items it JOIN pages p ON p.item_id = it.id
					WHERE it.source_id = ? AND it.key = ?`, sourceID, key).
					Scan(&id, &rowid, &got.Version, &got.UpdatedAt, &got.SyncedAt, &got.ParentID, &got.Labels)
				if err == nil && got != guards[key] {
					continue
				}
			}
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`DELETE FROM items_fts WHERE rowid = ?`, rowid); err != nil {
				return nil, err
			}
			// issues, comments, attachments, changelog and links go with it via
			// ON DELETE CASCADE, which is why foreign_keys=ON is not optional.
			if _, err := tx.Exec(`DELETE FROM items WHERE id = ?`, id); err != nil {
				return nil, err
			}
			if err := tombstone(tx, sourceID, key, at); err != nil {
				return nil, err
			}
			deleted++
		}
		if deleted == 0 {
			return nil, nil
		}
		// ponytail: tombstones expire on a fixed 90-day window. A client offline
		// longer than that needs a full bootstrap anyway, which it gets from the
		// version mismatch.
		if _, err := tx.Exec(`DELETE FROM deleted_items WHERE deleted_at < datetime('now', '-90 days')`); err != nil {
			return nil, err
		}
		// Children still carry parent_key of a deleted epic; scoped
		// recompute walks those keys (json_each, not the missing row).
		moved, err := recomputeEpicKeys(tx, keys)
		if err != nil {
			return nil, err
		}
		// A deleted blocker leaves its target outside the mirror, which is
		// not blocking (flow.go) — the blocked issues' counts must drop.
		// Same widening as the epic recompute.
		unblocked, err := recomputeOpenBlockers(tx, sourceID, keys)
		if err != nil {
			return nil, err
		}
		return append(append(moved, unblocked...), sourceID), nil
	})
	if err != nil {
		return 0, err
	}
	// Same pass as tombstone expiry: drop visit/search rows older than the
	// raw window. A missing/unattached local.db must not fail the deletion.
	if deleted > 0 {
		if err := db.PruneLocalHistory(ctx); err != nil {
			log.Printf("store: prune local history: %v", err)
		}
	}
	return deleted, nil
}

// PurgeIssueIDsOutsideNamespace deletes one source's issue rows whose item id
// does not start with ns+":". Upgrade path for GDK-241: a built-in mirror
// written before ids were namespaced holds `jira:N` rows whose keys the next
// sync re-inserts as `standalone-jira:N` — same (source_id, key), new id —
// which UNIQUE(source_id, key) rejects. The rows re-mirror immediately under
// the new namespace, so no tombstones are written. Children go via
// ON DELETE CASCADE; items_fts is contentless and needs the explicit delete.
func (db *DB) PurgeIssueIDsOutsideNamespace(ctx context.Context, sourceID, ns string) (int, error) {
	return db.purgeIDsOutsideNamespace(ctx, sourceID, ns, "issue")
}

// PurgePageIDsOutsideNamespace is the wiki sibling of
// PurgeIssueIDsOutsideNamespace (GDK-344). A built-in page's key is its
// numeric external id, so a pre-namespace `confluence:N` row and the
// namespaced `standalone-confluence:N` insert share UNIQUE(source_id, key).
func (db *DB) PurgePageIDsOutsideNamespace(ctx context.Context, sourceID, ns string) (int, error) {
	return db.purgeIDsOutsideNamespace(ctx, sourceID, ns, "page")
}

func (db *DB) purgeIDsOutsideNamespace(ctx context.Context, sourceID, ns, kind string) (int, error) {
	purged := 0
	err := db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		purged = 0
		rows, err := tx.Query(`SELECT id, rowid FROM items WHERE source_id = ? AND kind = ? AND id NOT LIKE ? ESCAPE '\'`,
			sourceID, kind, likeEscape(ns+":")+"%")
		if err != nil {
			return nil, err
		}
		type row struct {
			id    string
			rowid int64
		}
		var stale []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.rowid); err != nil {
				rows.Close()
				return nil, err
			}
			stale = append(stale, r)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		for _, r := range stale {
			if _, err := tx.Exec(`DELETE FROM items_fts WHERE rowid = ?`, r.rowid); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`DELETE FROM items WHERE id = ?`, r.id); err != nil {
				return nil, err
			}
			purged++
		}
		if purged == 0 {
			return nil, nil
		}
		return []string{sourceID}, nil
	})
	return purged, err
}

// What conversion drops now lives in origin_scope.go: the statements are
// derived from a classification every table must appear in, because the literal
// list that used to be here is what let four later tables opt out of it
// silently (GDK-418).

// insertComment writes one comments row. visibility_type/value are NOT NULL
// and store the empty string (unrestricted); jsd_public is NULL when the
// origin omitted the marker; parent_id is NULL when the parent is unknown
// (c.ParentID nil) and otherwise written as-is — no nz(), so a top-level
// wiki comment keeps its empty-parent value distinct from a pre-v52 NULL
// (schemaV52).
func insertComment(tx *sql.Tx, itemID string, c Comment) error {
	_, err := tx.Exec(`
		INSERT INTO comments (id, item_id, external_id, author, author_id,
		                      body_adf, body_text, created_at, updated_at,
		                      visibility_type, visibility_value, jsd_public, parent_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.ID, itemID, nz(c.ExternalID), nz(c.Author), nz(c.AuthorID),
		jsonRaw(c.BodyADF), nz(c.BodyText), nz(c.CreatedAt), nz(c.UpdatedAt),
		c.VisibilityType, c.VisibilityValue, jsdPublicSQL(c.JsdPublic), c.ParentID,
	)
	return err
}

func jsdPublicSQL(v *bool) any {
	if v == nil {
		return nil
	}
	if *v {
		return 1
	}
	return 0
}

// insertAttachment writes one attachments row — the issue path's INSERT,
// lifted so the page path writes the same columns the same way (GDK-1541:
// one table, one owner for its write shape). Strings go through nz() and
// size stays a plain int64, matching the row the issue path has always
// written; a page attachment differs only in item_id.
func insertAttachment(tx *sql.Tx, itemID string, a Attachment) error {
	_, err := tx.Exec(`
		INSERT INTO attachments (id, item_id, external_id, filename, mime_type, size, author, author_id, created_at, url)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		a.ID, itemID, nz(a.ExternalID), nz(a.Filename), nz(a.MimeType), a.Size,
		nz(a.Author), nz(a.AuthorID), nz(a.CreatedAt), nz(a.URL),
	)
	return err
}

func jsdPublicFromSQL(n sql.NullInt64) *bool {
	if !n.Valid {
		return nil
	}
	b := n.Int64 != 0
	return &b
}

// likeEscape escapes LIKE metacharacters so a namespace prefix matches
// literally (ESCAPE '\').
func likeEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// bumpVersion advances the counter the read API turns into an ETag. It moves on
// every write that changed mirrored rows and on nothing else, so an unchanged
// sync leaves it alone. Called only from mutate (GDK-579).
func bumpVersion(tx *sql.Tx, sourceID string, schemaVersion int) error {
	_, err := tx.Exec(`
		INSERT INTO sync_state (source_id, version, schema_version) VALUES (?, 1, ?)
		ON CONFLICT(source_id) DO UPDATE SET version = sync_state.version + 1`,
		sourceID, schemaVersion)
	return err
}

// SyncState is the per-source sync bookkeeping.
type SyncState struct {
	SourceID  string `json:"source_id"`
	Watermark string `json:"watermark"`
	// SyncedAt is the last run that finished without an error — the only field
	// here that means "the mirror is fresh". A watermark stalls on its own
	// whenever the project is simply quiet.
	SyncedAt       *string `json:"synced_at"`
	Version        int64   `json:"version"`
	LastFullSyncAt *string `json:"last_full_sync_at"`
	LastError      *string `json:"last_error"`
	// SchemaVersion is the mirror's migration level (PRAGMA user_version).
	// Diagnostic surfaces (status --json, MCP gadak_status, doctor) all
	// publish this field. The sync_state.schema_version column can lag
	// when Open migrates after the last sync wrote the row (GDK-526), so
	// SyncState overwrites the scanned column with the live PRAGMA rather
	// than introducing a second JSON name for the same fact.
	SchemaVersion int `json:"schema_version"`
	// SchemaVersionRow is the stored column. json omitted so it cannot
	// collide with schema_version on the wire; doctor uses it to name a lag.
	SchemaVersionRow int `json:"-"`
	// FirstSyncAt is the first successful sync for this source (retention).
	FirstSyncAt *string `json:"first_sync_at,omitempty"`
	// SyncCount is the number of successful sync runs (retention).
	SyncCount int64 `json:"sync_count"`
	// LastNotifiedAt is the OS-notification watermark. Independent of
	// feed_reads: delivering a desktop alert must not mark the feed read.
	LastNotifiedAt *string `json:"last_notified_at,omitempty"`
	// Locale is the origin locale the jira source's display names were
	// fetched under (GDK-597). NULL (pre-v35 mirror) reads as "" = English.
	Locale string `json:"locale,omitempty"`
	// ScopeHash is the configured scope signature this source last mirrored
	// under (GDK-1400). Empty means unrecorded — a pre-v44 mirror, or a
	// source that has never run — and forces nothing.
	ScopeHash string `json:"scope_hash,omitempty"`
	// Reconcile is the last two-way reconcile's tally. Zero At means no
	// reconcile has run since the mirror reached v44.
	Reconcile ReconcileStats `json:"reconcile"`
}

// ReconcileStats is one two-way reconcile pass's tally: how many keys the
// origin holds in scope, how many of them the mirror was missing and this
// pass fetched, and how many mirror rows were gone upstream and deleted.
// UpstreamKeys is the number `gadak status` compares the mirror's own count
// against — the comparison that took a second machine to make in the field
// (GDK-1400).
type ReconcileStats struct {
	At             string `json:"at,omitempty"`
	UpstreamKeys   int    `json:"upstream_keys"`
	MissingFetched int    `json:"missing_fetched"`
	// ChangedFetched counts rows both sides held but not at the same
	// `updated`, which the pass read again (GDK-2149).
	ChangedFetched int `json:"changed_fetched"`
	GoneDeleted    int `json:"gone_deleted"`
}

// Ran reports whether a reconcile pass has recorded a tally here.
func (r ReconcileStats) Ran() bool { return r.At != "" }

// SyncState reads the state for one source. A source that has never synced
// returns a zero state, not an error.
func (db *DB) SyncState(ctx context.Context, sourceID string) (SyncState, error) {
	s := SyncState{SourceID: sourceID, SchemaVersion: db.schemaVersion}
	var wm *string
	var loc *string
	var scope, reconciledAt *string
	err := db.sql.QueryRowContext(ctx, `
		SELECT st.watermark, st.version, st.last_full_sync_at, st.last_error,
		       st.schema_version, src.synced_at,
		       st.first_sync_at, st.sync_count, st.last_notified_at, st.locale,
		       st.scope_hash, st.reconcile_at,
		       st.reconcile_upstream_keys, st.reconcile_missing_fetched, st.reconcile_changed_fetched,
		       st.reconcile_gone_deleted
		FROM sync_state st LEFT JOIN sources src ON src.id = st.source_id
		WHERE st.source_id = ?`, sourceID).
		Scan(&wm, &s.Version, &s.LastFullSyncAt, &s.LastError, &s.SchemaVersionRow, &s.SyncedAt,
			&s.FirstSyncAt, &s.SyncCount, &s.LastNotifiedAt, &loc,
			&scope, &reconciledAt,
			&s.Reconcile.UpstreamKeys, &s.Reconcile.MissingFetched, &s.Reconcile.ChangedFetched,
			&s.Reconcile.GoneDeleted)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if wm != nil {
		s.Watermark = *wm
	}
	if loc != nil {
		s.Locale = *loc
	}
	if scope != nil {
		s.ScopeHash = *scope
	}
	if reconciledAt != nil {
		s.Reconcile.At = *reconciledAt
	}
	// The column is the schema at last sync/migration write; PRAGMA
	// user_version is the mirror. Publishing the column under
	// schema_version made status and doctor disagree (GDK-526).
	s.SchemaVersion = db.schemaVersion
	return s, nil
}

// syncStateHasIssueActivity is true when this source has actually run (or
// failed) as an issue origin. An empty jira row on a Linear-only mirror
// must not win status --json.
func syncStateHasIssueActivity(s SyncState) bool {
	if s.Watermark != "" || s.SyncCount > 0 {
		return true
	}
	if s.LastError != nil && *s.LastError != "" {
		return true
	}
	return s.SyncedAt != nil && *s.SyncedAt != ""
}

// IssueSyncState is the issue-origin freshness row status --json and
// gadak_status publish as top-level watermark / sync_count / last_error.
// Jira wins when it has activity so dual-source workspaces keep the
// historical shape; Linear wins when it is the only issue source that has
// run.
func (db *DB) IssueSyncState(ctx context.Context) (SyncState, error) {
	jira, err := db.SyncState(ctx, "jira")
	if err != nil {
		return jira, err
	}
	linear, err := db.SyncState(ctx, "linear")
	if err != nil {
		return jira, err
	}
	if !syncStateHasIssueActivity(jira) && syncStateHasIssueActivity(linear) {
		return linear, nil
	}
	return jira, nil
}

// IssueVersion is the version of the whole issue list: the counters of all
// issue sources added up. Each only grows, a replaced origin's included (see
// the sync_state rule in originScopedTables), so no sum comes back.
func (db *DB) IssueVersion(ctx context.Context) (int64, error) {
	var v int64
	err := db.sql.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(version), 0) FROM sync_state WHERE source_id <> ?`, wikiSourceID).Scan(&v)
	return v, err
}

// SyncResult is what a finished sync run reports.
type SyncResult struct {
	Watermark string // ignored when empty or not greater than the stored one
	FullSync  bool   // stamps last_full_sync_at
	Err       error  // recorded as last_error; nil clears it
	// Locale records the origin locale this pass fetched display names
	// under (GDK-597). Empty leaves the stored marker alone — an error
	// path or a source that does not localize must not clobber it.
	Locale string
	// Scope records the configured scope signature this pass mirrored under
	// (GDK-1400). Empty leaves the stored signature alone, so a source that
	// has no scope concept never clobbers another's.
	Scope string
}

// RecordSync stores the run's bookkeeping. It does not bump `version`: a run
// that changed no rows must leave the ETag alone. A successful run advances
// first_sync_at (once) and sync_count.
func (db *DB) RecordSync(ctx context.Context, sourceID string, r SyncResult) error {
	if sqliteBusy(r.Err) {
		// GDK-754: last_error is itself a write(). A holder that just
		// failed the caller will fail this too, stacking a second
		// busy_timeout cycle (~10s with two attempts at 5s). Skip; the
		// returned error already carries the holder hint from write() /
		// WithBusyHint. Production busy_timeout stays 5000ms.
		return nil
	}
	var errText, fullAt, firstAt any
	inc := 0
	if r.Err != nil {
		errText = r.Err.Error()
	} else {
		inc = 1
		firstAt = Now()
	}
	if r.FullSync {
		fullAt = Now()
	}
	return db.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`
			INSERT INTO sync_state (source_id, watermark, last_full_sync_at, last_error, schema_version,
			                       first_sync_at, sync_count, locale, scope_hash)
			VALUES (?,?,?,?,?,?,?,?,?)
			ON CONFLICT(source_id) DO UPDATE SET
				watermark = CASE
					WHEN excluded.watermark IS NOT NULL
					 AND excluded.watermark > COALESCE(sync_state.watermark, '')
					THEN excluded.watermark ELSE sync_state.watermark END,
				last_full_sync_at = COALESCE(excluded.last_full_sync_at, sync_state.last_full_sync_at),
				last_error = excluded.last_error,
				schema_version = excluded.schema_version,
				first_sync_at = CASE
					WHEN excluded.first_sync_at IS NOT NULL AND sync_state.first_sync_at IS NULL
					THEN excluded.first_sync_at ELSE sync_state.first_sync_at END,
				sync_count = sync_state.sync_count + excluded.sync_count,
				locale = COALESCE(excluded.locale, sync_state.locale),
				scope_hash = COALESCE(excluded.scope_hash, sync_state.scope_hash)`,
			sourceID, nz(r.Watermark), fullAt, errText, db.schemaVersion, firstAt, inc, nz(r.Locale), nz(r.Scope)); err != nil {
			return err
		}
		if r.Err != nil {
			return nil
		}
		_, err := tx.Exec(`UPDATE sources SET synced_at = ? WHERE id = ?`, Now(), sourceID)
		return err
	})
}

// CountIssuesInScope counts the issues one source mirrors under a project
// scope — the mirror's half of the divergence probe (GDK-1400), matched
// against the count the origin reports for the same scope. An empty projects
// list means the whole source, which is what an empty `projects` config means
// to the sync pass. Project keys compare case-insensitively: the config
// carries whatever the user typed and the origin's own casing is canonical.
//
// It is a COUNT, not a listing, because it runs on every incremental tick: a
// mirror with a hundred thousand issues must not load them all to answer
// "how many".
func (db *DB) CountIssuesInScope(ctx context.Context, sourceID string, projects []string) (int, error) {
	q := `SELECT COUNT(*) FROM issues_raw i JOIN items it ON it.id = i.item_id
	      WHERE it.source_id = ? AND it.kind = 'issue' AND it.key != ''`
	args := []any{sourceID}
	var ph []string
	for _, p := range projects {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		ph = append(ph, "?")
		args = append(args, strings.ToUpper(p))
	}
	if len(ph) > 0 {
		q += ` AND upper(COALESCE(i.project_key, '')) IN (` + strings.Join(ph, ",") + `)`
	}
	var n int
	err := db.sql.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// RecordReconcile stores one two-way reconcile pass's tally. It is a separate
// write from RecordSync because the reconcile runs after it: the watermark and
// last_error belong to the search pass, and the counts belong to the key scan
// that followed. Like RecordSync it never bumps `version` — a reconcile that
// changed no rows must leave the ETag alone, and the upserts and deletes it
// did make bumped it themselves.
func (db *DB) RecordReconcile(ctx context.Context, sourceID string, r ReconcileStats) error {
	at := r.At
	if at == "" {
		at = Now()
	}
	return db.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO sync_state (source_id, schema_version, version,
			                       reconcile_at, reconcile_upstream_keys,
			                       reconcile_missing_fetched, reconcile_changed_fetched, reconcile_gone_deleted)
			VALUES (?,?,0,?,?,?,?,?)
			ON CONFLICT(source_id) DO UPDATE SET
				reconcile_at = excluded.reconcile_at,
				reconcile_upstream_keys = excluded.reconcile_upstream_keys,
				reconcile_missing_fetched = excluded.reconcile_missing_fetched,
				reconcile_changed_fetched = excluded.reconcile_changed_fetched,
				reconcile_gone_deleted = excluded.reconcile_gone_deleted`,
			sourceID, db.schemaVersion, at, r.UpstreamKeys, r.MissingFetched, r.ChangedFetched, r.GoneDeleted)
		return err
	})
}

// FillResume is the stored point of an unfinished first fill, "" when there
// is none. internal/sync owns the document's shape.
func (db *DB) FillResume(ctx context.Context, sourceID string) (string, error) {
	var doc sql.NullString
	err := db.sql.QueryRowContext(ctx, `SELECT fill_resume FROM sync_state WHERE source_id = ?`, sourceID).Scan(&doc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return doc.String, err
}

// SetFillResume stores that point; "" clears it. Bookkeeping: `version` stays.
func (db *DB) SetFillResume(ctx context.Context, sourceID, doc string) error {
	return db.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO sync_state (source_id, schema_version, version, fill_resume)
			VALUES (?, ?, 0, ?)
			ON CONFLICT(source_id) DO UPDATE SET fill_resume = excluded.fill_resume`,
			sourceID, db.schemaVersion, nz(doc))
		return err
	})
}

// RefetchKeys lists the issues of a source stored without all their parts,
// for the next reconcile to read again, each with how often that failed.
// internal/sync owns the rule.
func (db *DB) RefetchKeys(ctx context.Context, sourceID string) (map[string]int, error) {
	var doc sql.NullString
	err := db.sql.QueryRowContext(ctx, `SELECT refetch_keys FROM sync_state WHERE source_id = ?`, sourceID).Scan(&doc)
	if errors.Is(err, sql.ErrNoRows) || err == nil && doc.String == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var keys map[string]int
	return keys, json.Unmarshal([]byte(doc.String), &keys)
}

// SetRefetchKeys replaces that list. Bookkeeping: `version` stays.
func (db *DB) SetRefetchKeys(ctx context.Context, sourceID string, keys map[string]int) error {
	var doc any
	if len(keys) > 0 {
		raw, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		doc = string(raw)
	}
	return db.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO sync_state (source_id, schema_version, version, refetch_keys)
			VALUES (?, ?, 0, ?)
			ON CONFLICT(source_id) DO UPDATE SET refetch_keys = excluded.refetch_keys`,
			sourceID, db.schemaVersion, doc)
		return err
	})
}

// SetLastNotifiedAt advances the OS-notification watermark. Never touches feed_reads.
func (db *DB) SetLastNotifiedAt(ctx context.Context, sourceID, at string) error {
	if at == "" {
		at = Now()
	}
	return db.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO sync_state (source_id, last_notified_at, schema_version, version)
			VALUES (?, ?, ?, 0)
			ON CONFLICT(source_id) DO UPDATE SET last_notified_at = excluded.last_notified_at`,
			sourceID, at, db.schemaVersion)
		return err
	})
}

// SavedView is a user's stored filter set. Personal state is the only thing in
// this database a user would miss, so it is also the only thing `gadak export`
// has to dump (Constitution Article 1). Since GDK-105 it lives in local.db,
// which survives `rm gadak.db`.
type SavedView struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Config    json.RawMessage `json:"config"`
	CreatedAt string          `json:"created_at"`
	UpdatedAt string          `json:"updated_at"`
}

func (db *DB) SavedViews(ctx context.Context) ([]SavedView, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT id, name, config, created_at, updated_at FROM local.saved_views ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SavedView{}
	for rows.Next() {
		var v SavedView
		var cfg string
		var created, updated *string
		if err := rows.Scan(&v.ID, &v.Name, &cfg, &created, &updated); err != nil {
			return nil, err
		}
		v.Config = json.RawMessage(cfg)
		if created != nil {
			v.CreatedAt = *created
		}
		if updated != nil {
			v.UpdatedAt = *updated
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// PutSavedView inserts or replaces a view. The caller owns id generation.
func (db *DB) PutSavedView(ctx context.Context, v SavedView) error {
	if v.ID == "" || v.Name == "" {
		return errors.New("saved view needs an id and a name")
	}
	if len(v.Config) == 0 {
		v.Config = json.RawMessage("{}")
	}
	now := Now()
	if v.CreatedAt == "" {
		v.CreatedAt = now
	}
	return db.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO local.saved_views (id, name, config, created_at, updated_at) VALUES (?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name, config = excluded.config, updated_at = excluded.updated_at`,
			v.ID, v.Name, string(v.Config), v.CreatedAt, now)
		return err
	})
}

func (db *DB) DeleteSavedView(ctx context.Context, id string) error {
	return db.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM local.saved_views WHERE id = ?`, id)
		return err
	})
}

// freshViewID backs AbsorbViews' id-collision guard. Same shape as the server
// package's newID (16 hex chars) — personal ids carry a "p-" prefix, so a
// collision only happens when the same browser row is re-absorbed under a new
// name; the row then keeps its identity elsewhere, this one starts fresh.
func freshViewID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return Now() // unique enough for a local single-user store
	}
	return hex.EncodeToString(b)
}

// AbsorbViews merges browser-local (localStorage) views into local.saved_views
// — the GDK-437 promotion day must not look like data loss. Same rules as
// AbsorbRecents: the server is already the owner, so an incoming view whose
// name exists there is dropped (server row wins), the rest are inserted.
// Reads order by name, so "server rows in front" reduces to that conflict
// rule. Kept ids stay stable — the client hides its absorbed rows by id — and
// an id that already exists gets a fresh one so an insert can never overwrite
// a server row (PutSavedView's upsert is deliberately not used here).
func (db *DB) AbsorbViews(ctx context.Context, incoming []SavedView) error {
	if len(incoming) == 0 {
		return nil
	}
	return db.write(ctx, func(tx *sql.Tx) error {
		for _, v := range incoming {
			v.Name = strings.TrimSpace(v.Name)
			if v.ID == "" || v.Name == "" {
				continue
			}
			var one int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM local.saved_views WHERE name = ? LIMIT 1`, v.Name).Scan(&one)
			if err == nil {
				continue // a server row already owns this name
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			id := v.ID
			err = tx.QueryRowContext(ctx, `SELECT 1 FROM local.saved_views WHERE id = ? LIMIT 1`, id).Scan(&one)
			if err == nil {
				id = freshViewID()
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			cfg := v.Config
			if len(cfg) == 0 {
				cfg = json.RawMessage("{}")
			}
			created := v.CreatedAt
			if created == "" {
				created = Now()
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO local.saved_views (id, name, config, created_at, updated_at) VALUES (?,?,?,?,?)`,
				id, v.Name, string(cfg), created, Now()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *DB) Watches(ctx context.Context) ([]string, error)   { return db.keys(ctx, "watches") }
func (db *DB) Favorites(ctx context.Context) ([]string, error) { return db.keys(ctx, "favorites") }

// SetWatch adds or removes a watched issue key.
func (db *DB) SetWatch(ctx context.Context, key string, on bool) error {
	return db.setKey(ctx, "watches", key, on)
}

// SetFavorite adds or removes a favorite issue key.
func (db *DB) SetFavorite(ctx context.Context, key string, on bool) error {
	return db.setKey(ctx, "favorites", key, on)
}

// keys/setKey address local.<table>: watches and favorites are personal state
// and live in local.db (GDK-105). The mirror-side tables of the same name are
// frozen leftovers of the schemaV26 copy — keep new readers on local.*.
func (db *DB) keys(ctx context.Context, table string) ([]string, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT key FROM local.`+table+` ORDER BY created_at, key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (db *DB) setKey(ctx context.Context, table, key string, on bool) error {
	return db.write(ctx, func(tx *sql.Tx) error {
		if !on {
			_, err := tx.Exec(`DELETE FROM local.`+table+` WHERE key = ?`, key)
			return err
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO local.`+table+` (key, created_at) VALUES (?, ?)`, key, Now())
		return err
	})
}

// FreshenSyncClock stamps every sync timestamp as now. It exists for throwaway
// fixtures — `gadak demo` and the demo recordings — where the snapshot's real age
// would surface as a stale-sync warning about data that is deliberately frozen.
// Never call this on a mirror that syncs for real: it would hide a stalled sync.
func (db *DB) FreshenSyncClock(ctx context.Context) error {
	now := Now()
	_, err := db.sql.ExecContext(ctx, `
		UPDATE sync_state SET watermark = ?, last_full_sync_at = ?, last_error = NULL;
		UPDATE sources    SET synced_at = ?;
		UPDATE items      SET synced_at = ?;`, now, now, now, now)
	return err
}

// devKind defaults an empty dev-link kind to pullrequest — the only kind v29 stores.
func devKind(k string) string {
	if k == "" {
		return "pullrequest"
	}
	return k
}

// ReplaceDevLinks swaps one issue's dev_links rows for a successful origin
// answer — the mirror-refresh half of a dev-link write-through (GDK-497).
// Never a source of truth: the same rows are rebuilt by any later sync.
// update is a complete pull-request answer (empty Links drains the PR rows
// — GDK-580); deployment/build rows are not part of a dev-status answer
// and survive, written only by `gadak dev deploy`/`dev build` (GDK-592).
func (db *DB) ReplaceDevLinks(ctx context.Context, key string, update DevLinksUpdate) error {
	return db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		var itemID, sourceID string
		if err := tx.QueryRow(`
			SELECT i.item_id, it.source_id
			FROM issues i JOIN items it ON it.id = i.item_id
			WHERE i.key = ?`, key).Scan(&itemID, &sourceID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM dev_links WHERE item_id = ? AND kind = 'pullrequest'`, itemID); err != nil {
			return nil, err
		}
		if err := insertDevLinks(tx, itemID, update.Links); err != nil {
			return nil, err
		}
		return []string{sourceID}, nil
	})
}

// ReplaceRemoteLinks swaps one issue's remote_links rows for a successful
// origin answer — the mirror-refresh half of a remote-link write-through
// (GDK-1032). Same never-a-source-of-truth contract as ReplaceDevLinks.
func (db *DB) ReplaceRemoteLinks(ctx context.Context, key string, update RemoteLinksUpdate) error {
	return db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		var itemID, sourceID string
		if err := tx.QueryRow(`
			SELECT i.item_id, it.source_id
			FROM issues_raw i JOIN items it ON it.id = i.item_id
			WHERE i.key = ?`, key).Scan(&itemID, &sourceID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM remote_links WHERE item_id = ?`, itemID); err != nil {
			return nil, err
		}
		if err := insertRemoteLinks(tx, itemID, update.Links); err != nil {
			return nil, err
		}
		return []string{sourceID}, nil
	})
}

func insertRemoteLinks(tx *sql.Tx, itemID string, links []RemoteLink) error {
	for _, rl := range links {
		if _, err := tx.Exec(`
			INSERT INTO remote_links (item_id, id, global_id, relationship, url, title, summary)
			VALUES (?,?,?,?,?,?,?)
			ON CONFLICT(item_id, id) DO UPDATE SET
			  global_id=excluded.global_id, relationship=excluded.relationship,
			  url=excluded.url, title=excluded.title, summary=excluded.summary`,
			itemID, rl.ID, rl.GlobalID, rl.Relationship, rl.URL, rl.Title, rl.Summary,
		); err != nil {
			return err
		}
	}
	return nil
}

func insertDevLinks(tx *sql.Tx, itemID string, links []DevLink) error {
	for _, dl := range links {
		if _, err := tx.Exec(`
			INSERT INTO dev_links (item_id, kind, external_id, url, title, status,
			                       author, actor, actor_name, branch, environment, updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(item_id, url) DO UPDATE SET
			  kind=excluded.kind, external_id=excluded.external_id,
			  title=excluded.title, status=excluded.status,
			  author=excluded.author, actor=excluded.actor,
			  actor_name=excluded.actor_name, branch=excluded.branch,
			  environment=excluded.environment, updated_at=excluded.updated_at`,
			itemID, devKind(dl.Kind), dl.ExternalID, dl.URL, dl.Title, dl.Status,
			dl.Author, dl.Actor, dl.ActorName, dl.Branch, dl.Environment, dl.UpdatedAt,
		); err != nil {
			return err
		}
	}
	return nil
}

func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

// ReplaceAgile writes the board and sprint listing for a source, wholesale:
// what the origin no longer lists is gone from the mirror. Both are cheap
// full listings, so there is no incremental path to drift from (GDK-1654).
//
// It also re-derives every issue row's sprint_state and sprint_name from the
// sprint rows it just wrote (GDK-1661): the denormalized columns are projected
// from the issue payload, and closing or renaming a sprint moves no `updated`
// on the issues in it, so the issue pass can never refresh them — the sprint
// listing is the only observation path the change has. An issue whose
// sprint_id has no sprints row (a board list the credential cannot read) is
// untouched — the projected value stays as the answer.
//
// This runs on every tick, so it moves the version only when the listing or
// an issue row really changed.
//
// kept are the mirror's own rows for sprints the pass could not read. They go
// back unchanged and after the derive: they are older than the issues the same
// pass may just have fetched, and must not overwrite what those say.
func (db *DB) ReplaceAgile(ctx context.Context, sourceID string, boards []BoardRow, sprints []SprintRow, kept ...SprintRow) error {
	if sourceID == "" {
		return nil
	}
	return db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		before, err := agileListing(tx, sourceID)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM sprints WHERE source_id = ?`, sourceID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM boards WHERE source_id = ?`, sourceID); err != nil {
			return nil, err
		}
		for _, b := range boards {
			if _, err := tx.Exec(`INSERT INTO boards (source_id, id, name, type, project_key) VALUES (?,?,?,?,?)`,
				sourceID, b.ID, b.Name, b.Type, b.ProjectKey); err != nil {
				return nil, fmt.Errorf("board %d: %w", b.ID, err)
			}
		}
		insert := func(s SprintRow) error {
			var board any
			if s.BoardID != 0 {
				board = s.BoardID
			}
			if _, err := tx.Exec(`
				INSERT INTO sprints (source_id, id, board_id, name, goal, state, start_at, end_at, complete_at, activated_at, external_id)
				VALUES (?,?,?,?,?,?,?,?,?,?,?)
				ON CONFLICT(source_id, id) DO NOTHING`,
				sourceID, s.ID, board, s.Name, s.Goal, s.State,
				nullIfEmpty(s.StartAt), nullIfEmpty(s.EndAt), nullIfEmpty(s.CompleteAt), nullIfEmpty(s.ActivatedAt),
				s.ExternalID,
			); err != nil {
				return fmt.Errorf("sprint %d: %w", s.ID, err)
			}
			return nil
		}
		for _, s := range sprints {
			if err := insert(s); err != nil {
				return nil, err
			}
		}
		// The same transaction, so a reader never sees the new sprint rows
		// with the old issue columns. items carries the source: issues_raw
		// predates the multi-source split and never got a source_id column,
		// so matching the source through it is what keeps this source's
		// sprint ids from touching another source's issue rows that happen
		// to hold the same sprint_id. sprint_id IS NOT NULL lets the partial
		// issues_sprint index (v30) enumerate candidates instead of walking
		// the whole table — this runs on every tick.
		moved, err := updateDerived(tx, `
			UPDATE issues_raw SET sprint_state = s.state,
				sprint_name = COALESCE(NULLIF(s.name, ''), issues_raw.sprint_name)
			FROM sprints s
			WHERE issues_raw.sprint_id IS NOT NULL
			  AND s.source_id = ?1 AND s.id = issues_raw.sprint_id
			  AND issues_raw.item_id IN (SELECT id FROM items WHERE source_id = ?1)
			  AND (issues_raw.sprint_state IS NOT s.state
			       OR issues_raw.sprint_name IS NOT COALESCE(NULLIF(s.name, ''), issues_raw.sprint_name))
			RETURNING item_id`, sourceID)
		if err != nil {
			return nil, fmt.Errorf("sprint derive: %w", err)
		}
		for _, s := range kept {
			if err := insert(s); err != nil {
				return nil, err
			}
		}
		after, err := agileListing(tx, sourceID)
		if err != nil {
			return nil, err
		}
		if after != before {
			moved = append(moved, sourceID)
		}
		return moved, nil
	})
}

// agileListing is a source's stored boards and sprints as one comparable value.
func agileListing(tx *sql.Tx, sourceID string) (string, error) {
	var out string
	err := tx.QueryRow(`
		SELECT (SELECT json_group_array(json_array(id, name, type, project_key) ORDER BY id)
		        FROM boards WHERE source_id = ?1)
		    || (SELECT json_group_array(json_array(id, board_id, name, goal, state, start_at, end_at,
		                                           complete_at, activated_at, external_id) ORDER BY id)
		        FROM sprints WHERE source_id = ?1)`, sourceID).Scan(&out)
	return out, err
}

// MarkEpicParents raises to hierarchy_level 1 every issue that is the parent
// of a standard (non-subtask) issue. It exists for Jira Server, which does
// not publish hierarchyLevel on issue types, so an epic arrives at level 0
// and the epic_key walk finds nothing (GDK-1658). Deriving it from who has
// a standard child needs no extra request and no display name — and an epic
// with no children is exactly the case where epic_key answers nothing
// anyway. This is the whole-table pass; a batch does its own part under
// Batch.EpicsFromChildren (markEpicParents, derived.go).
func (db *DB) MarkEpicParents(ctx context.Context, sourceID string) error {
	if sourceID == "" {
		return nil
	}
	return db.mutate(ctx, func(tx *sql.Tx) ([]string, error) {
		_, sources, err := markEpicParents(tx, sourceID, nil)
		return sources, err
	})
}

// nullIfEmpty stores "" as SQL NULL, so an absent date reads as absent
// rather than as an empty string that date functions silently accept.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
