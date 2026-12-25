/*
 * Issue Navigator — issue pool store (contract §2)
 *
 * "Browser as DB": this store is the sole source of truth (in-memory pool);
 *  IndexedDB is the durable cache, and the server is a background sync source.
 *  List/filter/search/grouping all derive from this pool via $derived.
 *
 * ⚠️ Svelte 5 reactivity traps:
 *  - Map reactivity needs `svelte/reactivity` SvelteMap, not a plain Map
 *    (plain Map set/delete does not trigger reactivity).
 *  - `$state`/`$derived` class fields compile to getters and stay reactive
 *    across module boundaries — export a singleton and read `issues.allIssues`
 *    anywhere.
 */

import { SvelteMap } from 'svelte/reactivity'
import type { FieldSpec, FlowSummary, IssueLite, Member, SyncHealth, SyncSourceHealth } from '../lib/types'
import * as api from '../lib/api'
import * as db from '../lib/db'
import { applyCacheScopeDebug, isHostedDemo } from '../lib/config'
import { invalidate, invalidateAll } from '../lib/detail-cache.svelte'
import { reachability } from '../lib/reachability.svelte'
import { worstIssueSource } from '../lib/source-health'
import { externalMoves, movedExternally } from '../lib/board-moves.svelte'
import { setStaleFlowSource } from '../lib/view-config'
import type { CacheMeta } from '../lib/types'

const POLL_MS = 15_000
/** Sync-progress cadence: tight while the mirror moves, slow while it does not. */
const ACTIVITY_BUSY_MS = 2_000
const ACTIVITY_IDLE_MS = 15_000
/**
 * How long a pass has to run before the UI mentions it. The watch loop's
 * incremental passes finish in a second or two, every minute — narrating those
 * would put a status that blinks on and off in front of someone all day, which
 * is noise, not information. What needed saying was the six-minute backfill.
 */
const ACTIVITY_MIN_VISIBLE_MS = 4_000

/**
 * How old the mirror may be when a backgrounded tab comes back before we pull
 * it from Jira ourselves. The server's watch loop runs every 60s, so this is
 * "slept through two ticks" — past that, polling the server faster only fetches
 * a fresher copy of an old mirror.
 */
const FOCUS_PULL_MAX_AGE_MS = 120_000

/** What lib/sync-now hands this store so the mirror can be pulled from here. */
export type MirrorPuller = (mode: 'full' | 'incremental', quiet: boolean) => Promise<void>

class IssuesStore {
  /** issue_key → IssueLite. Delta replaces individual Map entries → only those rows re-render. */
  pool = new SvelteMap<string, IssueLite>()
  /** email or account id → Member (avatar/part). Email-less people key on account id. */
  members = new SvelteMap<string, Member>()
  /** normalized email → Member, for case-insensitive legacy filter tokens. */
  #membersByNormalizedEmail = new SvelteMap<string, Member>()
  /** jira_account_id → Member. O(1) on the filter path. */
  #membersByAccountId = new SvelteMap<string, Member>()

  /** True once cache hydration or first bootstrap finishes and the UI can run. */
  ready = $state(false)
  /** Last server sync cursor (server_time). Used as delta's since. */
  lastSync = $state('')
  /** Per-source (Jira/Qase/members) server health. Cached so first paint can show it. */
  syncHealth = $state<SyncHealth | null>(null)
  /** Learned stale threshold (bootstrap/delta flow). In-memory only — the
   *  72h default covers first paint after a reload until bootstrap lands.
   *  Absent on the wire clears it: the workspace lost its distribution. */
  flow = $state<FlowSummary | null>(null)
  /** Previous session's last person read — the session strip's boundary.
   *  Claimed once per tab (#claimSessionBoundary), from the
   *  X-Gadak-Session-Boundary header that rides every sync answer. */
  lastSessionEndedAt = $state<string | null>(null)
  /** Discovered custom fields (bootstrap field_specs). Drives detail rows and filter axes. */
  fieldSpecs = $state<FieldSpec[]>([])
  /** project → alias → filled count. Which fields a board actually uses. */
  fieldUsage = $state<Record<string, Record<string, number>>>({})
  /** Newer published release, when the server's daily check found one. */
  /** Boot failure (usually auth). Blocks UI only when there is no cache (render-before-auth). */
  error = $state<string | null>(null)
  /**
   * True when gadak serve is unreachable after the pool was already ready —
   * UI shows an "Offline — showing cached data" strip without blocking the list.
   * Owner is lib/reachability.svelte (GDK-477); this getter is the banner's
   * existing read path.
   */
  get offline(): boolean {
    return reachability.offline
  }
  /**
   * True while a mirror pull (sync-now) runs — the server↔Jira leg, not the
   * 15s delta poll. Drives the freshness chip's spinner wherever the pull was
   * started from (chip click, focus auto-pull).
   */
  mirrorSyncing = $state(false)

  /**
   * What the mirror is fetching right now, whoever started it.
   *
   * mirrorSyncing above only knows about pulls this tab started. The background
   * watch loop does the long ones — a first Confluence backfill ran for six and
   * a half minutes with the screen saying nothing, because no surface here
   * could see it. The server reports every pass through sync/progress/'s
   * `activity`, and this is where it lands so one status line can speak for the
   * whole mirror instead of each surface guessing.
   *
   * `source` names the connector mid-pass ('issues' | 'documents'); `fetched`
   * is that pass's running total, reset when the source changes — carrying
   * Jira's count into the Confluence phase would report documents the mirror
   * does not have.
   */
  mirrorActivity = $state<{ running: boolean; source: string; fetched: number }>({
    running: false,
    source: '',
    fetched: 0,
  })

  /**
   * A first sync filling an empty mirror, landed by the same progress poll
   * as mirrorActivity (GDK-1677). The band above the list rows is its only
   * reader. Null whenever the server does not send first_sync — absent
   * means "no first sync" (older server, or the mirror was never empty),
   * and a value already held is cleared by the first answer without the
   * field, so the band disappears the poll after the sync ends. Inspectable
   * from the console like mirrorActivity.
   */
  firstSync = $state<NonNullable<api.SyncProgress['first_sync']> | null>(null)

  /** True when anything is fetching: this tab's pull, or the background loop. */
  get mirrorBusy(): boolean {
    return this.mirrorSyncing || this.mirrorActivity.running
  }

  /**
   * Health of the issue mirror: of its sources, the worst (worstIssueSource).
   * `synced_at` here is the last sync run that finished without an error
   * (server: store.SyncState.SyncedAt), so it is the one field that means "the
   * mirror is fresh" — the delta cursor (lastSync) only measures the
   * browser↔server leg.
   */
  get mirrorHealth(): SyncSourceHealth | null {
    return worstIssueSource(this.syncHealth?.sources)
  }

  /**
   * Mirror age in ms, or null when it has never synced. Reads the wall clock,
   * so it is a point-in-time answer, not something to hang a $derived on —
   * callers that render it drive their own tick.
   */
  get mirrorAgeMs(): number | null {
    const at = this.mirrorHealth?.synced_at
    if (!at) return null
    const ts = Date.parse(at)
    return Number.isNaN(ts) ? null : Date.now() - ts
  }

  /** Full list sorted by updated_at desc. Canonical collection for filter/grouping (contract). */
  allIssues = $derived.by(() => {
    const arr = [...this.pool.values()]
    arr.sort((a, b) => {
      const av = a.updated_at ?? ''
      const bv = b.updated_at ?? ''
      return av < bv ? 1 : av > bv ? -1 : 0
    })
    return arr
  })

  // ── Internal state (non-reactive) ──
  #etag: string | null = null
  #syncVersion = 0
  /** Stable members-set hash. Sent as delta mv so unchanged members are omitted. */
  #membersVersion = ''
  #initialized = false
  #syncing = false
  #pollTimer: ReturnType<typeof setInterval> | null = null

  /**
   * Boot sequence:
   *  ① IndexedDB → memory hydration (ready immediately when cache hits)
   *  ② Background bootstrap (ETag 304) or, off hosted, delta (since=stored server_time)
   *  ③ Start 15s delta polling (hosted skips: snapshot is session-static)
   */
  async init(): Promise<void> {
    if (this.#initialized) return
    this.#initialized = true
    applyCacheScopeDebug()

    // ① Hydration
    try {
      const [cached, meta] = await Promise.all([db.getAllIssues(), db.getMeta()])
      if (meta) {
        for (const m of meta.members) this.#setMember(m)
        this.lastSync = meta.server_time
        this.#syncVersion = meta.sync_version
        this.#membersVersion = meta.members_version ?? ''
        this.#etag = `"in-${meta.sync_version}"`
        this.syncHealth = meta.sync_health ?? null
        this.fieldSpecs = meta.field_specs ?? []
        this.fieldUsage = meta.field_usage ?? {}
      }
      if (cached.length > 0) {
        for (const it of cached) this.pool.set(it.issue_key, it)
        this.ready = true // usable immediately from cache
      }
    } catch (e) {
      console.warn('[issues] hydration 실패', e)
    }

    // ② Background sync
    await this.#sync()

    // ③ Polling
    this.#startPolling()
    this.#startActivityPolling()
  }

  /**
   * Pick delta vs bootstrap based on whether a cache exists.
   *
   * Returns false — and only false — when another sync was already in flight
   * and this call was coalesced away. A caller that syncs because it saw
   * something change (the mirrorVersion tick, GDK-1170) needs to tell "your
   * change is in the pool now" from "somebody else's request answered
   * instead", or it would advance its baseline over a write it never fetched.
   * A sync that ran and failed returns true: it ran, and its own retry is the
   * 15s poll.
   */
  async #sync(): Promise<boolean> {
    if (this.#syncing) return false
    this.#syncing = true
    try {
      // Hosted snapshots have no live delta. The former empty stub with
      // server_time=now froze returning visitors on the IndexedDB copy (GDK-440).
      if (!isHostedDemo() && this.pool.size > 0 && this.lastSync) {
        await this.#deltaSync()
      } else {
        await this.#bootstrap()
      }
      this.error = null
      reachability.markUp()
    } catch (e) {
      const status = e instanceof api.ApiError ? e.status : 0
      if (status === 401) {
        // With cache: stay quiet (render-before-auth). Without: block the UI.
        if (!this.ready) this.error = 'auth'
        else reachability.markDown()
      } else {
        console.warn('[issues] sync 실패', e)
        if (!this.ready) this.error = 'network'
        else reachability.markDown()
      }
    } finally {
      this.#syncing = false
    }
    return true
  }

  /**
   * The session strip's boundary, claimed once per tab (GDK-1537).
   *
   * Once, because the boundary is this tab's birth (G3) and the server's
   * answer moves: sit idle past the session gap and the same header starts
   * naming a later read. The strip component latches its own snapshot too,
   * but the store is where "does not move mid-session" belongs — a second
   * latch in a component is a rule nobody else can see.
   *
   * `null` is not a claim: a server that sends no boundary (none on record,
   * or one older than this client) must not overwrite one already held.
   */
  #claimSessionBoundary(at: string | null): void {
    if (!at || this.lastSessionEndedAt) return
    this.lastSessionEndedAt = at
  }

  /** Reads begun so far, and the rows that writes brought back with the newest
   *  read begun by then: that read and the ones before it may carry the row as
   *  it was. */
  #reads = 0
  #landed = new Map<string, { row: IssueLite; read: number }>()

  /** Takes the row a write (or a re-read after one) brought back. */
  land(row: IssueLite): void {
    this.#landed.set(row.issue_key, { row, read: this.#reads })
    this.pool.set(row.issue_key, row)
    void db.putIssues([row]).catch(() => {})
  }

  /** The rows of a read, without what they would undo of a later write. */
  #withLanded(rows: IssueLite[], read: number): IssueLite[] {
    for (const [key, w] of this.#landed) if (w.read < read) this.#landed.delete(key)
    if (this.#landed.size === 0) return rows
    return rows.map((row) => {
      const w = this.#landed.get(row.issue_key)
      return w && (row.updated_at ?? '') <= (w.row.updated_at ?? '') ? w.row : row
    })
  }

  async #bootstrap(): Promise<void> {
    const read = ++this.#reads
    const res = await api.getBootstrap(this.#etag)
    if (res.status === 'not_modified') {
      // The whole point of the header: a 304 has no body to read it from.
      this.#claimSessionBoundary(res.sessionBoundary)
      this.ready = true
      return
    }
    const { data, etag } = res
    data.issues = this.#withLanded(data.issues, read)
    const listed = new Set(data.issues.map((it) => it.issue_key))
    for (const [key, w] of this.#landed) if (!listed.has(key)) data.issues.push(w.row)

    // Full replace (drop stale tombstone leftovers)
    this.pool.clear()
    for (const it of data.issues) this.pool.set(it.issue_key, it)
    this.#clearMembers()
    for (const m of data.members) this.#setMember(m)
    invalidateAll()

    this.lastSync = data.server_time
    this.#syncVersion = data.sync_version
    this.#membersVersion = data.members_version ?? ''
    this.#etag = etag ?? `"in-${data.sync_version}"`
    this.syncHealth = data.sync_health
    this.flow = data.flow ?? null
    // The header is the boundary's only seat since 0.22 (GDK-1548): the body
    // field that carried it for pre-header clients is gone, and every server
    // that still matters answers the header on 200 and 304 alike.
    this.#claimSessionBoundary(res.sessionBoundary)
    this.fieldSpecs = data.field_specs ?? []
    this.fieldUsage = data.field_usage ?? {}
    this.ready = true

    // Persist (memory pool is already current even if this fails — works without IndexedDB)
    try {
      await db.replaceAllIssues(data.issues)
      await this.#persistMeta()
    } catch (e) {
      console.warn('[issues] bootstrap 영속화 실패', e)
    }
  }

  async #deltaSync(): Promise<void> {
    if (!this.lastSync) return this.#bootstrap()
    const read = ++this.#reads
    const { data: delta, sessionBoundary } = await api.getDelta(this.lastSync, this.#membersVersion)
    // A warm tab hydrates from IndexedDB and syncs by delta from then on, so
    // this is the only door the boundary comes through for a returning
    // visitor (GDK-1537). Claim-once is what keeps a 15s poll from moving it.
    this.#claimSessionBoundary(sessionBoundary)
    // Discovery may run server-side long after this tab bootstrapped.
    if (delta.field_specs) this.fieldSpecs = delta.field_specs
    if (delta.field_usage) this.fieldUsage = delta.field_usage
    // Same omitempty contract as bootstrap: absent means no newer release.
    // Same for flow — absent clears a carried value, so a threshold that
    // stopped being learnable (setting set, samples thinned) reverts within
    // one poll.
    this.flow = delta.flow ?? null
    await this.applyDelta(
      this.#withLanded(delta.upserted, read),
      delta.deleted_keys,
      delta.server_time,
      delta.members,
      delta.sync_health,
      delta.members_version,
    )
    // Issues whose deletion was never told: the server forgets it when its
    // cache is deleted and filled again. Read everything anew, and only once
    // for the same numbers.
    const count = `${this.pool.size}/${delta.total}`
    if (delta.total !== undefined && this.pool.size > delta.total && count !== this.#recounted) {
      this.#recounted = count
      this.#etag = null
      await this.#bootstrap()
    }
  }

  #recounted = ''

  /**
   * Apply a delta — replace changed issues, drop deleted keys, persist to IndexedDB,
   * advance the cursor. Reusable by later code that wants to inject a delta directly.
   */
  async applyDelta(
    upserted: IssueLite[],
    deletedKeys: string[],
    serverTime: string,
    members?: Member[],
    syncHealth?: SyncHealth,
    membersVersion?: string,
  ): Promise<void> {
    // A delta is the only door a change this tab did not make comes through
    // — bootstrap fills an empty pool, and this tab's own writes are already
    // in it. So the diff here is exactly "somebody else moved this card"
    // (board-moves.svelte.ts), and the board animates on that and nothing else.
    const moved: string[] = []
    for (const it of upserted) {
      if (movedExternally(this.pool.get(it.issue_key), it)) moved.push(it.issue_key)
      this.pool.set(it.issue_key, it)
      invalidate(it.issue_key)
    }
    externalMoves.note(moved)
    for (const key of deletedKeys) {
      this.pool.delete(key)
      invalidate(key)
    }
    // members arrive only when changed (omit → keep existing). Refresh hash when present.
    if (members) {
      this.#clearMembers()
      for (const member of members) this.#setMember(member)
    }
    if (membersVersion !== undefined) this.#membersVersion = membersVersion
    if (syncHealth) this.syncHealth = syncHealth
    this.lastSync = serverTime

    // Persist (memory pool is already current even if this fails)
    try {
      await db.putIssues(upserted)
      await db.deleteIssues(deletedKeys)
      await this.#persistMeta()
    } catch (e) {
      console.warn('[issues] delta 영속화 실패', e)
    }
  }

  async #persistMeta(): Promise<void> {
    // ⚠️ members·sync_health are $state/Svelte proxies — IndexedDB.put on them
    // fails structuredClone with DataCloneError. Flatten via $state.snapshot.
    await db.putMeta(
      $state.snapshot({
        key: 'sync',
        server_time: this.lastSync,
        sync_version: this.#syncVersion,
        members: [...this.members.values()],
        members_version: this.#membersVersion,
        sync_health: this.syncHealth ?? undefined,
        field_specs: this.fieldSpecs,
        field_usage: this.fieldUsage,
      }) as CacheMeta,
    )
  }

  #startPolling(): void {
    if (this.#pollTimer || typeof window === 'undefined') return
    // Hosted snapshot is immutable for the session; a poll would only re-bootstrap.
    if (isHostedDemo()) return
    this.#pollTimer = setInterval(() => {
      void this.#sync()
    }, POLL_MS)
    // Module-lifetime, never removed on purpose.
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState !== 'visible') return
      void this.#sync()
      // Coming back to a tab that slept past the watch loop's cadence, a delta
      // only buys a fresh copy of an old mirror — pull the mirror too. Quiet:
      // the user did not ask for it, and the 15s poll covers a failure.
      const age = this.mirrorAgeMs
      if (age !== null && age > FOCUS_PULL_MAX_AGE_MS) void this.pullMirror('incremental', true)
    })
  }

  /**
   * Registered by lib/sync-now at import time. Injected rather than imported:
   * sync-now already imports this store to refresh the pool, and importing it
   * back would close a module cycle for one call.
   */
  #mirrorPuller: MirrorPuller | null = null

  setMirrorPuller(fn: MirrorPuller): void {
    this.#mirrorPuller = fn
  }

  /**
   * Called while a document pass is committing batches, and once when any pass
   * ends. Injected for the same reason as the puller: the page store must not
   * be imported here, and this store must not know what a page is.
   */
  #mirrorBatch: (() => void) | null = null

  setMirrorBatchHandler(fn: () => void): void {
    this.#mirrorBatch = fn
  }

  /**
   * Poll what the mirror is doing. Tight while it moves, slow while it does
   * not: a count that updates every two seconds is the difference between a
   * long sync and a hung one, and outside a sync there is nothing to watch.
   */
  #activityTimer: ReturnType<typeof setTimeout> | null = null

  #startActivityPolling(): void {
    if (this.#activityTimer || typeof window === 'undefined' || isHostedDemo()) return
    const tick = async () => {
      let busy = false
      if (document.visibilityState === 'visible') {
        try {
          const progress = await api.getSyncProgress()
          // Absent must clear a held value, not just never set one: the band
          // disappears the poll after first_sync stops arriving (GDK-1677).
          // in_progress:false is treated the same way — the field is only
          // promised while a first sync runs.
          const first = progress.first_sync
          this.firstSync = first && first.in_progress ? first : null
          const a = progress.activity
          if (a) {
            const ended = this.mirrorActivity.running && !a.running
            const startedMs = Date.parse(a.started_at)
            const old = Number.isFinite(startedMs)
              ? Date.now() - startedMs >= ACTIVITY_MIN_VISIBLE_MS
              : true
            this.mirrorActivity = {
              running: a.running && old,
              source: a.source ?? '',
              fetched: a.fetched ?? 0,
            }
            // Cadence follows the real pass, not the reported one: a young pass
            // has to be watched closely enough to catch it crossing over.
            busy = a.running
            // Pages are committed in batches, so they can be shown as they
            // arrive rather than all at once at the end — which is when
            // someone who just configured the source is watching hardest.
            if (a.source === 'documents' || ended) this.#mirrorBatch?.()
          }
        } catch {
          /* progress is advisory: a failed poll keeps the last answer — a
           * first sync does not stop being in flight because one poll 404'd. */
        }
      }
      // A first sync is the other thing worth the busy cadence: its band's
      // count is the difference between a long sync and a hung one, exactly
      // like activity's (GDK-1677).
      if (this.firstSync) busy = true
      this.#activityTimer = setTimeout(tick, busy ? ACTIVITY_BUSY_MS : ACTIVITY_IDLE_MS)
    }
    this.#activityTimer = setTimeout(tick, 0)
  }

  /**
   * Pull the mirror itself from Jira, then let the pull's own refresh bring the
   * rows in. Single-flight so the chip, the palette and the focus handler
   * cannot stack runs.
   */
  async pullMirror(mode: 'full' | 'incremental' = 'incremental', quiet = false): Promise<void> {
    // Nothing to pull on the hosted demo — a snapshot service worker answers
    // every write with 501.
    if (this.mirrorSyncing || isHostedDemo() || !this.#mirrorPuller) return
    this.mirrorSyncing = true
    try {
      await this.#mirrorPuller(mode, quiet)
    } catch (e) {
      console.warn('[issues] 미러 동기화 실패', e)
    } finally {
      this.mirrorSyncing = false
    }
  }

  /**
   * Manual refresh (tab focus / user trigger / a moved mirrorVersion).
   * False means the call was coalesced into a sync already in flight — see
   * #sync. Every caller but the mirrorVersion tick ignores it.
   */
  async refresh(): Promise<boolean> {
    return this.#sync()
  }

  /** Convenience lookup. */
  get(issueKey: string): IssueLite | undefined {
    return this.pool.get(issueKey)
  }

  #clearMembers(): void {
    this.members.clear()
    this.#membersByNormalizedEmail.clear()
    this.#membersByAccountId.clear()
  }

  #setMember(member: Member): void {
    const email = member.email?.trim() ?? ''
    const accountId = member.jira_account_id?.trim() ?? ''
    if (email) {
      this.members.set(email, member)
      this.#membersByNormalizedEmail.set(email.toLowerCase(), member)
    } else if (accountId) {
      this.members.set(accountId, member)
    }
    if (accountId) this.#membersByAccountId.set(accountId, member)
  }

  memberOf(email: string | null | undefined): Member | undefined {
    if (!email) return undefined
    return (
      this.members.get(email) ??
      this.#membersByNormalizedEmail.get(email.toLowerCase()) ??
      this.#membersByAccountId.get(email)
    )
  }

  memberOfAccountId(accountId: string | null | undefined): Member | undefined {
    if (!accountId) return undefined
    return this.#membersByAccountId.get(accountId) ?? this.members.get(accountId)
  }
}

/** App-wide singleton. Import anywhere: `import { issues } from '../stores/issues.svelte'`. */
export const issues = new IssuesStore()

// view-config owns the effective stale threshold but must stay runes-free
// (the vitest unit project imports it without the svelte plugin), so it
// reads the learned flow through this registration rather than an import.
// Reading the $state proxy inside the closure is tracked like a direct
// read — stale marks and band ratios re-derive when a delta moves flow.
setStaleFlowSource(() => issues.flow)
