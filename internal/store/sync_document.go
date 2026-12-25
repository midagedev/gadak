package store

import "context"

// SyncSources is the sync state of each source, as `gadak status --json` and
// gadak_status print it under sources. The wiki's own row is there because
// the issue source's last_error says nothing about a wiki pass that failed.
func (db *DB) SyncSources(ctx context.Context) (map[string]any, error) {
	out := map[string]any{}
	for _, id := range []string{"jira", "linear", "confluence"} {
		ss, err := db.SyncState(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = ss.Document()
	}
	return out, nil
}

func (ss SyncState) Document() map[string]any {
	m := map[string]any{
		"watermark":  ss.Watermark,
		"version":    ss.Version,
		"sync_count": ss.SyncCount,
	}
	if ss.ScopeHash != "" {
		m["scope_hash"] = ss.ScopeHash
	}
	if ss.Reconcile.Ran() {
		m["reconcile"] = ss.Reconcile.Document()
	}
	if ss.SyncedAt != nil && *ss.SyncedAt != "" {
		m["synced_at"] = *ss.SyncedAt
	}
	if ss.LastFullSyncAt != nil && *ss.LastFullSyncAt != "" {
		m["last_full_sync_at"] = *ss.LastFullSyncAt
	}
	if ss.LastError != nil && *ss.LastError != "" {
		m["last_error"] = *ss.LastError
	}
	if ss.FirstSyncAt != nil && *ss.FirstSyncAt != "" {
		m["first_sync_at"] = *ss.FirstSyncAt
	}
	return m
}

// Document publishes the last two-way reconcile's tally (GDK-1400).
// upstream_keys is the origin's own count for the configured scope, so
// comparing it with `issues` answers "is this mirror level with its origin?"
// — the question that previously took a second machine paired to the same
// origin to answer.
func (r ReconcileStats) Document() map[string]any {
	return map[string]any{
		"at":              r.At,
		"upstream_keys":   r.UpstreamKeys,
		"missing_fetched": r.MissingFetched,
		"changed_fetched": r.ChangedFetched,
		"gone_deleted":    r.GoneDeleted,
	}
}
