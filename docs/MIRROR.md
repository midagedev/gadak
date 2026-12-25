# Using the mirror

gadak keeps a local SQLite mirror of Jira at `~/.gadak/gadak.db` (`--workspace x` puts
it under `~/.gadak/profiles/x/`). `--profile` is an alias of `--workspace`.
The origin is a Jira site, or — with no
Atlassian account — an in-process tracker (`gadak init --local`), or
another machine's `gadak serve` bound with `gadak init --pairing-code-stdin`.
Reads never touch the network. Writes go to the origin (the Jira site on a Jira
workspace, the built-in tracker, the home serve on a paired one)
and re-read the issue into the mirror afterwards. Kind lives on
`gadak doctor --json` (`workspace.origin_type` is `gadak`, `jira` or `linear`
and `workspace.transport` is `local` or `remote`; a paired
workspace is `connected` plus a `pairing` object on `gadak status --json`). If
`gadak status --json` includes `kind`, you may use that.

One file, two binaries: an installed release and a `0.0.0-dev` build from a
checkout can share a mirror, and the dev build will not migrate it forward —
it refuses, naming both schema versions and both ways out in the error
(`SchemaForwardRefusedError`). That refusal is what keeps the installed
release working. To migrate anyway, set `GADAK_DEV_MIGRATE=1`; to experiment
without deciding for the release, work on a copy of the profile directory as
the error's one-liner shows. The same override now governs the built-in
origin's persist: a dev build without it refuses to move the workspace's
`origin/issuetap.db` forward too (`PersistForwardRefusedError`, GDK-1967),
so refusing one file can no longer migrate another behind it. Release builds
migrate on open as they always
did. Sharing is the exception now, not the default: with `GADAK_HOME` unset
a dev build lives in `~/.gadak-dev`, the release in `~/.gadak`, and
`gadak doctor` prints `home` with the reason (`dev build` or `GADAK_HOME`),
plus one `schemas` line with have/head pairs for all three versioned files —
the mirror, local.db and the persist — read without opening anything, so
doctor itself never migrates what it is diagnosing.
Point a dev build at the real home only on purpose, with `GADAK_HOME`.

Four layers. Use the lowest one that answers the question:

| Layer | Use it for | Needs |
| --- | --- | --- |
| **SQL** | anything relational, aggregated, or historical | the file, or `gadak sql` |
| **CLI** | one issue, one search, one write | the `gadak` binary |
| **REST** | the same data from something that is not a shell | `gadak serve` running |
| **MCP** | shell-less clients only (Claude Desktop, etc.) | `gadak mcp` — see [docs/MCP.md](MCP.md) |

### Writing as an agent: the actor

Agents sharing the built-in tracker, local or paired, each get their own byline:
export `GADAK_ACTOR="slug|Display Name"` before the first write (Claude Code
is auto-detected per session; `gadak config set actor '{"slug":"…","name":"…"}'`
is the machine's fallback and env wins over it). Confirm recognition with the
`actor` row on `gadak status`. The header goes only to the issuetap origin —
never to a Jira Cloud site — and without an actor, writes keep the
workspace's default user.

Agents sharing one backlog claim with `gadak claim KEY` — assignee plus the
in-progress transition in one step — instead of a "[claim]" comment: while
another actor holds the issue in progress, the claim is refused with the
holder's name and exit code 75 (`--take-over` replaces them).

The person at the machine has their own verb: `gadak me set "Your Name"`
records a person identity (kind `person`, slug `person:<name>`) so their
own writes are authored as them rather than the workspace default user;
`gadak me` shows what is set and `gadak me clear` removes it. Refused on a
connected Jira/Linear workspace — there the account is the identity.

### Check freshness before you answer

`issue`, `search`, `comment`, `transition`, `assign`, and `fields` print one line
to **stderr** when the last sync failed or is over an hour old; stdout stays
clean and pipeable. (`sql`, `status`, `open`, `sync`, and others do not.) To
check explicitly:

```bash
gadak status --json
# {"profile":"…","issues":534,"issue_comments":614,"page_comments":20,"watermark":"…",
#  "version":6,"schema_version":31,"sync_count":1,"first_sync_at":"…"}
```

A `last_error` field means the last sync failed. A quiet project's `watermark`
stalls on its own, so treat an old watermark as "possibly behind", not "broken".
The `reconcile` field answers the harder question — whether the mirror holds
what the origin holds. It carries the origin's own key count for the configured
scope at the last reconcile, alongside how many rows that pass had to fetch and
delete; compare `reconcile.upstream_keys` with `issues`.
`watermark` / `sync_count` / `last_error` / `first_sync_at` are the issue-source
row: Jira when that source has run, Linear when Linear is the only issue source
that has (`status --json` `sources.jira` / `sources.linear` for the per-source
rows). `first_sync_at` / `sync_count` are retention instrumentation (successful
syncs only). A CLI-only session can start with `gadak sync --if-stale 15m`: no-op
when every source is fresh, one incremental pass when a source is older than
15m or its last sync failed. A running `gadak serve` keeps the mirror fresh.
An MCP host does not need that opener: `gadak mcp` keeps the mirror fresh
itself while the server process is running (`--no-sync` opts out).

### The one mistake that silently returns nothing

Filter on ids and categories, never on display names. Jira translates
`status.name` and `issuetype.name` per account and ignores `Accept-Language`.

```sql
WHERE status = 'In Progress'          -- WRONG: empty on a Korean account
WHERE status_category = 'inprogress'  -- RIGHT: stable on every site
```

`status_category` is one of `new`, `inprogress`, `done`. `status_id` and
`issue_type_id` are stable too.

### SQL cookbook

The schema in one paragraph: `items` is the source-neutral spine (title,
`body_text`, timestamps); `issues` is the Jira projection, joined on
`issues.item_id = items.id`; **`issues_full` is the agent convenience view**
(`summary` + every `issues` column + `description_text` from `items.body_text` — prefer it when you need a title or the description as plain text);
`pages` is the Confluence projection (`pages.item_id = items.id`);
`comments`, `attachments`, `changelog`, `links`, and `dev_links` hang off `items.id`;
`items_fts` is the FTS5 index over titles, bodies, and comment text (issues and pages);
`sync_state` holds freshness. There is no `description` column — the plain
text is `issues_full.description_text` and the origin document (ADF) is
`issues.description_adf`; a query naming bare `description` fails. `labels`,
`components`, and `fix_versions` are
JSON arrays — reach them with `json_each`. Sprint is three columns on `issues`
(`sprint_id`, `sprint_name`, `sprint_state` — filter on id or state, never the
name). `versions` is the project catalog; join it on `fix_version_ids` (same-order
ids next to the name array `fix_versions`). Every column is listed in
`specs/000-product/data-model.md`. JSON surfaces (`gadak search --json`,
`gadak issue --json`, HTTP IssueLite) name the tracker key `issue_key`; SQL
(`issues_full`) names the same value `key`. From 0.17 those JSON objects also
carry `key` as an alias of `issue_key`. The `source` field each row carries is
the storage slug `items.source_id` (`jira`, `linear`), not a claim about where
the data lives — rows from the built-in tracker also say `jira`, because that
origin is itself a minimal Jira (issuetap), so read it as “which projection
owns this row”. Each issue row carries `url` — the
origin's own page for it (Jira `<site>/browse/KEY`, Linear the URL its API
minted, the built-in tracker a relative `/browse/KEY`), the same stored value
`gadak open` deep-links through, so an external surface can offer "open in
the tracker" from the JSON alone (GDK-174).

Personal history lives in a second file next to the mirror (`local.db`),
ATTACHed as `local` when gadak opens the mirror — you do not type ATTACH.
`local.visits` is one row per view (`kind` is `issue` or `page`; `key` is the
issue key or page id; `viewed_at`) — written by the UI and, since GDK-502, by
the CLI read verbs themselves (`gadak issue`, `gadak search`). `local.searches` is one row per executed
search (`query`, `searched_at`, `result_count`, and `opened_kind`/`opened_key`
when something was opened from it). `gadak views save` writes `local.saved_views`
(not the mirror). There is no stored counter: `count(*)`
per key is the visit count. Rows older than 180 days are pruned. This file
survives `rm gadak.db` and is never sent to Jira. Do not write search-query
text into logs or tickets.

```bash
gadak sql "…"              # header row plus TSV, read-only, one statement
gadak sql --no-header "…"  # TSV/CSV without the header row
gadak sql --json "…"       # one JSON object per row
gadak sql --csv "…"        # header row plus CSV
```

```sql
-- Find a person's ids first; email may be empty if the site hides it.
SELECT DISTINCT assignee, assignee_id, assignee_email FROM issues
WHERE assignee LIKE '%dana%' OR assignee_email LIKE '%dana%';

-- 1. Someone's open work, most urgent first.
-- Prefer issues_full for titles (summary comes from items.title).
-- assignee_id is the value from the lookup above.
SELECT key, status, priority, summary
FROM issues_full
WHERE assignee_id = '<id from the lookup above>' AND status_category != 'done'
ORDER BY priority_rank = 0, priority_rank, updated_at DESC;

-- 2. What regressed — reopens are the highest-signal quality metric available
SELECT key, summary, reopen_count, reopened_at
FROM issues_full
WHERE reopen_count > 0 ORDER BY reopen_count DESC, reopened_at DESC LIMIT 20;

-- 3. What is stuck, and for how long
-- The built-in tracker's clock can sit far behind wall time (GDK-369);
-- julianday('now') then mis-ages rows. Do not rewrite this query.
SELECT key, status, ROUND(julianday('now') - julianday(status_changed_at), 1) AS days
FROM issues WHERE status_category = 'inprogress' ORDER BY days DESC LIMIT 20;

-- 4. Has anyone hit this before? (descriptions, comments AND wiki pages, one index)
SELECT it.kind, COALESCE(i.key, p.item_id) AS ref, it.title
FROM items_fts f JOIN items it ON it.rowid = f.rowid
LEFT JOIN issues i ON i.item_id = it.id
LEFT JOIN pages  p ON p.item_id = it.id
WHERE items_fts MATCH 'webhook AND retry' LIMIT 20;

-- 5. Who is loaded, per project
SELECT project_key, COALESCE(assignee, '(unassigned)') AS who, COUNT(*) AS n
FROM issues WHERE status_category != 'done'
GROUP BY project_key, who ORDER BY project_key, n DESC;

-- 6. What is in a release (JSON array column)
-- Name array is the 0.x recipe key; names rename — prefer the id join below.
SELECT i.key, i.status, i.summary
FROM issues_full i, json_each(i.fix_versions) v
WHERE v.value = '2026.8.0' ORDER BY i.resolved_at;

-- 6b. Same question, join on id (names rename; released/release_date live here)
SELECT i.key, i.summary, v.name, v.release_date
FROM issues_full i, json_each(i.fix_version_ids) j
JOIN versions v ON v.id = j.value
WHERE json_valid(i.fix_version_ids)
  AND v.released = 1
ORDER BY v.release_date, i.key;

-- 7. What moved this week, and who moved it
-- Same GDK-369 clock caveat on the built-in tracker: the window then returns no
-- rows. Do not rewrite this query. The bound is in the stamps' own format,
-- because they compare as strings.
SELECT c.at, c.author, c.field, c.from_value, c.to_value, i.key
FROM changelog c JOIN issues i ON i.item_id = c.item_id
WHERE c.at > strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-7 days') ORDER BY c.at DESC LIMIT 50;

-- 8. Untriaged: nobody on it, no priority set
SELECT key, created_at, summary
FROM issues_full
WHERE status_category = 'new' AND assignee_id IS NULL AND priority_rank = 0
ORDER BY created_at LIMIT 30;

-- 9. Recently viewed issues (shortcut: `gadak recents`; the SQL form adds
--    the visit count and feeds gadak views open --keys -)
SELECT key, MAX(viewed_at) AS last_seen, COUNT(*) AS n
FROM local.visits
WHERE kind = 'issue'
GROUP BY key
ORDER BY last_seen DESC
LIMIT 20;

-- 10. A search you ran, and what you opened from it
SELECT query, opened_key, searched_at, result_count
FROM local.searches
WHERE query LIKE '%upload%'
ORDER BY searched_at DESC
LIMIT 20;

-- 11. Read an issue description as plain text (no ADF parser)
SELECT key, substr(description_text,1,200) FROM issues_full WHERE key='...';

-- 12. Work in the active sprint (sprint_id / sprint_state are the stable keys;
-- sprint_name is a localized display name — never filter on it)
SELECT key, summary, sprint_id, sprint_name
FROM issues_full
WHERE sprint_state = 'active' AND status_category != 'done'
ORDER BY priority_rank = 0, priority_rank, updated_at DESC;
```

Pipe keys from (9) into the running UI: `gadak sql --no-header "select key from local.visits where kind='issue' group by key order by max(viewed_at) desc" | gadak views open --keys -` (or keep the header and `tail -n +2`).

Rules that come with the file:

- **Never write to the database.** Writes go through the origin (the Jira site on a
  Jira workspace, the built-in tracker); a row written
  directly is destroyed by the next sync. There is no exception for "just a
  label".
- **Do not depend on `issues.raw`.** It is an escape hatch shaped by Jira's API,
  not by gadak's contract.
- **Do not poll in a loop.** `sync_state.version` only moves when something
  changed; compare it instead.

### CLI reference

`gadak open` is the origin escape hatch (system browser to the issue's page on
Jira or Linear — the stored `items.url`); `gadak views open` is the "open in
gadak" verb (focus the running app or serve tab). The names collide; the
verbs do not.

**Handing a view to a human.** `gadak views open` acts — it pulls the window
forward now. When you would rather offer than act, or you are on a host with
no shell, use the link instead: every `views open` prints a `deeplink` line
(and a `"deeplink"` field under `--json`) of the form
`gadak://view/w/<name>?<hash>`. Put that in your message and the person
decides when to click. Unlike the `web` field beside it, it is always there —
`web` needs a `serve` already listening to know which port to name, and is
empty otherwise. Opening one needs the macOS desktop app installed.

```bash
gadak issue NMB-140                   # fields, description, comments, history, links
gadak issue NMB-140 --json            # the `GET <key>/detail/` document plus the list row
gadak issue NMB-140 --editmeta        # which configured fields this issue can edit (origin; not stored)
gadak sql --no-header "select key from issues_full where parent_key='NMB-140'" | gadak issue --keys -
# `gadak issue` is the context pack: one call returns everything an LLM needs
# about an issue — no follow-up requests, no pagination.

gadak open NMB-140                    # origin escape hatch: system browser to the issue's Jira/Linear page

gadak search "flaky upload" --limit 5
gadak search "idempotency" --json     # matching IssueLite rows, best match first
gadak search NMB-140 --explain        # why each hit ranked: key-exact, key-prefix, or fts
gadak search --jql 'project = NMA AND statusCategory = "In Progress"'
gadak search 'https://your-site.atlassian.net/issues/?jql=project%20%3D%20NMA'

gadak views                              # Jira filters (after sync) + saved views
gadak views open "NMA in progress"       # open in gadak: focus the running app or serve tab
gadak views open --jql 'project = NMA AND statusCategory = "In Progress"'
gadak views save "Night triage" --jql 'assignee = currentUser() AND resolution is EMPTY'

gadak create Batch worker drops the last page --project NMB --type Bug -m "repro on staging" --parent NMB-1
gadak create --batch -                # one JSON object per line on stdin
gadak create Severity required --project NMB --type Task --field severity=High
gadak attach NMB-140 screenshot.png trace.log
gadak edit NMB-140 --summary "…" --label +regression --label -needs-triage --priority High --parent none
gadak edit NMB-140 --type Task                # name, localized name, or id — same resolver as create --type
gadak edit NMB-140 --component +SDK --component -Docs
gadak edit NMB-140 --fix-version +v2.5 --fix-version -10012
gadak edit NMB-140 --field severity=High

gadak comment NMB-140 Reproduced on staging; trace attached.   # positional body
gadak comment NMB-140 -m "Reproduced on staging; trace attached."
gadak comment NMB-140 -m -            # body from stdin, for anything multi-line
gadak comment NMB-140 -m "done" --visibility role=Administrators
gadak comment NMB-140 -m "done" --internal
gadak transition NMB-140              # list tokens this credential can fire
gadak transition NMB-140 "In Review"  # transition name, target status name, or id
gadak transition NMB-140 31
gadak transition NMB-140 done         # status category: new | inprogress | done
gadak transition NMB-140 done --resolution "Won't Do" -m "fixed in 1.2"
gadak assign NMB-140 dana@example.com # email, display name, accountId, or me
gadak assign NMB-140 -                # unassign
gadak claim NMB-140                   # take it as yours: assignee + in-progress transition; held issues refuse (exit 75)
gadak link NMB-140 NMB-141 --type blocks   # A blocks B; "is blocked by" means A is blocked by B
gadak unlink NMB-140 NMB-141 --type blocks # removes that link (live id lookup; the mirror keeps no link ids)

gadak fields                          # custom-field usage on a sample (needs credential)
gadak fields --sample 100 --project NMB --json
gadak fields --apply                  # map in-use custom fields, then edit --field alias=value

# Custom-field writes: fields --apply → issue KEY --editmeta → edit --field alias=value

gadak team export --out gadak-team.json   # share views, fields, group rules (no credentials)
gadak team import gadak-team.json         # merge into this workspace; try --dry-run first

gadak page create --space LOC --title "Retention notes" -m "first draft"
gadak page edit <ID> --title "Renamed"
gadak page comment <ID> -m "a question"

gadak project create IDEA --name Ideas    # grow a built-in-tracker workspace by a project

gadak dev link STD-1 --pr https://github.com/org/app/pull/7   # built-in tracker: record a PR
gadak dev scan                            # built-in tracker: gh pr list, link matches

gadak config list                         # every editable path
gadak config set appearance.theme ink
gadak config set devStatus true           # Jira Cloud: mirror Jira's development panel into dev_links
gadak config set remoteLinks true         # Jira: mirror web links (GitHub PRs and others) into remote_links

gadak sync                            # incremental; --full re-fetches everything
gadak sync --issue PROJ-123           # one issue, even from a project this workspace does not sync; re-run to refresh it
gadak status --json
gadak sql --json "select count(*) from issues where reopen_count > 0"
gadak --workspace demo status         # separate credential and mirror per workspace
```

Keystroke-driven clients (a typeahead UI, Raycast) should not send every IME
intermediate as a query: Korean composition produces jamo states that match
nothing and flash the result list empty. If the host exposes composition
events, commit the query only when composition ends. If it does not (Raycast's
input has no composition visibility), keep the last non-empty result set
visible when a query returns 0 rows.

Text output for a search result or a write is one tab-separated line —
`key`, `status`, `assignee`, `summary` — so `cut -f1` gives you keys. `--json` on
a write answers `{"issue": {…IssueLite}}`, plus `"comment"` for `comment`.

Writes go through the origin: a **Jira** workspace needs a credential and
fails before calling Jira without one; the **built-in tracker** has no site
token and writes still succeed (`gadak init --local --json`). `gadak init`
takes the whole setup non-interactively, so an agent never has to drive a
prompt — it only falls back to asking when stdin is a terminal *and* nothing was
supplied (`--local` included):

```
GADAK_TOKEN=$(cat token) gadak init \
  --site https://your-site.atlassian.net --email you@example.com --projects ABC --json

gadak init --local --json
```

**Pairing.** A built-in-tracker home running `gadak serve` mints a device offer;
a remote machine binds a *fresh* workspace. Same CLI verbs after that; the
origin is the home serve. `workspace.kind` stays `connected`. If a command
fails with a `pairing:` prefix, show that error — do not invent a retry.

```bash
gadak pairing mint --label laptop --endpoint https://<machine>.<tailnet>.ts.net   # home: stdout is one offer line
gadak --workspace laptop init --pairing-code-stdin  # remote: paste the offer; the same command renews an expired token
gadak --workspace laptop status                     # confirm: paired with "laptop"
gadak pairing list                                # home: token table; remote: one status line
gadak pairing revoke laptop                       # home only
```

Pairing turns the wiki pass on with `confluence.spaces` empty, so the paired
mirror carries every global space the home origin lists alongside its issues.
A workspace that carries an *explicit* list from an origin it no longer talks
to (a pre-v0.20.0 pairing, or a `gadak migrate` into a new tracker) mirrors
zero pages until that list is cleared with `gadak config set confluence.spaces
"[]"` — the pass now fails and names the keys instead of reporting an empty
success ([runbook](runbooks/confluence-space-scope.md)).
Do not combine `--pairing-code-stdin` with `--local` or a site token.
`_home` is the home machine's routing token, not a device (`revoke` refuses
it; `mint --label _home` rotates). Details: [SECURITY.md](../SECURITY.md).

There is deliberately no `--token` flag: argv is visible in `ps` and lands in
shell history. Pass the token as `GADAK_TOKEN`, `--token-file <path>`, or
`--token-stdin`. Any flag or `GADAK_*` value switches init fully non-interactive,
so a missing value fails immediately — listing what is missing — instead of
blocking on a prompt no one is there to answer.
A body written by `gadak comment` is plain text; `@Name` is resolved to a site
user (ambiguous names are refused with the candidates, and the comment is not
posted). A name that matches nobody is left as plain text and named on stderr.

Discover flags from the binary: `gadak <verb> --help`, and `gadak issue KEY
--editmeta` for which configured custom fields this issue can edit.

`gadak transition` reports what is available when the name does not match, so a
failed guess tells you what to guess next:

```
gadak: no transition matching "Done" on NMB-140 — available: Start work (id 21, → 진행 중); Close (id 31, → 완료)
```

### REST

While `gadak serve` is running (loopback only, no auth by design):

```bash
# Everything, once. Send the ETag back and an unchanged mirror answers 304.
curl -s localhost:7777/api/v1/issues/bootstrap/ | jq '.issues | length'

# Only what changed since a cursor — the timestamp the previous response carried.
curl -s 'localhost:7777/api/v1/issues/delta/?since=2026-08-04T09:15:00.000Z' | jq '.deleted_keys'

# One issue, fully hydrated.
curl -s localhost:7777/api/v1/issues/NMB-140/detail/ | jq '.comments[-1].body'

# Full-text search.
curl -s 'localhost:7777/api/v1/issues/search/?q=idempotency&limit=10' | jq '.keys'

# Writes — each answers with the refreshed IssueLite under "issue".
curl -s -X POST localhost:7777/api/v1/issues/NMB-140/comment/ \
  -H 'Content-Type: application/json' -d '{"text":"Reproduced on staging."}'

curl -s localhost:7777/api/v1/issues/NMB-140/transitions/ | jq '.transitions'
curl -s -X POST localhost:7777/api/v1/issues/NMB-140/transition/ \
  -H 'Content-Type: application/json' -d '{"transition_id":"31"}'

# account_id comes from `GET users/?q=<email>`; null unassigns.
curl -s -X PUT localhost:7777/api/v1/issues/NMB-140/assignee/ \
  -H 'Content-Type: application/json' -d '{"account_id":"5b10a2…"}'

# What to add and what to remove; labels you do not name stay.
curl -s -X PUT localhost:7777/api/v1/issues/NMB-140/labels/ \
  -H 'Content-Type: application/json' -d '{"add":["tech-debt"],"remove":["batch"]}'

# priority_id comes from `GET priorities/`; null clears. Do not send the name.
curl -s -X PUT localhost:7777/api/v1/issues/NMB-140/priority/ \
  -H 'Content-Type: application/json' -d '{"priority_id":"2"}'

curl -s -X PUT localhost:7777/api/v1/issues/NMB-140/summary/ \
  -H 'Content-Type: application/json' -d '{"summary":"Rename without opening Jira"}'

curl -s -X PUT localhost:7777/api/v1/issues/NMB-140/duedate/ \
  -H 'Content-Type: application/json' -d '{"duedate":"2026-09-01"}'
# 409 description_changed when somebody changed it since the mirror's copy.
curl -s -X PUT localhost:7777/api/v1/issues/NMB-140/description/ \
  -H 'Content-Type: application/json' -d '{"description":"plain text"}'
curl -s -X PATCH localhost:7777/api/v1/issues/NMB-140/fields/ \
  -H 'Content-Type: application/json' -d '{"field":"severity","value":"High"}'
curl -s -X POST localhost:7777/api/v1/issues/pages/ \
  -H 'Content-Type: application/json' -d '{"space":"ENG","title":"Retention notes","text":"first draft"}'
```

A write on a **Jira** workspace with no stored credential answers
`409 {"error":"credential_required"}`. The built-in tracker has no site
token and writes still succeed.
The full endpoint list, response shapes, and error bodies are in
`specs/000-product/contracts/api.md`.

### MCP (for clients without a shell)

If you can run shell commands, **stop here** — use SQL or the CLI above. MCP is
only for hosts that cannot spawn `gadak sql` / `gadak issue` as one-shot processes.

```bash
gadak mcp                          # stdio JSON-RPC; logs go to stderr only
gadak --workspace demo mcp
```

Ten tools: `gadak_query` (read-only SQL), `gadak_search`, `gadak_issue`,
`gadak_status`, `gadak_show`, `gadak_retro` (the `gadak retro` document),
`gadak_sprint` (one sprint's daily burn-up), `gadak_recents` (this machine's read history, which `gadak_issue` and
`gadak_search` append to in `local.db` as they run), and
the design-token pair `gadak_ui_tokens` / `gadak_ui_set`. Tools do not write to the mirror or to Jira; `gadak_show`
writes a local ui-focus file so the running app presents the set (SQL answers;
show presents) and `gadak_ui_set` writes this workspace's `config.json`. The
process itself keeps the mirror fresh from the origin while it runs (see above; `--no-sync` opts out). Setup examples
(Claude Desktop config, workspaces, troubleshooting) live in **[docs/MCP.md](MCP.md)**.

The repository development contract is [AGENTS.md](../AGENTS.md#developing-gadak).
