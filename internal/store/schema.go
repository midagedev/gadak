package store

// migrations are applied in order and the index+1 is the schema version. A
// released migration is never edited; a schema change is a new entry at the end
// plus a documented row in specs/000-product/data-model.md.
var migrations = []string{schemaV1, schemaV2, schemaV3, schemaV4, schemaV5, schemaV6, schemaV7, schemaV8, schemaV9, schemaV10, schemaV11, schemaV12, schemaV13, schemaV14, schemaV15, schemaV16, schemaV17, schemaV18, schemaV19, schemaV20, schemaV21, schemaV22, schemaV23, schemaV24, schemaV25, schemaV26, schemaV27, schemaV28, schemaV29, schemaV30, schemaV31, schemaV32, schemaV33, schemaV34, schemaV35, schemaV36, schemaV37, schemaV38, schemaV39, schemaV40, schemaV41, schemaV42, schemaV43, schemaV44, schemaV45, schemaV46, schemaV47, schemaV48, schemaV49, schemaV50, schemaV51, schemaV52, schemaV53, schemaV54, schemaV55, schemaV56, schemaV57, schemaV58, schemaV59}

// MirrorSchemaVersion is the mirror schema level this build writes
// (len(migrations)) — the head of a have/head pair. `gadak doctor` prints it
// beside the file's own stamp so a dev-build refusal names both sides
// without a second command (GDK-1967); issuetap.PersistSchemaVersion is the
// persist side's twin.
func MirrorSchemaVersion() int { return len(migrations) }

// itemsFTSCreate is the canonical items_fts DDL, spliced into schemaV1 so a
// fresh database is born matching it (GDK-444: an inline copy in V1 lagged at
// three columns and every new mirror's first Open logged a rebuild). Editing
// V1 is safe precisely because migrations never re-run: an existing database
// keeps whatever V1 gave it and converges through repairItemsFTS, and a
// pre-v25 binary cannot open a v29 file at all (user_version gate). It is the
// single owner of the shape every writable mirror must have:
// contentless_delete=1 is what lets writeFTS replace rows with DELETE, and
// Open (fts_repair.go) checks live DDL against this statement and rebuilds
// the index when a database carries a different shape (GDK-112; the
// committed fixtures carry it since GDK-1756, and the Datasette Lite strip
// happens on the published copy only, tools/hosted-demo). cjk_bigram
// (GDK-259) is filled by FTSCJKBigramColumn; leaving it out
// of any writer is the silent-miss trap. labels (GDK-1021) is the space-joined
// label list (FTSLabelsText) — issues and pages both carry labels, so the
// column is per-item, not per-projection. script_runs (GDK-1978) is the
// CJK-adjacent Latin/digit runs (FTSScriptRunsColumn) — the runs unicode61
// swallows into the CJK token before them; same silent-miss trap if a writer
// omits it. The porter wrapper (GDK-1021) keeps
// unicode61's token boundaries and adds English stemming: measured 2026-09-10
// the CJK bigram contract survives it (bigram phrases, one-rune prefixes and
// mixed-script tokens all unchanged) while payment↔payments-class queries stop
// missing — docs/decisions/0009 addendum has the measurement.
const itemsFTSCreate = `CREATE VIRTUAL TABLE items_fts USING fts5(
  title, labels, body_text, comments_text, cjk_bigram, script_runs,
  content='',
  contentless_delete=1,
  tokenize='porter unicode61 remove_diacritics 2'
);`

const schemaV1 = `
CREATE TABLE sources (
  id        TEXT PRIMARY KEY,
  kind      TEXT NOT NULL,
  base_url  TEXT,
  synced_at TEXT
);

CREATE TABLE items (
  id          TEXT PRIMARY KEY,
  source_id   TEXT NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
  kind        TEXT NOT NULL,
  external_id TEXT,
  key         TEXT,
  title       TEXT,
  body_text   TEXT,
  author      TEXT,
  author_id   TEXT,
  url         TEXT,
  created_at  TEXT,
  updated_at  TEXT,
  synced_at   TEXT
);
CREATE UNIQUE INDEX items_source_key ON items(source_id, key);
CREATE INDEX items_kind_updated ON items(kind, updated_at);
CREATE INDEX items_updated ON items(updated_at);
CREATE INDEX items_synced ON items(synced_at);

CREATE TABLE issues (
  item_id             TEXT PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
  key                 TEXT NOT NULL,
  project_key         TEXT,
  issue_type          TEXT,
  issue_type_id       TEXT,
  status              TEXT,
  status_id           TEXT,
  status_category     TEXT,
  priority            TEXT,
  priority_rank       INTEGER NOT NULL DEFAULT 0,
  assignee            TEXT,
  assignee_id         TEXT,
  assignee_email      TEXT,
  reporter            TEXT,
  reporter_id         TEXT,
  reporter_email      TEXT,
  parent_key          TEXT,
  labels              TEXT,
  components          TEXT,
  fix_versions        TEXT,
  affects_versions    TEXT,
  environment_text    TEXT,
  duedate             TEXT,
  resolution          TEXT,
  created_at          TEXT,
  updated_at          TEXT,
  status_changed_at   TEXT,
  resolved_at         TEXT,
  reopen_count        INTEGER NOT NULL DEFAULT 0,
  reopened_at         TEXT,
  assignee_changed_at TEXT,
  comment_count       INTEGER NOT NULL DEFAULT 0,
  description_adf     TEXT,
  custom              TEXT,
  raw                 TEXT
);
CREATE INDEX issues_project_category ON issues(project_key, status_category);
CREATE INDEX issues_assignee ON issues(assignee_id);
CREATE INDEX issues_updated ON issues(updated_at);
CREATE INDEX issues_category_updated ON issues(status_category, updated_at);
CREATE INDEX issues_reopen ON issues(reopen_count);
CREATE INDEX issues_key ON issues(key);

CREATE TABLE comments (
  id          TEXT PRIMARY KEY,
  item_id     TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  external_id TEXT,
  author      TEXT,
  author_id   TEXT,
  body_adf    TEXT,
  body_text   TEXT,
  created_at  TEXT,
  updated_at  TEXT
);
CREATE INDEX comments_item_created ON comments(item_id, created_at);

CREATE TABLE attachments (
  id          TEXT PRIMARY KEY,
  item_id     TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  external_id TEXT,
  filename    TEXT,
  mime_type   TEXT,
  size        INTEGER,
  author      TEXT,
  created_at  TEXT
);
CREATE INDEX attachments_item ON attachments(item_id);

CREATE TABLE changelog (
  id         TEXT PRIMARY KEY,
  item_id    TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  at         TEXT,
  author     TEXT,
  field      TEXT,
  from_value TEXT,
  from_id    TEXT,
  to_value   TEXT,
  to_id      TEXT
);
CREATE INDEX changelog_item_at ON changelog(item_id, at);
CREATE INDEX changelog_field_at ON changelog(field, at);

CREATE TABLE links (
  item_id    TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  type       TEXT NOT NULL,
  direction  TEXT NOT NULL,
  target_key TEXT NOT NULL,
  PRIMARY KEY (item_id, type, direction, target_key)
);

` + itemsFTSCreate + `

CREATE TABLE deleted_items (
  key        TEXT PRIMARY KEY,
  source_id  TEXT NOT NULL,
  deleted_at TEXT NOT NULL
);
CREATE INDEX deleted_items_at ON deleted_items(deleted_at);

CREATE TABLE saved_views (
  id         TEXT PRIMARY KEY,
  name       TEXT NOT NULL,
  config     TEXT NOT NULL,
  created_at TEXT,
  updated_at TEXT
);

CREATE TABLE watches (
  key        TEXT PRIMARY KEY,
  created_at TEXT
);

CREATE TABLE favorites (
  key        TEXT PRIMARY KEY,
  created_at TEXT
);

CREATE TABLE sync_state (
  source_id         TEXT PRIMARY KEY,
  watermark         TEXT,
  version           INTEGER NOT NULL DEFAULT 0,
  last_full_sync_at TEXT,
  last_error        TEXT,
  schema_version    INTEGER NOT NULL DEFAULT 0
);
`

// schemaV2 adds the plugin boundary. Writes come from outside this process, so
// there is no Go write path here on purpose — see data-model.md, `enrichments`.
const schemaV2 = `
CREATE TABLE enrichments (
  key        TEXT NOT NULL,
  kind       TEXT NOT NULL,
  payload    TEXT NOT NULL,
  source     TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (key, kind)
);
CREATE INDEX enrichments_kind ON enrichments(kind);
`

// schemaV3 adds two derived columns (rules in data-model.md): reopen_reason is
// the first comment written at or after the last reopen (a heuristic, not a
// Jira field), cloned_from is the key of the issue this one was cloned from.
// Existing rows backfill on the next full sync — Derive computes both.
const schemaV3 = `
ALTER TABLE issues ADD COLUMN reopen_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE issues ADD COLUMN cloned_from TEXT NOT NULL DEFAULT '';
`

// schemaV4 records which personal-feed events the local user has already seen.
// Events themselves are never stored: the feed is computed from the mirror at
// query time (changelog / comments / attachments / issue creates).
const schemaV4 = `
CREATE TABLE feed_reads (
  event_id TEXT PRIMARY KEY,
  read_at  TEXT NOT NULL
);
`

// schemaV5 adds retention instrumentation (first_sync_at / sync_count), an OS
// notification watermark separate from feed_reads, and the agent convenience
// view issues_full (title as summary without joining items).
const schemaV5 = `
ALTER TABLE sync_state ADD COLUMN first_sync_at TEXT;
ALTER TABLE sync_state ADD COLUMN sync_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sync_state ADD COLUMN last_notified_at TEXT;
CREATE VIEW issues_full AS
  SELECT it.title AS summary, i.*
  FROM issues i JOIN items it ON it.id = i.item_id;
`

// schemaV6 records per-day outbound Jira HTTP volume for rate-limit visibility.
// This is personal operational data (our process's call counts), not mirrored
// Jira content. Counters are flushed from the client after each sync cycle.
const schemaV6 = `
CREATE TABLE api_usage (
  day               TEXT PRIMARY KEY,
  requests          INTEGER NOT NULL DEFAULT 0,
  throttled         INTEGER NOT NULL DEFAULT 0,
  server_errors     INTEGER NOT NULL DEFAULT 0,
  retries           INTEGER NOT NULL DEFAULT 0,
  wait_ms           INTEGER NOT NULL DEFAULT 0,
  last_throttled_at TEXT
);
`

// schemaV7 records per-project fill counts for discovered custom field aliases
// (issues.custom after specs applied). Recomputed after discovery or full sync.
const schemaV7 = `
CREATE TABLE field_usage (
  project_key TEXT NOT NULL,
  alias       TEXT NOT NULL,
  filled      INTEGER NOT NULL,
  total       INTEGER NOT NULL,
  PRIMARY KEY (project_key, alias)
);
`

// schemaV8 keeps a short history of meaningful sync runs (changed something,
// was a full pass, or failed) so the UI can answer "what did sync actually do".
const schemaV8 = `
CREATE TABLE sync_runs (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  source_id   TEXT NOT NULL,
  kind        TEXT NOT NULL,           -- full | incremental (+reconcile suffix)
  started_at  TEXT NOT NULL,
  finished_at TEXT NOT NULL,
  fetched     INTEGER NOT NULL,
  changed     INTEGER NOT NULL,
  deleted     INTEGER NOT NULL,
  error       TEXT                     -- NULL on success
);
CREATE INDEX idx_sync_runs_source ON sync_runs(source_id, id DESC);
`

// schemaV9 adds the document projection for wiki pages (second source). Comments
// stay on the existing comments table; the spine is still items.
const schemaV9 = `
CREATE TABLE pages (
  item_id    TEXT PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
  space_key  TEXT NOT NULL,
  parent_id  TEXT NOT NULL DEFAULT '',
  version    INTEGER NOT NULL DEFAULT 1,
  status     TEXT NOT NULL DEFAULT 'current'
);
CREATE INDEX idx_pages_space ON pages(space_key);
`

// schemaV10 stores the original ADF body on the pages projection so detail
// rendering does not re-fetch Confluence (R2 read path).
const schemaV10 = `
ALTER TABLE pages ADD COLUMN body_adf TEXT NOT NULL DEFAULT '';
`

// schemaV11 stores issue hierarchy level and a derived epic_key. hierarchy_level
// is the source's tree rank (Jira: Epic=1, standard=0, sub-task=-1). epic_key is
// the key of the nearest hierarchy_level==1 ancestor via parent_key (NULL when
// none). Backfill walks raw JSON for level, then two-hop parent joins for epic.
// issues_full (v5) expands i.* at CREATE VIEW time and is not recreated here —
// a follow-up migration must rebuild the view if agents need the new columns
// through issues_full.
const schemaV11 = `
ALTER TABLE issues ADD COLUMN hierarchy_level INTEGER NOT NULL DEFAULT 0;
ALTER TABLE issues ADD COLUMN epic_key TEXT;
UPDATE issues SET hierarchy_level = COALESCE(json_extract(raw, '$.fields.issuetype.hierarchyLevel'), 0);
UPDATE issues SET epic_key = (
  SELECT CASE
    WHEN p.hierarchy_level = 1 THEN p.key
    WHEN gp.hierarchy_level = 1 THEN gp.key
  END
  FROM issues p
  LEFT JOIN issues gp ON gp.key = p.parent_key
  WHERE p.key = issues.parent_key
);
`

// schemaV12 rebuilds issues_full: the view expanded i.* at CREATE VIEW time
// (v5), so databases migrated past v11 were missing hierarchy_level and
// epic_key through the agent-facing view. Recreating re-expands the star.
const schemaV12 = `
DROP VIEW issues_full;
CREATE VIEW issues_full AS
  SELECT it.title AS summary, i.*
  FROM issues i JOIN items it ON it.id = i.item_id;
`

// schemaV13 adds labels on the pages projection (JSON string array, same shape
// as issues.labels). Empty is '[]', never NULL — filters use json_each.
const schemaV13 = `
ALTER TABLE pages ADD COLUMN labels TEXT NOT NULL DEFAULT '[]';
`

// schemaV14 mirrors wiki space metadata (key → human name). Cloud space keys
// are often opaque auto-generated strings; the UI displays name via a join.
// kind is the source type string ('global' | 'personal').
const schemaV14 = `
CREATE TABLE spaces (
  source_id TEXT NOT NULL,
  key       TEXT NOT NULL,
  name      TEXT NOT NULL DEFAULT '',
  kind      TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (source_id, key)
);
`

// schemaV15 adds a one-line body preview on the pages projection for document
// lists. FTS is contentless so plain text cannot be recovered from the index;
// excerpt is derived from body_adf (max 200 runes, whitespace-normalized) on
// upsert and backfilled for existing rows in the same migration transaction
// (see backfillPageExcerpts).
const schemaV15 = `
ALTER TABLE pages ADD COLUMN excerpt TEXT NOT NULL DEFAULT '';
`

// schemaV16 stores text-derived cross-references between items: page bodies
// that mention issue keys, and issue bodies/comments that mention wiki page
// URLs. Targets need not exist in the mirror (no FK on target_key). Readers
// join items and only surface live rows. Existing rows are backfilled in the
// same migration transaction (see backfillItemRefs).
const schemaV16 = `
CREATE TABLE item_refs (
  item_id     TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  target_kind TEXT NOT NULL,
  target_key  TEXT NOT NULL,
  via         TEXT NOT NULL,
  PRIMARY KEY (item_id, target_kind, target_key)
);
CREATE INDEX idx_item_refs_target ON item_refs(target_kind, target_key);
`

// schemaV17 stores each space's homepage content id (Confluence expand=homepage).
// The UI drops the trail segment whose key equals homepage_id so the space
// label is not repeated. Empty until a listing or per-space GET fills it.
const schemaV17 = `
ALTER TABLE spaces ADD COLUMN homepage_id TEXT NOT NULL DEFAULT '';
`

// schemaV18 mirrors named queries from a connector (Jira saved filters).
// Disposable: Jira is the record; a re-sync replaces the source's rows.
// Distinct from saved_views, which are authored in gadak.
const schemaV18 = `
CREATE TABLE source_queries (
  id           TEXT PRIMARY KEY,
  source_id    TEXT NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
  external_id  TEXT NOT NULL,
  name         TEXT NOT NULL,
  query_text   TEXT NOT NULL,
  config       TEXT NOT NULL,
  favourite    INTEGER NOT NULL DEFAULT 0,
  owner        TEXT,
  applied      TEXT,
  unsupported  TEXT,
  updated_at   TEXT
);
CREATE UNIQUE INDEX source_queries_ext ON source_queries(source_id, external_id);
CREATE INDEX source_queries_source ON source_queries(source_id, favourite, name);
`

// schemaV19 is the per-space incremental floor for wiki sync. NULL/empty means
// the space has not been backfilled yet and the next pass must fetch it in
// full. A space added after a broad sync must not inherit sync_state.watermark.
const schemaV19 = `
ALTER TABLE spaces ADD COLUMN watermark TEXT;
`

// schemaV20 adds account ids on changelog and attachment authors. Display
// names collide across people and change on rename; feed self-exclusion and
// later readers key on author_id when present, and fall back to author for
// rows migrated from v19 (NULL).
const schemaV20 = `
ALTER TABLE changelog ADD COLUMN author_id TEXT;
ALTER TABLE attachments ADD COLUMN author_id TEXT;
`

// schemaV21 stores Confluence page version-history stamps (never bodies).
// (item_id, number) is the PK so a re-collect upserts. message is a plain
// column for gadak sql; it is not added to items_fts (contentless, per-item).
const schemaV21 = `
CREATE TABLE page_versions (
  item_id     TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  number      INTEGER NOT NULL,
  created_at  TEXT,
  author_id   TEXT NOT NULL DEFAULT '',
  author_name TEXT NOT NULL DEFAULT '',
  message     TEXT NOT NULL DEFAULT '',
  minor_edit  INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (item_id, number)
);
CREATE INDEX idx_page_versions_at ON page_versions(item_id, created_at);
`

// schemaV22 adds issues.priority_id so list filters can key on the stable
// Jira priority id (names localize per account). Existing rows keep the
// empty string until the next sync rewrites them; the web filter still falls back to
// the display name for those rows and for legacy saved views. issues_full
// is rebuilt because it expanded i.* at CREATE VIEW time (v12) and would
// otherwise hide the new column from agents.
const schemaV22 = `
ALTER TABLE issues ADD COLUMN priority_id TEXT NOT NULL DEFAULT '';
DROP VIEW issues_full;
CREATE VIEW issues_full AS
  SELECT it.title AS summary, i.*
  FROM issues i JOIN items it ON it.id = i.item_id;
`

// schemaV23 rebuilds issues_full to expose description_text (items.body_text).
// The view expanded i.* at CREATE VIEW time (v22) and cannot grow an extra
// expression without a recreate. NULL body_text becomes the empty string.
const schemaV23 = `
DROP VIEW issues_full;
CREATE VIEW issues_full AS
  SELECT it.title AS summary, i.*, COALESCE(it.body_text, '') AS description_text
  FROM issues i JOIN items it ON it.id = i.item_id;
`

// schemaV24 stores the origin content URL on attachment rows. Jira leaves it
// empty (the proxy reconstructs site+/rest/api/3/attachment/content/+id).
// Linear stores the URL the GraphQL node returned, verbatim.
const schemaV24 = `
ALTER TABLE attachments ADD COLUMN url TEXT;
`

// schemaV25 grows items_fts by the cjk_bigram column (CJK mid-compound
// search, GDK-259 / docs/decisions/0009). The DDL change itself is owned by
// itemsFTSCreate: repairItemsFTS rebuilds the index at Open when the stored
// CREATE differs, and that rebuild — not this statement — is the migration
// for databases created before the column existed. (Fresh databases get the
// four-column table straight from schemaV1, which splices itemsFTSCreate —
// GDK-444.) This entry exists so PRAGMA user_version (and with it
// sync_state.schema_version) moves to the documented level; the body is a
// no-op on purpose.
const schemaV25 = `SELECT 1`

// schemaV26 moves personal state out of the mirror (GDK-105): saved_views,
// watches, favorites and feed_reads now live in local.db (localSchemaV4), and
// every read and write goes there (write.go, feed.go). This migration copies
// whatever the mirror still holds across the file boundary. It runs on an
// Open() connection, where the driver hook has already ATTACHed local.db as
// `local` — and EnsureLocal has run before migrate() (see Open), so the
// localSchemaV4 tables exist by the time these INSERTs execute. When they do
// not (unattachable local.db), migrate() holds the mirror at
// personalStateCopyVersion - 1 rather than fail: see store.migrate.
//
// The mirror-side tables are deliberately NOT dropped here. The mirror is WAL
// and local.db is not, so a cross-file transaction has no inter-file atomicity
// to lean on: a crash between the two file commits can land user_version
// without the copy. INSERT OR IGNORE makes re-running the copy safe (and the
// upgrade test re-executes this statement to prove it — rewinding
// user_version stopped being a way to replay it once a later migration added
// a column, since ALTER TABLE ADD COLUMN is not re-runnable), and the source rows staying
// behind means that crash window loses nothing. From this version on the
// mirror-side tables are frozen leftovers that no code path reads or writes;
// schemaV38 (GDK-824) is the later release that drops them, now that every
// install has migrated.
const schemaV26 = `
INSERT OR IGNORE INTO local.saved_views (id, name, config, created_at, updated_at)
  SELECT id, name, config, created_at, updated_at FROM saved_views;
INSERT OR IGNORE INTO local.watches (key, created_at) SELECT key, created_at FROM watches;
INSERT OR IGNORE INTO local.favorites (key, created_at) SELECT key, created_at FROM favorites;
INSERT OR IGNORE INTO local.feed_reads (event_id, read_at) SELECT event_id, read_at FROM feed_reads;
`

// schemaV27 adds issues.resolution_id so queries can key on the stable Jira
// resolution id (names localize per account — 완료 vs Done). Existing rows
// keep the empty string until the next sync rewrites them; the migration
// does not backfill from changelog, because the mirror is a cache and the
// origin is the record (same contract as v22 priority_id). issues_full is
// rebuilt because it expanded i.* at CREATE VIEW time (v12, v22, v23) and
// would otherwise hide the new column from agents. The SELECT keeps v23's
// description_text expression.
const schemaV27 = `
ALTER TABLE issues ADD COLUMN resolution_id TEXT NOT NULL DEFAULT '';
DROP VIEW issues_full;
CREATE VIEW issues_full AS
  SELECT it.title AS summary, i.*, COALESCE(it.body_text, '') AS description_text
  FROM issues i JOIN items it ON it.id = i.item_id;
`

// schemaV28 adds comments.visibility_type, visibility_value, and jsd_public so
// restricted Jira comments (visibility.role/group) and JSM internal comments
// (jsdPublic) are distinguishable in the mirror. Existing rows keep ” / ” /
// NULL until the next sync rewrites them; the migration does not backfill,
// because the mirror is a cache and the origin is the record (same contract
// as v22 priority_id and v27 resolution_id). comments is not selected by any
// view (issues_full is items+issues only), so no view rebuild.
const schemaV28 = `
ALTER TABLE comments ADD COLUMN visibility_type  TEXT NOT NULL DEFAULT '';
ALTER TABLE comments ADD COLUMN visibility_value TEXT NOT NULL DEFAULT '';
ALTER TABLE comments ADD COLUMN jsd_public INTEGER;
`

// schemaV29 adds dev_links (GDK-497): the development-panel pull-request
// links the origin holds for an issue — Jira's dev-status on a connected
// workspace, issuetap's on a built-in one. Rows live and die with the
// issue rewrite when a DevLinksUpdate is present: a successful empty
// list drains, a fetch error cannot construct the update so existing
// rows stay (GDK-536 / GDK-580).
// Built-in / issuetap always fetches; Cloud keeps the DevStatus opt-in.
// url is the idempotent key per issue, matching both origins' upsert rule.
const schemaV29 = `
CREATE TABLE dev_links (
  item_id     TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  kind        TEXT NOT NULL DEFAULT 'pullrequest',
  external_id TEXT NOT NULL DEFAULT '',
  url         TEXT NOT NULL,
  title       TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL DEFAULT '',
  updated_at  TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (item_id, url)
);
CREATE INDEX dev_links_item ON dev_links(item_id);
`

// schemaV30 adds issues.sprint_id / sprint_name / sprint_state (GDK-518):
// one projected sprint per issue. Existing rows stay NULL until the next
// sync rewrites them; the migration does not backfill, because the mirror
// is a cache and the origin is the record (same contract as v22 priority_id
// and v27 resolution_id). issues_full is rebuilt because SQLite expands i.*
// at CREATE VIEW time (v12, v22, v23, v27) and would otherwise hide the
// new columns from agents. The SELECT keeps v23's description_text
// expression.
const schemaV30 = `
ALTER TABLE issues ADD COLUMN sprint_id INTEGER;
ALTER TABLE issues ADD COLUMN sprint_name TEXT;
ALTER TABLE issues ADD COLUMN sprint_state TEXT;
CREATE INDEX issues_sprint ON issues(sprint_id) WHERE sprint_id IS NOT NULL;
DROP VIEW issues_full;
CREATE VIEW issues_full AS
  SELECT it.title AS summary, i.*, COALESCE(it.body_text, '') AS description_text
  FROM issues i JOIN items it ON it.id = i.item_id;
`

// schemaV31 adds the project version catalog and issues.fix_version_ids
// (GDK-532). The origin already sends fixVersions as id+name pairs; ingest
// stored only names, so a rename broke joins and released/releaseDate never
// reached the mirror. Join versions on id, never on name. Existing
// fix_versions (name JSON array) keeps its 0.x recipe meaning; the new
// column is the same-order id array. Existing rows stay NULL until the
// next sync rewrites them — no backfill; the mirror is a cache (same
// contract as v22 priority_id, v27 resolution_id, v30 sprint_*).
// issues_full is rebuilt because SQLite expands i.* at CREATE VIEW time
// (v12, v22, v23, v27, v30).
const schemaV31 = `
CREATE TABLE versions (
  id           TEXT PRIMARY KEY,
  project_key  TEXT NOT NULL,
  name         TEXT NOT NULL,
  released     INTEGER NOT NULL DEFAULT 0,
  archived     INTEGER NOT NULL DEFAULT 0,
  release_date TEXT
);
CREATE INDEX versions_project ON versions(project_key);
ALTER TABLE issues ADD COLUMN fix_version_ids TEXT;
DROP VIEW issues_full;
CREATE VIEW issues_full AS
  SELECT it.title AS summary, i.*, COALESCE(it.body_text, '') AS description_text
  FROM issues i JOIN items it ON it.id = i.item_id;
`

// schemaV32 adds issues.security_level_id / security_level so a restricted
// issue is distinguishable from an unrestricted one in the mirror (GDK-519).
// The credential already cannot see issues outside its levels — those never
// enter the mirror — so this is not a read bypass. What it is: an issue that
// IS restricted and IS visible looks public without these columns, and an
// agent can quote it in a commit message with no warning. Id is the key
// (names localize); the name is display-only. Existing rows stay NULL until
// the next sync rewrites them — no backfill; the mirror is a cache (same
// contract as v22 priority_id, v27 resolution_id, v30 sprint_*, v31
// fix_version_ids). issues_full is rebuilt because SQLite expands i.* at
// CREATE VIEW time (v12, v22, v23, v27, v30, v31).
const schemaV32 = `
ALTER TABLE issues ADD COLUMN security_level_id TEXT;
ALTER TABLE issues ADD COLUMN security_level TEXT;
DROP VIEW issues_full;
CREATE VIEW issues_full AS
  SELECT it.title AS summary, i.*, COALESCE(it.body_text, '') AS description_text
  FROM issues i JOIN items it ON it.id = i.item_id;
`

// schemaV33 adds dev_links author / actor / actor_name / branch (GDK-589):
// the axes a pull-request link carries besides its state. author is the PR's
// author — the GitHub login on a scan, Cloud's author.name on a mirrored
// panel. actor/actor_name are who WROTE the link (issuetap's
// X-Issuetap-Actor accountId + display name; empty on Cloud, which has no
// such concept). author and actor are different axes — a bot links a
// human's PR — and must never be folded into one column. branch is the PR
// head ref (Cloud's source.branch). Existing rows keep the empty string
// until the next sync rewrites them — no backfill; the mirror is a cache
// (same contract as v22 priority_id, v27 resolution_id, v30 sprint_*,
// v31 fix_version_ids, v32 security_level_*). dev_links is selected by no
// view, so no view rebuild.
const schemaV33 = `
ALTER TABLE dev_links ADD COLUMN author TEXT NOT NULL DEFAULT '';
ALTER TABLE dev_links ADD COLUMN actor TEXT NOT NULL DEFAULT '';
ALTER TABLE dev_links ADD COLUMN actor_name TEXT NOT NULL DEFAULT '';
ALTER TABLE dev_links ADD COLUMN branch TEXT NOT NULL DEFAULT '';
`

// schemaV34 caches the origin's status catalog. The changelog stores bare
// status ids, and the id -> category map lived only in each sync pass's
// memory (Batch.Categories), so a history walk could only resolve the ids
// that happen to be some issue's *current* status (GDK-591: an issue
// claimed then finished left its in-progress id unresolvable, and the
// wait/progress spans silently empty). This is origin reference data —
// rebuilt by the next sync, never time-in-status values, which
// data-model.md keeps deliberately absent.
const schemaV34 = `
CREATE TABLE status_catalog (
  source_id TEXT NOT NULL,
  status_id TEXT NOT NULL,
  category  TEXT NOT NULL,
  PRIMARY KEY (source_id, status_id)
);
`

// schemaV35 records the origin locale the jira source's display names were
// fetched under (GDK-597). The mirror caches localized names (issues.status,
// issue_type, …); sync is watermark-incremental, so a locale change with no
// origin mutation would otherwise leave the old language in place — a mixed
// mirror. The sync pass compares this column with the configured locale and
// rebuilds (full refetch) when they differ. NULL (pre-v35 mirror) reads as
// "": English, which is what those mirrors were fetched under — no spurious
// rebuild on upgrade. Built-in only: a connected workspace's language is
// the Atlassian account's, not this setting.
const schemaV35 = `
ALTER TABLE sync_state ADD COLUMN locale TEXT;
`

// schemaV36 caches the origin's account catalog (GDK-590). accountType rides
// on every user payload sync already reads — assignee, reporter, creator,
// comment/changelog/attachment authors — but the mirror stored none of it, so
// "which of these actors is a bot" was unanswerable offline. Rows arrive via
// IssueRecord.Users during UpsertIssues (same pattern as v34 status_catalog);
// the migration does not backfill, because the mirror is a cache and the
// origin is the record — a wipe costs one re-sync. account_type keeps the
// origin's spelling ("agent" for built-in issuetap actors, "app" for Cloud
// Connect); the bot judgement on those values lives in one function
// (jira.IsBotAccountType), never in SQL. issue_actors is the actor axis as a
// view: comments ∪ changelog ∪ dev_links, so "issues this account touched"
// needs no new table and stays live with the base rows.
const schemaV36 = `
CREATE TABLE users (
  source_id    TEXT NOT NULL,
  account_id   TEXT NOT NULL,
  name         TEXT NOT NULL DEFAULT '',
  email        TEXT NOT NULL DEFAULT '',
  account_type TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (source_id, account_id)
);
CREATE VIEW issue_actors AS
SELECT i.key AS issue_key, i.source_id AS source_id,
       c.author_id AS actor_id, c.author AS actor_name, 'comment' AS via
  FROM comments c JOIN items i ON i.id = c.item_id
 WHERE c.author_id != ''
UNION ALL
SELECT i.key, i.source_id, cl.author_id, cl.author, 'changelog'
  FROM changelog cl JOIN items i ON i.id = cl.item_id
 WHERE cl.author_id != ''
UNION ALL
SELECT i.key, i.source_id, d.actor, d.actor_name, 'dev_link'
  FROM dev_links d JOIN items i ON i.id = d.item_id
 WHERE d.actor != '';
`

// schemaV37 adds dev_links.environment (GDK-592): the target a deployment
// row names (production, staging, …). A dedicated column, not a slot in
// title — environment is kind data the origin keys on (a url-less
// deployment's id is environment:<name>), while title stays the row's
// human label; stuffing one into the other is the exact hack this schema
// refuses. The deployment/build rows' other axes already have homes: state
// rides status (the generic per-kind state column), the build number rides
// external_id. Existing rows keep the empty string until a write fills
// them — no backfill; the mirror is a cache (same contract as v33).
// dev_links is selected by no view, so no view rebuild.
const schemaV37 = `
ALTER TABLE dev_links ADD COLUMN environment TEXT NOT NULL DEFAULT '';
`

// schemaV38 (GDK-824) drops the frozen mirror-side leftovers of the v26 copy:
// saved_views, watches, favorites, feed_reads. v26 kept them so a crash
// between the two file commits of the copy could re-run it; every install
// has since migrated, and the leftovers now answer `gadak sql` queries that
// should have used the local. prefix with a migration-time snapshot or empty
// silence instead of the local.db truth — SQLite resolves an unprefixed name
// against main first, so the leftover shadowed the ATTACHed local.db tables.
// After the drop the unprefixed name falls through to local.*, the current
// truth. Accepted loss window: an install whose v26 copy was lost to that
// cross-file crash keeps nothing here; personal state is watches/views/
// read-marks and the mirror is a cache by contract. IF EXISTS because a
// manually cleaned file must not fail the migration.
const schemaV38 = `
DROP TABLE IF EXISTS saved_views;
DROP TABLE IF EXISTS watches;
DROP TABLE IF EXISTS favorites;
DROP TABLE IF EXISTS feed_reads;
`

// schemaV39 (GDK-1179) re-keys the per-item child tables on (item_id, id).
// A child row's id is only unique inside its item, and the mirror had been
// asserting the stronger thing. issuetap mints history/comment/attachment
// ids from in-memory counters seeded when the persist is opened, so two
// gadak processes writing at the same time mint the same id for different
// issues — and it is durable, in the origin's persist. With a global
// PRIMARY KEY the second issue's re-read failed forever ("UNIQUE constraint
// failed: changelog.id"), and so did the `gadak sync` the warning told the
// user to run. The delete side was already per item (`DELETE FROM changelog
// WHERE item_id = ?`), so this only makes the key match the writes.
// Copying is safe: the old PK could not have admitted a duplicate.
// issue_actors selects comments and changelog, so it is dropped up front and
// recreated verbatim at the end — otherwise the DROP TABLE fails on it, and
// ALTER ... RENAME would rewrite it under our feet.
const schemaV39 = `
DROP VIEW issue_actors;

CREATE TABLE changelog_new (
  id         TEXT NOT NULL,
  item_id    TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  at         TEXT,
  author     TEXT,
  field      TEXT,
  from_value TEXT,
  from_id    TEXT,
  to_value   TEXT,
  to_id      TEXT,
  author_id  TEXT,
  PRIMARY KEY (item_id, id)
);
INSERT INTO changelog_new SELECT id, item_id, at, author, field, from_value, from_id, to_value, to_id, author_id FROM changelog;
DROP TABLE changelog;
ALTER TABLE changelog_new RENAME TO changelog;
CREATE INDEX changelog_item_at ON changelog(item_id, at);
CREATE INDEX changelog_field_at ON changelog(field, at);

CREATE TABLE comments_new (
  id          TEXT NOT NULL,
  item_id     TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  external_id TEXT,
  author      TEXT,
  author_id   TEXT,
  body_adf    TEXT,
  body_text   TEXT,
  created_at  TEXT,
  updated_at  TEXT,
  visibility_type  TEXT NOT NULL DEFAULT '',
  visibility_value TEXT NOT NULL DEFAULT '',
  jsd_public  INTEGER,
  PRIMARY KEY (item_id, id)
);
INSERT INTO comments_new SELECT id, item_id, external_id, author, author_id, body_adf, body_text, created_at, updated_at, visibility_type, visibility_value, jsd_public FROM comments;
DROP TABLE comments;
ALTER TABLE comments_new RENAME TO comments;
CREATE INDEX comments_item_created ON comments(item_id, created_at);

CREATE TABLE attachments_new (
  id          TEXT NOT NULL,
  item_id     TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  external_id TEXT,
  filename    TEXT,
  mime_type   TEXT,
  size        INTEGER,
  author      TEXT,
  created_at  TEXT,
  author_id   TEXT,
  url         TEXT,
  PRIMARY KEY (item_id, id)
);
INSERT INTO attachments_new SELECT id, item_id, external_id, filename, mime_type, size, author, created_at, author_id, url FROM attachments;
DROP TABLE attachments;
ALTER TABLE attachments_new RENAME TO attachments;
CREATE INDEX attachments_item ON attachments(item_id);

CREATE VIEW issue_actors AS
SELECT i.key AS issue_key, i.source_id AS source_id,
       c.author_id AS actor_id, c.author AS actor_name, 'comment' AS via
  FROM comments c JOIN items i ON i.id = c.item_id
 WHERE c.author_id != ''
UNION ALL
SELECT i.key, i.source_id, cl.author_id, cl.author, 'changelog'
  FROM changelog cl JOIN items i ON i.id = cl.item_id
 WHERE cl.author_id != ''
UNION ALL
SELECT i.key, i.source_id, d.actor, d.actor_name, 'dev_link'
  FROM dev_links d JOIN items i ON i.id = d.item_id
 WHERE d.actor != '';
`

// personalStateCopyVersion is the migration level schemaV26 lands on. migrate
// holds a mirror whose local.db is unreachable one version below it so the
// copy re-runs later instead of refusing the open.
const personalStateCopyVersion = 26

// schemaV40 (GDK-1214) recomputes cloned_from from the links the mirror
// already holds: the derive had read the inward Cloners link (the origin's
// side) instead of the outward one (the clone's), so every mirrored value
// was on the wrong issue. Same predicate as store.clonedFrom, in SQL.
const schemaV40 = `
UPDATE issues SET cloned_from = COALESCE((
  SELECT l.target_key FROM links l
  WHERE l.item_id = issues.item_id
    AND l.direction = 'outward'
    AND lower(l.type) LIKE '%clone%'
  ORDER BY l.target_key LIMIT 1
), '');
`

// schemaV41 (GDK-1258) gives the intuitive name to the right relation: the
// physical Jira projection becomes issues_raw (internal — writes only, never
// documented as a query surface), and `issues` is now the items-joined view
// that used to be issues_full, so SELECT key, summary, status FROM issues is
// correct by construction. issues_full stays as a compatibility alias — it
// is one of the three 0.x promises (data-model.md). The old view is dropped
// before the rename so SQLite's RENAME does not rewrite its body first.
// NOTE for the next column migration: BOTH views expand their * at CREATE
// VIEW time (the v32 rule) — an ALTER TABLE issues_raw ADD COLUMN must
// recreate `issues` AND `issues_full`, in that order.
const schemaV41 = `
DROP VIEW issues_full;
ALTER TABLE issues RENAME TO issues_raw;
CREATE VIEW issues AS
  SELECT it.title AS summary, i.*, COALESCE(it.body_text, '') AS description_text
  FROM issues_raw i JOIN items it ON it.id = i.item_id;
CREATE VIEW issues_full AS SELECT * FROM issues;
`

// schemaV42 (GDK-1032) mirrors remote issue links — pointers at things
// outside the origin tracker. url is the identity a client dereferences
// (gadak://<workspace>/<KEY> rows hydrate from that workspace's own mirror,
// no network). Rows are replaced wholesale per issue on sync, the dev_links
// contract. No view rebuild: this is its own table, not an issues column.
const schemaV42 = `
CREATE TABLE remote_links (
  item_id      TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  id           TEXT NOT NULL,
  global_id    TEXT NOT NULL DEFAULT '',
  relationship TEXT NOT NULL DEFAULT '',
  url          TEXT NOT NULL,
  title        TEXT NOT NULL DEFAULT '',
  summary      TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (item_id, id)
);
CREATE INDEX remote_links_item ON remote_links(item_id);
`

// schemaV43 adds the flow layer: the questions docs/project/THEORY.md calls
// aging, cycle time, silence and readiness become column reads instead of
// changelog walks. started_at / cycle_hours / last_activity_at are Derive
// columns (derive.go) — backfilled for existing rows by backfillFlow, the
// same hook shape as v15/v16. open_blockers is recomputed by
// recomputeOpenBlockers (flow.go) — backfilled by its full sweep. link_types
// caches the origin's issue-link-type catalog the way status_catalog does,
// so "which link types block" is answered from the mirror, not by a live
// origin read. Both views are recreated (issues first) per the v41 NOTE:
// they expand * at CREATE VIEW time.
const schemaV43 = `
ALTER TABLE issues_raw ADD COLUMN started_at TEXT;
ALTER TABLE issues_raw ADD COLUMN cycle_hours REAL;
ALTER TABLE issues_raw ADD COLUMN last_activity_at TEXT;
ALTER TABLE issues_raw ADD COLUMN open_blockers INTEGER NOT NULL DEFAULT 0;

CREATE TABLE link_types (
  source_id TEXT NOT NULL,
  id        TEXT NOT NULL,
  name      TEXT NOT NULL,
  inward    TEXT NOT NULL DEFAULT '',
  outward   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (source_id, id)
);

DROP VIEW issues_full;
DROP VIEW issues;
CREATE VIEW issues AS
  SELECT it.title AS summary, i.*, COALESCE(it.body_text, '') AS description_text
  FROM issues_raw i JOIN items it ON it.id = i.item_id;
CREATE VIEW issues_full AS SELECT * FROM issues;
`

// schemaV44 (GDK-1400) gives sync_state the two facts the field diagnosis
// needed and could not get. scope_hash is the configured scope this source
// last mirrored under: the incremental floor is one watermark per source_id,
// not per project, so widening the scope leaves the new project's existing
// issues behind a cursor that already passed them. Comparing the signature on
// the store side catches every path that widens scope — `config set projects`,
// a hand-edited config.json, a copied workspace — instead of one command.
// NULL (a pre-v44 mirror) reads as "unrecorded" and forces nothing; the first
// pass after the upgrade records it.
//
// The reconcile_* columns are the last two-way reconcile's tally. They exist
// so `gadak status` can answer "does the mirror hold what the origin holds?"
// without a full pass — the question that took a second machine to answer in
// the field.
const schemaV44 = `
ALTER TABLE sync_state ADD COLUMN scope_hash TEXT;
ALTER TABLE sync_state ADD COLUMN reconcile_at TEXT;
ALTER TABLE sync_state ADD COLUMN reconcile_upstream_keys INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sync_state ADD COLUMN reconcile_missing_fetched INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sync_state ADD COLUMN reconcile_gone_deleted INTEGER NOT NULL DEFAULT 0;
`

// schemaV45 (GDK-1654) makes sprints and boards rows of their own. Until
// now a sprint was three denormalized columns on issues, projected from the
// gh-sprint custom field, so a sprint with no issues did not exist, and its
// goal and dates existed nowhere. The Agile REST API is the origin for both
// and — measured on Jira Server 11.3.11 against Cloud — answers the same
// shape on either Jira, which is what lets one sync fill these.
//
// state is the lowercase active|future|closed the queries are told to ask
// for, never a display name. The issues columns stay: sprint_id is the join,
// and sprint_name / sprint_state remain the answer for a mirror whose board
// list could not be read.
const schemaV45 = `
CREATE TABLE boards (
  source_id  TEXT NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
  id         INTEGER NOT NULL,
  name       TEXT NOT NULL DEFAULT '',
  type       TEXT NOT NULL DEFAULT '',
  project_key TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (source_id, id)
);

CREATE TABLE sprints (
  source_id    TEXT NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
  id           INTEGER NOT NULL,
  board_id     INTEGER,
  name         TEXT NOT NULL DEFAULT '',
  goal         TEXT NOT NULL DEFAULT '',
  state        TEXT NOT NULL DEFAULT '',
  start_at     TEXT,
  end_at       TEXT,
  complete_at  TEXT,
  activated_at TEXT,
  PRIMARY KEY (source_id, id)
);

CREATE INDEX sprints_board ON sprints(source_id, board_id);
CREATE INDEX sprints_state ON sprints(source_id, state);
`

// schemaV46 (GDK-1667) adds sprints.external_id — the origin's own sprint id
// verbatim. Jira has it from the start (the integer id was already it);
// Linear's cycle ids are UUIDs, which the integer column cannot hold, and
// the mirror derives the stored integer from the UUID (linear.SprintID) —
// the verbatim id is what the write path resolves back to a cycle by, and
// what makes the derive reproducible from origin data alone. The default is
// the empty string, so the ALTER is one statement on an existing mirror; the
// index serves the
// external-id → row lookup the write adapter does not need per key but the
// by-external-id debugging query does.
const schemaV46 = `
ALTER TABLE sprints ADD COLUMN external_id TEXT NOT NULL DEFAULT '';
CREATE INDEX sprints_external ON sprints(source_id, external_id);
`

// schemaV47 (GDK-1677) adds sync_progress — the mirror-owned "a first full
// sync is running" fact. Until now the only in-flight signal was an
// in-memory activity slot in the serve process, invisible to `gadak sql`,
// `status --json` and MCP clients; this table makes the pass itself the
// single owner. source_id matches sync_state's ids ('jira', 'confluence',
// 'linear'); first is 1 when the pass started with an empty watermark (what
// readers surface — a `--full` resync of a filled mirror writes 0 and shows
// nothing); updated_at is the heartbeat, touched with every committed page
// and on a timer between them, and the liveness window lives in sync_progress.go. No index: one row per
// source, primary-key scans.
const schemaV47 = `
CREATE TABLE sync_progress (
  source_id  TEXT PRIMARY KEY,
  first      INTEGER NOT NULL,
  started_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  fetched    INTEGER NOT NULL,
  total      INTEGER
);
`

// schemaV48 (GDK-1694) adds the sprint carry-over columns. The history was
// always in the mirror — Jira sends every sprint move in the changelog, and
// on one measured site it was the second most common field there — but under
// the site's own custom field id, so nothing could ask for it. With the field
// normalised to `sprint`, Derive counts the distinct sprints an issue has
// entered: carryover_count is that count minus one, and first_sprint_id /
// first_sprint_at say which sprint it first entered and when, which is what
// turns "was this added mid-sprint?" into a join against sprints.start_at.
// carryover_count is nullable on purpose: an origin with no changelog
// (Linear) must read NULL, not 0.
const schemaV48 = `
ALTER TABLE issues_raw ADD COLUMN carryover_count INTEGER;
ALTER TABLE issues_raw ADD COLUMN first_sprint_id INTEGER;
ALTER TABLE issues_raw ADD COLUMN first_sprint_at TEXT;
CREATE INDEX issues_carryover ON issues_raw(carryover_count);
`

// schemaV49 adds no column: it recomputes the reopen triple
// (reopen_count / reopened_at / reopen_reason) under the rule that grew an
// inprogress→new axis. On the mirror that reported the bug, 59% of real
// reopens were 'QA testing → Reopened' moves on a workflow whose resolved
// states sit in the inprogress category — rows the done-only rule stored as
// reopen_count = 0. The work is backfillFlow's (flow.go), the same single
// owner the v43 migration and the snapshot pipeline use, so a migrated
// mirror and a freshly synced one cannot disagree. The SELECT is a no-op
// statement the migration runner can exec: a migration with no DDL still has
// to advance user_version, which only running an entry does.
const schemaV49 = `
SELECT 1;
`

// schemaV50 (GDK-1021) grows items_fts by the labels column and wraps its
// tokenizer in porter. The DDL change itself is owned by itemsFTSCreate:
// repairItemsFTS rebuilds the index at Open when the stored CREATE differs,
// and that rebuild — not this statement — is the migration for databases
// created before either change (the v25 shape). This entry exists so PRAGMA
// user_version (and with it sync_state.schema_version) moves to the
// documented level; the body is a no-op on purpose.
const schemaV50 = `SELECT 1`

// schemaV51 (GDK-1449) adds the flagged/blocked columns. Jira's Flagged
// checkbox arrives in the changelog under the site's own custom field id —
// sprint's exact story — so sync normalises it to the stable name `flagged`
// (internal/sync changelogField, the id discovered from the field catalog by
// the field's own name, "Flagged") and Derive folds the set/clear
// transitions into two columns: blocked_hours, the closed intervals summed
// in hours, and blocked_since, the open interval's start. blocked_hours is
// nullable for the same reason carryover_count is: an origin with no
// changelog (Linear) cannot answer, and 0 would claim "never blocked" where
// the mirror means "cannot be read".
//
// Unlike v48 there is no migration-time normalisation of pre-existing rows:
// normalising sprint could join the changelog against the sprints the mirror
// already holds, but a checkbox has no such table to join against, and the
// option's display name ("Impediment" by default) is site configuration a
// migration must not guess on. Rows written before this version keep their
// per-site field id until their issue's next sync rewrites the changelog —
// a `--full` resync heals every row, and the columns stay honestly NULL/0
// for the ones not yet rewritten.
const schemaV51 = `
ALTER TABLE issues_raw ADD COLUMN blocked_hours REAL;
ALTER TABLE issues_raw ADD COLUMN blocked_since TEXT;
CREATE INDEX issues_blocked ON issues_raw(blocked_since);
`

// schemaV52 (GDK-1888) adds comments.parent_id, the wiki thread parent. NULL
// means the parent is unknown: every row written before this version, and
// every comment from an origin with no thread parent (Jira, Linear — flat
// lists — and the agent's own printouts). An empty string means a known
// top-level wiki comment; any other value is a wiki reply and names the
// parent comment's external id. The distinction is load-bearing in one
// direction only: NULL must never read as top-level, or a pre-v52 reply row
// masquerades as a top-level comment forever. There is no migration-time
// backfill for the same reason as v51's hold: no origin-side parent is
// knowable from the mirror alone.
//
// What actually heals NULL rows, scoped precisely (GDK-1910): the
// comments-backfill fetch fires only where a gate holds the comment base
// (PageTopCommentIDs flags the page unknown) and the search hit carries a
// children.comment expansion — the reconcile scan's shape, so only on
// origins that answer the children expansion. Confluence Cloud answers.
// issuetap's search hits emit no children key, so on the built-in wiki the
// backfill can never fire; those rows heal only via `gadak sync --full`,
// where the nil gate re-reads every body and the unchanged-compare reads
// parent_id (NULL is not the empty string) so the re-fetch commits. And the
// reconcile scan itself runs only under Watch — Options.Reconcile is set by
// the watch reconcile ticker alone (default 3600s), by no CLI verb.
const schemaV52 = `
ALTER TABLE comments ADD COLUMN parent_id TEXT;
`

// schemaV53 (GDK-1906) moves api_usage to local.db (localSchemaV12): the
// per-day outbound HTTP counters are this process's own operational data —
// origin-unregenerable — yet the disposable mirror held their only copy, so
// `rm gadak.db`, the documented recovery, deleted them. Same shape as the v26
// copy: this runs on an Open() connection, where the driver hook has already
// ATTACHed local.db as `local`, and EnsureLocal has run before migrate()
// (see Open), so the localSchemaV12 table exists by the time the INSERT
// executes. When it does not (unattachable local.db), migrate() holds the
// mirror at apiUsageCopyVersion - 1 rather than fail — see
// localCopyMigrations in store.go.
//
// The mirror-side table is deliberately NOT dropped here, the v26 rule: the
// mirror is WAL and local.db is not, so the copy's transaction has no
// inter-file atomicity to lean on — a crash between the two file commits can
// land user_version without the copy, and the source rows staying behind keep
// the re-run (user_version still short, the copy re-executes on the next
// Open) lossless. From this version on the mirror-side table is a frozen
// leftover that no code path reads or writes — AddAPIUsage and APIUsage go
// to local.api_usage — so its rows stop growing the moment the copy lands;
// the drop belongs to a later release (the schemaV38-for-v26 precedent).
// Until then an unprefixed `SELECT ... FROM api_usage` resolves main first
// and answers the frozen snapshot, not local.db's truth.
//
// INSERT OR IGNORE not touching existing day-rows is the correct merge for
// this table, not just re-run safety. day is the PRIMARY KEY and rows are
// cumulative counters, so the only conflict a re-run can meet is a local
// day-row written after the first copy ran — and that row is strictly more
// current than the mirror-side row, which froze at copy time because every
// write since goes to local. Overwriting it (REPLACE) would reset a running
// counter to migration-time values; ignoring keeps the newer sum. v26's
// tables got the same property for a weaker reason (a re-run cannot beat a
// newer local edit); here the counters make it load-bearing.
const schemaV53 = `
INSERT OR IGNORE INTO local.api_usage (day, requests, throttled, server_errors, retries, wait_ms, last_throttled_at)
  SELECT day, requests, throttled, server_errors, retries, wait_ms, last_throttled_at FROM api_usage;
`

// apiUsageCopyVersion is the migration level schemaV53 lands on. migrate
// holds a mirror whose local.db has no localSchemaV12 one version below it,
// the same hold personalStateCopyVersion takes for the v26 copy.
const apiUsageCopyVersion = 53

// schemaV54 grows items_fts by the script_runs column (Latin and digit runs
// glued to CJK, GDK-1978). The DDL change itself is owned by itemsFTSCreate:
// repairItemsFTS rebuilds the index at Open when the stored CREATE differs,
// and that rebuild — not this statement — is the migration for databases
// created before the column existed. This entry exists so PRAGMA user_version
// (and with it sync_state.schema_version) moves to the documented level; the
// body is a no-op on purpose.
//
// It is also the half GDK-1978 landed without, and the half that matters
// here. Two items_fts shapes both stamped 53 are indistinguishable to the
// version gate, so neither SchemaTooNewError nor RefuseForward fires and a
// release binary rebuilds the index down to five columns on open — which is
// GDK-1978's fix silently undone, with the same sentence unfindable in
// Japanese again and nothing said. v25 and v50 took this entry for the same
// reason; script_runs is the one that skipped it (GDK-1999).
const schemaV54 = `SELECT 1`

// schemaV55 (GDK-1890) makes deleted_items' primary key (source_id, key). The
// key alone was the PK, so a Confluence page id and an issue key that spelled
// the same string overwrote each other's tombstone, source_id included, and
// the issue delta could not tell whose tombstone it was handed. SQLite cannot
// alter a PK: create, copy, drop, rename, recreate the index. Rows keep their
// source_id; the old PK made (source_id, key) unique already, so the copy
// cannot conflict. The table is a mirror cache (90-day tombstones) and holds
// nothing the origin cannot regenerate. The stamp moves user_version, so
// SchemaTooNewError and RefuseForward treat a v55 file like any newer one.
const schemaV55 = `
CREATE TABLE deleted_items_v55 (
  key        TEXT NOT NULL,
  source_id  TEXT NOT NULL,
  deleted_at TEXT NOT NULL,
  PRIMARY KEY (source_id, key)
);
INSERT INTO deleted_items_v55 (key, source_id, deleted_at)
  SELECT key, source_id, deleted_at FROM deleted_items;
DROP TABLE deleted_items;
ALTER TABLE deleted_items_v55 RENAME TO deleted_items;
CREATE INDEX deleted_items_at ON deleted_items(deleted_at);
`

// schemaV56 indexes the two hierarchy columns. parent_key and
// epic_key had none, so every "children of X" read walked the whole issue
// table — and the sync write path asks exactly that on every batch
// (affectedEpicKeys: the batch's children and grandchildren, three walks).
// Measured on an 80,000-issue mirror: that one query took up to 1.8s per
// 100-issue batch, 800 batches in a first sync. Indexes only; no row
// changes, nothing the origin would need to regenerate.
//
// issues_status covers the status id -> category map (StatusCategories),
// which every single-issue read builds — `gadak issue` and the issue detail
// route — by asking for the distinct pairs across all issues. Without it
// that was a walk of the table: 62ms of a 120ms `gadak issue` on the same
// mirror, 7ms with it.
const schemaV56 = `
CREATE INDEX IF NOT EXISTS issues_parent ON issues_raw(parent_key) WHERE parent_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS issues_epic ON issues_raw(epic_key) WHERE epic_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS issues_status ON issues_raw(status_id, status_category);
`

// schemaV57 moves the three large documents out of the rows that are scanned.
//
// issues_raw carried description_adf and raw (the origin's JSON for the issue,
// tens of kilobytes on a real Jira site) in the middle of the row, and every
// column added since v32 sits after them. SQLite reads a row front to back:
// reaching epic_key, sprint_name or last_activity_at meant walking raw's
// overflow chain first, for every row. pages had the same shape — body_adf
// ahead of labels and excerpt, which every document list reads.
//
// The documents go to side tables keyed by item_id, so no later ALTER TABLE
// ADD COLUMN can put a column behind them again. The views keep every column
// name and its position: `issues` and `issues_full` still answer raw and
// description_adf, and `pages` becomes a view over pages_raw with body_adf
// where it was. Writes go to the tables — issues_raw
// and issue_bodies, pages_raw and page_bodies — never to the views.
//
// The views reach a document with a scalar subquery, not a join. SQLite
// drops an unused LEFT JOIN for a plain read but keeps it for an aggregate,
// and a view that contains one is materialised whole when it is the right
// side of someone else's LEFT JOIN (the search recipe joins pages that way).
// A subquery in the select list has neither problem: it runs only for a row
// whose document was asked for, and pages stays a one-table view the planner
// can flatten anywhere. schema_v57_test pins this with query plans.
//
// The copies join items: foreign keys are on, and one orphan projection row
// (possible in a file an older build wrote with them off) would otherwise
// fail the INSERT and lock that mirror out of every later open.
//
// The column list is spelled out, not i.*: a view expands * when it is
// created (the v32 rule), and the two joined columns have to land in the
// middle. An ALTER TABLE issues_raw ADD COLUMN must still rebuild the view,
// as before.
//
// This is the one migration that rewrites most of the file; migrate checks
// the disk before it starts, says so on stderr, and compacts the file after.
const schemaV57 = `
CREATE TABLE issue_bodies (
  item_id         TEXT PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
  description_adf TEXT,
  raw             TEXT
);
INSERT INTO issue_bodies (item_id, description_adf, raw)
  SELECT r.item_id, r.description_adf, r.raw
  FROM issues_raw r JOIN items it ON it.id = r.item_id;

CREATE TABLE page_bodies (
  item_id  TEXT PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
  body_adf TEXT NOT NULL DEFAULT ''
);
INSERT INTO page_bodies (item_id, body_adf)
  SELECT p.item_id, p.body_adf FROM pages p JOIN items it ON it.id = p.item_id;

DROP VIEW issues_full;
DROP VIEW issues;
ALTER TABLE issues_raw DROP COLUMN raw;
ALTER TABLE issues_raw DROP COLUMN description_adf;
ALTER TABLE pages DROP COLUMN body_adf;
ALTER TABLE pages RENAME TO pages_raw;

CREATE VIEW pages AS
  SELECT p.item_id, p.space_key, p.parent_id, p.version, p.status,
         COALESCE((SELECT b.body_adf FROM page_bodies b WHERE b.item_id = p.item_id), '') AS body_adf,
         p.labels, p.excerpt
  FROM pages_raw p;

CREATE VIEW issues AS
  SELECT it.title AS summary,
         i.item_id, i.key, i.project_key, i.issue_type, i.issue_type_id,
         i.status, i.status_id, i.status_category, i.priority,
         i.priority_rank, i.assignee, i.assignee_id, i.assignee_email,
         i.reporter, i.reporter_id, i.reporter_email, i.parent_key, i.labels,
         i.components, i.fix_versions, i.affects_versions,
         i.environment_text, i.duedate, i.resolution, i.created_at,
         i.updated_at, i.status_changed_at, i.resolved_at, i.reopen_count,
         i.reopened_at, i.assignee_changed_at, i.comment_count,
         (SELECT b.description_adf FROM issue_bodies b WHERE b.item_id = i.item_id) AS description_adf,
         i.custom,
         (SELECT b.raw FROM issue_bodies b WHERE b.item_id = i.item_id) AS raw,
         i.reopen_reason, i.cloned_from,
         i.hierarchy_level, i.epic_key, i.priority_id, i.resolution_id,
         i.sprint_id, i.sprint_name, i.sprint_state, i.fix_version_ids,
         i.security_level_id, i.security_level, i.started_at, i.cycle_hours,
         i.last_activity_at, i.open_blockers, i.carryover_count,
         i.first_sprint_id, i.first_sprint_at, i.blocked_hours,
         i.blocked_since,
         COALESCE(it.body_text, '') AS description_text
  FROM issues_raw i JOIN items it ON it.id = i.item_id;
CREATE VIEW issues_full AS SELECT * FROM issues;
`

// schemaV58 (GDK-2140) gives sync_state the point a first fill reached, so
// one that was cut off goes on from there instead of from page one. It is a
// JSON document only internal/sync reads (resume.go), written after every
// committed page and NULL once the fill has recorded its watermark. It
// belongs to the source row, so replacing the origin drops it with the rest.
const schemaV58 = `
ALTER TABLE sync_state ADD COLUMN fill_resume TEXT;
`

// schemaV59 gives sync_state two facts about the reconcile. refetch_keys
// (GDK-2148) is a JSON array of issue keys whose links could not be read when
// the issue was stored; the next reconcile reads them again. NULL is none.
// reconcile_changed_fetched (GDK-2149) counts the rows the last reconcile
// found at another `updated` than the origin's and read again. The Go half in
// migrateOnce derives the carry-over columns again and indexes decomposed text
// again.
const schemaV59 = `
ALTER TABLE sync_state ADD COLUMN refetch_keys TEXT;
ALTER TABLE sync_state ADD COLUMN reconcile_changed_fetched INTEGER NOT NULL DEFAULT 0;
`
