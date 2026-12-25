/*
 * One phone, several home servers (GDK-2204, GDK-2207, GDK-2211, GDK-2212).
 *
 * Two serves behind a routed request(): each answers for the endpoint
 * configureApi was last given, the way lib/api.ts dials, and both sit at the
 * same mirror version — the tag is only a version number, so two serves can
 * hand out the same one.
 */
import 'fake-indexeddb/auto'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from './api'
import type { IssueLite } from './types'

vi.mock('./api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./api')>()
  return { ...actual, request: vi.fn(), configureApi: vi.fn() }
})
/** Storing the shell's token waits for this, as a Keychain does. */
const keychain = vi.hoisted(() => ({ ready: Promise.resolve() }))
vi.mock('./secure', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./secure')>()
  const tokenSet: typeof actual.tokenSet = async (token, kind, host) => {
    if (kind === 'terminal') await keychain.ready
    return actual.tokenSet(token, kind, host)
  }
  return { ...actual, tokenSet }
})
import { configureApi, request } from './api'
import { rowAgeBand } from './domain'
import { readList } from './list-store'
import { forgetAllLists } from './list-store.testing'
import { getActiveHostId, hostIdForEndpoint, setActiveHostId, upsertHostFromPairing } from './hosts'
import {
  app,
  boot,
  enterDemo,
  exitDemo,
  landIssue,
  markGlanceAllRead,
  openIssue,
  pair,
  sessionNumber,
  switchHost,
  sync,
  startClock,
  SYNC_QUIET_MS,
  unpair,
} from './store.svelte'

const A = 'https://a.example.ts.net'
const B = 'https://b.example.ts.net'
/** The issue list. A delta is logged, held and refused under this name too,
 *  with the time it was asked from. */
const BOOTSTRAP = 'issues/bootstrap/'
const DELTA = 'issues/delta/?'

interface Serve {
  version: number
  issues: IssueLite[]
  flow?: unknown
  /** Paths that wait for the promise before they answer. */
  hold: Map<string, Promise<void>>
  fail: Map<string, ApiError>
  /** What it answered with at each version. */
  was: Map<string, IssueLite[]>
  /** It says how many issues it has. */
  counts: boolean
}

const mem = new Map<string, string>()
let serves: Record<string, Serve>
let endpoint = ''
let log: string[] = []
/** What each bootstrap request was told about its caller. */
let signals: AbortSignal[] = []

const row = (key: string, over: Partial<IssueLite> = {}) =>
  ({
    issue_key: key,
    summary: key,
    updated_at: '2026-08-10T00:00:00Z',
    status_category: 'new',
    labels: [],
    ...over,
  }) as unknown as IssueLite

const serve = (key: string): Serve => ({
  version: 7,
  issues: [row(key)],
  hold: new Map(),
  fail: new Map(),
  was: new Map(),
  counts: true,
})

const settle = async (): Promise<void> => {
  for (let i = 0; i < 40; i++) await new Promise((r) => setImmediate(r))
}
const keys = (): string[] => app.issues.map((i) => i.issue_key)
const asked = (path: string): string[] => log.filter((l) => l.includes(path))

function gate(s: Serve, path: string): () => void {
  let open!: () => void
  s.hold.set(path, new Promise((r) => (open = r)))
  return () => {
    s.hold.delete(path)
    open()
  }
}

async function paired(ep: string, label: string): Promise<string> {
  const id = await hostIdForEndpoint(ep)
  await upsertHostFromPairing({ endpoint: ep, label })
  mem.set(`gadak.dev.token@${id}`, `tok-${label}`)
  mem.set(`gadak.pairing.meta@${id}`, JSON.stringify({ endpoint: ep, label, expires_at: '' }))
  return id
}

beforeEach(async () => {
  await forgetAllLists()
  mem.clear()
  log = []
  signals = []
  keychain.ready = Promise.resolve()
  globalThis.localStorage = {
    getItem: (k: string) => mem.get(k) ?? null,
    setItem: (k: string, v: string) => void mem.set(k, v),
    removeItem: (k: string) => void mem.delete(k),
    clear: () => mem.clear(),
    key: () => null,
    length: 0,
  } as Storage
  serves = { [A]: serve('A-1'), [B]: serve('B-1') }
  vi.mocked(configureApi).mockImplementation((s) => void (endpoint = s.endpoint))
  vi.mocked(request).mockImplementation((async (url: string, opts: any = {}) => {
    const since = url.startsWith(DELTA) ? new URLSearchParams(url.slice(DELTA.length)).get('since')! : null
    const path = since === null ? url : BOOTSTRAP
    const ep: string = opts.session?.endpoint ?? endpoint
    const s = serves[ep]
    log.push(`${ep.slice(8, 9)} ${path} ${since ?? opts.etag ?? ''}`.trim())
    if (path === BOOTSTRAP) signals.push(opts.signal)
    // The answer is what the serve held when it was asked, not when it arrived.
    const issues = s?.issues.map((i) => ({ ...i })) ?? []
    const server_time = `t${s?.version}`
    if (path === BOOTSTRAP) s?.was.set(server_time, issues)
    await s?.hold.get(path)
    if (opts.signal?.aborted) throw new Error('aborted')
    const refusal = s?.fail.get(path)
    if (refusal) throw refusal
    if (path === BOOTSTRAP) {
      const shared = { server_time, field_specs: [], flow: s?.flow }
      if (since === null) return { status: 200, etag: null, body: { ...shared, issues } }
      const before = new Map((s.was.get(since) ?? []).map((i) => [i.issue_key, JSON.stringify(i)]))
      const upserted = issues.filter((i) => before.get(i.issue_key) !== JSON.stringify(i))
      for (const i of issues) before.delete(i.issue_key)
      const total = s.counts ? issues.length : undefined
      return { status: 200, etag: null, body: { ...shared, upserted, deleted_keys: [...before.keys()], total } }
    }
    if (path === 'auth/me/') return { status: 200, etag: null, body: { name: ep } }
    if (path === 'credential/') return { status: 200, etag: null, body: { configured: ep === A } }
    if (path === 'issues/feed/read/') return { status: 200, etag: null, body: {} }
    throw new ApiError('not_found', 404)
  }) as never)
})

afterEach(async () => {
  vi.useRealTimers()
  app.phase = 'paired'
  await unpair()
})

describe('an answer belongs to the session that asked', () => {
  it('a sync the old serve answers late does not land on the new one', async () => {
    const [a, b] = [await paired(A, 'desk A'), await paired(B, 'desk B')]
    setActiveHostId(a)
    const release = gate(serves[A], BOOTSTRAP)
    await boot()
    await settle()
    await switchHost(b)
    await settle()
    // B's own first sync ran: A's was still out, and must not count as "busy".
    expect(keys()).toEqual(['B-1'])
    release()
    await settle()
    expect(keys()).toEqual(['B-1'])
    const kept = await readList<{ issues: IssueLite[] }>(`gadak.snapshot@${b}`)
    expect(kept?.issues[0].issue_key).toBe('B-1')
  })

  it('a step after the snapshot is checked too, not only the snapshot', async () => {
    const [a, b] = [await paired(A, 'desk A'), await paired(B, 'desk B')]
    setActiveHostId(a)
    const release = gate(serves[A], 'credential/')
    await boot()
    await settle()
    await switchHost(b)
    await settle()
    expect(app.writes).toBe('off')
    release()
    await settle()
    expect(app.writes).toBe('off')
    expect(app.me?.name).toBe(B)
  })

  it('the old serve refusing its token does not end the new pairing', async () => {
    const [a, b] = [await paired(A, 'desk A'), await paired(B, 'desk B')]
    setActiveHostId(a)
    const release = gate(serves[A], BOOTSTRAP)
    serves[A].fail.set(BOOTSTRAP, new ApiError('pairing_rejected', 401))
    await boot()
    await settle()
    await switchHost(b)
    release()
    await settle()
    expect([app.meta?.label, app.phase, app.rejected]).toEqual(['desk B', 'paired', false])
  })

  it('pairing a second serve drops the rows and the tag of the first', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    expect(keys()).toEqual(['A-1'])
    await pair({ endpoint: B, token: 'tok', label: 'desk B', expires_at: '' })
    await settle()
    expect(app.meta?.label).toBe('desk B')
    expect(keys()).toEqual(['B-1'])
  })

  it('a late sync does not land in the demo, nor in the gate after it', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    const release = gate(serves[A], BOOTSTRAP)
    await boot()
    await settle()
    await enterDemo()
    app.issues = []
    release()
    await settle()
    expect(keys()).toEqual([])
    exitDemo()
    expect(app.phase).toBe('unpaired')
  })

  it('a read receipt of the old serve does not empty the feed of the new one', async () => {
    const [a, b] = [await paired(A, 'desk A'), await paired(B, 'desk B')]
    setActiveHostId(a)
    await boot()
    await settle()
    const release = gate(serves[A], 'issues/feed/read/')
    const receipt = markGlanceAllRead()
    await switchHost(b)
    await settle()
    const feed = { items: [{ event_id: 'b-1', issue_key: 'B-1', unread: true }], unread_counts: {} }
    app.feed = feed as never
    release()
    await receipt
    expect(app.feed).toEqual(feed)
  })
})

describe('between two hosts', () => {
  it('a write that lands after the switch is not in the new list', async () => {
    const [a, b] = [await paired(A, 'desk A'), await paired(B, 'desk B')]
    setActiveHostId(a)
    await boot()
    await settle()
    const began = sessionNumber()
    await switchHost(b)
    await settle()
    landIssue(row('A-9'), began)
    expect(keys()).toEqual(['B-1'])
  })

  it('an answer that comes while the new pairing is being stored stays with the old one', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    serves[A].version = 8
    const release = gate(serves[A], BOOTSTRAP)
    void sync()
    await settle()
    // B is reachable for the probe and gone after it.
    serves[B].fail.set(BOOTSTRAP, new ApiError('network', 0))
    let stored = () => {}
    keychain.ready = new Promise((r) => (stored = r))
    const tokens = ['serve', 'terminal'].map((scope) => ({ scope, token: `tok-${scope}` }))
    const pairing = pair({ endpoint: B, token: 'tok', label: 'desk B', expires_at: '', tokens })
    await settle()
    release()
    await settle()
    stored()
    await pairing
    await settle()
    expect([app.meta?.label, keys()]).toEqual(['desk B', []])
  })

  it('a pairing whose token cannot be stored leaves the phone where it was', async () => {
    const a = await paired(A, 'desk A')
    setActiveHostId(a)
    await boot()
    await settle()
    keychain.ready = Promise.reject(new Error('locked'))
    keychain.ready.catch(() => {}) // nobody awaits it yet
    const tokens = ['serve', 'terminal'].map((scope) => ({ scope, token: `tok-${scope}` }))
    await expect(pair({ endpoint: B, token: 'tok', label: 'desk B', expires_at: '', tokens })).rejects.toThrow('locked')
    expect([getActiveHostId(), app.meta?.label, keys()]).toEqual([a, 'desk A', ['A-1']])
  })

  it('of two switches in a row the last one counts, shell and timer too', async () => {
    const [a, b] = [await paired(A, 'desk A'), await paired(B, 'desk B')]
    mem.set(`gadak.dev.token.terminal@${b}`, 'shell-B')
    mem.set(`gadak.pairing.meta.terminal@${b}`, JSON.stringify({ endpoint: B, label: 'desk B', expires_at: '' }))
    setActiveHostId(b)
    await boot()
    await settle()
    expect(app.terminal?.label).toBe('desk B')
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    await Promise.all([switchHost(b), switchHost(a)])
    await settle()
    expect([app.meta?.label, app.terminal, vi.getTimerCount()]).toEqual(['desk A', null, 1])
  })

  it('the age threshold one host taught is not used on the next', async () => {
    const [a, b] = [await paired(A, 'desk A'), await paired(B, 'desk B')]
    const started_at = new Date(Date.now() - 100 * 3600_000).toISOString()
    const old = row('A-1', { status_category: 'inprogress', started_at })
    setActiveHostId(a)
    serves[A].flow = { cycle_p85_hours: 400, samples: 20 }
    await boot()
    await settle()
    expect(rowAgeBand(old)).toBeNull()
    serves[B].fail.set(BOOTSTRAP, new ApiError('network', 0))
    await switchHost(b)
    await settle()
    expect(rowAgeBand(old)).not.toBeNull()
  })
})

describe('a time to ask from belongs to one serve', () => {
  it('a snapshot stored without its host is asked for again in full', async () => {
    // What an affected phone holds: A's rows at B's address. Nothing but a full
    // answer repairs it.
    const b = await paired(B, 'desk B')
    mem.set(
      `gadak.snapshot@${b}`,
      JSON.stringify({ etag: '"sv-7"', issues: [row('A-1')], serverTime: 'x' }),
    )
    setActiveHostId(b)
    await boot()
    await settle()
    expect(keys()).toEqual(['B-1'])
  })

  it('a new pairing with a known address reads everything', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    serves[A].issues = [row('NEW-1')] // another workspace, at the same version
    await pair({ endpoint: A, token: 'tok', label: 'desk A', expires_at: '' })
    await settle()
    expect(keys()).toEqual(['NEW-1'])
  })

  it('the same serve is asked for the changes only after a relaunch', async () => {
    const a = await paired(A, 'desk A')
    setActiveHostId(a)
    await boot()
    await settle()
    log = []
    serves[A].version = 8
    serves[A].issues = [row('A-3'), row('A-1', { summary: 'renamed' })]
    await boot()
    await settle()
    expect(asked(BOOTSTRAP)).toEqual([`a ${BOOTSTRAP} t7`])
    expect(app.issues.map((i) => i.summary)).toEqual(['A-3', 'renamed'])
    await sync()
    expect(asked(BOOTSTRAP)[1]).toBe(`a ${BOOTSTRAP} t8`)
  })
})

describe('the first session after a launch', () => {
  it('keeps the issue a cold link opened while the app was booting', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    app.phase = 'boot'
    const booting = boot()
    openIssue('A-1')
    await booting
    expect(app.detail).toEqual({ kind: 'issue', key: 'A-1' })
  })
})

describe('a sync that gets no answer', () => {
  it('stops looking current, and does not block a later one', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    expect(app.offline).toBe(false)
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    const release = gate(serves[A], BOOTSTRAP)
    log = []
    void sync()
    await settle()
    await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    expect([app.offline, app.syncing]).toEqual([true, false])
    release()
    serves[A].version = 8
    serves[A].issues = [row('A-2')]
    await sync()
    await settle()
    expect(app.offline).toBe(false)
    expect(keys()).toEqual(['A-2'])
  })

  it('a slow answer still counts when it comes, unless a newer one came first', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    serves[A].version = 8
    serves[A].issues = [row('A-8')]
    const first = gate(serves[A], BOOTSTRAP)
    void sync()
    await settle()
    await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    expect(app.offline).toBe(true)
    first()
    await settle()
    expect([keys(), app.offline]).toEqual([['A-8'], false])

    serves[A].version = 9
    serves[A].issues = [row('A-9')]
    const second = gate(serves[A], BOOTSTRAP)
    void sync()
    await settle()
    await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    serves[A].hold.delete(BOOTSTRAP)
    serves[A].version = 10
    serves[A].issues = [row('A-10')]
    void sync()
    await settle()
    expect(keys()).toEqual(['A-10'])
    second()
    await settle()
    expect(keys()).toEqual(['A-10'])
  })
})

describe('a serve that is there but does not answer', () => {
  it('has at most two requests to answer, and none once the phone left it', async () => {
    const [a, b] = [await paired(A, 'desk A'), await paired(B, 'desk B')]
    setActiveHostId(a)
    await boot()
    await settle()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    gate(serves[A], BOOTSTRAP)
    signals = []
    for (let i = 0; i < 4; i++) {
      void sync()
      await settle()
      await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    }
    const open = () => signals.filter((s) => !s.aborted).length
    expect([signals.length, open()]).toEqual([4, 2])
    const left = signals.slice()
    await switchHost(b)
    expect(left.every((s) => s.aborted)).toBe(true)
  })

  it('that only a later step hangs does not make the rows look old', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    gate(serves[A], 'credential/')
    void sync()
    await settle()
    await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    expect([app.offline, app.syncing]).toEqual([false, false])
  })

  it('a sync asked for meanwhile is dropped when the one under way finds the serve down', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    serves[A].fail.set(BOOTSTRAP, new ApiError('network', 0))
    log = []
    void sync()
    void sync()
    await settle()
    expect([app.offline, asked(BOOTSTRAP).length]).toEqual([true, 1])
  })
})

describe('a write while a sync is under way', () => {
  it('stays in the list, and the sync asked for meanwhile runs afterwards', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    serves[A].version = 8
    const release = gate(serves[A], BOOTSTRAP)
    void sync()
    await settle()
    const saved = row('A-1', { summary: 'renamed here', updated_at: '2026-08-11T00:00:00Z' })
    landIssue(saved)
    serves[A].version = 9
    serves[A].issues = [saved]
    log = []
    void sync()
    expect(app.issues[0].summary).toBe('renamed here')
    release()
    await settle()
    expect(app.issues[0].summary).toBe('renamed here')
    expect(asked(BOOTSTRAP)).toEqual([`a ${BOOTSTRAP} t8`])
  })

  it('gives way to a newer row, and to the origin once a later sync has read it', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    serves[A].version = 8
    serves[A].issues = [row('A-1', { summary: 'theirs', updated_at: '2026-08-12T00:00:00Z' })]
    const release = gate(serves[A], BOOTSTRAP)
    void sync()
    await settle()
    landIssue(row('A-1', { summary: 'mine', updated_at: '2026-08-11T00:00:00Z' }))
    landIssue(row('A-2'))
    release()
    await settle()
    expect(app.issues.map((i) => i.summary)).toEqual(['A-2', 'theirs'])
    // A-2 is gone at the origin by the next one.
    serves[A].version = 9
    await sync()
    expect(keys()).toEqual(['A-1'])
  })

  it('a created issue is in the list at once', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    landIssue(row('A-2'))
    expect(keys().sort()).toEqual(['A-1', 'A-2'])
  })
})

it('the learned age threshold survives a relaunch on an unchanged mirror', async () => {
  setActiveHostId(await paired(A, 'desk A'))
  serves[A].flow = { cycle_p85_hours: 400 }
  await boot()
  await settle()
  app.flow = null
  await boot()
  await settle()
  expect(app.flow).toEqual({ cycle_p85_hours: 400 })
})

describe('what a sync does not ask for again', () => {
  it('an issue deleted without a word is noticed by the count', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    serves[A].issues = [row('A-1'), row('A-2')]
    await boot()
    await settle()
    // The serve's cache was deleted and filled again: it no longer knows A-2.
    serves[A].issues = [row('A-1')]
    serves[A].was.set('t7', [row('A-1')])
    log = []
    await sync()
    expect(asked(BOOTSTRAP)).toEqual([`a ${BOOTSTRAP} t7`, `a ${BOOTSTRAP}`])
    expect(keys()).toEqual(['A-1'])
  })

  it('a serve that does not count is believed', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    serves[A].counts = false
    log = []
    await sync()
    expect(asked(BOOTSTRAP)).toEqual([`a ${BOOTSTRAP} t7`])
  })

  it('everything is read again once a day', async () => {
    setActiveHostId(await paired(A, 'desk A'))
    await boot()
    await settle()
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(Date.now() + 24 * 3600_000)
    log = []
    await sync()
    await sync()
    expect(asked(BOOTSTRAP)).toEqual([`a ${BOOTSTRAP}`, `a ${BOOTSTRAP} t7`])
  })

  it('the page list goes with its tag, also after a relaunch, and stays on a 304', async () => {
    const a = await paired(A, 'desk A')
    setActiveHostId(a)
    const serveIssues = vi.mocked(request).getMockImplementation()!
    const tags: unknown[] = []
    vi.mocked(request).mockImplementation((async (path: string, opts: any = {}) => {
      if (path !== 'issues/pages/') return serveIssues(path, opts)
      tags.push(opts.etag)
      if (opts.etag === '"sv-3"') return { status: 304, etag: '"sv-3"', body: null }
      return { status: 200, etag: '"sv-3"', body: { pages: [{ key: 'p1' }] } }
    }) as never)
    await boot()
    await settle()
    await sync()
    await boot()
    await settle()
    expect(tags).toEqual([null, '"sv-3"', '"sv-3"'])
    expect(app.pages.map((p) => p.key)).toEqual(['p1'])
  })
})

it('changes are stored when the app leaves the screen', async () => {
  const a = await paired(A, 'desk A')
  setActiveHostId(a)
  await boot()
  await settle()
  serves[A].version = 8
  serves[A].issues = [row('A-1', { summary: 'renamed' })]
  await sync()
  const kept = async () => (await readList<{ issues: IssueLite[]; serverTime: string }>(`gadak.snapshot@${a}`))!
  expect((await kept()).serverTime).toBe('t7')
  const listeners: (() => void)[] = []
  vi.stubGlobal('document', {
    visibilityState: 'hidden',
    addEventListener: (_: string, fn: () => void) => listeners.push(fn),
    removeEventListener: () => {},
  })
  const stop = startClock()
  for (const fn of listeners) fn()
  stop()
  vi.unstubAllGlobals()
  await settle()
  expect([(await kept()).serverTime, (await kept()).issues[0].summary]).toEqual(['t8', 'renamed'])
})
