package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
)

// updateDerived runs one UPDATE of columns gadak derives itself and stamps
// items.synced_at on the rows it moved. No origin stamp moves with such a
// column, so that stamp is the only thing a delta reader (IssueLitesSince)
// can see it by, and the returned source ids are what mutate bumps the ETag
// for. The query must therefore touch only rows whose value really differs —
// these run on every idle tick — and end in `RETURNING item_id`.
func updateDerived(tx *sql.Tx, query string, args ...any) ([]string, error) {
	ids, err := txStrings(tx, query, args...)
	if err != nil {
		return nil, err
	}
	return stampSynced(tx, ids)
}

// stampSynced marks items as rewritten now and returns their sources.
func stampSynced(tx *sql.Tx, itemIDs []string) ([]string, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	payload, err := json.Marshal(itemIDs)
	if err != nil {
		return nil, err
	}
	touched, err := txStrings(tx, `
		UPDATE items SET synced_at = ?
		WHERE id IN (SELECT value FROM json_each(?)) RETURNING source_id`, Now(), string(payload))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, s := range touched {
		seen[s] = true
	}
	return mapKeys(seen), nil
}

func txStrings(tx *sql.Tx, query string, args ...any) ([]string, error) {
	var out []string
	err := txEach(tx, query, func(rows *sql.Rows) error {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		out = append(out, s)
		return nil
	}, args...)
	return out, err
}

// recomputeParentChain is what a batch leaves to derive once its rows are in:
// the epic level (Jira Server only) and then epic_key, which reads it. It
// returns the sources whose rows moved.
func recomputeParentChain(tx *sql.Tx, sourceID string, keys []string, epicsFromChildren bool) ([]string, error) {
	var sources []string
	if epicsFromChildren && len(keys) > 0 {
		raised, marked, err := markEpicParents(tx, sourceID, keys)
		if err != nil {
			return nil, err
		}
		sources = append(sources, marked...)
		// A newly raised epic's other children are in no batch.
		keys = append(append([]string{}, keys...), raised...)
	}
	moved, err := recomputeEpicKeys(tx, keys)
	return append(sources, moved...), err
}

// markEpicParents raises to hierarchy_level 1 every issue of one source that
// is the parent of a standard (non-subtask) issue, and returns their keys and
// the source when any moved. keys, when non-empty, limits it to those issues
// and their parents. Levels the origin did state are never lowered.
func markEpicParents(tx *sql.Tx, sourceID string, keys []string) (raised, sources []string, err error) {
	scope, args := "", []any{sourceID}
	if len(keys) > 0 {
		payload, err := json.Marshal(keys)
		if err != nil {
			return nil, nil, err
		}
		scope = `
			  AND (key IN (SELECT value FROM json_each(?2))
			       OR key IN (SELECT b.parent_key FROM issues_raw b
			                  WHERE b.key IN (SELECT value FROM json_each(?2))))`
		args = append(args, string(payload))
	}
	ids, err := txStrings(tx, `
		UPDATE issues_raw SET hierarchy_level = 1
		WHERE hierarchy_level = 0`+scope+`
		  AND item_id IN (SELECT id FROM items WHERE source_id = ?1)
		  AND EXISTS (
			SELECT 1 FROM issues_raw c JOIN items ci ON ci.id = c.item_id
			WHERE c.parent_key = issues_raw.key AND c.hierarchy_level = 0 AND ci.source_id = ?1
		  )
		RETURNING item_id`, args...)
	if err != nil || len(ids) == 0 {
		return nil, nil, err
	}
	if sources, err = stampSynced(tx, ids); err != nil {
		return nil, nil, err
	}
	payload, err := json.Marshal(ids)
	if err != nil {
		return nil, nil, err
	}
	raised, err = txStrings(tx, `SELECT key FROM issues_raw WHERE item_id IN (SELECT value FROM json_each(?))`, string(payload))
	return raised, sources, err
}

// moveIssueKey follows an issue the origin renamed (moved to another project
// or team): the item keeps its id, so every row that names it by key is
// rewritten here. The old key gets a tombstone, because a client holds rows
// by key and would keep both. The caller recomputes the derived columns.
func moveIssueKey(tx *sql.Tx, sourceID, oldKey, newKey string) error {
	if oldKey == "" || oldKey == newKey {
		return nil
	}
	const mine = `item_id IN (SELECT id FROM items WHERE source_id = ?3 AND kind = 'issue')`
	linked, err := txStrings(tx, `
		UPDATE OR REPLACE links SET target_key = ?1 WHERE target_key = ?2 AND `+mine+`
		RETURNING item_id`, newKey, oldKey, sourceID)
	if err != nil {
		return fmt.Errorf("move links %s: %w", oldKey, err)
	}
	children, err := txStrings(tx, `
		UPDATE issues_raw SET parent_key = ?1 WHERE parent_key = ?2 AND `+mine+`
		RETURNING item_id`, newKey, oldKey, sourceID)
	if err != nil {
		return fmt.Errorf("move children %s: %w", oldKey, err)
	}
	if _, err := stampSynced(tx, append(linked, children...)); err != nil {
		return err
	}
	return tombstone(tx, sourceID, oldKey, Now())
}

func tombstone(tx *sql.Tx, sourceID, key, at string) error {
	_, err := tx.Exec(`
		INSERT INTO deleted_items (key, source_id, deleted_at) VALUES (?,?,?)
		ON CONFLICT(source_id, key) DO UPDATE SET deleted_at = excluded.deleted_at`,
		key, sourceID, at)
	return err
}

// refreshFixVersionNames rewrites fix_versions from the version catalog for
// one project: a rename moves no issue's `updated`. The ids are the identity;
// a row whose two lists do not pair up, or an id the catalog does not hold,
// keeps the name it came with.
func refreshFixVersionNames(tx *sql.Tx, projectKey string) ([]string, error) {
	const pairs = `
		FROM json_each(issues_raw.fix_version_ids) i
		JOIN json_each(issues_raw.fix_versions) n ON n.key = i.key
		LEFT JOIN versions v ON v.id = i.value AND v.project_key = issues_raw.project_key AND v.name != ''`
	return updateDerived(tx, `
		UPDATE issues_raw SET fix_versions = (
			SELECT json_group_array(COALESCE(v.name, n.value) ORDER BY i.key)`+pairs+`)
		WHERE project_key = ?
		  AND json_array_length(fix_version_ids) = json_array_length(fix_versions)
		  AND EXISTS (SELECT 1`+pairs+` WHERE v.name != n.value)
		RETURNING item_id`, projectKey)
}

// renameAffectsVersions follows a rename in affects_versions, which has names
// and no ids. A name that another version of the project has by now is left
// alone: whose it is cannot be told.
func renameAffectsVersions(tx *sql.Tx, projectKey string, renamed map[string]string) ([]string, error) {
	if len(renamed) == 0 {
		return nil, nil
	}
	names, err := json.Marshal(renamed)
	if err != nil {
		return nil, err
	}
	const pairs = `
		FROM json_each(issues_raw.affects_versions) n
		LEFT JOIN json_each(?1) r ON r.key = n.value
			AND NOT EXISTS (SELECT 1 FROM versions v WHERE v.project_key = ?2 AND v.name = n.value)`
	return updateDerived(tx, `
		UPDATE issues_raw SET affects_versions = (
			SELECT json_group_array(COALESCE(r.value, n.value) ORDER BY n.key)`+pairs+`)
		WHERE project_key = ?2 AND EXISTS (SELECT 1`+pairs+` WHERE r.value IS NOT NULL)
		RETURNING item_id`, string(names), projectKey)
}
