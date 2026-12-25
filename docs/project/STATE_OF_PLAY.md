# State of Play

**Read this first if you are picking this project up.** It is the bridge between
"what the docs describe" and "what actually exists right now", written so a fresh
session can start work without re-deriving anything.

Last updated: 2026-09-14 — main at v0.22.1, a patch on v0.22.0 (a copied
Jira link is the Jira link alone, GDK-1858), and v0.22.0 is **the release where a self-hosted
Jira became an origin and a sprint became an object**: `gadak init --site
<base-url> --server` binds Jira Server / Data Center with a personal access
token and reads every shape Server sends as Server sends it; the mirror
carries `sprints` and `boards` tables, `gadak sprint` writes through the
origin and re-reads, the board scopes by active sprint / backlog / all, and
*Weekly retro* is a screen that can be cut by sprint; `gadak doctor` says
which binary and which signature answered, and the daily GitHub update check
is gone. Before it, v0.21 was the release where the mirror tells you what
happened while you were away: `gadak retro` prints a
weekly retrospective with its definitions beside the numbers — and, since
the retrospective materials landed, the in-progress tail, the bucket's
surprises and the closures by type under it, with `--explain` saying how to
read each one — the list
opens on a "since you were last here" line and an issue on a resume card,
age and staleness are measured against the workspace's own cycle times
instead of a fixed day count, five built-in views ship in two stances,
agent writes on Jira Cloud and Linear carry a "via gadak" trailer, the
skill installs on seven agent hosts, the site and the type speak Japanese,
the phone opens the serve in its browser, and every landing clip is recorded in en, ko
and ja over a mirror translated into that language. A second release audit
ran before the tag (GDK-1563): six read-only axes, 28 findings fixed in
seven parallel rounds — one Esc closes one surface (an ordered claim stack
owns the key), menus never wait on the origin in silence, `reporter = …`
JQL no longer answers zero rows, wails is a pure upstream pin again, and
captures, tree walks, the JSON envelope and the jql binding each have one
owner. On top of **the patch where the Windows
app is on the Microsoft Store** (0.20.2): the Store-signed package (product
9NZW91TXH36G, certified 2026-09-05; the Store has served the 0.20.2
package since 2026-09-06, `winget` finds it under the msstore source, and a
Store install on the verification box put `gadak` on `PATH`) is the Windows
install route in every guide, `gadak-desktop.exe` is a GUI-subsystem image
at last (the console window beside the app since 0.16 is gone, and the pack
asserts the subsystem), the Store manifest declares a `gadak.exe`
app-execution alias and ja-JP; Linear relations mirror as `links`; a terminal key under the
resting pointer clicks at once; `wiki.*` config aliases; one name per field
in the list and one link-type catalog per workspace; and a fix round closed
the Confluence page-version FK death under two sync processes, the
transition id/status-id refusal's recourse, and two CI flakes. On top of
**the patch where a formatted body survives a markdown edit** (0.20.1):
the editing source carries a placeholder
for every node markdown cannot say (`<!-- adf:N:HASH … -->`, decision 0012
addendum 1) and the write puts each back where its marker stands, so an
agent's `gadak issue` → edit → `edit -m -` is lossless and `--adf-file` is
the raw path; `gadak issue` prints markdown; the list toolbar is one
view-settings menu; and a fix round closed resolution on a Built-in close,
the batch spelling of the edit flags, avatar initials, markers quoted in
code, and the terminal resize the kernel accepted but did not take (the
week-old CI flake, caught by a read-back and fixed by re-issuing). Same-day
on top of **the release where the shell is in the window, and it is the
issue's shell** (0.20.0): the terminal dock is a band
across the whole window with a roster column on its left and an appearance
of its own (dark under every theme, `follow` on request, a Settings →
Terminal tab; the light palette declares its own ANSI sixteen), `gadak
claim` typed in the pane names the roster tab after the issue, and the
README and the landing show exactly that in gadak's own pane — the
paper-terminal composites retired. A pass over the surface came with it
(sidebar as a return path, one-row toolbar and 36px rows, one property list
in the detail, one header band for every column screen, motion tokens,
first-run copy), back works everywhere, and a mirror can leave for Linear
(`migrate --to linear`), be backed up (`gadak backup`) or pair with the
home origin's wiki. Two pre-tag audits ran — the GDK-1310 delta audit and
GDK-1363 over the dock commits — and their findings landed before the tag
(one keyboard regression, GDK-1364; the rest precision). The recording
rigs migrate the demo mirror onto the built-in tracker so a claim on camera
is a real write, which found migrate dropping status categories (GDK-1361).
Under it, 0.18.1 (2026-08-26), **the patch where the terminal cleans up
after itself**, same-day on top of **the release where the agent moves in**
(0.18.0). `gadak serve` owns a PTY behind `/api/v1/terminal/` and one session core
feeds three renderers — the web pane (yeoul since 0.25.0; xterm.js before it, the
single web renderer since the ghostty-web default lost a measured shootout, GDK-1041 — parity on
throughput, IME composition and alt-screen at 189 KB gzip heavier, so the
dependency went away), the desktop app (a wails GoStream, because a WebSocket
cannot ride a custom scheme and the app opens no port), and the phone. A
third pairing scope, `terminal`, opens a shell and nothing else; a serve or
origin token opens no shell at all. **The pane ships Beta** — the ghostty
IME edge that mark was honest about is gone with the renderer (xterm
measured at parity). The phone does the
whole loop too, as a page the serve hands out (the iOS app of that time was
removed in GDK-2267). Also: `create --type` takes
Jira's English names on a localised site, and the site serves the changelog
with the SEO surface it never had. Behind the tag are three defects found *on
camera* while recording the release clip — a false `GADAK_TERMINAL` warning, an
agent skill that never said dashboard rows are positional, and a one-shot
ui-focus file any second client can steal ([GDK-960], still open).
Under it, 0.16.1. The tag that finished 0.16:
Linear is a write-through source ([GDK-263], [GDK-360], [GDK-361]) — a
`"linear"` block in the workspace `config.json` (`apiKey`, optional
`teamIds`) and `gadak sync --source linear` mirrors issues, comments,
labels and attachments; writes route by the mirror's source for the key
(comment, transition against the team's workflow states keyed by id,
summary/priority/due-date, assign, file attach). Label edits, clearing a
due date, and state history (`status_changed_at` stays NULL) refuse
honestly rather than half-applying. Wiki page create, edit, and comment
write through the origin ([GDK-380], [GDK-381], [GDK-382]).
Under it, v0.16.0, the release where gadak stops needing an
Atlassian account and stops needing a Mac: the built-in tracker, whose origin
is an in-process minimal Jira (`issuetap`) — mirror still a disposable cache,
every write through the origin, and the origin persist is on-disk SQLite in
WAL mode so a local CLI and a live serve can both embed the same file
([GDK-936]; pairing remotes still reach origin through the serve
passthrough). Earlier single-writer routing ([GDK-333], [GDK-340], and a
post-tag hardening wave [GDK-241] and [GDK-342]–348) is gone.
Windows gets a desktop zip and honest SmartScreen docs, Linux gets
tarball + `install-service`, Omarchy gets a bar widget verified on a real
guest. Issue editing now follows the issue's own editmeta: due date,
plain-text description with a format-loss guard, custom-field editors by
kind, `p` for priority. The hosted demo opens on the product, feedback
channels live in a Settings About tab and the macOS Help menu, the README
carries a coverage matrix instead of adjectives. (Linear shipped in 0.16.0
as a read-only client measured against the live API but unwired; 0.16.1
wired it as a source that writes.)
Under it, v0.15.0, the release that opens gadak outward:
`gadak://` deep links with producers on every surface (a copy-link action on
the detail, `gadak issue KEY --link`, and a documented contract for extension
authors), search fast enough to sit under someone else's keystroke (key
lookup before FTS, 20k-mirror worst case 1.6s → 110ms), a dark theme built
to the same measured contracts as light, Korean IME composition that no
longer flashes the list, chosung matching retired product-wide, and the
first run of the per-minor full-codebase audit (28 findings fixed, the rest
labeled `carryover-v0.15`).
Under it, v0.14.2, the onboarding-and-recovery release:
every token trap Atlassian's own page offers is now named *before* the paste
rather than after the 401, a rejected token is recoverable from the read path
(not just from a write), picking no projects is a scope instead of an
unfinished form, the embedded agent skill knows the write verbs the CLI
actually has, `gadak skill install` treats an upgrade as an upgrade, a quiet
Confluence tick reads zero page bodies (19.4s of a 21.4s tick), and
`gadak issue <KEY> --derive` explains where the derived columns came from.
Under it, v0.14.1, the dogfooding-day release: CLI writes
grew `create`, `attach`, `edit` and batch creation; the hosted demo dropped
its service worker for an in-page fetch adapter and gained a static first
frame readable at phone width; the browse pane yields to dialogs and toasts;
and the never-exercised in-app self-updater was removed — the macOS app is
notify-only (banner + brew/dmg), and releases deliberately ship no
`gadak-desktop-darwin-<arch>.zip`. The v0.14.0 base under it: the MCP surface
rebuilt around `query` with error echoes, the three pipe contracts written
down (`issues_full` + RECIPES, `gadak sql` stdout, `views open --keys -`),
personal-row export/import, brew renamed so `gadak` is the app cask, and the
first live benchmark (`docs/BENCHMARKS.md`). Last tagged: v0.26.0.

## In one paragraph

The tool works end to end on two surfaces over one SQLite mirror: the web UI
(`gadak serve`, or the desktop window around it) and the CLI that doubles as the
agent interface (`gadak issue/search/comment/transition/assign/sql`, plus an MCP
server for clients without a shell). `gadak demo` runs the whole thing against a
bundled snapshot with no Jira account. Sync (full, incremental, reconcile), the
read API, write-through, the settings UI, the enrichments plugin boundary with
working examples, i18n, single-binary packaging, and a Playwright suite are
implemented and tested. Identity is the stored Jira credential — there is no
account and no login.

## What is verified to work

Each claim here was executed against the real public demo site or the committed
snapshot, not assumed.

| Claim | Evidence |
| --- | --- |
| Full sync mirrors the demo site | 534 issues in ~5 s, `gadak sync --full` |
| Incremental sync is idempotent | Immediate re-run: fetched 193 (overlap window), changed 0, `version` unchanged |
| Derived fields match seeded ground truth | 224/144/166 per category and 95 reopen transitions — `examples/demo.db` counts |
| Live write-through | Comment and transition executed against real Jira; response carried the refreshed IssueLite (`comment_count` 0→1) |
| Settings round-trip without restart | `PUT settings/` → `config.json` reflects immediately; `groupRules` classified 39 issues on the next read |
| Plugin boundary | Two SQL statements (insert into `enrichments`, bump `sync_state.version`) surfaced a deploy badge and PR list in the API |
| Browser E2E | `playwright test --config e2e/playwright.config.ts` against `examples/demo.db` (`e2e/*.spec.ts` only; `demo/` and `hosted/` ignored) |
| Derived reopen_reason / cloned_from | Live demo-site sync: 87 reopened issues, 42 carrying a derived reason |
| Plugin examples end to end | `examples/plugins/github-prs` and `csv-import` run against a copy of the snapshot; the API then returns `linked_prs` and both the list badge (`deploy_status`) and detail `deploy` |
| Single binary | `go build` embeds `dist/app`; a fresh binary with no `--static` serves the UI and `/api/v1/issues/bootstrap/` returns 200 |
| Agent CLI | `gadak issue NMB-20`, `gadak search pagination`, `--json` shapes verified against the demo profile |
| JQL subset | `internal/jql` parse/emit/match tests; `gadak search --jql` and `POST /api/v1/issues/jql/` round-trip `project` + `statusCategory` against the fixture |
| Jira filter import | Sync `GET /filter/my?includeFavourites=true` → `source_queries`; sidebar **Jira filters**; partial JQL listed |
| Agent view focus | `gadak views open --jql '…'` writes `ui-focus.json`; the app / serve tab applies the hash; `--no-open` for tests |
| Secret scan | `scripts/scan-internal.sh` clean across the tracked tree and the demo snapshot |
| Release artifacts | `goreleaser release --snapshot` → six archives; the extracted darwin/arm64 binary serves the embedded UI and a 200 bootstrap with no `--static` |
| MCP server | stdio JSON-RPC round trip: initialize / tools/list / all five tools; write SQL rejected as a tool error; stdout carries frames only |
| Demo media | `make media` regenerates the hero GIF/MP4 and the agent-focus split (terminal + paper list) from the snapshot |
| Attachment cache | Fake-Jira test: one upstream fetch for two views, `immutable` validator on the second, and a cached image still served with the credential removed. Live: 0.6 ms from disk |
| Inline comment images | Live demo site: three uploads, a comment carrying two media nodes with real UUIDs and `alt` filenames, both rendering in a browser at full resolution |
| Offline attachments | `gadak demo` imports `examples/attachments/`; both inline images render with no Jira account |
| Onboarding | Live site: credential rejected vs verified, four projects listed, 409 on a concurrent sync start, progress 100 → 193 → done |
| Settings runtime panel | `GET settings/` carries profile, absolute DB and config paths, sizes, counts, watermark; a 5-second sync interval is refused with 400 and the credential survives a PUT |
| Whole test tree | `go test ./...` green across store/jira/sync/server/tools; `npm run typecheck` 0 errors |
| Gates | G1–G4 test evidence recorded per task in `../specs/000-product/tasks.md` |

## How the pieces fit

- `internal/store` — SQLite schema (documented in `data-model.md`, promised in
  part), migrations,
  FTS5, derived-field computation. Single writer, WAL.
- `internal/jira` — stdlib REST client: token-cursor search, changelog/comment
  paging, retry/backoff, id/category-only logic.
- `internal/sync` — full/incremental/reconcile passes, watermark with a 2-minute
  overlap, `SyncIssue` for post-write refresh, `Watch` loop.
- `internal/server` — the whole HTTP contract (`contracts/api.md`): bootstrap
  ETag, delta, detail (history carries `from_category`/`to_category`), search,
  attachment proxy, write-through, `settings/`, enrichments merge.
- `internal/config` — `~/.gadak/config.json` (0600). **Profiles**: `--profile x` /
  `GADAK_PROFILE` keep separate credentials and mirrors under
  `~/.gadak/profiles/x/` — this is how one machine points at a work site and the
  demo site at once.
- `web/` — the Svelte app. Feature flags (`feed/deploy/qa/teamGroups`)
  actually gate their surfaces; staleness comes from `status_changed_at`; i18n
  catalogs live in `web/src/lib/i18n/`.
- `tools/seed-demo` — Go port of the demo-site seeder (the Python original is
  gone).
- `internal/mcp` — stdio JSON-RPC server, ten tools (four reads, `gadak_retro` for the retrospective document, `gadak_sprint` for one sprint's daily burn-up, `gadak_recents` for this machine's read trail (which `gadak_issue` and `gadak_search` append to), `gadak_show` for presentation, and the `gadak_ui_tokens` / `gadak_ui_set` design-token pair that writes `config.json` only), no writes to the mirror or to Jira, no SDK.
- `internal/attachcache` — attachment bytes on disk, content-addressed, single
  flight, LRU budget. Why it exists: proxying every image view contradicted the
  premise, and a cached image renders with no credential, which is what lets the
  offline snapshot show real screenshots.
- `internal/snapshot` — `gadak snapshot`. Builds a fresh schema and copies rows
  into it rather than duplicating the file, so personal tables leave no residue;
  optional timestamp spreading and issue cloning for fixtures.
- `internal/teamconfig` — `gadak team export/import`. Whitelist-only settings
  sharing; a reflection test refuses to compile past an unclassified `Config`
  field.
- `internal/secretscan` — the credential-shaped patterns every outbound
  artifact is checked against. Separate from both producers on purpose: a
  snapshot and a team file have nothing else in common, and whichever owned the
  patterns would have become the other's dependency.
- `examples/plugins/` — working enrichment plugins (GitHub PRs, deploy status
  from git tags, CSV import) with self-tests behind `make plugins-test`.
- `e2e/` — Playwright suite over `examples/demo.db`; runs in CI. `e2e/demo/` and
  `tools/tapes/` are the recording pipeline (`make media`), excluded from it.

## The plugin boundary (how company-specific surfaces come back)

The open-source core does not embed a GitHub/CD/test-management client.
Development-panel pull requests live in `dev_links`: the built-in tracker
writes them through `gadak dev link` / `gadak dev scan` (the latter shells
out to user-invoked `gh`); a Jira Cloud workspace mirrors Jira's
dev-status into the same table when `devStatus` is on. Separately, an
external process — any language, any schedule — may still upsert rows into
the `enrichments` table and bump `sync_state.version`; the server merges them
into list rows (`deploy_status`, `qa_impact_*`) and detail responses
(`deploy`, `qa_context`, `linked_prs`, `development_opinion`). The web PR
list is not gated on `features.deploy`. Payload shapes:
`docs/PLUGINS.md`. Enrichments can never shadow mirrored fields.

## What remains before a public launch

| Item | Task | Note |
| --- | --- | --- |
| Live-site assignee display names | T6.8 | The committed snapshot is clean (fictional personas); the live site shows placeholder handles until each invitation is accepted. Affects live-site screenshots only |
| Zero-install hosted demo | v0.3 | Live at https://gadak.dev/demo/ (the apex is a static landing page, GDK-676) — static JSON + an in-page fetch adapter (not sqlite-wasm; the former demo-sw.js was retired for in-app browsers, decision 0004 addendum). `make hosted-demo` → `dist/hosted/`; Pages workflow deploys on `main` |
| Web push (VAPID) | v0.2 | Removed ([GDK-711]): vendor push services are outbound traffic `SECURITY.md` does not list; the server already 404s the endpoints. Desktop native notifications were the stated replacement but are not built (`desktop/` imports no notification API — v0.18 audit); the sync `--watch` OS notifier on the CLI side is what exists |
| Bootstrap payload cost at 10k | G5 | ≈61 ms/op on an M4 Pro — over the 50 ms product target, but it is a once-per-boot cost and the client caches it in IndexedDB. Streaming or a columnar payload is the lever if it matters |

Everything else on the original launch list is done: benchmarks (T6.7), the CI
secret scan (T7.4), Docker and the release pipeline (T7.5/T7.6), the MCP server
(T5.4), and the demo media pipeline.

## Operational notes

- All commits are authored `midagedev <midagedev@users.noreply.github.com>`.
- Everything in CI runs against `examples/demo.db`; no Jira credential is
  needed to build, test, or review a change. The snapshot's personas are
  fictional.
- Live-site verification uses a throwaway Atlassian site through a named profile
  (`gadak --profile demo …`). Credentials live outside the repo by construction —
  see [SECURITY.md](../../SECURITY.md).
- From this tree, `.github/workflows/desktop-release.yml` attaches an unsigned
  Windows portable zip (`Gadak-<ver>-windows-<x64|arm64>.zip`) on `v*` tags,
  next to the macOS dmg. Staying unsigned is the decision ([GDK-211]; why, in
  `WINDOWS-SIGNING.md`). The first release that carries
  the zip is 0.16. `tools/winsmoke.ps1` is the real-machine startup gate;
  it is not a CI job (`windows-latest` has no interactive desktop).

## Hard-won knowledge (do not rediscover these)

1. **Organization API keys are not product API keys.** `ATCTT` keys from
   admin.atlassian.com 401 on every product endpoint; you need a user token
   (`ATATT`) with Basic auth.
2. **Team-managed projects lack `priority`/`components`/`fixVersions`.**
   Company-managed only for demo data.
3. **Jira localizes type/status names per account language and ignores
   `Accept-Language`.** All logic keys on ids or `statusCategory`. The sync test
   suite runs the same fixture in English and Korean and asserts identical
   derived output.
4. **A reopen is a `done`-category → non-`done` transition.** Never a name match.
5. **Default workflows have a direct `Backlog -> Done` edge** that leaves a
   one-entry changelog; the seeder walks the category ladder instead.
6. **Changelog history cannot be backfilled.** Time spread is a snapshot-tool
   concern (T6.4).
7. **`search/jql` supports `expand=changelog`** with `nextPageToken` paging; when
   an issue reports a truncated changelog, page `GET /issue/{key}/changelog`.
8. **Issue deletion needs a permission the default scheme lacks.** Plan seeding
   runs assuming you cannot undo.
9. **The frontend build target rejects top-level `await`** — `web/src/main.ts`
   wraps its config load in an async IIFE.
10. **Admins cannot set display names on Jira Cloud** for accounts outside a
    verified domain; only the account holder can, after accepting the invite.
11. **Go's ServeMux panics at registration on intersecting patterns**
    (`watches/{key}/` vs `{key}/assignee/` under the same method). The server
    registers one `{key}/{action}` pattern and branches inside;
    `TestRoutesRegister` keeps it honest.
12. **goreleaser `--clean` empties its own output directory.** Pointing it at
    `dist/` deleted `dist/app`, the web build `go:embed` needs, so every tagged
    release would have failed its own before-hook. Output goes to `.release/`.
13. **The sync-health badge reads `sources.synced_at`, not the watermark.** A
    quiet project's watermark stays in the past forever and would read as
    permanently delayed; recordings freshen the former (`GADAK_FRESHEN=1`).
14. **`waitForLoadState('networkidle')` is a trap here.** The client polls for a
    delta every 15 s, so "no network for 500 ms" only becomes true after that
    poll fires. Wait on the boot payload instead.
15. **JQL `updated` comparisons are minute-granular and read in account time.**
    The watermark is stored verbatim and rendered into JQL with the offset Jira
    supplied; the 2-minute overlap makes the boundary loss-proof.

## Where to look for what

| Question | File |
| --- | --- |
| What is the product and why | `CONCEPT.md`, `../README.md` |
| What am I allowed to do | `../.specify/memory/constitution.md` |
| State of every task, with test evidence | `../specs/000-product/tasks.md` |
| Database contract | `../specs/000-product/data-model.md` |
| HTTP contract | `../specs/000-product/contracts/api.md` |
| Sync behavior | `../specs/000-product/contracts/sync.md` |
| Plugin payloads | `PLUGINS.md` |
| Agent access | `../specs/000-product/contracts/agent.md`, `AGENT_ACCESS.md` |
| Gate definitions | `../specs/000-product/gates.md` |
| Why it is shaped this way | `decisions/` |
| Running locally | `runbooks/local-dev.md` |
| Refilling demo data | `../tools/README.md` |
| Browser E2E | `../e2e/README.md` |

[GDK-211]: https://midagedev.github.io/gadak/backlog/#/?ks=GDK-211
[GDK-241]: https://midagedev.github.io/gadak/backlog/#/?ks=GDK-241
[GDK-263]: https://midagedev.github.io/gadak/backlog/#/?ks=GDK-263
[GDK-333]: https://midagedev.github.io/gadak/backlog/#/?ks=GDK-333
[GDK-340]: https://midagedev.github.io/gadak/backlog/#/?ks=GDK-340
[GDK-342]: https://midagedev.github.io/gadak/backlog/#/?ks=GDK-342
[GDK-936]: https://midagedev.github.io/gadak/backlog/#/?ks=GDK-936
[GDK-711]: https://midagedev.github.io/gadak/backlog/#/?ks=GDK-711
