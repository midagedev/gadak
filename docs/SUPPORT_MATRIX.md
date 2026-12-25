# Origin support matrix

One table answers "does this work on my origin?". A gadak workspace has
exactly one origin — **Jira** (Atlassian Cloud), **Linear**, or **Built-in**
(the tracker that travels with the app, from 0.16). The mirror is a cache on
all three; every write passes through the origin and the mirror row is
re-read after it lands.

Every cell carries a footnote pointing at the code that makes it true — a
`path#Symbol` in this repository, or a symbol or table row of the Built-in
origin's module
(`github.com/midagedev/issuetap@v0.0.0-20261225034640-36a13146a5c4`, cited
below as `issuetap/…`; its source is not in this tree, so nothing checks
those). A Built-in cell is never "same
as Jira": it means the Jira REST verb exists and the Built-in origin
implements the route.

Jira **Server / Data Center** is the fourth origin type (`gadak init
--server`, a base URL and a Personal Access Token; GDK-1635; or the app's
setup screen, `internal/server/onboarding.go#server.handleConnect`,
GDK-1828). Its column was measured row by row on a Jira Software 11.3.11
Data Center instance seeded for exactly that:
`tools/jira-server-lab/seed.sh` plants the data every row needs (an epic
with epic links, a sub-task, components, versions, a blocking link, a
remote link, an attachment, a role-restricted comment, a worklog,
transitions through done and a reopen, three sprints in the three states,
and hundreds of plain issues for the rate-limit run), and
`tools/jira-server-lab/measure.sh` runs one command per row and keeps the
output; `docs/runbooks/jira-server-lab.md` brings the instance up. Where a
Server cell shares a footnote with the Cloud one, the code path is the
same and the measurement said so; a Server-only footnote names the dialect
difference and the commit that closed it. Confluence Server has no client
here (GDK-1664), so the two wiki rows are refusals.

Markers:

- ✅ — works
- ◐ — works, with a limitation the footnote names
- — — not on this origin; gadak refuses with a sentence rather than
  half-applying

| Capability | Jira Cloud | Jira Server | Linear | Built-in |
| --- | --- | --- | --- | --- |
| **Read** · issue sync | ✅[^1] | ✅[^117] | ✅[^2] | ✅[^3] |
| **Read** · full-text search (`gadak search`) | ✅[^4] | ✅[^4] | ✅[^4] | ✅[^4] |
| **Read** · SQL (`gadak sql`, `issues_full` + RECIPES) | ✅[^5] | ✅[^5] | ✅[^6] | ✅[^5] |
| **Read** · `--jql` / pasted Jira URL | ✅[^7] | ✅[^7] | ✅[^8] | ✅[^7] |
| **Read** · comments | ✅[^9] | ✅[^118] | ✅[^10] | ✅[^9] |
| **Read** · attachment bytes | ✅[^11] | ✅[^119] | ✅[^12] | ✅[^13] |
| **Read** · attachment download (`gadak attach get`) | ✅[^110] | ✅[^119] | ✅[^111] | ✅[^112] |
| **Read** · history → `status_changed_at`, `reopen_count`, `started_at` / `cycle_hours` (time-in-status computed, never stored) | ✅[^14] | ✅[^120] | ◐[^15] | ✅[^16] |
| **Read** · issue links | ✅[^17] | ✅[^17] | ✅[^106] | ✅[^19] |
| **Read** · `gadak ready` / `open_blockers` — blocking-link catalog | ✅[^107] | ✅[^107] | ✅[^108] | ✅[^109] |
| **Read** · remote issue links / cross-workspace refs (`ref`) — a PR-shaped one also feeds `linked_prs` | ◐[^158] | ◐[^158] | —[^20] | ◐[^21] |
| **Read** · development-panel links (`dev`) | ◐[^22] | ◐[^121] | —[^23] | ✅[^24] |
| **Read** · labels | ✅[^25] | ✅[^25] | ✅[^26] | ✅[^25] |
| **Read** · components | ✅[^25] | ✅[^25] | —[^27] | ✅[^28] |
| **Read** · fix versions + `versions` catalog | ✅[^29] | ✅[^29] | —[^30] | ✅[^31] |
| **Read** · sprints (columns `sprint_id`/`sprint_name`/`sprint_state`) | ✅[^32] | ✅[^32] | ✅[^33] | ✅[^139] |
| **Read** · boards + sprints as rows (`boards`, `sprints`, `gadak sprint list`) | ✅[^135] | ✅[^122] | ✅[^141] | ✅[^139] |
| **Read** · sprint carry-over (`carryover_count`, `first_sprint_id` / `first_sprint_at`) | ✅[^143] | ✅[^143] | —[^144] | ✅[^145] |
| **Read** · retro by sprint (`gadak retro --by-sprint`, `?by=sprint`) | ✅[^146] | ✅[^146] | ✅[^146] | ✅[^146] |
| **Write** · sprint — add / remove / create / start / close | ✅[^136] | ✅[^123] | ◐[^142] | ✅[^140] |
| **Read** · custom fields (`fields --apply`) | ✅[^35] | ✅[^124] | —[^36] | ◐[^37] |
| **Read** · issue type | ✅[^38] | ✅[^38] | —[^39] | ✅[^40] |
| **Read** · hierarchy — `parent_key` / `epic_key` | ✅[^41] | ✅[^125] | ◐[^42] | ✅[^43] |
| **Read** · wiki pages | ✅[^44] | —[^126] | —[^45] | ✅[^46] |
| **Read** · wiki page attachments (listing + byte proxy) | ✅[^147] | —[^126] | —[^45] | —[^148] |
| **Read** · origin web URL — `gadak open`, web key anchor, copy link | ✅[^47] | ✅[^47] | ✅[^48] | ◐[^49] |
| **Read** · view link — toolbar / palette "Copy link to this view" | ✅[^103] | ✅[^103] | ◐[^104] | ◐[^105] |
| **Read** · workspace export — built-in origin as seed YAML (`gadak workspace export`) | —[^150] | —[^150] | —[^150] | ✅[^151] |
| **Write** · create issue | ✅[^50] | ✅[^127] | ◐[^51] | ✅[^52] |
| **Write** · comment — visibility / internal | ✅[^53] | ✅[^128] | ◐[^54] | ✅[^55] |
| **Write** · comment edit / delete (`comment edit` / `comment rm`) | ✅[^114] | ✅[^137] | ✅[^115] | ✅[^116] |
| **Write** · transition — screen fields | ✅[^56] | ✅[^129] | ◐[^57] | ✅[^58] |
| **Write** · assign / unassign | ✅[^59] | ✅[^130] | ✅[^60] | ✅[^61] |
| **Write** · label edits | ✅[^62] | ✅[^62] | —[^63] | ✅[^64] |
| **Write** · component edits | ✅[^62] | ✅[^62] | —[^63] | ✅[^65] |
| **Write** · priority edit | ✅[^62] | ✅[^62] | ✅[^66] | ✅[^64] |
| **Write** · due date — set | ✅[^67] | ✅[^67] | ✅[^67] | ✅[^67] |
| **Write** · due date — clear | ✅[^68] | ✅[^68] | —[^69] | ✅[^68] |
| **Write** · summary / description edit | ✅[^70] | ✅[^131] | ◐[^71] | ✅[^70] |
| **Write** · custom-field edit | ✅[^35] | ✅[^124] | —[^72] | ◐[^37] |
| **Write** · issue type edit (`edit --type`) | ✅[^73] | ✅[^73] | —[^74] | ✅[^75] |
| **Write** · parent set / clear | ✅[^76] | ✅[^76] | —[^77] | ✅[^78] |
| **Write** · attachment upload | ✅[^79] | ✅[^119] | ✅[^80] | ✅[^113] |
| **Write** · link / unlink issues | ✅[^81] | ✅[^132] | —[^18] | ✅[^82] |
| **Write** · remote link — `link KEY <url> --title --as` / `ref` / `unlink KEY <url>` | —[^20] | —[^20] | —[^20] | ◐[^21] |
| **Write** · wiki write — page create / edit / comment | ✅[^83] | —[^126] | —[^45] | ✅[^84] |
| **Write** · wiki page attachment — `gadak page attach` | ✅[^159] | —[^126] | —[^45] | —[^148] |
| **Write** · `claim` | ◐[^85] | ◐[^133] | —[^86] | ✅[^87] |
| **Write** · worklog (`gadak api --write`) | ✅[^88] | ✅[^88] | —[^89] | —[^90] |
| **Write** · `migrate --from` (source) | ✅[^91] | ✅[^91] | ◐[^92] | ✅[^93] |
| **Write** · `migrate --to` (destination) | ◐[^149] | —[^94] | ◐[^94] | ✅[^95] |
| **Write** · person identity — `gadak me set`, the Settings name field (GDK-1973) | —[^156] | —[^156] | —[^156] | ✅[^157] |
| **Surface** · agent surfaces — skill / MCP / SQL | ✅[^96] | ✅[^96] | ✅[^96] | ✅[^96] |
| **Surface** · board layout (0.19) | ✅[^97] | ✅[^97] | ✅[^97] | ✅[^97] |
| **Surface** · board sprint scope + Sprint axes (0.22) | ✅[^138] | ✅[^138] | ✅[^138] | ✅[^138] |
| **Surface** · `views open --keys -` | ✅[^98] | ✅[^98] | ✅[^98] | ✅[^98] |
| **Surface** · watch feed + OS alerts | ✅[^99] | ✅[^134] | ◐[^100] | ✅[^99] |
| **Surface** · in-process origin (no network to the tracker) | —[^101] | —[^101] | —[^101] | ✅[^102] |
| **Surface** · config.json `capabilities` — the origin's statement of its own abilities (GDK-1152) | ✅[^152] | ✅[^153] | ✅[^154] | ✅[^155] |

[^1]: Atlassian Cloud REST (`internal/jira/client.go#New`), mirrored by the
    Jira-family sync pass (`internal/sync/run.go#defaultWatchSources`,
    `internal/sync/sync.go#Run`).

[^2]: Read-only GraphQL at `api.linear.app` (`internal/linear/client.go`),
    mirrored by the Linear pass (`internal/sync/run.go#defaultWatchSources`,
    `internal/sync/linear.go`).

[^3]: The same Jira-family pass, answered in-process by the origin
    (`internal/origin/transport.go#handlerTransport.RoundTrip`) or by a
    paired serve
    (`internal/origin/transport.go#serveOriginTransport.RoundTrip`).

[^4]: Runs on the mirror — SQLite FTS over `issues_full`, origin-agnostic
    (`cmd/gadak/agent_search.go#cmdSearch`).

[^5]: The mirror's schema is the contract (`specs/000-product/data-model.md`);
    queries never touch the origin.

[^6]: Same schema, but columns Linear does not map (issue type, components,
    fix versions, custom fields) read empty/NULL
    (`internal/sync/linear.go#buildLinearRecord`,
    `internal/linear/MAPPING.md`). The sprint columns are mapped from Cycle
    (footnote 33); `epic_key` stays empty and Linear Projects stay unmapped.

[^7]: The documented JQL subset (`docs/decisions/0007-jql-subset.md`),
    evaluated in-memory over mirror rows
    (`cmd/gadak/agent_search.go#searchJQL`) — the origin is not queried, so
    the subset is the same on every origin.

[^8]: Same in-memory evaluation; a clause over a column Linear does not
    populate matches nothing rather than erroring. A project key or a person
    that the mirror does not hold is named as not applied.

[^9]: Comments mirror with the issue (`internal/sync/sync.go#build`).

[^10]: Fetched as follow-up passes after the issue list — comments, labels,
    attachments each round-trip once
    (`internal/sync/linear.go#runLinearPass`); comment bodies are Linear
    markdown.

[^11]: Serve proxies `cfg.Site + /rest/api/3/attachment/content/{id}`
    (`internal/server/attachment.go#server.fetchAttachment`), passing the
    browser's `Range` through and relaying 206. Measured against a live
    Cloud site: the media target advertises `Accept-Ranges: bytes` and
    answers `bytes=100-199` with 206 and the right slice, on an image and on
    a 33 MB QuickTime alike — so seeking works here too. It sends no `ETag`,
    so a conditional request never becomes a 304 on this origin; gadak
    forwards `If-None-Match` anyway, which is what the Built-in origin needs
    ([^13]).

[^12]: Serve fetches `uploads.linear.app` with the workspace's Linear API
    key (`internal/server/attachment.go#fetchStoredURL`).

[^13]: The origin serves the bytes from disk with `Accept-Ranges` and an
    `ETag` (`issuetap/docs/COMPATIBILITY.md#"Attachments"`) and serve
    streams them through `origin.Client`, passing `Range` on and relaying
    206 (`internal/server/attachment.go#server.fetchBuiltInAttachment`) — so
    seeking in a video works on the path that does not go through the byte
    cache (GDK-1617). Until GDK-1613 the proxy concatenated `cfg.Site`,
    which a Built-in workspace does not have — every view answered 502 on
    both transports, in-process and paired.

[^14]: Changelog events (`internal/jira/client.go#Client.Search`) feed
    `status_changed_at` and `reopen_count`, and since v43 `started_at` /
    `cycle_hours` — all four derive from the same history in one owner
    (`internal/store/derive.go`); time-in-status is computed from
    `status_changed_at`, never stored as a column
    (`specs/000-product/data-model.md`).

[^15]: Linear's read path carries no state history — `status_changed_at`,
    `reopen_count` and `reopened_at` stay NULL
    (`internal/sync/linear.go#RunLinear`). Every Linear batch says so
    (`Batch.NoHistory`, `internal/sync/linear.go#runLinearPass`,
    `internal/sync/linear.go#SyncLinearIssue`), which is what stops the
    born-in-progress rule from guessing a start off an empty changelog. The
    flow columns do fill: the issue's own `startedAt` / `completedAt` /
    `canceledAt` stamps ride the batch as Derive hints
    (`internal/sync/linear.go#buildLinearRecord`), and the NoHistory hint
    rule fills `started_at` / `resolved_at` / `cycle_hours` from them
    (`internal/store/derive.go#Derive`). A stamp is not a timeline — no
    synthetic changelog comes from it. An existing mirror row fills when its
    Linear `updated_at` next moves, or on a full sync, which rewrites
    unchanged rows too (`Batch.Force`, GDK-1457).

[^16]: The origin keeps a changelog and serves it
    (`issuetap/docs/COMPATIBILITY.md#"Changelog"`); the same columns derive
    from it.

[^17]: `issuelinks` in the issue payload plus the link-type catalog
    (`internal/sync/sync.go#build`,
    `internal/jira/write.go#Client.IssueLinkTypes`).

[^18]: The write half refuses with `ErrNoIssueLinks`
    (`internal/origin/writer.go#ErrNoIssueLinks`); reading relations is
    [^106].

[^19]: Link-type catalog and both-direction elements
    (`issuetap/docs/COMPATIBILITY.md#"Issue link type"`,
    `issuetap/docs/COMPATIBILITY.md#"Writes"`).

[^20]: `ref`, `link KEY <url>` and `unlink KEY <url>` need an origin that
    stores remote links where gadak can read them back; every non-Built-in
    origin is refused (`internal/origin/writer.go#ErrNoRemoteLinks`,
    `internal/origin/writer.go#AsRemoteLinker`).

[^21]: Works embedded and paired (`cmd/gadak/link.go#linkRemoteURL`,
    `cmd/gadak/ref.go#addRemoteLink`,
    `internal/jira/remotelink.go#Client.RemoteLinks`); the sync pass
    refreshes the mirror only when the origin is embedded — on a paired
    workspace the rows update when `ref`/`link` writes, not on sync
    (`internal/origin/writer.go#SyncFetchesRemoteLinks`). A remote link
    whose URL is a GitHub pull request also feeds the issue's `linked_prs`,
    on the CLI and in the app (`internal/store/linked_prs.go#ListLinkedPRs`).

[^22]: Opt-in: `devStatus` in config gates the fetch and the panel
    (`internal/sync/sync.go#shouldFetchDevLinks`).

[^23]: Linear exposes no development panel to mirror — the Linear record
    builder has no dev-link half (`internal/sync/linear.go`).

[^24]: Always fetched, embedded or paired
    (`internal/sync/sync.go#shouldFetchDevLinks`); `dev link|deploy|build`
    writes pass through (`cmd/gadak/dev.go#cmdDevLink`,
    `issuetap/docs/COMPATIBILITY.md#"Dev status"`).

[^25]: Mirrored with the issue row (`internal/sync/sync.go#build`).

[^26]: Labels arrive as a follow-up fetch
    (`internal/sync/linear.go#runLinearPass`).

[^27]: Not a Linear concept in gadak's mapping — the columns stay empty
    (`internal/sync/linear.go#buildLinearRecord`).

[^28]: A per-project catalog derived from the project's issues
    (`issuetap/docs/COMPATIBILITY.md#"Project catalogs"`).

[^29]: `GET /project/{key}/versions`
    (`internal/jira/write.go#Client.ProjectVersions`).

[^30]: `ErrNoVersionCatalog`
    (`internal/origin/writer.go#ErrNoVersionCatalog`); the columns stay
    empty (`internal/sync/linear.go#buildLinearRecord`).

[^31]: The catalog is derived from the project's issues, and this is the one
    origin where a write may mint a version by name (GDK-678,
    `internal/origin/writer.go#VersionCatalog.CreatesVersionsByName`).

[^32]: The sprint columns come from the Jira Software sprint field,
    discovered per site (`internal/sync/sprint.go#ghSprintCustom`,
    `internal/sync/sprint.go#lookupSprintField`); a site without it syncs
    empty. Cloud sends an object array, Server the Java `toString` of its
    own bean — both are read, and the state is lowercased so `active` means
    the same thing on either (`internal/sync/sprint.go#pickSprint`,
    GDK-1650). The state on an issue row is re-derived from the `sprints`
    table on every tick (`internal/store/write.go#DB.ReplaceAgile`,
    GDK-1661): a sprint closing moves no `updated` on the done issues that
    stay in it, so the projection alone went stale.

[^33]: Linear's Cycle is the sprint, and it maps whole (GDK-1667).
    `Issue.cycle { id number name startsAt endsAt completedAt }` fills the
    three columns (`internal/sync/linear.go#buildLinearRecord`); the state
    is derived from the dates rather than stored — `completedAt` set or
    `endsAt` past is `closed`, a window containing now is `active`, a future
    `startsAt` is `future` (`internal/linear/client.go#CycleState`). Cycle
    UUIDs become the mirror's INTEGER sprint space through one FNV-1a derive
    (`internal/linear/client.go#SprintID`), with the UUID kept in
    `sprints.external_id` (schemaV46) so a write can walk it back.

[^135]: `/rest/agile/1.0/board` and `/board/{id}/sprint`, which answer the
    same shape on Cloud and Server — measured on Jira Software 11.3.11 DC
    (`internal/jira/agile.go#agileBase`,
    `internal/sync/agile.go#importAgile`, GDK-1654). A site without Jira
    Software has no Agile API and syncs no boards; that is silent, not an
    error. With `projects` configured the boards are listed per project
    (`?projectKeyOrId=`), and kanban boards are not asked for sprints
    (`internal/sync/agile.go#listBoards`, GDK-2069).

[^136]: `gadak sprint` (`cmd/gadak/sprint.go#cmdSprint`) over `POST
    /rest/agile/1.0/sprint/{id}/issue`, `/backlog/issue`, `/sprint` and
    `/sprint/{id}` (`internal/jira/agile.go#Client.MoveToSprint`, GDK-1655).
    Every state change re-reads the sprint listing and the issues that were
    in it, so the mirror states what the origin holds rather than what gadak
    sent.

[^35]: `GET /field` catalog (`internal/jira/client.go#Client.Fields`);
    editable kinds `text`, `number`, `date`, `option`, `user`,
    `multi_option` / `version_array`, gated by the issue's editmeta and the
    configured field allowlist. Cascading selects and textarea custom fields
    have no editor. `create --field alias=value` / `edit --field
    alias=value` take an option by id or by display label (case- and
    whitespace-insensitive); an unknown label is refused with the valid set
    and an ambiguous one with the matching `label (id)` candidates, never
    resolved to the first hit (`cmd/gadak/edit.go#matchAllowedID`). A
    multi-valued field takes the flag repeated; repeating a single-valued
    one is refused (`cmd/gadak/edit.go#shapeForArity`).

[^36]: No custom-field mapping exists (`internal/linear/MAPPING.md`).

[^37]: Only fields declared by the workspace's data exist, and there is no
    field-creation route (`issuetap/docs/COMPATIBILITY.md#"Edit meta"` —
    "fixture custom fields").

[^38]: Mirrored with the issue row (`internal/sync/sync.go#build`); the
    catalogs a write picks from are the create and edit metadata
    (`internal/jira/write.go#CreateMetaIssueType`,
    `internal/jira/write.go#Client.EditMeta`).

[^39]: `issue_type` maps from nothing
    (`internal/linear/MAPPING.md#"Linear has no issue-type concept"`).

[^40]: Editable set with allowed values
    (`issuetap/docs/COMPATIBILITY.md#"Edit meta"`).

[^41]: `parent_key` mirrors the direct parent; `epic_key` (nearest
    hierarchy-level-1 ancestor) is derived as the rows are stored
    (`internal/store/write.go#recomputeEpicKeys`).

[^42]: `parent_key` is a true mapping from `Issue.parent`; `epic_key` stays
    NULL — "epic" is a Jira-ism that would lie whenever a team nests
    sub-issues
    (`internal/linear/MAPPING.md#"hierarchy-level-1 ancestor, which is a Jira-ism"`).

[^43]: A parent must exist and sit exactly one hierarchy level above the
    child (`issuetap/docs/COMPATIBILITY.md#"Writes"`).

[^44]: Confluence Cloud through the wiki client
    (`internal/origin/origin.go#Wiki`, `internal/sync/confluence.go`). A
    team-spaces fix landed on main after this table's base (17e48607).

[^45]: Linear provides no wiki — the client refuses with one sentence
    (`internal/origin/origin.go#errNoWikiOrigin`).

[^46]: `/wiki/rest/api` spaces, CQL, pages, versions, comments
    (`issuetap/docs/COMPATIBILITY.md#"Spaces"`).

[^47]: One resolver per surface, and it branches on the origin type with no
    fallback across them (GDK-1308): Jira is `cfg.Site + /browse/KEY`
    (`web/src/lib/issue-origin.ts#issueOriginUrl`,
    `cmd/gadak/agent_issue.go#cmdOpen`); the header key anchor and the
    copy-link paste lead with it
    (`web/src/components/detail/DetailHeader.svelte#"href={issueOriginUrl(issue.issue_key)}"`).

[^48]: Linear has no site; the page Linear itself minted is stored on the
    row (`items.url`) by sync, and `gadak open`, the key anchor, copy-link
    and the palette all open that
    (`web/src/lib/issue-origin.ts#issueOriginUrl`,
    `cmd/gadak/agent_issue.go#cmdOpen`; GDK-1149). A row without a stored
    url is a missing link, never a Jira URL.

[^49]: There is no origin page — the Built-in tracker's page is this app.
    `gadak open` focuses the running serve on the issue
    (`cmd/gadak/agent_issue.go#cmdOpen`); the web has no origin link and
    copy-link pastes app links only.

[^50]: `POST /issue` (`internal/jira/write.go#Client.CreateIssue`). A CLI
    (agent) create ends the description with the actor trailer `— via gadak
    · <actor>` (`internal/origin/trailer.go#WithActorTrailer`, off with
    `actor.trailer false`); the web create does not
    (`internal/server/write_create.go#server.handleCreate`).

[^51]: Create works; assignee, labels, parent, and issue type are refused on
    create (`internal/origin/linearwriter.go#linearWriter.CreateIssue`). The
    CLI create carries the same actor trailer as Jira[^50], as the last
    paragraph of the markdown.

[^52]: `issuetap/docs/COMPATIBILITY.md#"Writes"`, with the same
    parent-hierarchy rule.

[^53]: ADF body with optional visibility and internal flag
    (`internal/jira/write.go#Client.AddComment`). A CLI (agent) comment
    carries the actor trailer as its last paragraph
    (`internal/origin/trailer.go#actorTrailerWriter.AddComment`); the web
    comment does not — the person is the author.

[^54]: Neither visibility nor internal
    (`internal/origin/linearwriter.go#linearWriter.AddComment`); the typed
    markdown is sent as it is (GDK-2157), so a mention is its text. A
    document from `--adf-file` is serialized to markdown, where mentions and
    inline media degrade to their text.

[^55]: `visibility` plus the `sd.public.comment` internal mapping
    (`issuetap/docs/COMPATIBILITY.md#"Writes"`).

[^56]: `POST /issue/{key}/transitions` with fields and comment
    (`internal/jira/write.go#Client.Transition`). A transition comment from
    the CLI carries the actor trailer
    (`internal/origin/trailer.go#actorTrailerWriter.Transition`); a
    transition without a comment gains none.

[^57]: Linear transitions carry no screen fields
    (`internal/origin/linearwriter.go#linearWriter.Transition`).

[^58]: `fields.resolution` and `update.comment` are honored, screen-checked
    (`issuetap/docs/COMPATIBILITY.md#"Transitions"`). The seeded workflow
    puts an optional `resolution` on the done transition's screen
    (`internal/origin/origin.go#builtInFixture`, GDK-1347); a workspace
    seeded before 0.20.1 has none, and its screen 400 is reworded in gadak's
    terms (`cmd/gadak/agent_write.go#formatTransitionError`).

[^59]: `PUT /issue/{key}/assignee`
    (`internal/jira/write.go#Client.SetAssignee`).

[^60]: The fields path carries assign and unassign
    (`internal/origin/linearwriter.go#linearWriter.UpdateFields`); refused
    only at create time
    (`internal/origin/linearwriter.go#linearWriter.CreateIssue`).

[^61]: `PUT /issue/{key}/assignee`
    (`issuetap/docs/COMPATIBILITY.md#"Writes"`).

[^62]: The two-part edit — `fields` replaces, `update` carries add/remove
    operations (`internal/jira/write.go#Client.EditIssue`).

[^63]: The `update` half is refused outright
    (`internal/origin/linearwriter.go#linearWriter.EditIssue`) and any field
    outside the editable set is refused
    (`internal/origin/linearwriter.go#linearWriter.UpdateFields`); labels
    are deliberately absent from Linear edit metadata.

[^64]: Editable set (`issuetap/docs/COMPATIBILITY.md#"Edit meta"`).

[^65]: Full replace on `fields`, `add`/`remove`/`set` on `update`, by id or
    by name (`issuetap/docs/COMPATIBILITY.md#"Writes"`).

[^66]: Linear's 0-4 scale; clearing a priority maps to 0, "No priority"
    (`internal/origin/linearwriter.go#linearWriter.UpdateFields`,
    `internal/origin/linearwriter.go#priorityID`).

[^67]: `edit --due YYYY-MM-DD` → `fields.duedate`
    (`cmd/gadak/edit.go#applyEditChange`); Linear takes the date as-is
    (`internal/origin/linearwriter.go#linearWriter.UpdateFields`).

[^68]: `edit --due none` → `fields.duedate = nil`
    (`cmd/gadak/edit.go#applyEditChange`).

[^69]: "clearing a due date is not supported yet"
    (`internal/origin/linearwriter.go#linearWriter.UpdateFields`).

[^70]: `fields.summary` / `fields.description`
    (`cmd/gadak/edit.go#applyEditChange`,
    `internal/jira/write.go#Client.EditIssue`).

[^71]: The typed markdown is sent as it is
    (`internal/origin/linearwriter.go#linearWriter.UpdateFields`, create
    `internal/origin/linearwriter.go#linearWriter.CreateIssue`), checklists
    and escapes included (GDK-2157). On Jira and Built-in, what markdown
    cannot carry of a body stands as placeholders in the editing source and
    `edit -m` puts it back (GDK-1396, decision 0012 addenda 1 and 2); a text
    with none over a body that has them is refused without `--force-plain`.
    Linear bodies have no such nodes, and a placeholder in a Linear edit is
    refused. `edit --adf-file` / `comment --adf-file` send a document as it
    is and skip that guard (GDK-1395) — on Linear that document is
    serialized to markdown on the way in: headings, lists, tables and marks
    survive; panels, media and mentions degrade to text.

[^72]: Any field outside Linear's editable set is refused
    (`internal/origin/linearwriter.go#linearWriter.UpdateFields`).

[^73]: `edit --type` → `fields.issuetype`
    (`cmd/gadak/edit.go#applyEditChange`).

[^74]: `ErrNoIssueTypes` — Linear has no issue types
    (`internal/origin/writer.go#ErrNoIssueTypes`).

[^75]: `issuetype` with allowed values
    (`issuetap/docs/COMPATIBILITY.md#"Edit meta"`).

[^76]: `create --parent` / `edit --parent KEY|none` → `fields.parent`
    (`cmd/gadak/create.go#createOne`, `cmd/gadak/edit.go#applyEditChange`).
    Jira has no dedicated REST parent route — the edit fields path is the
    only road. Jira Server keys only a sub-task's parent there; a standard
    issue's epic is the Epic Link custom field, and a `parent` sent for one
    is answered 204 and dropped (measured on 11.3.11). The client rewrites
    it at the dialect (`internal/jira/epiclink.go#Client.serverParent`),
    refusing by name on a Server with no Epic Link field. After any edit the
    refreshed row is compared with what was asked before it is printed as
    success (`cmd/gadak/edit_verify.go#verifyEditLanded`, GDK-1645).

[^77]: Refused on create (`cmd/gadak/create.go#createLinearOne`) and on edit
    (`internal/origin/linearwriter.go#linearWriter.UpdateFields`).

[^78]: Same `fields.parent`, with hierarchy validation and honest 400s
    (`issuetap/docs/COMPATIBILITY.md#"Writes"`).

[^79]: `POST /issue/{key}/attachments` multipart
    (`internal/jira/write.go#Client.Upload`), streamed through a pipe rather
    than buffered. The part declares its type from the filename
    (`internal/atlhttp/filepart.go#filePartHeader`): Cloud sniffs
    server-side, but an origin that keeps what it is told stored every
    screenshot as `application/octet-stream` and the app then had no
    thumbnail to show (GDK-1617).

[^80]: URL-first: reserve storage, PUT the bytes, confirm
    (`internal/origin/linearwriter.go#linearWriter.Upload`).

[^81]: `POST /issueLink`, `DELETE /issueLink/{id}`, catalog via `GET
    /issueLinkType` (`internal/jira/write.go#Client.LinkIssues`,
    `internal/jira/write.go#Client.DeleteIssueLink`,
    `internal/jira/write.go#Client.IssueLinkTypes`).

[^82]: Same routes (`issuetap/docs/COMPATIBILITY.md#"Issue link type"`,
    `issuetap/docs/COMPATIBILITY.md#"Writes"`).

[^83]: `gadak page create|edit|comment` → Confluence REST through the wiki
    client (`cmd/gadak/page.go#cmdPageCreate`,
    `cmd/gadak/page.go#cmdPageEdit`, `cmd/gadak/page.go#cmdPageComment`;
    `internal/origin/origin.go#Wiki`).

[^84]: `POST /wiki/rest/api/content`, `PUT …/{id}` with a version check
    (`issuetap/docs/COMPATIBILITY.md#"Wiki writes"`).

[^85]: No atomic claim route on Cloud — the fallback runs assignee +
    transition as two calls and says so
    (`internal/claim/claim.go#cloudFallback`,
    `cmd/gadak/agent_write.go#cmdClaim`).

[^86]: Refused before any call: claim is a Jira-workflow verb and the Linear
    writer does not implement it (`cmd/gadak/agent_write.go#cmdClaim`).

[^87]: One atomic mutation — the origin's own extension route
    (`issuetap/docs/COMPATIBILITY.md#"Claim"`).

[^88]: The `api` verb passes any Jira REST route through the origin client
    (`cmd/gadak/api.go#cmdAPI`).

[^89]: The `api` verb needs a Jira-family credential; a Linear-only
    workspace is refused (`internal/origin/origin.go#errLinearNotJira`).

[^90]: Unknown Jira routes get the honest 501 `unsupported_endpoint`
    (`issuetap/internal/api/errors.go#writeUnsupported`).

[^91]: The export reads the mirror; attachment bytes come from the origin's
    attachment route first and the source workspace's own attachment cache
    second (`cmd/gadak/migrate.go#attachSourceFor`,
    `internal/migrate/fetch.go`; GDK-1960), so a source whose origin is out
    of reach — frozen for the cutover, its credential revoked — still
    carries out everything it had already fetched. The count line names
    which of the two supplied each file.

[^92]: Linear attachment URLs are not byte-fetchable the way Jira's are, so
    only the cache can supply them; a workspace whose attachments it does not
    hold refuses without `--skip-attachments` (`internal/migrate/fetch.go`,
    the coverage refusal).

[^93]: The export's byte fetch uses the same passthrough route, behind the
    same cache fallback (`cmd/gadak/migrate.go#attachSourceFor`). Bodies
    leave as the origin's ADF beside their text
    (`internal/migrate/migrate.go#Issue.DescriptionADF`), so headings, lists
    and paragraph breaks arrive as written (GDK-1382).

[^94]: `--to linear --team KEY` sends a mirror's issues into a Linear team
    through the Linear workspace the command runs in
    (`cmd/gadak/migrate.go#migrateToLinear`, `internal/migrate/linear.go`;
    GDK-1265): issues, comments, parents and relations land; a re-run finds
    its issues by a `gadak-migrate: KEY` footer and sends only what is
    missing under them (GDK-2154); change history, wiki pages, dev links,
    custom fields and sprints stay behind and the report says so. Linear
    cannot restrict a comment, so restricted ones stay behind too, and an
    issue with a security level goes only with `--include-restricted`
    (`internal/migrate/jira.go#levelReport`).

[^149]: `--to jira --project KEY` sends a mirror's issues into a Jira Cloud
    project through the Jira credential of the workspace the command runs in
    (`cmd/gadak/migrate.go#migrateToJira`, `internal/migrate/jira.go`;
    GDK-378) — the exit `init --replace-local` never had, since that verb
    deletes locally originated issues instead of carrying them out. Issues,
    descriptions (the origin's ADF), issue types, priorities, labels,
    parents, links, comments and attachment bytes land; the status is set by
    one transition into a status of the same `status_category`, never by
    name. A re-run finds its issues by the same `gadak-migrate: KEY` footer
    the Linear path uses and sends only what is missing under them
    (GDK-2154). Left behind, and named in the report: change history (Jira
    has no changelog write API, so reopen counts and time-in-status start
    over), wiki pages (this verb writes issues; a Confluence space is not a
    destination), authorship (the credential's user is the creator and the
    source author is a line in the body), assignees, dev links, custom
    fields and sprints. The command does not refuse a Jira Server, but it
    has only run against a stand-in for one, never a real site, and bodies
    arrive there as plain text; that is why that column does not claim it.

[^95]: The migrate command creates a fresh Built-in workspace as its target,
    which must not exist yet (`cmd/gadak/migrate.go#cmdMigrate`). The
    fixture's `descriptionAdf` / `bodyAdf` slots are stored verbatim when
    they parse as a document; a body without one is wrapped as a single
    paragraph (`issuetap/internal/store/store.go#fixtureBody`; GDK-1382).
    Sprints do not fit the seed document, so they travel after it through
    the destination's Agile write API — boards, names, goals, dates and
    membership (`internal/migrate/sprints.go`; GDK-1961). A closed sprint
    holds done issues only, so closing sweeps the rest to the backlog and
    the report counts the sweep.

[^96]: All three surfaces run against the mirror; the MCP tools expose no
    write verb on any origin (`internal/mcp/tools.go#toolDefinitions`) —
    `gadak_ui_set` writes local design tokens to `config.json` and never
    reaches an origin (`internal/mcp/tools_uitokens.go#toolUISet`) — and
    `gadak_status` reports which origin the workspace has.

[^97]: The board is the same filtered list laid out as columns, saved per
    view (`web/src/lib/view-config.ts#ViewDisplay.layout`); a status-axis
    drag is a real transition where transitions exist.

[^98]: Mirror-side contract — reads saved views and emits keys; no origin call
    (`specs/000-product/data-model.md`).

[^99]: The Jira-family source notifies — OS alerts on macOS and Linux
    (`internal/sync/run.go#defaultWatchSources`).

[^100]: Linear issues are mirrored by the same loop but never notify
    (`internal/sync/run.go#defaultWatchSources`). Jira's own notification
    inbox, rules, and email are not mirrored on any origin.

[^101]: The origin is a remote host — `https://<site>.atlassian.net` for Jira,
    `https://api.linear.app` for Linear (`internal/linear/client.go`).

[^102]: Embedded in the same process
    (`internal/origin/transport.go#handlerTransport.RoundTrip`), or one hop
    to a paired serve
    (`internal/origin/transport.go#serveOriginTransport.RoundTrip`).

[^117]: Server keeps REST v2 only (a v3 route answers 401, not 404) and the
    classic `POST /search` paged by `startAt`/`total`
    (`internal/jira/client.go#Client.searchPath`, GDK-1636); `expand` is a
    list there, a string on Cloud (`internal/jira/client.go#Client.Search`).
    Users key by `name`, not `accountId` (GDK-1638); the credential is a PAT
    Bearer, because basic auth is off by default on 11.x (GDK-1640).
    Measured: 409 issues in one 3 s full sync, then quiet incremental ticks.
    Data Center states its rate-limit budget on every response
    (`X-RateLimit-*`); the Server client spaces requests from it before a
    429 (`internal/httppolicy/ratebudget.go`,
    `internal/jira/client.go#NewServer`, GDK-1646) — Cloud publishes no such
    headers and its path is untouched.

[^118]: v2 comment bodies are wiki-markup strings and land in `body_text`
    as-is; the visibility block is read into `comments.visibility_type` /
    `visibility_value` (`internal/sync/sync.go#build`). Measured: a comment
    restricted to the Administrators role mirrors as `role` /
    `Administrators`.

[^119]: Attachment bytes live under `/secure/attachment/{id}/{filename}` on
    Server, not `/rest/api/3/attachment/content`
    (`internal/jira/types.go#Attachment.Content`); `gadak attach get`
    streamed a 50-byte seed file back byte for byte. Uploads carry
    `X-Atlassian-Token: no-check` or Server answers 403
    (`internal/jira/write.go#Client.Upload`).

[^120]: The changelog arrives through the v2 `expand` list and feeds the same
    derivations. Measured: an issue moved To Do → In Progress → Done → To Do
    reads `reopen_count` 1, `started_at` set, and the Done → To Do row in
    `changelog`; Server's own Done transition sets the resolution by
    post-function, so `cycle_hours` fills when the issue is done.

[^121]: The same opt-in (`devStatus`); Server has the dev-status API and the
    sync ran clean with it on (no dev tool is connected to the lab, so 0
    rows). `gadak dev link` is refused there with a sentence about Server's
    own panel (`cmd/gadak/dev.go#refuseConnectedDevWrite`, GDK-1663).

[^122]: Boards and sprints list the same way (footnote 135), but Server's
    board listing carries no `location`, so `boards.project_key` comes from
    the per-project listing when `projects` is configured and from one
    `/board/{id}/project` read per board when it is not
    (`internal/sync/agile.go#backfillBoardProjects`, GDK-1665). Sprints
    themselves are complete: three seeded states read back as `closed` /
    `active` / `future`.

[^123]: `gadak sprint create <board> <name>`, `add`, `remove` measured on
    the lab (issue row follows: `future` after add, empty after remove);
    `start` and `close` measured the day before on the same instance
    (`sprint start 3` → the issue reads `active`; `sprint close 2` →
    `closed`). Same routes as footnote 136; the write returns 201/204 with
    an empty `text/html` body, which the page guard now lets through
    (GDK-1662).

[^124]: `gadak fields --apply` mapped Sprint, Story Points and the three Epic
    fields from the Server catalog; `story_points` read back 3/5/2/8 and
    `edit --field story_points=13` landed on a Story. Server honours field
    contexts: the same edit on a Task is refused as "not editable" because
    Story Points is not in that type's context — Jira's answer, passed
    through.

[^125]: Server publishes no `hierarchyLevel` on issue types; sub-tasks come
    from the `subtask` flag (`internal/sync/sync.go#build`) and epics are
    derived from who has a standard child
    (`internal/store/derived.go#markEpicParents`, GDK-1658). A standard
    issue's epic is the Epic Link custom field, read into `parent_key` /
    `epic_key` (GDK-1651). Measured: epic → story → sub-task reads levels 1
    / 0 / −1 with both keys filled.

[^126]: There is no Confluence Server / Data Center client — the wiki client
    speaks Confluence Cloud's API and a Server wiki is a separate site with
    v1 REST (GDK-1664). `gadak page create` on a Server workspace refuses
    and says so (`internal/origin/origin.go#errNoWikiServer`, GDK-1663).

[^127]: `gadak create` through the per-project createmeta route
    (`internal/jira/write.go#Client.createMetaServer`, GDK-1636); the
    description goes out as wiki markup and comes back byte for byte
    (`internal/origin/body.go#BodyValue`, GDK-1637). An Epic needs Epic Name
    (`gh-epic-label`) or Server answers 400 — the lab seed sets it.
    Measured: a Bug with priority, label and a formatted body created and
    re-read.

[^128]: `--visibility role=NAME` measured (a comment only Administrators can
    read mirrors with that visibility). `--internal` is a Service Management
    property and there is no JSM on the lab, so it is not measured on
    Server.

[^129]: `gadak transition KEY` lists the transitions; `done` / `new` moved
    an issue there and back, and Server's Done transition set Resolution by
    post-function. A field the transition screen does not carry
    (`--resolution` on the scrum template's Done) is Server's own 400,
    passed through unchanged — the same as Cloud; a screen carrying one was
    not configured on the lab.

[^130]: Server's assignee body is `{"name": …}`
    (`internal/jira/write.go#Client.SetAssignee`, GDK-1638); `gadak assign
    KEY dana` and `assign KEY -` measured, the row reading the username as
    `assignee_id`.

[^131]: The description round-trips as wiki markup (`h2.` / `*` lists came
    back as typed; GDK-1637); summary edits are the same v2 PUT. After any
    edit the re-read row is compared with what was asked before it is
    printed (GDK-1645).

[^132]: Same routes as Cloud; Server answers the link POST with 201 and an
    empty `text/html` body, which the page guard refused until GDK-1662
    (`internal/atlhttp/transport.go#refuseHTML`). Measured after the fix:
    link, `links` rows on both issues, unlink.

[^133]: Same two-call fallback as Cloud (footnote 85) and the same warning
    sentence; measured on the lab: assignee plus the in-progress
    transition, `atomic: false`.

[^134]: The Server workspace's issue source is `jira`, the same source id
    the notifier keys on (`internal/sync/run.go#defaultWatchSources`), and
    the feed is computed from the mirror. The sync loop was exercised on the
    lab (a comment made through the API arrived on the next tick); the OS
    alert itself was not fired on Server.

[^137]: The same `PUT` / `DELETE …/comment/{id}` on the v2 base; measured:
    `comment edit` re-read the new text, `comment rm --yes` removed the
    row.
[^138]: The board's Active sprint · Backlog · All is a filter on
    `sprint_state` (`web/src/components/board/SprintScope.svelte`), so it is
    in the URL, in saved views and in `views open --jql`; the filter bar's
    Sprint and Sprint state axes read the same columns, and `sprint is
    EMPTY` round-trips as `sprint_state=none` (`internal/jql/match.go`,
    GDK-1656). The control appears only when the mirror has a sprint row
    (`GET /api/v1/issues/sprints/`), so an origin without sprints never
    shows it — which is what the two refusal cells mean today.
[^141]: One `boards` row per in-scope team (`type = 'cycles'`, `project_key`
    = the team key) and every one of that team's cycles as a `sprints` row,
    walked each tick (`internal/sync/linear.go#importLinearCycles`). A cycle
    the listing does not carry — another team's cycle on an in-scope issue —
    keeps its issue-side projection and gets no `sprints` row.

[^142]: `sprint add` / `remove` go through `issueUpdate`
    (`internal/origin/linearwriter.go#linearWriter.MoveToSprint`); `remove`
    sends `cycleId: null` because an omitted field means unchanged. Measured
    on a live Linear team with cycles switched on: an add fills the issue's
    three sprint columns and the `sprints` row's count, a remove empties
    them again, and `sprint in futureSprints()` finds the issue in between.
    **Three verbs refuse by name.** `start` and `close`
    (`internal/origin/writer.go#ErrLinearCycleByDates`): a cycle begins and
    ends by its dates, so the place to move one is the cycle's dates.
    `create` (`internal/origin/writer.go#ErrLinearCycleCadence`, GDK-1678):
    Linear answers `cycleCreate` with "Cycle creation is not supported." —
    cycles come from the team's cadence setting. The writer's `UpdateSprint`
    maps name/goal and the window onto `cycleUpdate`; no CLI verb reaches it
    yet.

[^139]: The built-in tracker serves the same Agile surface — one scrum board
    per project, created lazily — plus `customfield_10020` in Cloud's
    object-array shape and JQL's three sprint functions, so gadak reads it
    through exactly the code path Jira uses
    (`issuetap/internal/api/agile.go`,
    `issuetap/docs/decisions/0002-agile-api-surface.md`, GDK-1666). Measured
    end to end on the built-in tracker: create, add, start, `sprint in
    openSprints()`, close.

[^140]: Same routes as footnote 136 against the in-process origin. Closing
    a sprint sweeps its unfinished issues to the backlog, the way Jira's
    own close does — measured: two issues in, `sprint close 1`, both rows
    back to no sprint.

## How this file is maintained

This file is the single owner of the matrix — the READMEs summarize it and
link here. The Jira Server column is re-measured with
`tools/jira-server-lab/seed.sh --reset` and
`tools/jira-server-lab/measure.sh` against the lab instance the runbook
describes. A commit that touches `internal/origin/writer.go`,
`internal/origin/linearwriter.go`, `internal/linear/`, `internal/sync/`, or
bumps the issuetap dependency updates this file in the same commit: a
refusal added or removed there is a cell changed here. Structural drift — a
missing file, a malformed row, a footnote marker with no definition, a
README that stopped linking — is caught by `tools/doc-checks.sh` check
**#39**, and a cited symbol that is gone by the test in `internal/archcite`;
whether a cell still tells the truth is review's job. Generating this table
from the code instead of maintaining it by hand is GDK-1301.
[^103]: The issue navigator with this view's JQL (`<site>/issues/?jql=…`,
    `web/src/lib/view-link.ts#buildViewLink`) is the whole paste when the
    JQL carries every clause the view has (GDK-1343, GDK-1858). The JQL
    comes from the server's `jql/emit/`; when a clause cannot become JQL the
    app lines follow the address and the toast names the clause.
[^104]: Linear has no public URL parameter that carries a filter, so the
    paste is the app lines alone (`web/src/lib/view-link.ts#buildViewLink`)
    — the same branch the issue copy-link takes on the Built-in origin. No
    stand-in.
[^105]: The Built-in tracker's page is this app: app lines only
    (`web/src/lib/view-link.ts#buildViewLink`).

[^106]: `Issue.relations` / `inverseRelations` in the issue query
    (`internal/linear/queries.go#issueSelection`) land as outward / inward
    `links` rows named like the Jira ones — Blocks, Duplicate, Relates
    (`internal/sync/linear.go#buildLinearRecord`); GDK-1299.

[^107]: The link-type catalog is fetched once per sync run
    (`internal/sync/sync.go#runJiraPass`) and cached into `link_types`;
    `open_blockers` resolves which types block from that catalog; only a
    source with no catalog rows falls back to the name `Blocks`
    (`internal/store/flow.go#blockingLinkTypeNames`,
    `internal/store/flow.go#openBlockersSelect`), and `gadak ready` reads
    the column (`cmd/gadak/list.go#readyBlockerFilter`). "Ready" means no
    *recorded* open blocker — block links are typed far less consistently
    than epic links.

[^108]: Linear has one blocking relation and no site catalog to fetch; a
    fixed one-row catalog rides every Linear batch
    (`internal/sync/linear.go#linearLinkTypeCatalog`), so the same column
    and verb work over the relations GDK-1299 mirrored as `links` ([^106]).

[^109]: The origin serves a link-type catalog
    (`issuetap/docs/COMPATIBILITY.md#"Issue link type"`); the column and the
    verb are the Jira path (`internal/store/flow.go#openBlockersSelect`).

[^110]: `gadak attach get` resolves the name or id in the mirror, then reads
    `GET /rest/api/3/attachment/content/{id}` through `origin.Client`
    (`cmd/gadak/attach_get.go#openAttachment`). Membership is the mirror
    query, so an id belonging to another issue is not found rather than
    fetched (`cmd/gadak/attach_get.go#resolveAttachment`).

[^111]: The Linear branch fetches the stored `uploads.linear.app` URL with
    the workspace's API key (`cmd/gadak/attach_get.go#openAttachment` →
    `internal/linear/download.go#Download`). A stored URL on any other host
    is refused before the request leaves the process (GDK-560,
    `internal/linear/download.go#IsUploadsURL`).

[^112]: The in-process Built-in origin answers the same content route, so
    the verb needs no site: measured on a `gadak init --local` workspace,
    `attach get` wrote the bytes `gadak attach` had uploaded. The branch is
    on the mirrored row's source, never a fallback
    (`cmd/gadak/attach_get.go#openAttachment`).

[^113]: Same multipart route as Jira ([^79]), streamed end to end: the CLI
    builds the multipart body through a pipe
    (`internal/atlhttp/filepart.go#FilePart`) and the origin writes it
    straight to a content-addressed file
    (`issuetap/internal/store/store.go#Store.AddAttachmentStream`). The cap
    is settings, not a constant — `gadak config set attachmentMaxMB`,
    default 1 GiB (GDK-1617) — and over it is a 413 naming the limit, with
    `gadak attach` exiting non-zero on that sentence. Until GDK-1614 an
    oversize upload was truncated instead: stored as its first 8 MiB and
    reported as success.

[^114]: `PUT` / `DELETE /rest/api/3/issue/{key}/comment/{id}`
    (`internal/jira/write.go#Client.UpdateComment`,
    `internal/jira/write.go#Client.DeleteComment`); an edit sends what a
    post sends, so a Jira Server origin's edit carries the wiki-markup
    string the post path already sends
    (`internal/origin/body.go#BodyValue`). The CLI verb is `gadak comment
    edit|rm` (`cmd/gadak/agent_write.go#cmdCommentEdit`), and an edited body
    carries the actor trailer with the same idempotence a post has
    (`internal/origin/trailer.go#actorTrailerWriter.UpdateComment`).

[^115]: `commentUpdate` / `commentDelete` over GraphQL
    (`internal/linear/write.go#Client.UpdateComment`,
    `internal/linear/write.go#Client.DeleteComment`,
    `internal/origin/linearwriter.go#linearWriter.UpdateComment`); the body
    is markdown, the same dialect `comment` posts in.

[^116]: The built-in tracker answers the same two routes since issuetap
    `17ce397` (`issuetap/internal/api/jira.go#Server.putComment`,
    `issuetap/internal/api/jira.go#Server.deleteComment`; pinned in
    `go.mod`). Measured 2026-09-09 on a fresh `gadak init --local`
    workspace: `gadak comment edit STD-2 standalone-jira:90001 -m …`
    replaced the body and `gadak comment rm … --yes` removed it, both with
    the mirror's own namespaced id.

[^143]: The sprint field's id is per-site, so its changelog rows arrived
    under that site's own custom field id and nothing could ask for them;
    sync normalises the field to `sprint` using the id it already discovers
    for the issue field (`internal/sync/sync.go#changelogField`,
    `internal/sync/sprint.go`). `Derive` then counts the distinct sprints an
    issue has entered (`internal/store/derive.go`), reading both origin
    shapes — Jira's growing membership list and the built-in tracker's
    single-id move — with one rule. Existing mirrors are recognised and
    backfilled at the v48 migration (`internal/store/flow.go`).

[^144]: Linear supplies no changelog at all (`Batch.NoHistory`), so
    `carryover_count` is NULL rather than 0 — a cycle an issue was never
    carried out of and a history that cannot be read are different answers
    (`internal/store/derive.go`).

[^145]: The built-in tracker records each sprint move in the changelog under
    the same `customfield_10020` id Cloud uses, stating the single sprint
    moved into rather than the whole membership; the one counting rule reads
    both.

[^146]: The bucket source is the only thing that changes: every metric is
    computed from a `[From, To)` span and none assumes seven days, so
    `SprintBuckets` (`internal/retro/retro.go#SprintBuckets`) reads each
    sprint's own start, planned end and completion from the `sprints` table
    and the rest of `Compute` is untouched. That table is filled on every
    origin that has sprints, so this works wherever the row above it does —
    Linear included, where the buckets are cycles.

[^147]: Listed with the fetched page — `GET
    /wiki/api/v2/pages/{pageId}/attachments`, 250 rows at a time along
    `_links.next` (GDK-2129) — and mirrored into the same attachments table
    an issue's ride, keyed apart by `item_id`
    (`internal/confluence/v2.go#Client.attachmentsV2`,
    `internal/sync/confluence.go#fetchPageRecordTolerant`,
    `internal/store/write.go#upsertPageRecord`). The page detail carries
    them in the same wire shape the issue detail does
    (`internal/server/read.go#server.handlePageDetailKey`), and the bytes
    stream from `content/{pageId}/child/attachment/{attId}/download`, one of
    the v1 routes Cloud keeps, through `origin.Wiki` on the `pages/` byte
    route, which reuses the issue byte handler rather than growing a second
    copy (`internal/server/attachment.go#server.handlePageAttachment`,
    `internal/server/attachment.go#server.fetchPageAttachment`). The listing
    was measured against a live Cloud site on 2026-12-23. Adding or deleting
    an attachment bumps no page version, so the hourly reconcile compares
    each search hit's `children.attachment` ids and versions (the ids are a
    shape measured live) with the cached set and re-fetches the page when
    they differ. A listing truncated at the expansion's limit (25) shows a
    file the cache lacks, but not that one past the limit is gone
    (`internal/sync/confluence.go#confluencePass.scanSpaces`).

[^159]: `POST /wiki/rest/api/content/{pageId}/child/attachment`, one file
    per request (`cmd/gadak/page_attach.go#cmdPageAttach`,
    `internal/confluence/client.go#Client.UploadAttachment`), then the page
    is re-read. A filename the page already carries is the site's 400,
    passed through rather than turned into a new version. Covered against a
    stand-in server, not yet a live site.

[^148]: The built-in wiki serves the page surface (footnote 46) but not this
    one: `child/attachment` and `content/{id}/download` fall to
    `handleContent`'s catch-all 501 `unsupported_endpoint`
    (`issuetap/internal/api/confluence.go#Server.handleContent`). The sync
    pass measures the refusal once, skips the listing for the rest of the
    pass, and reports the degrade in one summary line while the pages
    themselves mirror normally
    (`internal/sync/confluence.go#attachmentSupport.summary`); the byte
    proxy needs no change when the origin grows the routes — that is an
    issuetap round.

[^150]: The seed YAML is the built-in tracker's own format — a Jira, Server,
    or Linear workspace has nothing to hand over in it, and the verb says so
    instead of exporting an empty document
    (`internal/origin/origin.go#EmbeddedSnapshot`).

[^151]: `gadak workspace export [--out FILE]` writes the persist file's
    contents as the seed YAML `origin/issuetap.yaml` always was — the export
    half of a format that until GDK-768 could only be imported. The REST
    twin is `GET /api/v1/issues/origin/export/`, and the gate (built-in
    origin, not paired — a paired client must not mint a fresh origin on the
    wrong machine) is one owner for both halves
    (`cmd/gadak/workspace_cmd.go#exportWorkspace`,
    `internal/server/origin_rest.go#server.handleOriginExport`).

[^152]: One owner states the whole block — `origin.CapabilitiesOf`
    (`internal/origin/capabilities.go#CapabilitiesOf`) — and config.json
    carries it beside the legacy `originWritable`, which stays as an alias
    of `capabilities.issueWrite`
    (`internal/server/settings.go#webConfigDoc.Capabilities`). The axes on
    Cloud: `issueWrite`, `wikiWrite` and `identity` follow the site
    credential (with no token all three are false — the row the
    set-credentials CTA lives on), `originDeepLink` + `originBaseUrl` need
    only the site, and `credentialRequired` is true: the site token is the
    one credential the in-app dialog can rotate. The origin type × transport
    expectation table is `internal/origin/capabilities_table_test.go`.

[^153]: Same owner and block; Server states `wikiWrite` false — there is no
    Confluence Server client ([^126]) — and `credentialRequired` true: the
    PAT is a site credential
    (`internal/origin/capabilities.go#CapabilitiesOf`).

[^154]: Same owner and block; Linear states `issueWrite` **false** on
    purpose — a Linear key rides the per-key credential gate
    (`credential.linear`), not the Jira-family predicate the axis aliases —
    `wikiWrite` false ([^45]), `identity` false (an API key has no email for
    auth/me to answer with), and `originDeepLink` true with an empty
    `originBaseUrl`: the link is the per-issue URL the mirror stores ([^48]),
    never a base the client could build from.

[^155]: Same owner and block; the built-in tracker states `issueWrite` and
    `wikiWrite` true on both transports (issuetap answers issue and page
    writes in-process and one machine away), `identity` false — anonymous
    writers are the norm here and every write still lands — and
    `credentialRequired` false: no site token exists on this workspace to
    rotate, so the SyncTab entry point stays hidden
    (`web/src/components/settings/SyncTab.svelte`). Web surfaces ask this
    block through `can(...)` (`web/src/lib/config.ts`) instead of guessing
    from the workspace kind, an empty site URL, or auth/me identity — the
    class of defect GDK-1152 closed; `web/src/lib/capability-gate.test.ts`
    is the source gate that keeps it closed.

[^156]: Refused: on a Jira or Linear workspace the account is the identity,
    so `gadak me set` exits with that sentence (`cmd/gadak/me.go#meSet`),
    the settings PUT answers `actor_not_gadak_origin`
    (`internal/server/settings.go#applySettings`), and the web hides the
    field (`web/src/components/settings/WorkspacesTab.svelte#identityHere`).
    Agents still stamp an identity through `gadak config set actor`.

[^157]: `gadak me set "Your Name"` writes the person block
    (`cmd/gadak/me.go#meSet`); the web and phone Settings name field writes
    the same block through the two person verbs
    (`internal/server/settings.go#applySettings`); the transports send
    `X-Issuetap-Actor-Type: person` so the origin provisions a human account
    (`internal/origin/transport.go#handlerTransport.RoundTrip`); a phone
    reaching the serve declares the name per request as
    `X-Gadak-Actor-Name`, attribution only
    (`internal/server/viewer.go#server.withViewerActor`).

[^158]: Opt-in, reading only: with `remoteLinks` set, a pass reads
    `/remotelink` for each issue it fetches, and `gadak sync --full` fills
    the rest (`internal/sync/sync.go#remoteLinksFor`,
    `internal/origin/writer.go#SyncFetchesRemoteLinks`). Off by default
    because Jira answers one issue at a time. Response shape measured on a
    public Jira 10.3 Server; the pass itself ran in tests only. `ref` and
    `link KEY <url>` still refuse here ([^20]).
