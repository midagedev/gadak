// App state (Svelte 5 runes). One store module: the connection to
// the serve, the issue snapshot, and navigation. Screens mutate state only through the
// exported functions.

import { request, isShutOut, setApiActorName, ApiError, type Envelope } from './api'
import { VISIT_DEBOUNCE_MS } from '../../../web/src/lib/history'
import {
  SCOPE_MY_WORK,
  feedAfterRead,
  foldVisit,
  migrateScopeId,
  relatchBoundary,
  sessionDelta,
  setFlow,
  type FeedResponse,
  type MarkFeedReadResponse,
  type SessionDelta,
} from './domain'
import {
  ACTOR_NAME_KEY,
  CACHE_KEY,
  FIELD_SPECS_KEY,
  PAGES_KEY,
  RECENTS_KEY,
  SCOPE_KEY,
  SPRINTS_KEY,
  VIEWS_KEY,
} from './storage-keys'
import { countKeys, mergeDelta } from './delta'
import { readList, writeList } from './list-store'
import { loadSprints } from './sprint'
import { applyTerminalFontSize, readTerminalFontSize, writeTerminalFontSize } from './termprefs'
import type { GroupBy } from '../../../web/src/lib/view-config'
import type { ListOrder } from '../../../web/src/lib/issue-sort'
import type {
  BootstrapResponse,
  CredentialDoc,
  DeltaResponse,
  FieldSpec,
  FlowSummary,
  IssueLite,
  Me,
  PageLite,
  PagesResponse,
  SavedViewDoc,
  SourceViewDoc,
  SprintRow,
  SprintsResponse,
  ViewFilters,
  ViewsResponse,
  VisitedRow,
} from './types'

/**
 * Who draws the one column (GDK-902, DESIGN.md §2). Not a tab set: the
 * owners a user actually has are the scopes they made at the desk, an
 * unbounded list that never fitted fixed slots. `list` means "the current
 * scope draws the column" — which scope stays `app.scopeId`.
 */
export type Owner = 'list' | 'shell' | 'sprints' | 'retro'
/** Push layers above the column. Settings is one; it is not an owner. */
export type Layer = 'settings'
/** 'unreachable': the serve did not answer the page's first question, or it
 *  no longer lets this browser in. */
export type Phase = 'boot' | 'unreachable' | 'ready'
export type DetailRef = { kind: 'issue'; key: string } | { kind: 'page'; key: string }

/**
 * Where the rows held came from, which is what lets a sync ask for the changes
 * only (GDK-2265).
 */
interface Base {
  /** The serve's clock when it last answered. */
  serverTime: string
  membersVersion: string
  /** When the whole list was last read, by this phone's clock. */
  fullAt: number
}

/** An older build's has no `fullAt`. */
type Snapshot = Partial<Base> & { issues: IssueLite[] }

interface PagesCache {
  pages: PageLite[]
  etag?: string | null
}

/** What bootstrap carries beside the rows; a 304 brings neither (GDK-2212). */
interface SpecsCache {
  specs: FieldSpec[]
  flow?: FlowSummary | null
}

interface ViewsCache {
  views: SavedViewDoc[]
  sources: SourceViewDoc[]
}

/* The lists a sync brings are replaced, never changed in place, so they are held
 * raw: as deep state every field of 17,000 issues was read through a proxy, and
 * one count over them took half a second on a phone (GDK-2263). */
let heldIssues = $state.raw<IssueLite[]>([])
let heldPages = $state.raw<PageLite[]>([])
let heldSprints = $state.raw<SprintRow[]>([])

export const app = $state({
  phase: 'boot' as Phase,
  /**
   * Whether this serve can write to origin (GDK-952): GET credential/'s
   * `configured` bit, probed in sync's cycle. 'unknown' — probe not answered — draws like
   * 'on': a paint cannot conjure a credential, and the refusal sentence
   * stays one honest tap away.
   */
  writes: 'unknown' as 'unknown' | 'on' | 'off',

  get issues(): IssueLite[] {
    return heldIssues
  },
  set issues(next: IssueLite[]) {
    heldIssues = next
  },
  me: null as Me | null,
  /** Views the developer saved at the desk (GET issues/views/ → `views`). */
  views: [] as SavedViewDoc[],
  /** Jira filters imported at the desk (same response → `source`). */
  sources: [] as SourceViewDoc[],
  /** Mirrored wiki pages (GET issues/pages/). Empty → no Documents section. */
  get pages(): PageLite[] {
    return heldPages
  },
  set pages(next: PageLite[]) {
    heldPages = next
  },
  /**
   * The mirror's sprint rows (GET issues/sprints/, GDK-1867). Empty on a
   * kanban workspace, on a serve older than the route, and offline before
   * the first answer — all three mean the same thing to the Issues screen:
   * no sprint line and no sprint scope. Never derived from the issue rows:
   * a sprint the snapshot has no issues for still exists, and `state` lives
   * only here.
   */
  get sprints(): SprintRow[] {
    return heldSprints
  },
  set sprints(next: SprintRow[]) {
    heldSprints = next
  },
  /**
   * The site's discovered custom fields (bootstrap `field_specs`, GDK-1870)
   * — the Fields section's extra rows, in the order the site's own catalog
   * lists them. Empty on a serve older than the field, on a site that
   * configured none, and offline before the first answer; all three mean the
   * same thing to Detail: the system rows it can derive, and nothing else.
   */
  fieldSpecs: [] as FieldSpec[],
  /**
   * Personal feed (GET issues/feed/), the glance strip's data (GDK-871).
   * Null = no cycle has answered yet — the strip is absent,
   * never an error chrome (optional surface, DESIGN.md §1).
   */
  feed: null as FeedResponse | null,
  /**
   * Last scope the user picked; the heading is this scope's name. The first
   * run wants My issues — the desk's first-run rule (GDK-1542). It is a
   * *want*, evaluated at module load before auth/me has answered, so the
   * identity condition lives in `resolveScope`/`defaultScopeId`: without an
   * identity the row is not offered and All open is what paints.
   */
  scopeId: SCOPE_MY_WORK as string,
  /**
   * True once the first bootstrap attempt has settled — cache restore,
   * successful sync, or a failed sync. Distinct
   * from "a snapshot exists": that is `showOfflineBanner` / `issuesBootKind`.
   */
  loaded: false,
  syncing: false,
  offline: false,
  lastSyncAt: null as Date | null,

  /**
   * The column's owner (GDK-902). Boot is always `list`: the first paint is
   * the scope's rows, so "what's on my plate" stays a glance with no taps.
   */
  owner: 'list' as Owner,
  /**
   * True once the shell has been the owner at least once. The Shell mounts
   * on that latch, so opening the page does not boot a PTY nobody asked for; once
   * mounted it stays mounted (hidden with `.off`) so the session survives a
   * switch back to the list.
   */
  shellEntered: false,
  /**
   * True once the sprints screen has been the owner at least once (GDK-1827)
   * — the same latch `shellEntered` is: the pane mounts on it rather than on
   * `app.sprints.length > 0`, so a workspace without sprints pays no mount
   * cost, and a screen already entered does not blank its column when the
   * cache empties underneath it (the empty state is reachable, not skipped).
   */
  sprintsEntered: false,
  /**
   * True once the retro screen has been the owner at least once (GDK-1827,
   * second half) — the same latch `sprintsEntered` is. The report is fetched
   * by the screen itself (the doc moves with the serve's clock, so there is
   * nothing to cache), which is why the store's whole share in this surface
   * is the mount latch and the owner.
   */
  retroEntered: false,
  /**
   * The palette, in place of the list body (GDK-902). Dormant on boot.
   */
  palette: false,
  /**
   * Whether this open should focus the field (GDK-1990). The search button
   * in the header is the door that means "I want to type", and it is the
   * only caller that sets this. The other road in — the "this list" sheet's
   * scope row (GDK-1994) — does not, because an autofocus there would put
   * the keyboard over the owner list and kill the glance, which is what
   * GDK-1985 measured. One-shot: the palette clears it when it has acted, so
   * a re-render is not a second focus.
   */
  paletteFocus: false,
  /**
   * The "this list" sheet (GDK-1994) — the chevron's own body, where the
   * heading's tap now lands. The palette behind the magnifier is the other
   * door and the two no longer share one; this is the flag that made them
   * separable.
   */
  listSheet: false,
  /**
   * The session's own narrowing of the list on screen (GDK-1994): the sheet's
   * toggles as a plain `Partial<ViewFilters>`, which is what lets `buildList`
   * hand it to the same `applyFilters` a stored view goes through.
   *
   * Session RAM only, and that is the decision rather than a gap — a triage
   * phone narrows to find something and leaves; iOS Mail's filter is the
   * precedent, and authoring a view is the desk's job (GDK-1875). It is
   * never written to storage and never POSTed, and `setScope` clears it: a
   * narrow carried into another view would silently disagree with the counts
   * the picker just showed for that view.
   */
  narrow: {} as Partial<ViewFilters>,
  /**
   * The session's own cut and order (GDK-1993), the sheet's other two rows.
   * Null means "the view's own", which is the answer for every list nobody
   * has touched — the sheet writes here only when a reader picks something,
   * so a view's authored order and grouping are never quietly replaced by a
   * phone default. Cleared with `narrow` for the same reason.
   */
  listGroupBy: null as GroupBy | null,
  listOrder: null as ListOrder | null,
  /** The open push layer, or none. Mutually exclusive with `detail`. */
  layer: null as Layer | null,
  detail: null as DetailRef | null,
  /**
   * The last issue this session opened (GDK-1527). Outlives closeIssue() —
   * closing the detail is exactly how the Terminal tab becomes reachable
   * (the detail layer covers the whole tab column), and the session
   * sheet's key field wants the issue the person was just reading, not an
   * empty box. Written beside the visit post in recordVisit, the same
   * single owner the resume card's boundary (GDK-1495 ③) comes from — no
   * second "last viewed issue" to drift from the recorded one.
   * RAM only, never persisted.
   */
  lastViewedIssueKey: null as string | null,
  /**
   * The visit ledger the serve folded (GDK-875): one row per issue key at
   * its newest visit, newest first — the Search idle plate's issue half.
   * Claimed by sync() (GET issues/history/visited/?kind=issue — the desk's
   * own route), folded locally by recordVisit on the same write the serve
   * gets, so the plate agrees with the resume boundary's arithmetic. RAM
   * only, like lastViewedIssueKey.
   */
  recentVisits: [] as VisitedRow[],
  /**
   * The terminal grid's font size (GDK-901), in termprefs.ts's set. Kept on
   * `app` so Settings can mark the chosen button and the shell can follow
   * the setting reactively; the persisted truth and the --text-terminal
   * override both stay in termprefs.ts, the one owner. 13 is the token's
   * own value — a phone that never opted out holds the default here.
   */
  terminalFontSize: 13,
  /**
   * The declared name (GDK-1973): what a person typed under "You on this
   * tracker" in Settings, attributing this phone's writes. Restored on boot from
   * the gadak.actorName key and
   * pushed onto every request through setApiActorName — attribution only,
   * never authority (the server's terminal gate ignores it by test). Empty
   * means the workspace-default attribution stands.
   */
  actorName: '',
  /** Ticks every 30s so relative times stay honest while the app is open. */
  now: new Date(),

  /**
   * The learned stale threshold the serve sent with the last bootstrap
   * (GDK-1495 ②). Null → the row age falls back to the shared default. Read
   * through the seam registered below, never by screens.
   */
  flow: null as FlowSummary | null,

  /**
   * The session strip's latch (GDK-1495 ①). `boundary` is where the previous
   * session of person reads ended — the serve's on the first bootstrap, and
   * the moment the app went away on a re-latch. `delta` is a *snapshot*
   * frozen the moment the boundary and a pool first meet: a value that grew
   * with every later sync would make the strip an interruption instead of a
   * session-start reading. `computed` is what makes it a snapshot; the whole
   * latch is reset only by a real re-latch.
   */
  session: {
    boundary: null as string | null,
    delta: null as SessionDelta | null,
    computed: false,
    dismissed: false,
  },
})

/**
 * Issues list plate. `loaded` used to mean both "stop the skeleton" and
 * "a snapshot exists", so a failed first sync painted an infinite skeleton
 * under a banner that claimed cached data. One owner, three values.
 */
export type IssuesBootKind = 'skeleton' | 'failed' | 'ready'

export function showOfflineBanner(s: {
  offline: boolean
  issueCount: number
  pageCount: number
  lastSyncAt: Date | null
}): boolean {
  if (!s.offline) return false
  return s.issueCount > 0 || s.pageCount > 0 || s.lastSyncAt !== null
}

export function issuesBootKind(s: {
  loaded: boolean
  offline: boolean
  issueCount: number
  pageCount: number
  lastSyncAt: Date | null
}): IssuesBootKind {
  if (!s.loaded) return 'skeleton'
  if (s.offline && !showOfflineBanner(s)) return 'failed'
  return 'ready'
}

/* ── session strip latch (GDK-1495 ①) ── */

/**
 * Freezes the strip's answer, once per session. Called after every bootstrap
 * lands, because three things must be in hand at the same moment and they
 * arrive in no fixed order: the boundary (bootstrap), the pool (bootstrap),
 * and the identity (auth/me, which the mine count needs). The `computed`
 * guard is what makes the result a snapshot rather than a running total.
 */
function latchSession(): void {
  if (app.session.computed) return
  if (!app.session.boundary || app.issues.length === 0) return
  app.session.computed = true
  app.session.delta = sessionDelta(app.issues, app.session.boundary, app.me)
}

/**
 * Claims the session boundary, once (GDK-1537). Only when nothing has claimed
 * it yet: a re-latch is a *newer* session than anything the serve can know
 * about, so it must not be overwritten by the refresh the return itself
 * triggers — and the serve's own answer moves too, once this phone sits idle
 * past the session gap. `null` is not a claim (no previous session on record,
 * or a serve older than 0.21).
 */
function claimSessionBoundary(at: string | null): void {
  if (!at || app.session.boundary) return
  app.session.boundary = at
}

/**
 * A new session begins (GDK-1495 ①): the app was away longer than the
 * session gap, so the previous session ended when it went away. Clears the
 * latch so the strip speaks once more — with the pool the return's own sync
 * is about to refresh, not the one from before the app was hidden.
 */
function relatchSession(hiddenAtMs: number | null): void {
  const since = relatchBoundary(hiddenAtMs, Date.now())
  if (!since) return
  app.session = { boundary: since, delta: null, computed: false, dismissed: false }
}

/** The strip is a reading, and reading it is done with (tap = dismiss). */
export function dismissSessionStrip(): void {
  app.session.dismissed = true
}

/**
 * Search body plate. Empty, in-flight, and failed must not be the same
 * picture (DESIGN.md §3.5 / §4.6 / §5). Hits always win so local-only
 * degradation stays visible.
 */
export type SearchPaint = 'idle' | 'searching' | 'failed' | 'empty' | 'results'

export function searchPaint(s: {
  query: string
  resultCount: number
  pageCount: number
  searching: boolean
  failed: boolean
}): SearchPaint {
  if (s.query.trim() === '') return 'idle'
  if (s.resultCount > 0 || s.pageCount > 0) return 'results'
  if (s.searching) return 'searching'
  if (s.failed) return 'failed'
  return 'empty'
}

let base: Base | null = null
/** Rows on screen that the stored list does not have yet. */
let unsaved = false
let pagesTag: string | null = null
let syncTimer: ReturnType<typeof setInterval> | null = null

/**
 * The whole list is still read once a day. A delta brings only the rows that
 * changed, so a field that a newer serve or a newer app adds would otherwise
 * stay empty on all the others.
 */
const FULL_EVERY_MS = 24 * 3600_000

/* ── storage helpers (all guarded: storage can be unavailable or full) ── */

function readJSON<T>(key: string): T | null {
  try {
    const raw = localStorage.getItem(key)
    return raw ? (JSON.parse(raw) as T) : null
  } catch {
    return null
  }
}

function writeJSON(key: string, value: unknown): void {
  try {
    localStorage.setItem(key, JSON.stringify(value))
  } catch {
    // Over-quota or unavailable: the cache is a convenience, never a requirement.
  }
}

function drop(key: string): void {
  try {
    localStorage.removeItem(key)
  } catch {
    /* ignore */
  }
}

/* ── declared name (GDK-1973) ── */

/**
 * The server's cap on a self-declared name (internal/server/viewer.go
 * declaredActorMaxRunes): over the cap the server *ignores* the declaration
 * — a truncated name would be a different person's attribution — so the
 * phone caps at the field instead: what the person sees typed is always
 * exactly what will be sent, and the ignore case cannot arrive.
 */
const ACTOR_NAME_MAX_RUNES = 64

/**
 * The Settings identity field's one verb (GDK-1973): trim, cap, persist,
 * and push onto every request from here on. An
 * empty name removes the key and clears the header — the workspace-default
 * attribution stands again.
 */
export function setActorName(name: string): void {
  const capped = [...name.trim()].slice(0, ACTOR_NAME_MAX_RUNES).join('')
  app.actorName = capped
  setApiActorName(capped)
  if (capped === '') drop(ACTOR_NAME_KEY)
  else writeJSON(ACTOR_NAME_KEY, capped)
}

/* ── boot ── */

/**
 * Asks the serve once, then paints what this browser kept and starts syncing.
 * The page came from that serve, so there is no address to pick and nothing to
 * pair (GDK-1966, GDK-2267). No answer is a page of its own: the address was
 * opened some other way, or the serve went down in between.
 */
export async function boot(): Promise<void> {
  // The font preference must be on the root before a renderer can be created
  // (it reads --text-terminal once, at creation).
  app.terminalFontSize = readTerminalFontSize()
  applyTerminalFontSize(app.terminalFontSize)
  try {
    await request<Me>('auth/me/')
  } catch {
    app.phase = 'unreachable'
    return
  }
  // The declared name (GDK-1973) is restored before the first sync: its
  // header must ride the bootstrap itself, not appear a round-trip late.
  const storedName = readJSON<string>(ACTOR_NAME_KEY)
  app.actorName = typeof storedName === 'string' ? storedName : ''
  setApiActorName(app.actorName)
  const [cached, cachedPages] = await Promise.all([
    readList<Snapshot>(CACHE_KEY),
    readList<PagesCache>(PAGES_KEY),
  ])
  if (cached) {
    app.issues = cached.issues
    const { serverTime, membersVersion = '', fullAt } = cached
    if (serverTime && fullAt) base = { serverTime, membersVersion, fullAt }
    app.loaded = true
  }
  if (cachedPages) {
    app.pages = cachedPages.pages ?? []
    pagesTag = cachedPages.etag ?? null
  }
  // Views are cached too, so a restored scope paints its own name on the
  // first frame instead of flashing the default until sync answers.
  const cachedViews = readJSON<ViewsCache>(VIEWS_KEY)
  if (cachedViews) {
    app.views = cachedViews.views ?? []
    app.sources = cachedViews.sources ?? []
  }
  // Cached for the same reason views are: a phone whose stored scope is the
  // active sprint would otherwise paint the fallback's name for one frame
  // and jump when sync answered.
  const cachedSprints = readJSON<{ sprints: SprintRow[] }>(SPRINTS_KEY)
  if (cachedSprints) {
    app.sprints = cachedSprints.sprints ?? []
  }
  // Cached beside the snapshot for the same reason (GDK-1870): the rows it
  // labels are restored on the first frame, so a Detail opened offline shows
  // the site's own field names instead of raw aliases until sync answers.
  const cachedSpecs = readJSON<SpecsCache>(FIELD_SPECS_KEY)
  if (cachedSpecs) {
    app.fieldSpecs = cachedSpecs.specs ?? []
    app.flow = cachedSpecs.flow ?? null
    setFlow(app.flow)
  }
  const scope = readJSON<string>(SCOPE_KEY)
  // A scope id an older build wrote may name a row that no longer exists
  // (GDK-1542): domain.ts owns that mapping, not this reader.
  if (typeof scope === 'string' && scope !== '') app.scopeId = migrateScopeId(scope)
  app.phase = 'ready'
  void sync()
  // Once: a retry from the no-answer screen boots again.
  syncTimer ??= setInterval(() => {
    if (!app.syncing) void sync()
  }, 60_000)
}

/** A sync run that a newer one overtook: what it still hears lands nowhere. */
class Overtaken extends Error {}

/** A step a cycle can do without: its failure keeps what is painted. */
async function optional(step: () => Promise<void>): Promise<void> {
  try {
    await step()
  } catch (err) {
    if (err instanceof Overtaken) throw err
  }
}

/* ── sync ── */

/**
 * The writability verdict's one derivation (GDK-952): GET credential/'s
 * `configured` bit — the same fact the serve's own 409 credential_required
 * gate reads, answered from the mirror's own config with no origin round
 * trip. Detail consumes it through `app.writes`; a write refused
 * mid-session still latches the screen's own fallback (a credential can
 * disappear between cycles).
 */
async function probeWrites(read: typeof request): Promise<void> {
  // A failure is not worth a failed sync: 'unknown' draws like 'on', and a
  // refused write still latches the screen-local fallback.
  await optional(async () => {
    const res = await read<CredentialDoc>('credential/')
    app.writes = res.body?.configured ? 'on' : 'off'
  })
}

/**
 * How long a cycle may go without an answer before the screen stops calling
 * the data current and a later sync may start (GDK-2207). Not a limit on the
 * request: a slow answer still lands. A serve that accepts and never answers would otherwise
 * hold `syncing` for the life of the page.
 */
export const SYNC_QUIET_MS = 10_000

interface SyncRun {
  no: number
  abort: AbortController
}
let runNo = 0
/** Newest run whose snapshot was adopted; an older run's rows are dropped. */
let landedRun = 0
let runs: SyncRun[] = []
/** Set when sync() was asked for while a run was under way. */
let syncAgain = false
/** Rows writes brought back, with the newest run that had begun by then: that
 *  run and the ones before it may carry the row as it was (GDK-2211). */
let landedWrites = new Map<string, { row: IssueLite; run: number }>()

/** Run `no`'s rows, with the writes it cannot have seen put back over it. */
function withLandedWrites(rows: IssueLite[], no: number): IssueLite[] {
  for (const [key, w] of landedWrites) if (w.run < no) landedWrites.delete(key)
  if (landedWrites.size === 0) return rows
  const kept = new Map(landedWrites)
  const out = rows.map((row) => {
    const w = kept.get(row.issue_key)
    kept.delete(row.issue_key)
    return w && (row.updated_at ?? '') <= (w.row.updated_at ?? '') ? w.row : row
  })
  return [...[...kept.values()].map((w) => w.row), ...out]
}

/** Puts the row a write brought back into the list, before any sync does. */
export function landIssue(row: IssueLite): void {
  landedWrites.set(row.issue_key, { row, run: runNo })
  unsaved = true
  const known = app.issues.some((i) => i.issue_key === row.issue_key)
  app.issues = known
    ? app.issues.map((i) => (i.issue_key === row.issue_key ? row : i))
    : [row, ...app.issues]
}

export async function sync(): Promise<void> {
  if (app.phase !== 'ready') return
  if (app.syncing) {
    syncAgain = true
    return
  }
  const run: SyncRun = { no: ++runNo, abort: new AbortController() }
  runs.push(run)
  // A quiet run is kept, so a serve that is only slow still gets through; one
  // is enough, or a serve that never answers would collect one a minute.
  if (runs.length > 2) runs.shift()!.abort.abort()
  app.syncing = true
  syncAgain = false

  /** This run still owns `app.syncing`. */
  const current = () => run.no === runNo
  let snapshotIn = false
  let quiet: ReturnType<typeof setTimeout> | undefined
  const listen = () => {
    clearTimeout(quiet)
    quiet = setTimeout(() => {
      if (!current()) return
      app.syncing = false
      if (snapshotIn) return
      app.offline = true
      app.loaded = true
    }, SYNC_QUIET_MS)
  }
  const read: typeof request = async (path, opts) => {
    listen()
    try {
      const res = await request<any>(path, { ...opts, signal: run.abort.signal })
      if (run.no < landedRun) throw new Overtaken()
      return res
    } finally {
      clearTimeout(quiet)
    }
  }

  try {
    await readIssues(read, run.no)
    landedRun = run.no
    snapshotIn = true
    app.offline = false
    await syncRest(read)
    app.loaded = true
    app.lastSyncAt = new Date()
  } catch (err) {
    if (err instanceof Overtaken || !current()) return
    if (isShutOut(err)) {
      app.phase = 'unreachable'
    } else {
      app.offline = true
      // Settled: Issues must leave the skeleton. Do not write the snapshot —
      // a failed request never mutates cached issues (DESIGN.md §5).
      app.loaded = true
    }
  } finally {
    runs = runs.filter((r) => r !== run)
    if (current()) {
      app.syncing = false
      if (syncAgain && !app.offline) void sync()
    }
  }
}

/** The issue list: what changed since the last answer, or all of it. */
async function readIssues(read: typeof request, run: number): Promise<void> {
  if (base && Date.now() - base.fullAt < FULL_EVERY_MS) {
    const since = new URLSearchParams({ since: base.serverTime, mv: base.membersVersion })
    const { body, sessionBoundary } = await read<DeltaResponse>(`issues/delta/?${since}`)
    const held = body && mergeDelta(app.issues, body)
    // More rows than the serve has: some were deleted and it no longer says so.
    if (held && !(countKeys(held) > (body.total ?? Infinity))) {
      claimSessionBoundary(sessionBoundary ?? null)
      if (held !== app.issues) {
        app.issues = withLandedWrites(held, run)
        unsaved = true
      }
      adoptShared(body)
      base = {
        ...base,
        serverTime: body.server_time,
        membersVersion: body.members_version ?? base.membersVersion,
      }
      return
    }
  }
  const { body, sessionBoundary } = await read<BootstrapResponse>('issues/bootstrap/')
  // A response header (GDK-1537), and once-only: a re-latch is a newer session
  // than any the serve can know about.
  claimSessionBoundary(sessionBoundary ?? null)
  if (!body) return
  app.issues = withLandedWrites(body.issues, run)
  adoptShared(body)
  base = {
    serverTime: body.server_time,
    membersVersion: body.members_version ?? '',
    fullAt: Date.now(),
  }
  saveIssues()
}

/** What every answer about the issues carries beside them. */
function adoptShared(body: Pick<DeltaResponse, 'flow' | 'field_specs'>): void {
  // The learned threshold the age bands read (GDK-1495 ②). Absent means
  // "nothing to learn from" — the desktop's own default takes over.
  const next: SpecsCache = { specs: body.field_specs ?? app.fieldSpecs, flow: body.flow ?? null }
  if (JSON.stringify(next) === JSON.stringify({ specs: app.fieldSpecs, flow: app.flow })) return
  app.flow = next.flow ?? null
  setFlow(app.flow)
  app.fieldSpecs = next.specs
  writeJSON(FIELD_SPECS_KEY, next)
}

/**
 * After the whole list was read, and when the app leaves the screen: a delta a
 * minute is not worth megabytes written each time. Killed before that, the
 * phone asks from the older time again.
 */
function saveIssues(): void {
  if (!base) return
  unsaved = false
  void writeList(CACHE_KEY, { ...base, issues: app.issues } satisfies Snapshot)
}

/** The cycle after the snapshot. Every step keeps what is painted when it fails. */
async function syncRest(read: typeof request): Promise<void> {
  // Identity is optional (builtIn serves have none); the list falls back.
  await optional(async () => {
    app.me = (await read<Me>('auth/me/')).body
  })
  // Rides the same cycle as identity (GDK-952): the composer's verdict
  // should be settled by the first paint, not by the first refused tap.
  await probeWrites(read)
  // The names the scope picker wears. Read-only: the phone consumes the
  // desk's view list and never POSTs one (DESIGN.md §5). A serve that refuses
  // it still lists issues under the two hardcoded scopes.
  await optional(async () => {
    const { body } = await read<ViewsResponse>('issues/views/')
    if (!body) return
    app.views = body.views ?? []
    app.sources = body.source ?? []
    writeJSON(VIEWS_KEY, { views: app.views, sources: app.sources } satisfies ViewsCache)
  })
  // With its tag: the list is megabytes on a large wiki, asked for once a
  // minute (GDK-2265). An empty list or a refusal hides the Documents section —
  // no error chrome.
  await optional(async () => {
    const { body, etag } = await read<PagesResponse>('issues/pages/', {
      etag: pagesTag,
    })
    if (!body) return
    app.pages = body.pages ?? []
    pagesTag = etag
    void writeList(PAGES_KEY, { pages: app.pages, etag } satisfies PagesCache)
  })
  // The sprint line's rows (GDK-1867). Same cache shape and same stance
  // as pages: an answer is adopted, a refusal keeps what is painted.
  // `[]` is an answer — a workspace that closed its last sprint takes the
  // line away — while a 404 (serve older than the route) or a network
  // error is not, and null is how loadSprints says which happened. No
  // error chrome either way: no rows, no line, no sprint scope row.
  const sprintRows = await loadSprints(
    async () => (await read<SprintsResponse>('issues/sprints/')).body,
  )
  if (sprintRows) {
    app.sprints = sprintRows
    writeJSON(SPRINTS_KEY, { sprints: app.sprints })
  }
  // The idle plate's issue half (GDK-875): the visit ledger the serve
  // already folds, read over the desk's own route. Older serves have no
  // such route — absent section, never error chrome, the same stance pages take.
  await optional(async () => {
    const { body } = await read<{ items: VisitedRow[] }>('issues/history/visited/?kind=issue')
    if (body) app.recentVisits = body.items ?? []
  })
  // The glance strip's data (GDK-871): what moved while the phone was
  // away. Rides sync()'s cycle — no timer of its own. A failure costs
  // the strip, never the boot; the next cycle retries.
  await optional(async () => {
    const { body } = await read<FeedResponse>('issues/feed/?focus=all&limit=20')
    if (body) app.feed = body
  })
  // After identity, because the mine count needs it.
  latchSession()
}

/* ── glance strip read receipts (GDK-871) ── */

/**
 * Marks one issue's feed events read (POST issues/feed/read/). A read
 * receipt lives in feed_reads beside the mirror, not in origin — no
 * credential is needed, so `gadak demo` answers it too. Local state moves
 * only after the reply lands: nothing is removed optimistically, so a
 * refused receipt cannot eat a row. Throws ApiError for the caller's copy.
 */
export async function markGlanceIssueRead(key: string): Promise<void> {
  const res = await request<MarkFeedReadResponse>('issues/feed/read/', {
    method: 'POST',
    body: { issue_keys: [key] },
  })
  if (app.feed) app.feed = feedAfterRead(app.feed, [key], res.body?.unread_counts)
}

/** Marks everything read. Same receipt, same no-optimistic contract. */
export async function markGlanceAllRead(): Promise<void> {
  const res = await request<MarkFeedReadResponse>('issues/feed/read/', {
    method: 'POST',
    body: { all: true },
  })
  if (app.feed) app.feed = feedAfterRead(app.feed, null, res.body?.unread_counts)
}

/**
 * Sets the terminal grid's font size (GDK-901): persist, apply the
 * --text-terminal override, and move the state Settings marks its buttons
 * by and the shell's effect follows. One road — every caller of the three
 * underlying termprefs functions is this function or boot(), so the
 * variable and the stored key cannot disagree with `app.terminalFontSize`.
 */
export function setTerminalFontSize(px: number): void {
  writeTerminalFontSize(px)
  applyTerminalFontSize(px)
  app.terminalFontSize = px
}

/* ── navigation ── */

/*
 * One owner for "the phone looked at this" (GDK-1538). Before this the
 * phone read details and posted nothing, so `last_visited_at` /
 * `previous_visit_at` on the detail response — which the serve computes
 * from recorded visits — stayed empty on a workspace nobody opens at a
 * desk, and the resume card (Detail.svelte ③) was permanently silent.
 *
 * The route is the desk's own (POST /api/v1/issues/history/visits/,
 * internal/server/server.go:234 — every serve route sits under the
 * `issues/` base, which the phone's API_V1 does not include, so the path
 * spelled here carries it) and the *server* decides the source: the POST body has no
 * field for it, so the phone is recorded as `ui` like every other client
 * and retro aggregation keeps one meaning per row. That is why no server
 * change rides with this — a phone-specific `source` would be a wire
 * contract change for a distinction nothing reads yet.
 *
 * Fire and forget: a visit is a side effect of opening, never a gate on
 * it. Offline or refused, the screen opens exactly the same.
 * The debounce window is the desk's constant, imported rather than
 * re-picked (web/src/lib/history.ts VISIT_DEBOUNCE_MS) — a remount inside
 * it is the same read; A → B → A is two visits of A.
 */
let lastVisitId: string | null = null
let lastVisitAt = 0

export function recordVisit(kind: 'issue' | 'page', key: string, now = Date.now()): void {
  if (key === '') return
  const id = `${kind}:${key}`
  if (lastVisitId === id && now - lastVisitAt < VISIT_DEBOUNCE_MS) return
  lastVisitId = id
  lastVisitAt = now
  // The last *issue* read is remembered here, beside the record itself
  // (GDK-1527): this is already the one owner of "the phone looked at
  // this", so a remembered key can never disagree with what the serve's
  // resume boundary will be computed from. A page read records too, but
  // must not eat the remembered issue.
  if (kind === 'issue') {
    app.lastViewedIssueKey = key
    // The ledger folds here too (GDK-875), on the same write the serve gets,
    // so the idle plate and the resume boundary can never disagree about
    // what was read when. Synchronous on purpose — the POST below stays the
    // fire-and-forget half.
    app.recentVisits = foldVisit(app.recentVisits, key, new Date().toISOString())
  }
  void request('issues/history/visits/', {
    method: 'POST',
    body: { kind, key },
  }).catch(() => {
    // A visit that did not land is not a failure the reader must see: the
    // only thing it costs is one resume boundary. Never a toast.
  })
}

/** Test seam: forget the debounce so a spec can post the same key twice. */
export function resetVisitDebounce(): void {
  lastVisitId = null
  lastVisitAt = 0
}

export function openIssue(key: string): void {
  app.detail = { kind: 'issue', key }
  recordVisit('issue', key)
}

export function openPage(key: string): void {
  app.detail = { kind: 'page', key }
  recordVisit('page', key)
}

export function closeIssue(): void {
  app.detail = null
}

/**
 * Changes the column's owner (GDK-902). Entering the shell arms its mount
 * latch; either direction leaves the palette, which is how the owner was
 * picked in the first place.
 */
export function setOwner(owner: Owner): void {
  app.owner = owner
  if (owner === 'shell') app.shellEntered = true
  if (owner === 'sprints') app.sprintsEntered = true
  if (owner === 'retro') app.retroEntered = true
  app.palette = false
}

/**
 * Opens the palette in place of the list body. Two doors land here and they
 * land differently (GDK-1990, re-judging GDK-1985's one): the heading opens
 * the owner list with the keyboard down, and the header's search button
 * opens the same body with the field focused. `focus` is what separates
 * them; the heading passes nothing.
 */
export function openPalette(focus = false): void {
  app.palette = true
  app.paletteFocus = focus
}

/** Closes it. The list restores the scroll position it had (DESIGN.md §2). */
export function closePalette(): void {
  app.palette = false
  app.paletteFocus = false
}

/**
 * Opens Settings as a push layer. Refused while a Detail is up: the two
 * share the layer's z-order, and only one of them is ever open.
 */
export function openSettings(): void {
  if (app.detail !== null) return
  app.layer = 'settings'
}

export function closeSettings(): void {
  app.layer = null
}

/** True when system back has something to close — App binds this. */
export function hasBackTarget(): boolean {
  return app.detail !== null || app.layer !== null || app.palette || app.owner !== 'list'
}

/**
 * What system back closes, in the order the entry/exit table gives
 * (DESIGN.md §2): the detail first, then a push layer, then the palette,
 * and last the column's own owner when that owner is the shell.
 *
 * The palette is deliberately NOT registered with `systemBack.registerSheet`
 * — sheets outrank the detail there, so a row tapped out of the palette
 * would have back close the palette underneath and leave the Detail
 * standing. Sheets keep their precedence for the surfaces that are sheets
 * (the transition sheet over a Detail is right).
 *
 * The shell is last and is not a layer at all (GDK-902 R3, 2026-09-15): it
 * is the column. Back was a no-op from it because this function only knew
 * the three surfaces that stack ABOVE the column and §2 gives the root no
 * exit — but the root is the list, not the shell. The table gives the shell
 * one exit, "← back in its header → the last scope", and the same table's
 * dead-end rule says system back is that same edge. So the gesture performs
 * the header control's own call, through the one setter that changes an
 * owner, and the list comes back wearing the scope it had.
 */
export function closeTop(): void {
  if (app.detail !== null) {
    closeIssue()
    return
  }
  if (app.layer !== null) {
    app.layer = null
    return
  }
  if (app.palette) {
    app.palette = false
    return
  }
  // An owner that is not the list — the shell since GDK-902 R3, the sprints
  // screen since GDK-1827 — exits the same way its header control does.
  if (app.owner !== 'list') setOwner('list')
}

/** Picks a scope and remembers it — boot restores the last one used. */
export function setScope(id: string): void {
  app.scopeId = id
  // The narrow belonged to the list being left (GDK-1994). Carrying it over
  // would make the new heading's count disagree with the count the picker
  // row just showed for that same scope.
  app.narrow = {}
  app.listGroupBy = null
  app.listOrder = null
  writeJSON(SCOPE_KEY, id)
}

/* ── The "this list" sheet and the narrow it edits (GDK-1994) ── */

export function openListSheet(): void {
  app.listSheet = true
}

export function closeListSheet(): void {
  app.listSheet = false
}

/** Replaces the narrow wholesale — the sheet computes the next one. */
export function setNarrow(next: Partial<ViewFilters>): void {
  app.narrow = next
}

export function clearNarrow(): void {
  app.narrow = {}
}

/** The sheet's cut row. Null puts the view's own axis back. */
export function setListGroupBy(by: GroupBy | null): void {
  app.listGroupBy = by
}

/** The sheet's order row. Null puts the view's own order back. */
export function setListOrder(order: ListOrder | null): void {
  app.listOrder = order
}

/* ── search recents ── */

export function recentSearches(): string[] {
  return readJSON<string[]>(RECENTS_KEY) ?? []
}

export function rememberSearch(q: string): void {
  const t = q.trim()
  if (t === '') return
  const list = [t, ...recentSearches().filter((x) => x !== t)].slice(0, 5)
  writeJSON(RECENTS_KEY, list)
}

/* ── clock ── */

export function startClock(): () => void {
  const id = setInterval(() => {
    app.now = new Date()
  }, 30_000)
  // The app's away-time, owned here because this is already the one place
  // that hears the app leave and come back (GDK-1495 ①).
  let hiddenAt: number | null = null
  const onVisible = () => {
    if (document.visibilityState === 'hidden') {
      hiddenAt = Date.now()
      if (unsaved) saveIssues()
      return
    }
    if (document.visibilityState === 'visible') {
      relatchSession(hiddenAt)
      hiddenAt = null
      app.now = new Date()
      void sync()
    }
  }
  document.addEventListener('visibilitychange', onVisible)
  return () => {
    clearInterval(id)
    document.removeEventListener('visibilitychange', onVisible)
  }
}

/** Re-export for screens that need to distinguish server refusals. */
export { ApiError }
