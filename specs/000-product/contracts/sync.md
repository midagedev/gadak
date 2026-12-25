# Sync Contract

How the mirror is filled and kept current. The rules here exist because a mirror
that is subtly stale is worse than no mirror: the UI looks authoritative either
way.

## Invariants

1. **Jira is the record.** Sync only ever writes to the mirror. It never writes
   to Jira.
2. **A failed sync leaves the last good mirror intact** and does not advance the
   watermark. Partial progress is committed per page, so a failure halfway
   through keeps the pages already written.
3. **The watermark only moves forward** and only after the page that justified it
   is committed.
4. **Deletions propagate.** An issue that leaves scope must leave the mirror.
5. **Derived fields are recomputed from the changelog**, never carried over from
   a previous row.

## Full sync

Triggered when the mirror has no rows for a source, when `--full` is passed, or
when the schema version changed.

```
for each configured project:
  JQL: project = <KEY> ORDER BY updated DESC
  POST /rest/api/3/search/jql
    fields: <field list>          # explicit, except *all on first discovery full-sync
    expand: changelog
    maxResults: 100
    nextPageToken: <cursor>       # token pagination, not startAt
  for each page:
    upsert items + issues + comments + attachments + changelog + links
    recompute derived fields
    commit
    first fill only: store the oldest `updated` reached (`sync_state.fill_resume`)
more than one project, or a fill that was cut off and resumed:
  for each project: ask once for `updated >= <newest seen when its listing began>`
record watermark = max(updated) seen before those last requests
```

Notes:

- A first fill that is cut off (quit, crash, network) goes on from the stored
  point with `updated <= "<point + overlap>"`. The point is written down, not
  derived from the rows present: `gadak sync --issue` can add one old row. It is
  dropped when the requested fields, the locale or the schema version changed.
  A resumed pass is followed by the key reconcile, which finds any hole.
- The last requests exist because one watermark covers every project. Without
  them, an issue of the first project changed while the second is read ends up
  behind the watermark and no incremental run asks for it again.
- Linear follows the same rules per team, and asks the last request for a
  single team and an empty one too: its listing alone decides what is deleted.
  Confluence keeps the point per space. The point stops at the first page whose
  body was refused, so a space with a restricted page finishes in the run that
  reaches its end, and one that is cut off again reads from that page on once
  more. A resumed space is compared by page id before its watermark is set.
  That watermark is never later than the newest page when the listing began, by
  Confluence's own clock: a comment moves no page stamp.
- `--full` does not go on from a stored point; it reads everything again. The
  serve's own full request (onboarding, its retry) does go on from the point of
  a source that has never finished.
- Jira Server has only `startAt`. Its pages are walked with an overlap of one
  row; when the first row of a page is not one already read, the listing has
  shifted and the walk steps back.
- `POST /rest/api/3/search/jql` is used with token pagination. The legacy
  `startAt` search API is deprecated and drifts under concurrent writes.
- `expand=changelog` returns at most the most recent entries for very long
  histories. When an issue reports a truncated changelog, sync fetches
  `GET /issue/{key}/changelog` separately and pages it.
- Comments are paged separately for issues with more than the inline limit.
- The field list comes from configuration. `*all` is used only for the first
  discovery full-sync (no `fields` / `fieldMap` yet); after that the list is
  explicit. Requesting `*all` on a large site is slow and pulls custom fields
  nobody mapped.

## Incremental sync

```
JQL: project in (<KEYS>) AND updated >= "<watermark - overlap>" ORDER BY updated ASC
```

- `overlap` defaults to 2 minutes. Jira's `updated` has minute granularity in
  JQL, so an exact `>=` boundary drops issues updated within the same minute as
  the watermark. The overlap makes re-processing harmless and loss impossible.
- JQL reads a time without an offset in the time zone of the account's Jira
  profile, which need not be the offset the stamps carry (Server stamps in its
  own zone, and an account can move). Sync reads the zone from `/myself`, once
  per reconcile in a running loop, and writes every JQL time in it. When clocks
  go back one hour comes twice: a lower bound takes the earlier reading. An
  origin that names no zone gets the stamp's own offset, as before.
- Re-processing is idempotent: every write is an upsert keyed on the source id.
- Bumps `sync_state.version` once per completed run, which is what invalidates
  the UI's `bootstrap` ETag.

## Deletion detection

Jira does not report deletions in a search result, so absence has to be proven.

- **Cheap pass, every incremental run:** none. Absence cannot be inferred from an
  `updated >=` window.
- **Reconcile pass, on a schedule (default hourly) and on `--full`:** fetch all
  keys in scope with `updated` as the only field, diff against the mirror's key set,
  and delete the difference.
- A key that 404s on a detail fetch is deleted immediately.

Reconcile is a separate pass because it is the only operation whose cost scales
with total issue count rather than change volume.

Confluence uses the same absence proof at page-ID level. A full wiki pass
reuses its unfiltered, per-space page listings; a scheduled reconcile scans
page IDs without fetching unchanged bodies. The scan also compares what changes
without a new page version: space, parent, labels, attachment ids and versions,
top-level comment ids. A page is read again when one differs. Only after the complete listing
for a resolvable space succeeds does sync check mirrored pages absent from
that listing. It confirms each candidate through direct page GET, then
deletes it only if the local row has not changed since the listing began.
This includes the last page in an otherwise empty space.
If a candidate's confirm GET returns 403, sync keeps its existing mirror row,
logs its page ID and status, and continues confirming other candidates. The
pass can complete successfully; the retained page remains searchable and is
checked again on the next reconcile. A 403 alone does not prove deletion.
The same holds for a page body GET that returns 403 during a wiki pass: sync
keeps that page's existing row, logs its page ID and status, and continues. A
403 on a page's comments or attachments keeps the page without them for that
pass. A full pass in which every body GET returns 403 and none succeeds
fails as a rejected credential. An incremental pass does not: it may list
only the restricted page, and the listing already proved the credential.
An ordinary incremental CQL window cannot prove a deletion. Space-scope
pruning still removes pages when a space leaves the configured scope.

## Saved filters

After a successful Jira issue pass, sync lists the account's owned and starred
filters (`GET /rest/api/3/filter/my?includeFavourites=true`) and replaces
`source_queries` for source `jira`. Each JQL is compiled with the same subset
as paste. Failure is logged and the previous rows stay — a filter-list 500
must not undo a finished issue pass. Dashboards are not imported (they are
gadget layouts).

## Derived field computation

Computed after each issue's changelog is written, in one pass over that issue's
entries ordered by time. Rules are in `../data-model.md`.

The reopen rule is worth restating because it replaces a site-specific one: a
reopen is any transition **from** a status whose category is `done` **to** one
whose category is not. The internal version matched on status names
(`"Reopened"`, `"다시 열림"`), which breaks on every other site and on every
account language. Categories are stable across both.

## Field mapping

Custom fields are configuration, never code:

```json
{
  "fieldMap": {
    "severity": "customfield_10050",
    "solution": "customfield_10092"
  },
  "bodyFields": ["customfield_10101"]
}
```

- `fieldMap` entries land in `issues.custom` keyed by the alias.
- `bodyFields` are ADF fields flattened into `description_text` so they are
  searchable, which is how a site that keeps its repro steps in a custom field
  still gets useful full-text search.
- The repository ships an empty map. No site's ids are committed.

## Localization hazard

Jira returns `issuetype.name` and `status.name` translated into the **account's**
display language and ignores `Accept-Language`. Two consequences:

1. Sync stores both the display name and the id, and all logic keys on the id or
   on `statusCategory`.
2. Anything that needs canonical English names (tooling, fixtures, the seed
   script) reads `GET /rest/api/3/project/{key}/statuses`, which is not
   localized.

## Rate limits and backoff

- Retry on `429`, `500`, `502`, `503`, `504` with exponential backoff capped at
  30 s; respect `Retry-After` when present.
- At most 4 concurrent requests per source by default.
- A `401` or `403` aborts the run immediately and records `last_error`; retrying
  a bad credential just burns the rate budget. The exception is a Confluence
  missing-page confirm GET during reconcile: its `403` keeps only that page
  and lets the pass continue, as described above. The other is a Confluence
  page body `403`: it keeps only that page. Listing and write failures, and a
  full pass where every body fetch returns `403`, retain the normal
  credential-rejection policy.

## Watch mode

`gadak sync --watch` runs incremental sync on an interval (default 60 s) and a
reconcile pass on a longer one (default 3600 s). `gadak serve` runs the
same loop inside the server process so a single command is enough for normal use.

Reconcile is a two-way divergence probe. It lists every key the origin holds in
scope, deletes mirror rows that are gone upstream, and fetches upstream keys the
mirror never received or holds at another `updated`. It also reads again the
issues whose remote or development links could not be read (no answer, `429`,
`5xx`): their keys wait in `sync_state.refetch_keys`, at most 1,000, for up to 24 tries. That second
direction exists because the incremental pass
asks the origin `updated >= watermark`: a row that enters the origin carrying an
older stamp — a bulk import that preserved original timestamps, an origin
restored from a backup — is invisible to every future incremental pass, not just
the next one. Each incremental pass also runs a one-request count probe and
escalates to a reconcile immediately when the origin and the mirror disagree
about how many issues the scope holds, so the repair usually lands on the next
tick rather than the next hour. Widening the scope — adding a project or a
Linear team — forces one full pass, because the stored watermark was earned
under the old scope and has already passed everything the new one brings. The
last reconcile's tally is published as `status --json` `reconcile`.

## Snapshot generation

`gadak snapshot <out.db>` produces a shareable database for demos and tests:

- Copies `items`, `issues`, `comments`, `attachments` (metadata only),
  `changelog`, `links`, `pages`, `spaces`, and `item_refs`.
- Drops `saved_views`, `watches`, `favorites`, `source_queries`, and every
  credential-bearing row. Jira filters are site-specific; they are not
  personal state, but they do not belong in a shareable snapshot either.
- Optionally rewrites timestamps to spread them over a requested window, because
  Jira assigns `created` at insert time and seeded demo data is otherwise all
  created within minutes of itself.
- Optionally scales volume by cloning issues with new keys, for benchmarking the
  10k-issue latency target without needing a 10k-issue Jira site. Clones rotate
  assignee and priority through the source's own value pools, so a filtered
  slice is a mix of sources rather than one issue repeated; the rotation is
  weighted by how often the source uses each value, so the snapshot keeps the
  source's facet shape instead of flattening it. Content, status and timestamps
  stay the source's (spread aside).
- Refuses to write if any credential-shaped string is found in the output.
- Keeps issues with a security level and restricted comments, because the file is
  a copy of the mirror, and warns on stderr with the count of each.
  `gadak export-static` leaves them out.
