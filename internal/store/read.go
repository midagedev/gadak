package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/midagedev/gadak/internal/adf"
)

// IssueLite is the row shape the read API hydrates the client with. Field names
// are the ones web/src/lib/types.ts already parses (contracts/api.md,
// "IssueLite"): adding is safe, renaming is not.
type IssueLite struct {
	IssueKey       string  `json:"issue_key"`
	Summary        string  `json:"summary"`
	ProjectKey     string  `json:"project_key"`
	IssueType      string  `json:"issue_type"`
	IssueTypeID    string  `json:"issue_type_id"`
	Status         string  `json:"status"`
	StatusID       string  `json:"status_id"`
	StatusCategory string  `json:"status_category"`
	Priority       *string `json:"priority"`
	// PriorityID is the stable Jira priority id (issues.priority_id). Empty
	// on rows a sync has not rewritten since the column was added — clients
	// fall back to the display name for those, the same way they do for a
	// missing status_id / issue_type_id.
	PriorityID    string  `json:"priority_id"`
	PriorityRank  int     `json:"priority_rank"`
	Assignee      *string `json:"assignee"`
	AssigneeID    *string `json:"assignee_id"`
	AssigneeEmail *string `json:"assignee_email"`
	Reporter      *string `json:"reporter"`
	ReporterID    *string `json:"reporter_id"`
	ReporterEmail *string `json:"reporter_email"`
	// EpicKey is the nearest hierarchy_level==1 ancestor (derived). Nil when
	// none. Distinct from ParentKey, which is the direct parent only.
	EpicKey *string `json:"epic_key"`
	// ParentKey is the direct parent issue key (source field), not the epic.
	ParentKey *string `json:"parent_key"`
	// HierarchyLevel is issues.hierarchy_level as stored (epic 1, standard
	// 0, sub-task −1). Projected, not recomputed.
	HierarchyLevel int      `json:"hierarchy_level"`
	Labels         []string `json:"labels"`
	Components     []string `json:"components"`
	FixVersions    []string `json:"fix_versions"`
	Duedate        *string  `json:"duedate"`
	Resolution     *string  `json:"resolution"`
	// ResolutionID is the stable Jira resolution id (issues.resolution_id).
	// Empty on rows a sync has not rewritten since the column was added —
	// the same contract as priority_id. Unresolved issues also store ''.
	ResolutionID    string  `json:"resolution_id"`
	CreatedAt       *string `json:"created_at"`
	UpdatedAt       *string `json:"updated_at"`
	StatusChangedAt *string `json:"status_changed_at"`
	ResolvedAt      *string `json:"resolved_at"`
	ReopenCount     int     `json:"reopen_count"`
	ReopenedAt      *string `json:"reopened_at"`
	ReopenReason    *string `json:"reopen_reason"`
	ClonedFrom      *string `json:"cloned_from"`
	// SourceProject is ClonedFrom's project prefix, precomputed because the
	// list filter groups by it.
	SourceProject *string `json:"source_project"`
	CommentCount  int     `json:"comment_count"`
	// Custom holds the configured field aliases from issues.custom. The server
	// spreads them into the response as top-level keys, which is where the client
	// reads severity and friends.
	Custom map[string]any `json:"custom,omitempty"`
	// Source is items.source_id (jira / linear / …). Write pickers key on it
	// so a Linear row does not consume a Jira catalog or credential.
	Source string `json:"source,omitempty"`
	// SprintID/SprintName/SprintState are the projected sprint (GDK-518).
	// Nil when the origin had none, the site has no sprint field, or the
	// row predates the next sync after v30.
	SprintID    *int64  `json:"sprint_id"`
	SprintName  *string `json:"sprint_name"`
	SprintState *string `json:"sprint_state"`
	// SecurityLevelID/SecurityLevel are the origin issue security level
	// (v32). Nil when the issue is unrestricted, the origin sent no
	// security object, or the row predates the next sync after v32.
	// Id is the key (names localize); the name is display-only.
	SecurityLevelID *string `json:"security_level_id"`
	SecurityLevel   *string `json:"security_level"`
	// URL is items.url — the origin's own page for the row, exactly as the
	// sync stored it: Jira writes <site>/browse/KEY, Linear the url its API
	// minted (workspace slug and title slug included), the built-in tracker
	// a relative /browse/KEY. It is the deep-link source for every origin
	// (GDK-1149): a Linear workspace has no site to join a key onto, and
	// sources.base_url carries no workspace slug. Clients accept only an
	// absolute http(s) value here — the same rule as `gadak open`.
	URL string `json:"url,omitempty"`
	// Flow columns (v43, Derive-owned — DERIVE.md). StartedAt is the first
	// in-progress transition; CycleHours is resolved−started kept only while
	// the issue is done now; LastActivityAt is the newest of item stamp,
	// changelog and comments; OpenBlockers counts inward blocking links whose
	// target is in the mirror and not done. Nil/0 mean "not observed", never
	// "unknown" — clients can filter on them directly.
	StartedAt      *string  `json:"started_at"`
	LastActivityAt *string  `json:"last_activity_at"`
	CycleHours     *float64 `json:"cycle_hours"`
	OpenBlockers   int      `json:"open_blockers"`
	// CarryoverCount is issues_raw.carryover_count (v48, Derive-owned —
	// DERIVE.md): distinct sprints the issue has ever entered, minus one.
	// Nil, never 0, on an origin that supplies no changelog (Linear) — the
	// column was written that way on purpose, and flattening it to 0 here
	// would tell a reader "never carried" where the mirror means "cannot be
	// read" (GDK-1711).
	CarryoverCount *int `json:"carryover_count"`
	// BlockedHours / BlockedSince are the flagged columns (v51, Derive-owned
	// — DERIVE.md): closed flag intervals summed in hours, and the open
	// interval's start. BlockedHours is nil only on an origin that supplies
	// no changelog (the same nil-vs-0 rule as CarryoverCount); 0 means never
	// flagged. BlockedSince is nil when no flag is up — a stamp, not a live
	// duration, so "how long blocked" is the reader's now − blocked_since.
	BlockedHours *float64 `json:"blocked_hours"`
	BlockedSince *string  `json:"blocked_since"`
}

// MarshalJSON adds `key` as an alias of `issue_key` so JSON surfaces and
// SQL (`issues_full.key`) share a name (GDK-255). Derived at marshal time
// so a constructor cannot emit one without the other.
func (l IssueLite) MarshalJSON() ([]byte, error) {
	type wire IssueLite
	return MarshalWithIssueKeyAlias(l.IssueKey, wire(l))
}

// MarshalWithIssueKeyAlias encodes v then sets `"key"` equal to issueKey.
// Callers pass a named type alias of themselves so this is not recursive.
// Map-built JSON uses AliasIssueKey.
func MarshalWithIssueKeyAlias(issueKey string, v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	kb, err := json.Marshal(issueKey)
	if err != nil {
		return nil, err
	}
	obj["key"] = kb
	return json.Marshal(obj)
}

// AliasIssueKey copies m["issue_key"] onto m["key"] so map-built JSON
// cannot emit one name without the other (GDK-255).
func AliasIssueKey(m map[string]any) {
	if m == nil {
		return
	}
	if v, ok := m["issue_key"]; ok {
		m["key"] = v
	}
}

const issueLiteSelect = `
	SELECT i.key, COALESCE(it.title, ''), COALESCE(i.project_key, ''),
	       COALESCE(i.issue_type, ''), COALESCE(i.issue_type_id, ''),
	       COALESCE(i.status, ''), COALESCE(i.status_id, ''), COALESCE(i.status_category, ''),
	       i.priority, COALESCE(i.priority_id, ''), i.priority_rank,
	       i.assignee, i.assignee_id, i.assignee_email, i.reporter, i.reporter_id, i.reporter_email,
	       i.epic_key, i.parent_key, COALESCE(i.hierarchy_level, 0),
	       COALESCE(i.labels, '[]'), COALESCE(i.components, '[]'), COALESCE(i.fix_versions, '[]'),
	       i.duedate, i.resolution, COALESCE(i.resolution_id, ''), i.created_at, i.updated_at,
	       i.status_changed_at, i.resolved_at, i.reopen_count, i.reopened_at,
	       COALESCE(i.reopen_reason, ''), COALESCE(i.cloned_from, ''), i.comment_count,
	       COALESCE(i.custom, '{}'), COALESCE(it.source_id, ''),
	       i.sprint_id, i.sprint_name, i.sprint_state,
	       i.security_level_id, i.security_level, COALESCE(it.url, ''),
	       i.started_at, i.last_activity_at, i.cycle_hours, i.open_blockers,
	       i.carryover_count, i.blocked_hours, i.blocked_since
	FROM issues_raw i JOIN items it ON it.id = i.item_id`

// ErrKeyAmbiguous means one key exists under more than one source (a Jira
// project ENG and a Linear team key ENG both mint ENG-1). A write routed by
// that key could land on the wrong tracker while the UI shows the other row
// (GDK-400), so callers refuse instead of picking one.
var ErrKeyAmbiguous = errors.New("this key is mirrored from more than one source — scope one side out (projects / linear.teamIds) before writing to it")

// distinctSources answers the single-owner question every key-routed write
// asks: bind arg into query, then collapse the distinct source ids it
// returned — none means not mirrored (""), one names the owner, more is
// ErrKeyAmbiguous with arg in front of it. KeySource and ProjectSource
// shared this switch by hand, each copy able to drift from the GDK-400
// refusal the other enforced.
func (db *DB) distinctSources(ctx context.Context, query, arg string) (string, error) {
	rows, err := db.sql.QueryContext(ctx, query, arg)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	srcs, err := scanStrings(rows)
	if err != nil {
		return "", err
	}
	switch len(srcs) {
	case 0:
		return "", nil
	case 1:
		return srcs[0], nil
	default:
		return "", fmt.Errorf("%s: %w", arg, ErrKeyAmbiguous)
	}
}

// scanStrings collects a single-column string result into a non-nil slice.
// Non-nil is load-bearing on the JSON paths: DeletedKeysSince and
// KeysInSprint feed API responses where nil marshals as null and [] as an
// empty array — the delta contract is an empty array, never null.
func scanStrings(rows *sql.Rows) ([]string, error) {
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// KeySource returns the source_id owning key in the mirror, "" when the key
// is not mirrored, and ErrKeyAmbiguous when two sources both mint it —
// silently preferring one source sent writes to a tracker the screen was
// not showing (GDK-400).
func (db *DB) KeySource(ctx context.Context, key string) (string, error) {
	return db.distinctSources(ctx,
		`SELECT DISTINCT source_id FROM items WHERE key = ?`, key)
}

// ProjectSource is KeySource for a project key: the source_id owning
// issues.project_key in the mirror. Create has no issue key yet, so routing
// a Linear-team create uses this. Empty when the project is not
// mirrored; ErrKeyAmbiguous when Jira and Linear both mint it.
func (db *DB) ProjectSource(ctx context.Context, projectKey string) (string, error) {
	return db.distinctSources(ctx, `
		SELECT DISTINCT it.source_id
		FROM issues i JOIN items it ON it.id = i.item_id
		WHERE i.project_key = ?`, projectKey)
}

// ProjectIssueCounts returns the issue count per project key for one
// source's mirrored issues (GDK-973). Keys the source holds no issues under
// do not appear; callers read absence as zero. sourceID is the items.source_id
// slug ("jira"), so a Linear team key never counts toward a Jira scope
// verdict.
func (db *DB) ProjectIssueCounts(ctx context.Context, sourceID string) (map[string]int, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT i.project_key, COUNT(*)
		FROM issues_raw i JOIN items it ON it.id = i.item_id
		WHERE it.source_id = ? AND i.project_key IS NOT NULL AND i.project_key != ''
		GROUP BY i.project_key`, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[strings.TrimSpace(k)] = n
	}
	return out, rows.Err()
}

// IssueLites returns the whole mirror, which is what `bootstrap` sends.
func (db *DB) IssueLites(ctx context.Context) ([]IssueLite, error) {
	return db.issueLites(ctx, issueLiteSelect+` ORDER BY it.updated_at DESC`)
}

// IssueLitesSince returns rows written at or after the given cursor. Only a row
// whose content actually changed has a newer synced_at, so an idle poll returns
// none. The bound is inclusive on purpose: re-sending a row the client already
// has is a harmless upsert, while missing one leaves it stale forever.
func (db *DB) IssueLitesSince(ctx context.Context, since string) ([]IssueLite, error) {
	return db.issueLites(ctx, issueLiteSelect+` WHERE it.synced_at >= ? ORDER BY it.updated_at DESC`, since)
}

// IssueKeyCount is how many keys IssueLites returns.
func (db *DB) IssueKeyCount(ctx context.Context) (int, error) {
	var n int
	err := db.sql.QueryRowContext(ctx, `SELECT COUNT(DISTINCT key) FROM issues_raw`).Scan(&n)
	return n, err
}

// IssueLitesByKeys returns the IssueLite rows for keys, in the order asked.
// Missing and empty keys are skipped. Duplicate keys yield duplicate rows.
// The SQL IN-list is de-duplicated; callers that need FTS rank pass the
// ranked key list and get that order back.
func (db *DB) IssueLitesByKeys(ctx context.Context, keys []string) ([]IssueLite, error) {
	if len(keys) == 0 {
		return []IssueLite{}, nil
	}
	seen := make(map[string]struct{}, len(keys))
	uniq := make([]string, 0, len(keys))
	for _, k := range keys {
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		uniq = append(uniq, k)
	}
	if len(uniq) == 0 {
		return []IssueLite{}, nil
	}
	// Same IN-placeholder shape as PruneConfluenceSpaces (write.go).
	qs := strings.Repeat("?,", len(uniq)-1) + "?"
	args := make([]any, len(uniq))
	for i, k := range uniq {
		args[i] = k
	}
	rows, err := db.issueLites(ctx, issueLiteSelect+` WHERE i.key IN (`+qs+`)`, args...)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]IssueLite, len(rows))
	for _, l := range rows {
		byKey[l.IssueKey] = l
	}
	out := make([]IssueLite, 0, len(keys))
	for _, k := range keys {
		if l, ok := byKey[k]; ok {
			out = append(out, l)
		}
	}
	return out, nil
}

func (db *DB) issueLites(ctx context.Context, query string, args ...any) ([]IssueLite, error) {
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IssueLite{}
	for rows.Next() {
		var v IssueLite
		var labels, components, fixVersions, custom string
		var reopenReason, clonedFrom string
		if err := rows.Scan(&v.IssueKey, &v.Summary, &v.ProjectKey, &v.IssueType, &v.IssueTypeID,
			&v.Status, &v.StatusID, &v.StatusCategory, &v.Priority, &v.PriorityID, &v.PriorityRank,
			&v.Assignee, &v.AssigneeID, &v.AssigneeEmail, &v.Reporter, &v.ReporterID, &v.ReporterEmail,
			&v.EpicKey, &v.ParentKey, &v.HierarchyLevel,
			&labels, &components, &fixVersions,
			&v.Duedate, &v.Resolution, &v.ResolutionID, &v.CreatedAt, &v.UpdatedAt,
			&v.StatusChangedAt, &v.ResolvedAt, &v.ReopenCount, &v.ReopenedAt,
			&reopenReason, &clonedFrom, &v.CommentCount,
			&custom, &v.Source,
			&v.SprintID, &v.SprintName, &v.SprintState,
			&v.SecurityLevelID, &v.SecurityLevel, &v.URL,
			&v.StartedAt, &v.LastActivityAt, &v.CycleHours, &v.OpenBlockers,
			&v.CarryoverCount, &v.BlockedHours, &v.BlockedSince,
		); err != nil {
			return nil, err
		}
		if reopenReason != "" {
			v.ReopenReason = &reopenReason
		}
		if clonedFrom != "" {
			v.ClonedFrom = &clonedFrom
			if i := strings.IndexByte(clonedFrom, '-'); i > 0 {
				prefix := clonedFrom[:i]
				v.SourceProject = &prefix
			}
		}
		v.Labels = parseArray(&labels)
		v.Components = parseArray(&components)
		v.FixVersions = parseArray(&fixVersions)
		_ = json.Unmarshal([]byte(custom), &v.Custom)
		out = append(out, v)
	}
	return out, rows.Err()
}

// TombstoneScope says whose tombstones DeletedKeysSince lists. deleted_items
// holds issue keys and wiki page ids side by side (GDK-1890); a client of one
// must never be handed the other's.
type TombstoneScope int

const (
	// TombstoneIssues is every source except the wiki: Jira, Linear and the
	// built-in tracker. It is the exclusion, not a list, so a new issue
	// source id needs no edit here.
	TombstoneIssues TombstoneScope = iota
	// TombstoneWiki is the Confluence source only.
	TombstoneWiki
)

// wikiSourceID duplicates sync.ConfluenceSourceID (store cannot import sync);
// the sync Confluence delete tests read page tombstones through TombstoneWiki,
// so a drift between the two fails them.
const wikiSourceID = "confluence"

// DeletedKeysSince lists keys tombstoned after the cursor, within one scope.
// `delta` must report these: a missed deletion leaves a tombstone visible in
// the client forever. The issue delta asks for TombstoneIssues so a page id
// never reaches the issue client as a stray key.
func (db *DB) DeletedKeysSince(ctx context.Context, since string, scope TombstoneScope) ([]string, error) {
	// A key that came back is not deleted: the reader drops these after it
	// takes the new rows.
	cond := `source_id <> ? AND key NOT IN (SELECT key FROM issues_raw)`
	if scope == TombstoneWiki {
		cond = `source_id = ?`
	}
	rows, err := db.sql.QueryContext(ctx, `SELECT key FROM deleted_items WHERE deleted_at >= ? AND `+cond+` ORDER BY deleted_at`, since, wikiSourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanStrings(rows)
}

// DetailComment is one comment as the detail panel renders it.
type DetailComment struct {
	ID         string          `json:"id"`
	ExternalID string          `json:"external_id"`
	Author     string          `json:"author"`
	AuthorID   string          `json:"author_id"`
	BodyADF    json.RawMessage `json:"body_adf"`
	Body       string          `json:"body"`              // flattened; the client's fallback when ADF will not render
	BodyMD     string          `json:"body_md,omitempty"` // adf.Present Source (GDK-1394)
	CreatedAt  string          `json:"created_at"`
	UpdatedAt  string          `json:"updated_at"`
	// VisibilityType/VisibilityValue are empty when the origin sent no
	// restriction. JsdPublic is nil when the jsdPublic key was absent.
	VisibilityType  string `json:"visibility_type"`
	VisibilityValue string `json:"visibility_value"`
	JsdPublic       *bool  `json:"jsd_public"`
}

// DetailAttachment is metadata only; the handler turns ExternalID into the
// content proxy path. URL is the origin content URL when stored (Linear);
// empty for Jira.
type DetailAttachment struct {
	ID         string `json:"id"`
	ExternalID string `json:"external_id"`
	Filename   string `json:"filename"`
	MimeType   string `json:"mime_type"`
	Size       int64  `json:"size"`
	Author     string `json:"author,omitempty"`
	AuthorID   string `json:"author_id,omitempty"`
	CreatedAt  string `json:"created_at"`
	URL        string `json:"url,omitempty"`
}

// DetailChange is one history row. The ids come along because display values are
// localized: a caller that wants the `from_category` / `to_category` the detail
// contract allows has to resolve them from an id, never from a name.
type DetailChange struct {
	At        string `json:"at"`
	Author    string `json:"author"`
	AuthorID  string `json:"author_id,omitempty"`
	Field     string `json:"field"`
	FromValue string `json:"from_value"`
	FromID    string `json:"from_id"`
	ToValue   string `json:"to_value"`
	ToID      string `json:"to_id"`
}

// DetailLink is an edge plus whatever the mirror knows about the far side. A
// target outside the mirror keeps an empty summary and category.
type DetailLink struct {
	Key            string `json:"key"`
	Type           string `json:"type"`
	Direction      string `json:"direction"`
	Summary        string `json:"summary"`
	StatusCategory string `json:"status_category"`
}

// Detail is everything the on-demand detail view needs, assembled from the
// mirror with no call to the source.
type Detail struct {
	// JSON alias "key" is added by issueDoc / detailResponse / AliasIssueKey,
	// not by MarshalJSON on this type: an anonymous Marshaler embed would
	// replace the whole `gadak issue --json` object (GDK-255).
	IssueKey       string          `json:"issue_key"`
	DescriptionADF json.RawMessage `json:"description_adf"`
	// DescriptionText is items.body_text. Linear (and any source that does not
	// store ADF) lands markdown/plain here; surfaces fall back to it when
	// DescriptionADF is empty. Never stuff markdown into DescriptionADF.
	DescriptionText string `json:"description_text,omitempty"`
	// DescriptionMD is the markdown an editor opens with — adf.Present's
	// Source, the one owner the web and the CLI share (GDK-1394). Derived on
	// read, never stored: the mirror keeps the origin's shape.
	DescriptionMD string             `json:"description_md,omitempty"`
	Comments      []DetailComment    `json:"comments"`
	Attachments   []DetailAttachment `json:"attachments"`
	History       []DetailChange     `json:"history"`
	LinkedIssues  []DetailLink       `json:"linked_issues"`
	// RefPages are wiki pages this issue's body/comments mention (item_refs,
	// target_kind=page). Only pages present in the mirror; empty omitted.
	RefPages []PageLite `json:"ref_pages,omitempty"`
	// BacklinkPages are wiki pages that mention this issue key. Empty omitted.
	BacklinkPages []PageLite `json:"backlink_pages,omitempty"`
	// Custom is the issue's full alias→value map. List rows strip body-role
	// values (they can be document-sized); detail is where they surface.
	Custom map[string]any `json:"-"`
	// Created is items.created_at — the origin stamp Durations measures the
	// wait span from. Internal like Custom: the wire already carries the
	// lites' created_at, and the detail response exposes only the derived
	// spans (wait_ms / progress_ms), not this raw input.
	Created string `json:"-"`
	// DevLinks are the development-panel links (GDK-497), newest first.
	DevLinks []DevLink `json:"dev_links"`
	// Refs are cross-workspace / external pointers (GDK-1032). Hydration —
	// the target's live state out of that workspace's own mirror — is the
	// server's job, not this loader's: it opens a second mirror file.
	Refs []RemoteLink `json:"refs,omitempty"`
}

// Detail assembles one issue. An unknown key returns ErrNotFound so the
// handler can answer 404 without importing database/sql. Bodies present as
// the markdown dialect — the pre-GDK-1637 shape; callers that hold the
// workspace config say which dialect with DetailWithDialect.
func (db *DB) Detail(ctx context.Context, key string) (*Detail, error) {
	return db.DetailWithDialect(ctx, key, adf.DialectMarkdown)
}

// DetailWithDialect is Detail with the body dialect chosen by the caller —
// the one holding the workspace config (GDK-1637): DialectWiki on a Jira
// Server origin, whose bodies are wiki markup carried verbatim. The mirror
// layer never derives the dialect itself; internal/store does not import
// internal/config.
func (db *DB) DetailWithDialect(ctx context.Context, key string, dialect adf.Dialect) (*Detail, error) {
	var itemID string
	var descADF *string
	var customJSON string
	var bodyText string
	var createdAt string
	if err := db.sql.QueryRowContext(ctx, `
		SELECT i.item_id, i.description_adf, COALESCE(i.custom, '{}'), COALESCE(it.body_text, ''),
		       COALESCE(it.created_at, '')
		FROM issues i JOIN items it ON it.id = i.item_id
		WHERE i.key = ?`, key).
		Scan(&itemID, &descADF, &customJSON, &bodyText, &createdAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	d := &Detail{
		IssueKey:        key,
		DescriptionADF:  rawOrNull(descADF),
		DescriptionText: bodyText,
		Comments:        []DetailComment{},
		History:         []DetailChange{},
		LinkedIssues:    []DetailLink{},
		// Created feeds Durations (GDK-590/591); json:"-" keeps it out of
		// the wire shape, which the lites' created_at already covers.
		Created: createdAt,
	}
	_ = json.Unmarshal([]byte(customJSON), &d.Custom)
	d.DescriptionMD = adf.Present(d.DescriptionADF, d.DescriptionText, dialect).Source

	if err := each(ctx, db.sql, `
		SELECT id, COALESCE(external_id,''), COALESCE(author,''), COALESCE(author_id,''),
		       body_adf, COALESCE(body_text,''), COALESCE(created_at,''), COALESCE(updated_at,''),
		       COALESCE(visibility_type,''), COALESCE(visibility_value,''), jsd_public
		FROM comments WHERE item_id = ? ORDER BY created_at, id`,
		func(rows *sql.Rows) error {
			var c DetailComment
			var body *string
			var jsd sql.NullInt64
			if err := rows.Scan(&c.ID, &c.ExternalID, &c.Author, &c.AuthorID, &body, &c.Body, &c.CreatedAt, &c.UpdatedAt,
				&c.VisibilityType, &c.VisibilityValue, &jsd); err != nil {
				return err
			}
			c.BodyADF = rawOrNull(body)
			c.BodyMD = adf.Present(c.BodyADF, c.Body, dialect).Source
			c.JsdPublic = jsdPublicFromSQL(jsd)
			d.Comments = append(d.Comments, c)
			return nil
		}, itemID); err != nil {
		return nil, err
	}

	if err := each(ctx, db.sql, `
		SELECT COALESCE(kind,''), COALESCE(external_id,''), url, COALESCE(title,''),
		       COALESCE(status,''), COALESCE(author,''), COALESCE(actor,''),
		       COALESCE(actor_name,''), COALESCE(branch,''), COALESCE(environment,''),
		       COALESCE(updated_at,'')
		FROM dev_links WHERE item_id = ? ORDER BY updated_at DESC, url`,
		func(rows *sql.Rows) error {
			var l DevLink
			if err := rows.Scan(&l.Kind, &l.ExternalID, &l.URL, &l.Title, &l.Status,
				&l.Author, &l.Actor, &l.ActorName, &l.Branch, &l.Environment, &l.UpdatedAt); err != nil {
				return err
			}
			d.DevLinks = append(d.DevLinks, l)
			return nil
		}, itemID); err != nil {
		return nil, err
	}

	if err := each(ctx, db.sql, `
		SELECT id, COALESCE(global_id,''), COALESCE(relationship,''), url,
		       COALESCE(title,''), COALESCE(summary,'')
		FROM remote_links WHERE item_id = ? ORDER BY id`,
		func(rows *sql.Rows) error {
			var rl RemoteLink
			if err := rows.Scan(&rl.ID, &rl.GlobalID, &rl.Relationship, &rl.URL, &rl.Title, &rl.Summary); err != nil {
				return err
			}
			d.Refs = append(d.Refs, rl)
			return nil
		}, itemID); err != nil {
		return nil, err
	}

	attachments, err := db.attachmentsOf(ctx, itemID)
	if err != nil {
		return nil, err
	}
	d.Attachments = attachments

	if err := each(ctx, db.sql, `
		SELECT COALESCE(at,''), COALESCE(author,''), COALESCE(author_id,''), COALESCE(field,''),
		       COALESCE(from_value,''), COALESCE(from_id,''),
		       COALESCE(to_value,''), COALESCE(to_id,'')
		FROM changelog WHERE item_id = ? ORDER BY at, id`,
		func(rows *sql.Rows) error {
			var c DetailChange
			if err := rows.Scan(&c.At, &c.Author, &c.AuthorID, &c.Field, &c.FromValue, &c.FromID, &c.ToValue, &c.ToID); err != nil {
				return err
			}
			d.History = append(d.History, c)
			return nil
		}, itemID); err != nil {
		return nil, err
	}

	if err := each(ctx, db.sql, `
		SELECT l.target_key, l.type, l.direction,
		       COALESCE(it.title, ''), COALESCE(i.status_category, '')
		FROM links l
		LEFT JOIN issues i ON i.key = l.target_key
		LEFT JOIN items it ON it.id = i.item_id
		WHERE l.item_id = ? ORDER BY l.type, l.target_key`,
		func(rows *sql.Rows) error {
			var l DetailLink
			if err := rows.Scan(&l.Key, &l.Type, &l.Direction, &l.Summary, &l.StatusCategory); err != nil {
				return err
			}
			d.LinkedIssues = append(d.LinkedIssues, l)
			return nil
		}, itemID); err != nil {
		return nil, err
	}

	// Outgoing page refs (this issue mentions pages).
	refPages, err := db.pageLitesFromRefs(ctx, `
		SELECT COALESCE(it.key, ''), COALESCE(it.title, ''), COALESCE(p.space_key, ''),
		       COALESCE(sp.name, ''), COALESCE(sp.homepage_id, ''), COALESCE(p.parent_id, ''), COALESCE(it.author, ''),
		       COALESCE(it.author_id, ''),
		       COALESCE(it.updated_at, ''), COALESCE(p.version, 0), COALESCE(it.url, ''),
		       COALESCE(p.excerpt, ''), COALESCE(p.labels, '[]')
		FROM item_refs r
		JOIN items it ON it.kind = 'page' AND it.key = r.target_key
		JOIN pages p ON p.item_id = it.id
		LEFT JOIN spaces sp ON sp.source_id = it.source_id AND sp.key = p.space_key
		WHERE r.item_id = ? AND r.target_kind = 'page'
		ORDER BY it.updated_at DESC, it.key`, itemID)
	if err != nil {
		return nil, err
	}
	d.RefPages = refPages

	// Incoming page backlinks (pages that mention this issue key).
	backPages, err := db.pageLitesFromRefs(ctx, `
		SELECT COALESCE(it.key, ''), COALESCE(it.title, ''), COALESCE(p.space_key, ''),
		       COALESCE(sp.name, ''), COALESCE(sp.homepage_id, ''), COALESCE(p.parent_id, ''), COALESCE(it.author, ''),
		       COALESCE(it.author_id, ''),
		       COALESCE(it.updated_at, ''), COALESCE(p.version, 0), COALESCE(it.url, ''),
		       COALESCE(p.excerpt, ''), COALESCE(p.labels, '[]')
		FROM item_refs r
		JOIN items it ON it.id = r.item_id AND it.kind = 'page'
		JOIN pages p ON p.item_id = it.id
		LEFT JOIN spaces sp ON sp.source_id = it.source_id AND sp.key = p.space_key
		WHERE r.target_kind = 'issue' AND r.target_key = ?
		ORDER BY it.updated_at DESC, it.key`, key)
	if err != nil {
		return nil, err
	}
	d.BacklinkPages = backPages

	return d, nil
}

// AttachmentBelongs reports whether the mirror lists attachmentID on issueKey.
// The id is the Jira external id when that column is set, otherwise the store
// row id — the same rule handleDetail uses when it builds content URLs.
// One EXISTS query: serving bytes must not pay for Detail's comments/history/links/refs.
func (db *DB) AttachmentBelongs(ctx context.Context, issueKey, attachmentID string) (bool, error) {
	if issueKey == "" || attachmentID == "" {
		return false, nil
	}
	var one int
	err := db.sql.QueryRowContext(ctx, `
		SELECT 1
		FROM attachments a
		JOIN issues i ON i.item_id = a.item_id
		WHERE i.key = ?
		  AND COALESCE(NULLIF(a.external_id, ''), a.id) = ?
		LIMIT 1`, issueKey, attachmentID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// KeysBySource returns issue keys mirrored from one source, in key order.
func (db *DB) KeysBySource(ctx context.Context, sourceID string) ([]string, error) {
	var keys []string
	err := each(ctx, db.sql, `
		SELECT key FROM items WHERE source_id = ? AND kind = 'issue' AND key != '' ORDER BY key`,
		func(rows *sql.Rows) error {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			keys = append(keys, k)
			return nil
		}, sourceID)
	return keys, err
}

// KeyStamps is KeysBySource with each issue's stored updated_at: what a
// reconcile holds against the origin's own listing.
func (db *DB) KeyStamps(ctx context.Context, sourceID string) (map[string]string, error) {
	out := map[string]string{}
	err := each(ctx, db.sql, `
		SELECT key, COALESCE(updated_at, '') FROM items WHERE source_id = ? AND kind = 'issue' AND key != ''`,
		func(rows *sql.Rows) error {
			var k, at string
			if err := rows.Scan(&k, &at); err != nil {
				return err
			}
			out[k] = at
			return nil
		}, sourceID)
	return out, err
}

// ExternalID is the origin's own id for a mirrored issue key — what Jira's
// dev-status calls issueId (numeric on Cloud, issuetap's id builtIn).
func (db *DB) ExternalID(ctx context.Context, key string) (string, error) {
	var id string
	err := db.sql.QueryRowContext(ctx, `
		SELECT COALESCE(it.external_id, '') FROM items it
		JOIN issues i ON i.item_id = it.id
		WHERE i.key = ? LIMIT 1`, key).Scan(&id)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", ErrNotFound
	}
	return id, nil
}

// AttachmentOrigin is the proxy's lookup: which source owns this attachment
// and, when stored, the origin content URL. Matches AttachmentBelongs' id rule
// (external_id when set, else store id).
func (db *DB) AttachmentOrigin(ctx context.Context, issueKey, attachmentID string) (sourceID, contentURL string, err error) {
	if issueKey == "" || attachmentID == "" {
		return "", "", ErrNotFound
	}
	err = db.sql.QueryRowContext(ctx, `
		SELECT it.source_id, COALESCE(a.url, '')
		FROM attachments a
		JOIN issues i ON i.item_id = a.item_id
		JOIN items it ON it.id = a.item_id
		WHERE i.key = ?
		  AND COALESCE(NULLIF(a.external_id, ''), a.id) = ?
		LIMIT 1`, issueKey, attachmentID).Scan(&sourceID, &contentURL)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	return sourceID, contentURL, err
}

// AttachmentSize is the byte count the origin recorded for one attachment,
// or 0 when the mirror has no number for it (GDK-1616). It is a claim, not a
// measurement: an origin may state a size and send a different one, so a
// caller that needs certainty still has to count what arrives. What it is
// good for is deciding, before a byte moves, whether an attachment could
// ever fit a cache with a per-entry cap.
func (db *DB) AttachmentSize(ctx context.Context, issueKey, attachmentID string) (int64, error) {
	if issueKey == "" || attachmentID == "" {
		return 0, ErrNotFound
	}
	var size sql.NullInt64
	err := db.sql.QueryRowContext(ctx, `
		SELECT a.size
		FROM attachments a
		JOIN issues i ON i.item_id = a.item_id
		WHERE i.key = ?
		  AND COALESCE(NULLIF(a.external_id, ''), a.id) = ?
		LIMIT 1`, issueKey, attachmentID).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if !size.Valid || size.Int64 < 0 {
		return 0, nil
	}
	return size.Int64, nil
}

// AttachmentMime is the mirror's recorded media type for one issue
// attachment: the artifact route's gate reads it to decide
// whether the id may be served as a sandboxed HTML document — the mirror
// row, not the bytes or an upstream claim, is the authority. Same join and
// id rule as AttachmentBelongs, so ErrNotFound here is also that route's
// membership answer. An empty string (no error) means the row carries no
// mime, which the caller treats as not-an-artifact.
func (db *DB) AttachmentMime(ctx context.Context, issueKey, attachmentID string) (string, error) {
	if issueKey == "" || attachmentID == "" {
		return "", ErrNotFound
	}
	var mimeType string
	err := db.sql.QueryRowContext(ctx, `
		SELECT COALESCE(a.mime_type, '')
		FROM attachments a
		JOIN issues i ON i.item_id = a.item_id
		WHERE i.key = ?
		  AND COALESCE(NULLIF(a.external_id, ''), a.id) = ?
		LIMIT 1`, issueKey, attachmentID).Scan(&mimeType)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return mimeType, err
}

// PageAttachment is the byte route's one lookup for a page attachment
// (GDK-1541): the source that owns it, the stored origin content URL, and the
// origin's size claim — AttachmentBelongs + AttachmentOrigin +
// AttachmentSize folded into one query, because the page path reaches the
// mirror through items (kind='page') rather than the issues join, and one
// round trip answers all three. The id rule matches theirs: external_id when
// set, else the store row id. ErrNotFound when the mirror lists no such
// attachment on that page — which is also the membership answer.
func (db *DB) PageAttachment(ctx context.Context, pageKey, attachmentID string) (sourceID, contentURL string, size int64, err error) {
	if pageKey == "" || attachmentID == "" {
		return "", "", 0, ErrNotFound
	}
	var sizeN sql.NullInt64
	err = db.sql.QueryRowContext(ctx, `
		SELECT it.source_id, COALESCE(a.url, ''), a.size
		FROM attachments a
		JOIN items it ON it.id = a.item_id AND it.kind = 'page'
		WHERE it.key = ?
		  AND COALESCE(NULLIF(a.external_id, ''), a.id) = ?
		LIMIT 1`, pageKey, attachmentID).Scan(&sourceID, &contentURL, &sizeN)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", 0, ErrNotFound
	}
	if err != nil {
		return "", "", 0, err
	}
	if sizeN.Valid && sizeN.Int64 > 0 {
		size = sizeN.Int64
	}
	return sourceID, contentURL, size, nil
}

// PageAttachmentVersion is what the mirror's row says about which version of a
// wiki file it describes: the stamp and the size. Same membership rule as
// PageAttachment.
func (db *DB) PageAttachmentVersion(ctx context.Context, pageKey, attachmentID string) (stamp string, size int64, err error) {
	if pageKey == "" || attachmentID == "" {
		return "", 0, ErrNotFound
	}
	err = db.sql.QueryRowContext(ctx, `
		SELECT COALESCE(a.created_at, ''), COALESCE(a.size, 0)
		FROM attachments a
		JOIN items it ON it.id = a.item_id AND it.kind = 'page'
		WHERE it.key = ?
		  AND COALESCE(NULLIF(a.external_id, ''), a.id) = ?
		LIMIT 1`, pageKey, attachmentID).Scan(&stamp, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, ErrNotFound
	}
	return stamp, size, err
}

// PageAttachmentMime is AttachmentMime's page half: the mirror's
// mime row for one page attachment, reached through the items/kind='page'
// join the page routes take. ErrNotFound is the membership answer, exactly
// as PageAttachment's.
func (db *DB) PageAttachmentMime(ctx context.Context, pageKey, attachmentID string) (string, error) {
	if pageKey == "" || attachmentID == "" {
		return "", ErrNotFound
	}
	var mimeType string
	err := db.sql.QueryRowContext(ctx, `
		SELECT COALESCE(a.mime_type, '')
		FROM attachments a
		JOIN items it ON it.id = a.item_id AND it.kind = 'page'
		WHERE it.key = ?
		  AND COALESCE(NULLIF(a.external_id, ''), a.id) = ?
		LIMIT 1`, pageKey, attachmentID).Scan(&mimeType)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return mimeType, err
}

// RemoteLinks reads one issue's mirrored remote links (GDK-1032). An issue
// with none — or one this mirror does not carry — is an empty list, not an
// error: a pointer list is a read, and callers print what is there.
func (db *DB) RemoteLinks(ctx context.Context, key string) ([]RemoteLink, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT r.id, r.global_id, r.relationship, r.url, r.title, r.summary
		FROM remote_links r JOIN issues i ON i.item_id = r.item_id
		WHERE i.key = ? ORDER BY r.id`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemoteLink
	for rows.Next() {
		var rl RemoteLink
		if err := rows.Scan(&rl.ID, &rl.GlobalID, &rl.Relationship, &rl.URL, &rl.Title, &rl.Summary); err != nil {
			return nil, err
		}
		out = append(out, rl)
	}
	return out, rows.Err()
}

// pageLitesFromRefs runs a PageLite-shaped SELECT and returns the rows (nil when empty).
func (db *DB) pageLitesFromRefs(ctx context.Context, query string, args ...any) ([]PageLite, error) {
	var out []PageLite
	err := each(ctx, db.sql, query, func(rows *sql.Rows) error {
		var v PageLite
		var labels string
		if err := rows.Scan(&v.Key, &v.Title, &v.SpaceKey, &v.SpaceName, &v.SpaceHomepageID, &v.ParentID,
			&v.Author, &v.AuthorID, &v.UpdatedAt, &v.Version, &v.URL, &v.Excerpt, &labels); err != nil {
			return err
		}
		v.Labels = parseArray(&labels)
		out = append(out, v)
		return nil
	}, args...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PageLite is the list/search row for a mirrored wiki page. Field names are
// snake_case JSON to match IssueLite and the read API contract.
type PageLite struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	SpaceKey string `json:"space_key"`
	// SpaceName is the human-readable space title from the spaces table join.
	// Empty when no spaces row is mirrored for this key (never omitted in JSON).
	SpaceName string `json:"space_name"`
	// SpaceHomepageID is the content id of the space root page (spaces.homepage_id).
	// Empty when the space row is missing or homepage has not been learned yet.
	SpaceHomepageID string `json:"space_homepage_id"`
	ParentID        string `json:"parent_id"`
	Author          string `json:"author"`
	// AuthorID is items.author_id. Empty on legacy rows that only have a
	// display name — clients group by this when present and fall back to Author.
	AuthorID  string `json:"author_id"`
	UpdatedAt string `json:"updated_at"`
	Version   int    `json:"version"`
	URL       string `json:"url"`
	// Excerpt is a one-line body preview derived from body_adf (schema v15):
	// whitespace-normalized, at most 200 runes. Empty when the body is empty.
	Excerpt string   `json:"excerpt"`
	Labels  []string `json:"labels"`
}

// PageComment is one comment on a page detail response.
type PageComment struct {
	Author    string          `json:"author"`
	CreatedAt string          `json:"created_at"`
	BodyADF   json.RawMessage `json:"body_adf"`
	BodyText  string          `json:"body_text"`
}

// PageDetail is PageLite plus the raw ADF body, its plain-text form, and comments.
type PageDetail struct {
	PageLite
	BodyADF json.RawMessage `json:"body_adf"`
	// BodyText is BodyADF flattened by adf.PlainText — the same walker FTS
	// indexes. Always present (empty when the body is empty) so a text client
	// does not have to parse ADF.
	BodyText string `json:"body_text"`
	// BodyMD is the markdown an editor opens with — adf.Present's Source,
	// placeholders included (GDK-1394/GDK-1396). Derived on read, never stored.
	BodyMD   string        `json:"body_md,omitempty"`
	Comments []PageComment `json:"comments"`
	// RefIssueKeys are issue keys this page's body mentions (item_refs). Only
	// issues present in the mirror, sorted ascending. Empty omitted.
	RefIssueKeys []string `json:"ref_issue_keys,omitempty"`
	// BacklinkIssueKeys are issue keys that mention this page. Empty omitted.
	BacklinkIssueKeys []string `json:"backlink_issue_keys,omitempty"`
	// Attachments are the page's rows in the shared attachments table
	// (GDK-1541), read with the same query the issue detail reads. Serialized
	// by the server into the wire shape the issue detail also carries —
	// json:"-" keeps this raw form off the wire.
	Attachments []DetailAttachment `json:"-"`
}

// PageStamp is the mirror's record of one page's upstream identity: the
// source's version number and lastModified, plus this mirror's synced_at.
// The latter guards a reconcile against concurrent writes after its listing.
// Version and lastModified stay paired because a rollback can reuse a number.
type PageStamp struct {
	Version   int
	UpdatedAt string
	SyncedAt  string
	// ParentID and Labels change without a new version (GDK-2150).
	ParentID string
	Labels   string // the stored JSON array; the type stays comparable
}

// PageStamps returns the version stamp of every mirrored page in one space,
// keyed by the source's own page id (items.external_id). It exists so an
// incremental sync can answer "do I already hold this page?" from the mirror
// instead of spending a body fetch to find out — a search hit already carries
// version.number and version.when.
//
// The mirror is a disposable cache, so a missing or malformed row simply
// means "fetch it": callers must treat an absent key as unknown, never as
// unchanged.
func (db *DB) PageStamps(ctx context.Context, sourceID, spaceKey string) (map[string]PageStamp, error) {
	out := map[string]PageStamp{}
	if sourceID == "" || spaceKey == "" {
		return out, nil
	}
	err := each(ctx, db.sql, `
			SELECT COALESCE(it.external_id, ''), COALESCE(p.version, 0), COALESCE(it.updated_at, ''), COALESCE(it.synced_at, ''),
			       COALESCE(p.parent_id, ''), COALESCE(p.labels, '')
		FROM pages p
		JOIN items it ON it.id = p.item_id
		WHERE it.source_id = ? AND it.kind = 'page' AND p.space_key = ?`,
		func(rows *sql.Rows) error {
			var id string
			var st PageStamp
			if err := rows.Scan(&id, &st.Version, &st.UpdatedAt, &st.SyncedAt, &st.ParentID, &st.Labels); err != nil {
				return err
			}
			if id == "" {
				return nil
			}
			out[id] = st
			return nil
		}, sourceID, spaceKey)
	return out, err
}

// IssueStamps returns the mirror's updated_at per issue external id, for the
// ids asked about. The Jira incremental pass uses it the way the Confluence
// pass uses PageStamps: a search hit whose stamp the mirror already holds is
// the watermark's overlap window echoing, not a change, so the pass spends no
// build (and none of build's per-issue child fetches) on it (GDK-1075).
// Jira's `updated` moves on comments and transitions too, so stamp equality
// really does mean nothing changed.
func (db *DB) IssueStamps(ctx context.Context, sourceID string, externalIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if sourceID == "" || len(externalIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(externalIDs)+1)
	args = append(args, sourceID)
	ph := make([]string, len(externalIDs))
	for i, id := range externalIDs {
		ph[i] = "?"
		args = append(args, id)
	}
	err := each(ctx, db.sql, `
		SELECT COALESCE(external_id, ''), COALESCE(updated_at, '')
		FROM items
		WHERE source_id = ? AND kind = 'issue' AND external_id IN (`+strings.Join(ph, ",")+`)`,
		func(rows *sql.Rows) error {
			var id, at string
			if err := rows.Scan(&id, &at); err != nil {
				return err
			}
			if id == "" {
				return nil
			}
			out[id] = at
			return nil
		}, args...)
	return out, err
}

// PageCommentStamps returns one space's mirrored wiki-comment stamps keyed by
// the comment's source id (external_id → updated_at). The comments-only sync
// pass uses it the way PageStamps gates page bodies: a comment search hit the
// mirror already holds at the same stamp is inside cqlTime's overlap window,
// not a change, so its container page body is not re-read (GDK-1074 — a
// comment pinned inside the window re-read its page on every tick, forever).
func (db *DB) PageCommentStamps(ctx context.Context, sourceID, spaceKey string) (map[string]string, error) {
	out := map[string]string{}
	if sourceID == "" || spaceKey == "" {
		return out, nil
	}
	err := each(ctx, db.sql, `
		SELECT COALESCE(c.external_id, ''), COALESCE(c.updated_at, '')
		FROM comments c
		JOIN pages p ON p.item_id = c.item_id
		JOIN items it ON it.id = c.item_id
		WHERE it.source_id = ? AND it.kind = 'page' AND p.space_key = ?`,
		func(rows *sql.Rows) error {
			var id, at string
			if err := rows.Scan(&id, &at); err != nil {
				return err
			}
			if id == "" {
				return nil
			}
			out[id] = at
			return nil
		}, sourceID, spaceKey)
	return out, err
}

// PageAttachmentIDs returns every mirrored page's attachment external ids in
// one space, keyed by the page's source id (items.external_id → set of
// attachments.external_id). It is the reconcile scan's comparison base for
// the search-side children.attachment expansion (GDK-1888): adding or
// deleting an attachment bumps no page version, so the id set is the only
// thing that can disagree. Every mirrored page of the space has an entry —
// an empty set is "no attachments", not absence, which is what makes a page
// whose attachments were all deleted comparable. Absence means the page is
// not mirrored (the stamp gate has already answered "fetch" for it). A row
// without an external id stays out of the sets: no origin id can ever match
// it, and the fetch the difference triggers rewrites the row with one.
//
// The value is the stored created_at, which for a wiki file is its newest
// version's stamp: a replaced file keeps its id (GDK-2150).
func (db *DB) PageAttachmentIDs(ctx context.Context, sourceID, spaceKey string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	if sourceID == "" || spaceKey == "" {
		return out, nil
	}
	err := each(ctx, db.sql, `
			SELECT COALESCE(it.external_id, ''), COALESCE(a.external_id, ''), COALESCE(a.created_at, '')
		FROM pages p
		JOIN items it ON it.id = p.item_id
		LEFT JOIN attachments a ON a.item_id = p.item_id
		WHERE it.source_id = ? AND it.kind = 'page' AND p.space_key = ?`,
		func(rows *sql.Rows) error {
			var pageID, attID, at string
			if err := rows.Scan(&pageID, &attID, &at); err != nil {
				return err
			}
			if pageID == "" {
				return nil
			}
			set, ok := out[pageID]
			if !ok {
				set = map[string]string{}
				out[pageID] = set
			}
			if attID != "" {
				set[attID] = at
			}
			return nil
		}, sourceID, spaceKey)
	return out, err
}

// PageTopCommentIDs returns, for one space's mirrored pages, the external-id
// set of each page's top-level comments and the set of pages whose parent is
// still unknown — the comparison base for the search-side children.comment
// expansion (GDK-1888): deleting a comment bumps no page version, so the
// top-level id set is the only thing that can disagree. Every mirrored page
// of the space has a top entry (an empty set is "no top-level comments", not
// absence); replies stay out of the sets — the expansion lists top-level ids
// only, so a reply in the set would make every reply-bearing page compare
// unequal forever. A page with any NULL parent_id row lands in unknown: its
// set cannot be trusted, and the scan's answer is one comments-backfill
// fetch that heals the column (schemaV52) rather than a guess.
func (db *DB) PageTopCommentIDs(ctx context.Context, sourceID, spaceKey string) (top map[string]map[string]bool, unknown map[string]bool, err error) {
	top, unknown = map[string]map[string]bool{}, map[string]bool{}
	if sourceID == "" || spaceKey == "" {
		return top, unknown, nil
	}
	err = each(ctx, db.sql, `
			SELECT COALESCE(it.external_id, ''), COALESCE(c.external_id, ''),
			       COALESCE(c.parent_id, ''),
			       c.item_id IS NOT NULL AND c.parent_id IS NULL
		FROM pages p
		JOIN items it ON it.id = p.item_id
		LEFT JOIN comments c ON c.item_id = p.item_id
		WHERE it.source_id = ? AND it.kind = 'page' AND p.space_key = ?`,
		func(rows *sql.Rows) error {
			var pageID, cmID, parent string
			var nullParent bool
			if err := rows.Scan(&pageID, &cmID, &parent, &nullParent); err != nil {
				return err
			}
			if pageID == "" {
				return nil
			}
			set, ok := top[pageID]
			if !ok {
				set = map[string]bool{}
				top[pageID] = set
			}
			if nullParent {
				unknown[pageID] = true
				return nil
			}
			if cmID != "" && parent == "" {
				set[cmID] = true
			}
			return nil
		}, sourceID, spaceKey)
	return top, unknown, err
}

// PageLites returns every mirrored page, ordered by space then title.
func (db *DB) PageLites(ctx context.Context) ([]PageLite, error) {
	out := []PageLite{}
	err := each(ctx, db.sql, `
		SELECT COALESCE(it.key, ''), COALESCE(it.title, ''), COALESCE(p.space_key, ''),
		       COALESCE(sp.name, ''), COALESCE(sp.homepage_id, ''), COALESCE(p.parent_id, ''), COALESCE(it.author, ''),
		       COALESCE(it.author_id, ''),
		       COALESCE(it.updated_at, ''), COALESCE(p.version, 0), COALESCE(it.url, ''),
		       COALESCE(p.excerpt, ''), COALESCE(p.labels, '[]')
		FROM pages p
		JOIN items it ON it.id = p.item_id
		LEFT JOIN spaces sp ON sp.source_id = it.source_id AND sp.key = p.space_key
		WHERE it.kind = 'page'
		ORDER BY p.space_key, it.title`,
		func(rows *sql.Rows) error {
			var v PageLite
			var labels string
			if err := rows.Scan(&v.Key, &v.Title, &v.SpaceKey, &v.SpaceName, &v.SpaceHomepageID, &v.ParentID,
				&v.Author, &v.AuthorID, &v.UpdatedAt, &v.Version, &v.URL, &v.Excerpt, &labels); err != nil {
				return err
			}
			v.Labels = parseArray(&labels)
			out = append(out, v)
			return nil
		})
	return out, err
}

// PageDetail assembles one page. An unknown key returns (nil, nil).
func (db *DB) PageDetail(ctx context.Context, key string) (*PageDetail, error) {
	var itemID string
	var bodyADF *string
	var labels string
	var d PageDetail
	err := db.sql.QueryRowContext(ctx, `
		SELECT it.id, COALESCE(it.key, ''), COALESCE(it.title, ''), COALESCE(p.space_key, ''),
		       COALESCE(sp.name, ''), COALESCE(sp.homepage_id, ''), COALESCE(p.parent_id, ''), COALESCE(it.author, ''),
		       COALESCE(it.author_id, ''),
		       COALESCE(it.updated_at, ''), COALESCE(p.version, 0), COALESCE(it.url, ''),
		       COALESCE(p.excerpt, ''), p.body_adf, COALESCE(p.labels, '[]')
		FROM pages p
		JOIN items it ON it.id = p.item_id
		LEFT JOIN spaces sp ON sp.source_id = it.source_id AND sp.key = p.space_key
		WHERE it.kind = 'page' AND it.key = ?`, key).
		Scan(&itemID, &d.Key, &d.Title, &d.SpaceKey, &d.SpaceName, &d.SpaceHomepageID, &d.ParentID,
			&d.Author, &d.AuthorID, &d.UpdatedAt, &d.Version, &d.URL, &d.Excerpt, &bodyADF, &labels)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.Labels = parseArray(&labels)
	d.BodyADF = rawOrNull(bodyADF)
	d.BodyText = adf.PlainText(d.BodyADF)
	// Pages are Confluence / built-in wiki — ADF bodies, always the markdown
	// dialect, whatever the issue origin of this workspace is (GDK-1637).
	d.BodyMD = adf.Present(d.BodyADF, d.BodyText, adf.DialectMarkdown).Source
	d.Comments = []PageComment{}
	if err := each(ctx, db.sql, `
		SELECT COALESCE(author, ''), COALESCE(created_at, ''),
		       body_adf, COALESCE(body_text, '')
		FROM comments WHERE item_id = ? ORDER BY created_at, id`,
		func(rows *sql.Rows) error {
			var c PageComment
			var body *string
			if err := rows.Scan(&c.Author, &c.CreatedAt, &body, &c.BodyText); err != nil {
				return err
			}
			c.BodyADF = rawOrNull(body)
			d.Comments = append(d.Comments, c)
			return nil
		}, itemID); err != nil {
		return nil, err
	}

	if d.Attachments, err = db.attachmentsOf(ctx, itemID); err != nil {
		return nil, err
	}

	// Outgoing: this page mentions these issue keys (mirrored issues only).
	var refKeys []string
	if err := each(ctx, db.sql, `
		SELECT r.target_key
		FROM item_refs r
		JOIN items it ON it.kind = 'issue' AND it.key = r.target_key
		WHERE r.item_id = ? AND r.target_kind = 'issue'
		ORDER BY r.target_key`,
		func(rows *sql.Rows) error {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			refKeys = append(refKeys, k)
			return nil
		}, itemID); err != nil {
		return nil, err
	}
	d.RefIssueKeys = refKeys

	// Incoming: issues that mention this page id.
	var backKeys []string
	if err := each(ctx, db.sql, `
		SELECT it.key
		FROM item_refs r
		JOIN items it ON it.id = r.item_id AND it.kind = 'issue'
		WHERE r.target_kind = 'page' AND r.target_key = ?
		ORDER BY it.key`,
		func(rows *sql.Rows) error {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			backKeys = append(backKeys, k)
			return nil
		}, key); err != nil {
		return nil, err
	}
	d.BacklinkIssueKeys = backKeys

	return &d, nil
}

// SearchMatch says which FTS column matched and shows a plain-text snippet.
// Field is "title" | "labels" | "body" | "comment". Snippet has no HTML or
// highlight markers — the client highlights against its own query string.
type SearchMatch struct {
	Field   string `json:"field"`
	Snippet string `json:"snippet"`
}

// SearchExplain is why one returned hit sits where it does. Reason is
// "key-exact", "key-prefix", or "fts". Field and Score are set only for fts
// (winning column and bm25). Filled only by SearchExplain; Search leaves
// Explain nil so the normal path does not allocate it.
type SearchExplain struct {
	Key    string   `json:"key"`
	Reason string   `json:"reason"`
	Field  string   `json:"field,omitempty"`
	Score  *float64 `json:"score,omitempty"`
}

// SearchResult is a kind-aware hit list. Keys are issue keys (key-lookup
// hits first, then FTS among issues); Pages are page hits in the same
// window. Total is the number of issues and pages that match, whatever limit
// cut off.
// Matches maps each returned issue or page key to the winning FTS column
// match when FTS contributed one.
type SearchResult struct {
	Keys  []string   `json:"keys"`
	Pages []PageLite `json:"pages"`
	Total int        `json:"total"`
	// Truncated says that Total is more than the hits returned.
	Truncated bool                   `json:"truncated,omitempty"`
	Matches   map[string]SearchMatch `json:"matches"`
	Explain   []SearchExplain        `json:"explain,omitempty"`
	// ElapsedMS is the searchAll wall time in milliseconds. Search leaves it
	// 0 (omitted from JSON); SearchExplain fills it so --explain can name
	// the query cost without changing the default Search contract.
	ElapsedMS float64 `json:"elapsed_ms,omitempty"`

	ftsHits []ftsHit // unexported: FTS stream order + bm25, for merge/explain
}

type ftsHit struct {
	kind  string
	key   string
	score float64
}

// searchSnippetRunes is the target plain-snippet length (~120 runes).
const searchSnippetRunes = 120

// ftsBM25Title/Body/Comments are the bm25 column weights for items_fts
// (title, body_text, comments_text). Measured 2026-08-17:
//
//   - Relevance fixture, default equal weights: a 24-repeat body hit (REL-B)
//     ranked above a single title hit (REL-T): [REL-B, REL-T, REL-C].
//   - 10 / 2 / 1 still left REL-B first (body tf outweighed the title column).
//   - 20 / 2 / 1 flips that fixture to [REL-T, REL-B, REL-C].
//   - examples/demo.db "retry": default started NMA-111 (body-heavy);
//     20 / 2 / 1 (same as 10 / 2 / 1) promoted title hits NMA-57, NMA-67 first.
//   - "NMB-140" as an FTS query still matches only mention pages (the key
//     is not indexed); the key lookup below is what puts NMB-140 first.
//
// Do not invent a second ranker — these weights plus key promotion are
// the whole scoring model.
const (
	ftsBM25Title    = 20.0
	ftsBM25Body     = 2.0
	ftsBM25Comments = 1.0
	// ftsBM25Labels weights the labels column (GDK-1021): between title and
	// body. A label is curated taxonomy — a hit names what the issue IS, the
	// way a title token does — but one issue can carry several, so a label
	// hit stays below a title hit. 8.0 measured 2026-09-10: the one-hit-per-
	// field fixture orders [LT, LL, LB, LC] (TestSearchRelevanceLabelBetween-
	// TitleAndBody), and on examples/demo.db the label-only hits of the terms
	// "regression" and "auth" (the two with both classes present) rank under
	// every title hit of the same term and above the body-only hits.
	ftsBM25Labels = 8.0
	// ftsBM25CJKBigram weights the cjk_bigram column (GDK-259): body-hit
	// strength — a mid-compound hit is real evidence, weaker than a title
	// token hit. 2.0 is the starting point 0009 §3a prescribes; renumber only
	// with a relevance fixture run, like the 2026-08-17 one above.
	ftsBM25CJKBigram = 2.0
	// ftsBM25ScriptRuns weights the script_runs column (GDK-1978): the same
	// 2.0 as cjk_bigram — it is the same kind of auxiliary projection of the
	// same body text, and a different weight would be a ranking claim nothing
	// here has measured.
	ftsBM25ScriptRuns = 2.0
)

// ftsRankSQL passes one bm25 weight per items_fts column, in DDL order
// (title, labels, body_text, comments_text, cjk_bigram, script_runs). Fewer
// weights than columns leaves the tail at SQLite's discretion — always pass
// all six.
func ftsRankSQL() string {
	return fmt.Sprintf("bm25(items_fts, %g, %g, %g, %g, %g, %g)",
		ftsBM25Title, ftsBM25Labels, ftsBM25Body, ftsBM25Comments, ftsBM25CJKBigram, ftsBM25ScriptRuns)
}

// Search runs a key lookup (when the query looks like a key) then an FTS5
// query over titles, labels, bodies and comment text. Key hits are reserved at the
// front of Keys/Pages so FTS cannot drop them when filling limit. Bare terms
// are rewritten as quoted prefix queries (see ftsPrefixQuery). A query FTS5
// cannot parse is retried in the plainer forms of ftsQueries rather than
// surfaced as an error, because this is fed raw user input. limit applies to the combined
// result (key hits + FTS), with key hits taking slots first.
func (db *DB) Search(ctx context.Context, query string, limit int) (SearchResult, error) {
	return db.searchAll(ctx, query, limit, false)
}

// SearchExplain is Search plus a per-hit reason list. The FTS query is the
// same; only the returned Explain slice is extra.
func (db *DB) SearchExplain(ctx context.Context, query string, limit int) (SearchResult, error) {
	return db.searchAll(ctx, query, limit, true)
}

func (db *DB) searchAll(ctx context.Context, query string, limit int, explain bool) (SearchResult, error) {
	empty := SearchResult{Keys: []string{}, Pages: []PageLite{}, Matches: map[string]SearchMatch{}}
	query = norm.NFC.String(strings.TrimSpace(query))
	if query == "" {
		return empty, nil
	}
	if limit <= 0 {
		limit = 50
	}
	start := time.Now()

	var keyHits []keyHit
	if looksLikeKey(query) {
		hits, err := db.lookupKeyHits(ctx, query, limit)
		if err != nil {
			return empty, err
		}
		keyHits = hits
	}

	fts := empty
	if len(keyHits) < limit {
		err := eachFTSQuery(query, func(match string) (err error) {
			fts, err = db.search(ctx, match, query, limit)
			return err
		})
		if err != nil {
			if len(keyHits) == 0 {
				return empty, err
			}
			fts = empty
		}
	}
	out := mergeSearch(keyHits, fts, limit, explain)
	if len(out.Keys)+len(out.Pages) >= limit {
		total, err := db.countMatches(ctx, query, len(keyHits) > 0)
		if err != nil {
			return empty, err
		}
		out.Truncated = total > out.Total
		out.Total = max(total, out.Total)
	}
	if explain {
		out.ElapsedMS = float64(time.Since(start).Microseconds()) / 1000
	}
	return out, nil
}

// countMatches is how many issues and pages Search would return without a
// limit. An item can match by its key and by its text; it counts once.
func (db *DB) countMatches(ctx context.Context, query string, byKey bool) (int, error) {
	if !byKey {
		total := 0
		err := eachFTSQuery(query, func(match string) error {
			return db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM items_fts WHERE items_fts MATCH ?`, match).Scan(&total)
		})
		return total, err
	}
	hits, err := db.lookupKeyHits(ctx, query, math.MaxInt32)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, h := range hits {
		seen[h.key] = true
	}
	err = eachFTSQuery(query, func(match string) error {
		return each(ctx, db.sql, `SELECT COALESCE(key, '') FROM items WHERE rowid IN (SELECT rowid FROM items_fts WHERE items_fts MATCH ?)`,
			func(rows *sql.Rows) error {
				var key string
				if err := rows.Scan(&key); err != nil {
					return err
				}
				if key != "" {
					seen[key] = true
				}
				return nil
			}, match)
	})
	return len(seen), err
}

func mergeSearch(keyHits []keyHit, fts SearchResult, limit int, explain bool) SearchResult {
	out := SearchResult{Keys: []string{}, Pages: []PageLite{}, Matches: map[string]SearchMatch{}}
	if explain {
		out.Explain = []SearchExplain{}
	}
	ftsPages := make(map[string]PageLite, len(fts.Pages))
	for _, p := range fts.Pages {
		ftsPages[p.Key] = p
	}
	seen := map[string]bool{}
	add := func(kind, key, reason, field string, score *float64, page *PageLite) {
		if key == "" || seen[key] || len(out.Keys)+len(out.Pages) >= limit {
			return
		}
		switch kind {
		case "issue":
			out.Keys = append(out.Keys, key)
		case "page":
			if page == nil {
				if p, ok := ftsPages[key]; ok {
					cp := p
					page = &cp
				}
			}
			if page == nil {
				return
			}
			out.Pages = append(out.Pages, *page)
		default:
			return
		}
		seen[key] = true
		if m, ok := fts.Matches[key]; ok {
			out.Matches[key] = m
			if field == "" {
				field = m.Field
			}
		}
		if explain {
			e := SearchExplain{Key: key, Reason: reason, Field: field}
			if score != nil {
				sc := *score
				e.Score = &sc
			}
			out.Explain = append(out.Explain, e)
		}
	}

	for _, h := range keyHits {
		add(h.kind, h.key, h.reason, "", nil, h.page)
	}
	for _, h := range fts.ftsHits {
		score := h.score
		add(h.kind, h.key, "fts", "", &score, nil)
	}
	out.Total = len(out.Keys) + len(out.Pages)
	return out
}

// ftsPrefixQuery rewrites bare terms into quoted FTS5 queries. Korean is
// agglutinative — 로그인이/로그인을/로그인은 are all one FTS token, so
// whole-token matching misses nearly every inflected form; prefix matching
// recovers it (and helps English: retri* → retries). A term that is all CJK
// and two runes or longer becomes the AND of its overlapping bigrams
// ("간편결제" → "간편" "편결" "결제"), which is what the cjk_bigram column
// indexes — that is mid-compound matching (GDK-259); a single CJK rune keeps
// the prefix form, because an exact "결" was measured to return 0 against a
// bigram-only index (0009 §2d). Queries that already use FTS5 syntax
// (quotes, operators, *) pass through untouched; brackets alone are
// punctuation.
func ftsPrefixQuery(q string) string {
	if strings.ContainsAny(q, `"*`) {
		return q
	}
	toks := strings.Fields(q)
	for _, t := range toks {
		switch t {
		case "AND", "OR", "NOT", "NEAR":
			return q
		}
	}
	return ftsPlainQuery(q)
}

// ftsPlainQuery is every word of q as a bare term, its syntax dropped.
func ftsPlainQuery(q string) string {
	var out []string
	for _, t := range snippetTokens(q) {
		out = append(out, ftsTermQueries(t)...)
	}
	return strings.Join(out, " ")
}

// eachFTSQuery runs q as written, then as plain words, then as one phrase,
// until FTS5 accepts one. It is the only way user text becomes a MATCH.
func eachFTSQuery(q string, run func(match string) error) error {
	q = norm.NFC.String(strings.TrimSpace(q))
	var err error
	for _, match := range []string{ftsPrefixQuery(q), ftsPlainQuery(q), `"` + strings.ReplaceAll(q, `"`, `""`) + `"`} {
		if match == "" {
			continue
		}
		if err = run(match); err == nil {
			return nil
		}
	}
	return err
}

// ftsTermQueries is one bare search term as FTS5 phrases: a wholly-CJK term
// of two or more runes → quoted bigram phrases (AND of exact 2-grams);
// anything else → the quoted prefix form. Mixed-script terms (결제API) take
// the prefix form — only wholly CJK terms are indexed as bigrams.
func ftsTermQueries(t string) []string {
	if isCJKTerm(t) && utf8.RuneCountInString(t) >= 2 {
		out := make([]string, 0, 2) // most real terms are 2–3 runes
		for _, bg := range cjkBigrams(t) {
			out = append(out, `"`+strings.ReplaceAll(bg, `"`, `""`)+`"`)
		}
		return out
	}
	return []string{`"` + strings.ReplaceAll(t, `"`, `""`) + `"*`}
}

func (db *DB) search(ctx context.Context, match, rawQuery string, limit int) (SearchResult, error) {
	res := SearchResult{Keys: []string{}, Pages: []PageLite{}, Matches: map[string]SearchMatch{}}
	// Two-pass: the inner query resolves only rowid+bm25+LIMIT (the MATCH/rank
	// scan we have to pay). Snippets, comment concat, and body_text run on at
	// most `limit` rows. Column hits used to be three correlated
	// EXISTS(... MATCH 'title : …') probes — on a contentless FTS those re-scan
	// the prefix posting list per returned row (GDK-166: ~75 ms × 3 × limit
	// for q="p" on 20k). Field attribution is the same prefix test in Go on
	// the source text we already fetch for snippets.
	// items_fts is contentless (content=''): Open always rebuilds it that way
	// (repairItemsFTS) and the only path that reaches this query is through
	// Open, so FTS5 snippet()/highlight() would always return NULL. The plain
	// snippet is built from the source text we already fetch, which also lets
	// the outer query drop the items_fts join the snippet() calls needed —
	// `it` joins on ranked.rowid directly (GDK-920).
	rank := ftsRankSQL()
	err := each(ctx, db.sql, `
		SELECT it.kind, COALESCE(it.key, ''), COALESCE(it.title, ''),
		       COALESCE(it.author, ''), COALESCE(it.author_id, ''), COALESCE(it.updated_at, ''), COALESCE(it.url, ''),
		       COALESCE(p.space_key, ''), COALESCE(sp.name, ''), COALESCE(sp.homepage_id, ''), COALESCE(p.parent_id, ''),
		       COALESCE(p.version, 0), COALESCE(p.excerpt, ''), COALESCE(p.labels, '[]'),
		       COALESCE(ir.labels, p.labels, '[]'),
		       COALESCE(it.body_text, ''),
		       COALESCE((SELECT group_concat(c.body_text, char(10)) FROM comments c WHERE c.item_id = it.id), ''),
		       ranked.rank
		FROM (
			SELECT rowid, `+rank+` AS rank
			FROM items_fts
			WHERE items_fts MATCH ?
			ORDER BY `+rank+`
			LIMIT ?
		) ranked
		JOIN items it ON it.rowid = ranked.rowid
		LEFT JOIN issues_raw ir ON ir.item_id = it.id
		LEFT JOIN pages p ON p.item_id = it.id
		LEFT JOIN spaces sp ON sp.source_id = it.source_id AND sp.key = p.space_key
		ORDER BY ranked.rank`,
		func(rows *sql.Rows) error {
			var kind, key, title, author, authorID, updatedAt, url, spaceKey, spaceName, spaceHomepageID, parentID, excerpt, labels string
			var version int
			var labelsAll, bodyText, commentsText string
			var score float64
			if err := rows.Scan(&kind, &key, &title, &author, &authorID, &updatedAt, &url,
				&spaceKey, &spaceName, &spaceHomepageID, &parentID, &version, &excerpt, &labels,
				&labelsAll,
				&bodyText, &commentsText,
				&score); err != nil {
				return err
			}
			labelsText := FTSLabelsText(labelsAll)
			matchTitle := norm.NFC.String(title)
			labelsText, bodyText, commentsText = norm.NFC.String(labelsText), norm.NFC.String(bodyText), norm.NFC.String(commentsText)
			switch kind {
			case "issue":
				if key != "" {
					res.Keys = append(res.Keys, key)
				}
			case "page":
				res.Pages = append(res.Pages, PageLite{
					Key: key, Title: title, SpaceKey: spaceKey, SpaceName: spaceName,
					SpaceHomepageID: spaceHomepageID,
					ParentID:        parentID, Author: author, AuthorID: authorID, UpdatedAt: updatedAt,
					Version: version, URL: url, Excerpt: excerpt, Labels: parseArray(&labels),
				})
			}
			if key != "" {
				res.ftsHits = append(res.ftsHits, ftsHit{kind: kind, key: key, score: score})
				if m, ok := resolveSearchMatch(
					matchTitle, labelsText, bodyText, commentsText, rawQuery,
					ftsColumnPrefixHit(matchTitle, rawQuery),
					ftsColumnPrefixHit(labelsText, rawQuery),
					ftsColumnPrefixHit(bodyText, rawQuery),
					ftsColumnPrefixHit(commentsText, rawQuery),
				); ok {
					res.Matches[key] = m
				}
			}
			return nil
		}, match, limit)
	res.Total = len(res.Keys) + len(res.Pages)
	return res, err
}

// resolveSearchMatch picks the winning field (title > labels > body >
// comment — the bm25 weight order) and a plain-text snippet built as a window
// around the query token in the source text. items_fts is contentless
// (GDK-920), so there is no FTS snippet() to prefer — the column-filter hits
// alone decide the field. A stem-only hit (porter matched payments against
// payment) takes the default branch and is omitted rather than guessed at,
// the same precision lock English mid-token matches already sit under.
func resolveSearchMatch(
	title, labels, body, comments, rawQuery string,
	titleHit, labelsHit, bodyHit, commentHit bool,
) (SearchMatch, bool) {
	switch {
	case titleHit:
		return SearchMatch{Field: "title", Snippet: makeSearchSnippet(title, rawQuery)}, true
	case labelsHit:
		return SearchMatch{Field: "labels", Snippet: makeSearchSnippet(labels, rawQuery)}, true
	case bodyHit:
		return SearchMatch{Field: "body", Snippet: makeSearchSnippet(body, rawQuery)}, true
	case commentHit:
		return SearchMatch{Field: "comment", Snippet: makeSearchSnippet(comments, rawQuery)}, true
	default:
		// Overall MATCH hit without a per-column signal — omit rather than guess.
		return SearchMatch{}, false
	}
}

// makeSearchSnippet returns a ~120-rune plain window around the first query
// token found in text, or the front of the text when no token hits.
func makeSearchSnippet(text, rawQuery string) string {
	text = normalizeWhitespace(text)
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= searchSnippetRunes {
		return text
	}
	// Lowered rune by rune, so an offset into lower is an offset into runes;
	// strings.ToLower can change the length.
	lower := strings.Map(unicode.ToLower, text)
	startRune, matchRunes := -1, 0
	for _, tok := range snippetTokens(rawQuery) {
		tok = strings.Map(unicode.ToLower, tok)
		i := strings.Index(lower, tok)
		if i < 0 {
			continue
		}
		if at := utf8.RuneCountInString(lower[:i]); startRune < 0 || at < startRune {
			startRune, matchRunes = at, utf8.RuneCountInString(tok)
		}
	}
	if startRune < 0 {
		return string(runes[:searchSnippetRunes])
	}
	pad := (searchSnippetRunes - matchRunes) / 2
	if pad < 0 {
		pad = 0
	}
	start := startRune - pad
	if start < 0 {
		start = 0
	}
	end := start + searchSnippetRunes
	if end > len(runes) {
		end = len(runes)
		start = end - searchSnippetRunes
		if start < 0 {
			start = 0
		}
	}
	snip := string(runes[start:end])
	if start > 0 {
		snip = "…" + snip
	}
	if end < len(runes) {
		snip = snip + "…"
	}
	return snip
}

// ftsColumnPrefixHit reports whether text would satisfy a column-filtered
// MATCH for rawQuery (AND of snippet tokens, each as a token prefix). A CJK
// token of two or more runes additionally counts bigram containment as a hit:
// that is exactly what the cjk_bigram column indexes, and without this a
// mid-compound row takes the omit branch in resolveSearchMatch and loses its
// field/snippet (0009 §3a.9). English mid-token matches stay non-hits on
// purpose — the precision lock. Used instead of EXISTS(... MATCH 'title : …')
// so field attribution does not re-scan the FTS prefix posting list per
// returned row.
func ftsColumnPrefixHit(text, rawQuery string) bool {
	toks := snippetTokens(rawQuery)
	if len(toks) == 0 || text == "" {
		return false
	}
	for _, tok := range toks {
		if ftsHasTokenPrefix(text, tok) {
			continue
		}
		if ftsHasCJKBigrams(text, tok) {
			continue
		}
		return false
	}
	return true
}

// ftsHasCJKBigrams reports whether text contains every overlapping bigram of
// tok as a substring, mirroring what a cjk_bigram MATCH can hit. tok must be
// a wholly-CJK term of two or more runes; everything else returns false.
func ftsHasCJKBigrams(text, tok string) bool {
	if !isCJKTerm(tok) || utf8.RuneCountInString(tok) < 2 {
		return false
	}
	lower := strings.ToLower(text)
	for _, bg := range cjkBigrams(tok) {
		if !strings.Contains(lower, bg) {
			return false
		}
	}
	return true
}

// ftsHasTokenPrefix is a unicode61-shaped scan: hyphen and other
// non-token runes split both sides, then the query tokens must appear
// consecutively (each as a prefix). "REL-140" therefore hits "See REL-140."
// (tokens rel+140) and "p" hits "payment" but not mid-token "Aperture".
func ftsHasTokenPrefix(text, prefix string) bool {
	qToks := ftsTokens(prefix)
	if len(qToks) == 0 {
		return false
	}
	textToks := ftsTokens(text)
	for i := 0; i+len(qToks) <= len(textToks); i++ {
		ok := true
		for j, q := range qToks {
			if !strings.HasPrefix(textToks[i+j], q) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// ftsTokens splits lowercased text on everything that is not a letter, digit
// or underscore — the same cut the FTS tokenizer makes, mirrored here so the
// snippet windows line up with what the index matched.
func ftsTokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_')
	})
}

// snippetTokens pulls plain search words out of a raw user query for windowing.
func snippetTokens(q string) []string {
	var out []string
	for _, t := range strings.Fields(q) {
		t = strings.Trim(t, `"()*`)
		if t == "" {
			continue
		}
		switch t {
		case "AND", "OR", "NOT", "NEAR":
			continue
		}
		out = append(out, t)
	}
	return out
}

// HasSource reports whether a sources row exists for id.
func (db *DB) HasSource(ctx context.Context, id string) (bool, error) {
	var n int
	err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM sources WHERE id = ?`, id).Scan(&n)
	return n > 0, err
}

// attachmentsOf reads one item's attachments, issue and page alike (GDK-1541).
// Never nil: a detail answers [] and not null.
func (db *DB) attachmentsOf(ctx context.Context, itemID string) ([]DetailAttachment, error) {
	out := []DetailAttachment{}
	err := each(ctx, db.sql, `
		SELECT id, COALESCE(external_id,''), COALESCE(filename,''), COALESCE(mime_type,''),
		       COALESCE(size,0), COALESCE(author,''), COALESCE(author_id,''), COALESCE(created_at,''),
		       COALESCE(url,'')
		FROM attachments WHERE item_id = ? ORDER BY created_at, id`,
		func(rows *sql.Rows) error {
			var a DetailAttachment
			if err := rows.Scan(&a.ID, &a.ExternalID, &a.Filename, &a.MimeType, &a.Size, &a.Author, &a.AuthorID, &a.CreatedAt, &a.URL); err != nil {
				return err
			}
			out = append(out, a)
			return nil
		}, itemID)
	return out, err
}

// each is the query-rows-and-scan boilerplate, once.
func each(ctx context.Context, db *sql.DB, query string, scan func(*sql.Rows) error, args ...any) error {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// SprintRowWithCount is one sprint plus how many mirrored issues sit in it,
// split by status category so a reader can draw progress without holding the
// issues (GDK-1709). Done + InProgress + Todo always equals IssueCount: Todo
// is the remainder, not a fourth COUNT, so a mirror carrying a category
// outside the three lands in "to do" instead of vanishing from the bar.
//
// Points/DonePoints are the story-point sums when the workspace maps a
// `story_points` alias (config custom fields) and nil when it does not — a
// zero would read as "nobody estimated", which is a different answer from
// "this origin has no points at all".
type SprintRowWithCount struct {
	ID         int64  `json:"id"`
	BoardID    int64  `json:"board_id"`
	Name       string `json:"name"`
	Goal       string `json:"goal"`
	State      string `json:"state"`
	StartAt    string `json:"start_at,omitempty"`
	EndAt      string `json:"end_at,omitempty"`
	IssueCount int    `json:"issue_count"`
	Done       int    `json:"done"`
	InProgress int    `json:"in_progress"`
	Todo       int    `json:"todo"`

	Points     *float64 `json:"points,omitempty"`
	DonePoints *float64 `json:"done_points,omitempty"`
}

// Sprints lists the mirror's sprints, active first, then future, then closed
// — the order a person reads a sprint list in (GDK-1654). Ordering is by the
// stored lowercase state, never a display name.
func (db *DB) Sprints(ctx context.Context) ([]SprintRowWithCount, error) {
	// The counts are correlated subqueries over the same predicate the total
	// uses, keyed on status_category — never a display name, which is empty
	// on a Korean-language site (CLAUDE.md). Points come from the aliased
	// custom blob; SUM over no estimated issue is SQL NULL, which is exactly
	// the "no points here" the pointer preserves.
	rows, err := db.sql.QueryContext(ctx, `
		SELECT s.id, COALESCE(s.board_id, 0), s.name, s.goal, s.state,
		       COALESCE(s.start_at, ''), COALESCE(s.end_at, ''),
		       (SELECT COUNT(*) FROM issues_raw i WHERE i.sprint_id = s.id),
		       (SELECT COUNT(*) FROM issues_raw i WHERE i.sprint_id = s.id AND i.status_category = 'done'),
		       (SELECT COUNT(*) FROM issues_raw i WHERE i.sprint_id = s.id AND i.status_category = 'inprogress'),
		       (SELECT SUM(CAST(json_extract(i.custom, '$.story_points') AS REAL))
		          FROM issues_raw i WHERE i.sprint_id = s.id),
		       (SELECT SUM(CAST(json_extract(i.custom, '$.story_points') AS REAL))
		          FROM issues_raw i WHERE i.sprint_id = s.id AND i.status_category = 'done')
		FROM sprints s
		ORDER BY CASE s.state WHEN 'active' THEN 0 WHEN 'future' THEN 1 ELSE 2 END,
		         s.start_at DESC, s.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SprintRowWithCount{}
	for rows.Next() {
		var s SprintRowWithCount
		if err := rows.Scan(&s.ID, &s.BoardID, &s.Name, &s.Goal, &s.State, &s.StartAt, &s.EndAt,
			&s.IssueCount, &s.Done, &s.InProgress, &s.Points, &s.DonePoints); err != nil {
			return nil, err
		}
		// The remainder, so the three always add up to the total.
		s.Todo = s.IssueCount - s.Done - s.InProgress
		if s.Todo < 0 {
			s.Todo = 0
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// KeysInSprint lists the mirrored issue keys in one sprint.
func (db *DB) KeysInSprint(ctx context.Context, sprintID int64) ([]string, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT key FROM issues_raw WHERE sprint_id = ? ORDER BY key`, sprintID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanStrings(rows)
}

// BoardRowWithSprints is one mirrored board. `HasSprints` says whether the board can
// answer a sprint-cut report (GDK-1713) — a board with no dated sprint is
// not a choice a retro picker should offer.
type BoardRowWithSprints struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	ProjectKey string `json:"project_key,omitempty"`
	HasSprints bool   `json:"has_sprints"`
}

// Boards lists the mirror's boards by id, with the sprint-bearing flag the
// retro's board picker keys on. The sprint predicate is the same one
// retro.SprintBuckets uses to decide the report is ambiguous — a dated
// sprint on this board — so the picker offers exactly the boards the report
// would have accepted, and not one more.
func (db *DB) Boards(ctx context.Context) ([]BoardRowWithSprints, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT b.id, b.name, b.type, b.project_key,
		       EXISTS (SELECT 1 FROM sprints s
		               WHERE s.source_id = b.source_id AND s.board_id = b.id
		                 AND s.start_at IS NOT NULL AND s.start_at != '')
		FROM boards b
		ORDER BY b.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BoardRowWithSprints{}
	for rows.Next() {
		var b BoardRowWithSprints
		if err := rows.Scan(&b.ID, &b.Name, &b.Type, &b.ProjectKey, &b.HasSprints); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// SprintRows answers one source's sprints as ReplaceAgile takes them, so a
// pass that could not read a board can put its rows back unchanged.
func (db *DB) SprintRows(ctx context.Context, sourceID string) ([]SprintRow, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT id, COALESCE(board_id, 0), name, COALESCE(goal, ''), COALESCE(state, ''),
		       COALESCE(start_at, ''), COALESCE(end_at, ''), COALESCE(complete_at, ''),
		       COALESCE(activated_at, ''), COALESCE(external_id, '')
		FROM sprints WHERE source_id = ? ORDER BY id`, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SprintRow
	for rows.Next() {
		var s SprintRow
		if err := rows.Scan(&s.ID, &s.BoardID, &s.Name, &s.Goal, &s.State,
			&s.StartAt, &s.EndAt, &s.CompleteAt, &s.ActivatedAt, &s.ExternalID); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SprintStates answers each mirrored sprint's state by id for one source —
// what the sync pass compares a fetched issue's own sprint against to decide
// whether the sprint listing needs reading again.
func (db *DB) SprintStates(ctx context.Context, sourceID string) (map[int64]string, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT id, state FROM sprints WHERE source_id = ?`, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, err
		}
		out[id] = state
	}
	return out, rows.Err()
}
