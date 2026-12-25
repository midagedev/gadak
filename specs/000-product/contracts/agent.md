# Agent Contract

How a coding agent is meant to read the mirror. This is half the reason gadak
exists, so it gets a contract rather than a paragraph in the README.

## The interface is the database

```bash
sqlite3 ~/.gadak/gadak.db "select key, summary from issues_full where status_category != 'done'"
```

No tool schema, no endpoint list, no rate limit, no pagination. An agent that can
run a shell command can already use gadak at full power, and the schema in
`../data-model.md` is the only documentation it needs.

This is a deliberate rejection of the alternative: designing a REST or MCP
surface that exposes N pre-baked questions. Every such surface is a guess about
what will be asked. SQL is not a guess.

The database stays the agent's *answer* interface. `gadak views open` is the
*presentation* interface. SQL answers; views present. When the human should see
the set, focus the running app instead of pasting a markdown table. `gadak open`
is the Jira escape hatch (system browser to `/browse/KEY`); `gadak views open`
is the "open in gadak" verb.

## Why this beats calling Jira directly

| | Jira REST | gadak mirror |
| --- | --- | --- |
| Relational questions ("issues reopened twice with a comment from QA") | Multiple calls plus client-side joins | One query |
| Aggregation | Not supported; fetch and count | `GROUP BY` |
| Full-text over comments | Weak, and separate from issue search | One FTS match |
| Rate limits | Yes, and shared with the human's session | None |
| Context cost | Large JSON payloads | Exactly the columns asked for |
| Works offline | No | Yes |
| Determinism for tests | No | Yes, with a snapshot |

## Guarantees

1. **The 0.x contract is the three promises in `../data-model.md`:**
   `issues_full` and the RECIPES queries, `gadak sql` stdout, and
   `gadak views open --keys -`. A column any of those names is never
   repurposed. A rename of a promised column keeps the old name readable
   for one minor version.
2. **The example queries in `../data-model.md` keep working** across minor
   versions. They are the executable part of this contract.
3. **`status_category`, `issue_type_id`, and `status_id` are stable across sites
   and account languages.** Display names are not — an agent that filters on
   `status = 'In Progress'` will silently return nothing on a Korean account.
   This is the single most likely mistake and the schema is shaped to make the
   right choice available.
4. **Reads never block writes.** The database runs in WAL mode, so an agent
   querying during a sync sees a consistent earlier snapshot rather than a lock
   error.

## Staleness

An agent must be able to tell how old its answer is:

```sql
SELECT watermark, version, last_full_sync_at, last_error FROM sync_state;
```

Agents doing anything consequential should check `last_error IS NULL` and that
`watermark` is recent. `gadak status --json` prints the same information for
agents that prefer not to write SQL for it.

## Read-only convenience

```bash
gadak sql "select count(*) from issues where reopen_count > 0"
gadak sql --json "select key, summary from issues_full limit 5"
gadak search --jql 'project = NMA AND statusCategory = "In Progress"' --json
gadak views open --jql 'project = NMA AND statusCategory = "In Progress"'
gadak views open --keys 'NMA-1,NMA-2'
gadak views open --keys -
gadak views open NMB-140
```

`search --jql` (or a pasted navigator URL) applies the documented JQL subset
against the mirror: a clause is applied, or named on stderr, and a query of
which nothing applies is refused. In `--json`, `total` counts every match and
`truncated` says that `--limit` cut the list. `views open` writes a one-shot hash the running app or
serve tab applies (`--jql`, `--keys` / `--keys -`, or a positional KEY) — do
not describe chips to the human; set them. Flags may sit on either side of the
query.

Opens the database read-only and rejects anything that is not a `SELECT` or
`WITH`. It exists so an agent that has been given a narrow command allowlist can
still be granted mirror access without granting arbitrary `sqlite3`.

## MCP server

For agents **without shell access** (Claude Desktop and similar). Agents that can
run a shell should keep using `gadak sql` / `gadak issue` / `gadak search` — MCP is
the fallback path, not the preferred one. Docs and client config: `docs/MCP.md`.

```bash
gadak mcp                     # stdio JSON-RPC 2.0; stdout is frames only
gadak --workspace demo mcp
```

Implemented as a thin stdlib server (`internal/mcp`) over the same schema. No
MCP SDK dependency. Protocol version `2025-03-26` (a client that asks for another
version is answered with this one, not rejected). MCP does not write to the
mirror or to Jira. `gadak_show` is a local presentation act (the same ui-focus
file as `gadak views open`); SQL answers; show presents. `gadak_ui_set` is the
other local-only write: this workspace's `config.json`, through the same
settings catalog `gadak config set` uses.

| Tool | Shape |
| --- | --- |
| `gadak_query` | `{sql, limit?}` → rows. Read-only (`mode=ro` + SELECT/WITH only), default limit 200, hard max 1000, byte-capped; truncation is reported in the result |
| `gadak_search` | `{query, limit?}` (aliases: `text`, `q`) → `{total, truncated?, issues: [{key, summary, status}], pages, matches}` via FTS; `total` counts every match; `matches` is key → `{field: title\|body\|comment, snippet}` plain text |
| `gadak_issue` | `{key}` → full detail including comments and history (plus list fields) |
| `gadak_status` | `{}` → sync state (watermark, version, last_error, counts) |
| `gadak_show` | `{jql}` \| `{keys}` \| `{issue}` \| `{name}` (exactly one) → `{hash, applied, unsupported, file}`. Writes the process workspace's ui-focus file; does not open a window; does not return issue rows |
| `gadak_retro` | `{since?, session-gap?, by-sprint?, board?, open?, week?}` → the `gadak retro --json` document, through `retro.Compute` / `retro.Report.JSON()` — the owners the CLI and `GET /api/v1/issues/retro/` already share. The table answer omits each column's event log and key lists (`omitted` names them); `open` answers one cell's issue keys, or `not_available` with the reason where the origin keeps no change history |
| `gadak_ui_tokens` | `{axis?}` → `{axes, targets, tokens, rules, catalog, warnings, config_file, config_version}`. The stored `ui.tokens`, `ui.tokensByTheme` and `ui.dataColors`, read through `config.SettingByPath` — the owner the CLI and PUT `/api/settings` share. The read-only color / dimension catalogs come only when an `axis` is named: they are tens of KB and an omitted optional argument must not be the expensive call |
| `gadak_ui_set` | `{axis, values, palette?}` → `{axis, path, saved, tokens, previous, warnings}`. Key-wise merge into one axis (`null` deletes, `{}` is a no-op); `palette` targets `ui.tokensByTheme.<palette>`, `axis: "dataColors"` targets `ui.dataColors` with `<family>.<key>` keys. `previous` is the undo patch for the keys named. Unparseable values refuse by field name, judgments warn and save. Writes `config.json`, never the mirror or the origin |

Tool execution failures (bad SQL, missing key, no mirror) return
`isError: true` with a readable message so the agent can fix and retry.
Protocol violations use JSON-RPC error codes. Missing DB guidance:
`run gadak init && gadak sync`.

Deliberately not planned: one tool per question, or any write to the mirror or
to Jira. `gadak_query` plus the documented schema subsumes pre-baked reads, and
every extra tool is context an agent has to read before it can act. Jira writes
stay on the CLI and REST. Presentation stays `gadak_show` / `gadak views open`.
Local settings stay the `ui` pair: they route through the settings catalog, so
they cannot grow a rule of their own, and they reach no namespace but
`ui.tokens`.

## Anti-patterns

- **Do not write to the database.** Writes are Jira's job; a row written directly
  is destroyed by the next sync. There is no exception for "just a label".
- **Do not treat the mirror as an archive.** It reflects current Jira state.
  Deleted issues disappear. If history matters, snapshot it.
- **Do not depend on `issues.raw`.** It is an escape hatch for fields not yet
  mapped, and its shape follows Jira's API, not gadak's contract.
- **Do not poll in a loop.** Check `sync_state.version`; it only changes when
  something changed.
