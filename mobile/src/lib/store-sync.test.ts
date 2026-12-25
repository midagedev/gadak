/*
 * What a sync does with answers that come late, twice or never (GDK-2207,
 * GDK-2211, GDK-2265). One serve behind a routed request(). Every test, and
 * every relaunch in one, loads the store anew, as opening the page does.
 */
import 'fake-indexeddb/auto'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { IssueLite } from './types'
import { forgetAllLists } from './list-store.testing'

vi.mock('./api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./api')>()
  return { ...actual, request: vi.fn() }
})

type Store = typeof import('./store.svelte')
let app: Store['app']
let boot: Store['boot']
let landIssue: Store['landIssue']
let openIssue: Store['openIssue']
let startClock: Store['startClock']
let sync: Store['sync']
let SYNC_QUIET_MS: number
let ApiError: (typeof import('./api'))['ApiError']
let request: (typeof import('./api'))['request']
let readList: (typeof import('./list-store'))['readList']

/** Opens the page: everything the last one held in memory is gone. */
async function load(): Promise<void> {
  vi.resetModules()
  ;({ app, boot, landIssue, openIssue, startClock, sync, SYNC_QUIET_MS } = await import('./store.svelte'))
  ;({ ApiError, request } = await import('./api'))
  ;({ readList } = await import('./list-store'))
  vi.mocked(request).mockImplementation(answer as never)
}

/** The issue list. A delta is logged, held and refused under this name too,
 *  with the time it was asked from. */
const BOOTSTRAP = 'issues/bootstrap/'
const DELTA = 'issues/delta/?'

interface Serve {
  version: number
  issues: IssueLite[]
  flow?: unknown
  /** The tag of its one page's list; without it there is no wiki. */
  pages?: string
  /** Paths that wait for the promise before they answer. */
  hold: Map<string, Promise<void>>
  fail: Map<string, Error>
  /** What it answered with at each version. */
  was: Map<string, IssueLite[]>
  /** It says how many issues it has. */
  counts: boolean
}

const mem = new Map<string, string>()
let serve: Serve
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

const newServe = (): Serve => ({
  version: 7,
  issues: [row('A-1')],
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

function gate(path: string): () => void {
  let open!: () => void
  serve.hold.set(path, new Promise((r) => (open = r)))
  return () => {
    serve.hold.delete(path)
    open()
  }
}

async function answer(url: string, opts: any = {}): Promise<unknown> {
  const since = url.startsWith(DELTA) ? new URLSearchParams(url.slice(DELTA.length)).get('since')! : null
  const path = since === null ? url : BOOTSTRAP
  const s = serve
  log.push(`${path} ${since ?? opts.etag ?? ''}`.trim())
  if (path === BOOTSTRAP) signals.push(opts.signal)
  // The answer is what the serve held when it was asked, not when it arrived.
  const issues = s.issues.map((i) => ({ ...i }))
  const server_time = `t${s.version}`
  if (path === BOOTSTRAP) s.was.set(server_time, issues)
  await s.hold.get(path)
  if (opts.signal?.aborted) throw new Error('aborted')
  const refusal = s.fail.get(path)
  if (refusal) throw refusal
  if (path === BOOTSTRAP) {
    const shared = { server_time, field_specs: [], flow: s.flow }
    if (since === null) return { status: 200, etag: null, body: { ...shared, issues } }
    const before = new Map((s.was.get(since) ?? []).map((i) => [i.issue_key, JSON.stringify(i)]))
    const upserted = issues.filter((i) => before.get(i.issue_key) !== JSON.stringify(i))
    for (const i of issues) before.delete(i.issue_key)
    const total = s.counts ? issues.length : undefined
    return { status: 200, etag: null, body: { ...shared, upserted, deleted_keys: [...before.keys()], total } }
  }
  if (path === 'auth/me/') return { status: 200, etag: null, body: { name: 'Dana' } }
  if (path === 'issues/pages/' && s.pages) {
    if (opts.etag === s.pages) return { status: 304, etag: s.pages, body: null }
    return { status: 200, etag: s.pages, body: { pages: [{ key: 'p1' }] } }
  }
  if (path === 'credential/') return { status: 200, etag: null, body: { configured: true } }
  throw new ApiError('not_found', 404)
}

beforeEach(async () => {
  await forgetAllLists()
  mem.clear()
  log = []
  signals = []
  globalThis.localStorage = {
    getItem: (k: string) => mem.get(k) ?? null,
    setItem: (k: string, v: string) => void mem.set(k, v),
    removeItem: (k: string) => void mem.delete(k),
    clear: () => mem.clear(),
    key: () => null,
    length: 0,
  } as Storage
  serve = newServe()
  await load()
})

afterEach(() => {
  vi.useRealTimers()
})

describe('boot', () => {
  it('without an answer says so, and a retry that gets one goes on with one timer', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    serve.fail.set('auth/me/', new ApiError('network', 0))
    await boot()
    expect(app.phase).toBe('unreachable')
    serve.fail.clear()
    await boot()
    await settle()
    expect([app.phase, keys()]).toEqual(['ready', ['A-1']])
    serve.fail.set(BOOTSTRAP, new ApiError('forbidden_host', 403))
    await sync()
    expect(app.phase).toBe('unreachable')
    serve.fail.clear()
    await boot()
    expect([app.phase, vi.getTimerCount()]).toEqual(['ready', 1])
  })

  it('keeps the issue that was opened meanwhile', async () => {
    const booting = boot()
    openIssue('A-1')
    await booting
    expect(app.detail).toEqual({ kind: 'issue', key: 'A-1' })
  })

  it('reads everything when the stored list says no time to ask from', async () => {
    mem.set('gadak.snapshot', JSON.stringify({ etag: '"sv-7"', issues: [row('OLD-1')], serverTime: 'x' }))
    await boot()
    await settle()
    expect(keys()).toEqual(['A-1'])
  })

  it('the same serve is asked for the changes only after a relaunch', async () => {
    await boot()
    await settle()
    log = []
    serve.version = 8
    serve.issues = [row('A-3'), row('A-1', { summary: 'renamed' })]
    await load()
    await boot()
    await settle()
    expect(asked(BOOTSTRAP)).toEqual([`${BOOTSTRAP} t7`])
    expect(app.issues.map((i) => i.summary)).toEqual(['A-3', 'renamed'])
    await sync()
    expect(asked(BOOTSTRAP)[1]).toBe(`${BOOTSTRAP} t8`)
  })
})

describe('a sync that gets no answer', () => {
  it('stops looking current, and does not block a later one', async () => {
    await boot()
    await settle()
    expect(app.offline).toBe(false)
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    const release = gate(BOOTSTRAP)
    log = []
    void sync()
    await settle()
    await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    expect([app.offline, app.syncing]).toEqual([true, false])
    release()
    serve.version = 8
    serve.issues = [row('A-2')]
    await sync()
    await settle()
    expect(app.offline).toBe(false)
    expect(keys()).toEqual(['A-2'])
  })

  it('a slow answer still counts when it comes, unless a newer one came first', async () => {
    await boot()
    await settle()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    serve.version = 8
    serve.issues = [row('A-8')]
    const first = gate(BOOTSTRAP)
    void sync()
    await settle()
    await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    expect(app.offline).toBe(true)
    first()
    await settle()
    expect([keys(), app.offline]).toEqual([['A-8'], false])

    serve.version = 9
    serve.issues = [row('A-9')]
    const second = gate(BOOTSTRAP)
    void sync()
    await settle()
    await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    serve.hold.delete(BOOTSTRAP)
    serve.version = 10
    serve.issues = [row('A-10')]
    void sync()
    await settle()
    expect(keys()).toEqual(['A-10'])
    second()
    await settle()
    expect(keys()).toEqual(['A-10'])
  })
})

describe('a serve that is there but does not answer', () => {
  it('has at most two requests to answer', async () => {
    await boot()
    await settle()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    gate(BOOTSTRAP)
    signals = []
    for (let i = 0; i < 4; i++) {
      void sync()
      await settle()
      await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    }
    const open = () => signals.filter((s) => !s.aborted).length
    expect([signals.length, open()]).toEqual([4, 2])
  })

  it('that only a later step hangs does not make the rows look old', async () => {
    await boot()
    await settle()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    gate('credential/')
    void sync()
    await settle()
    await vi.advanceTimersByTimeAsync(SYNC_QUIET_MS)
    expect([app.offline, app.syncing]).toEqual([false, false])
  })

  it('a sync asked for meanwhile is dropped when the one under way finds the serve down', async () => {
    await boot()
    await settle()
    serve.fail.set(BOOTSTRAP, new ApiError('network', 0))
    log = []
    void sync()
    void sync()
    await settle()
    expect([app.offline, asked(BOOTSTRAP).length]).toEqual([true, 1])
  })
})

describe('a write while a sync is under way', () => {
  it('stays in the list, and the sync asked for meanwhile runs afterwards', async () => {
    await boot()
    await settle()
    serve.version = 8
    const release = gate(BOOTSTRAP)
    void sync()
    await settle()
    const saved = row('A-1', { summary: 'renamed here', updated_at: '2026-08-11T00:00:00Z' })
    landIssue(saved)
    serve.version = 9
    serve.issues = [saved]
    log = []
    void sync()
    expect(app.issues[0].summary).toBe('renamed here')
    release()
    await settle()
    expect(app.issues[0].summary).toBe('renamed here')
    expect(asked(BOOTSTRAP)).toEqual([`${BOOTSTRAP} t8`])
  })

  it('gives way to a newer row, and to the origin once a later sync has read it', async () => {
    await boot()
    await settle()
    serve.version = 8
    serve.issues = [row('A-1', { summary: 'theirs', updated_at: '2026-08-12T00:00:00Z' })]
    const release = gate(BOOTSTRAP)
    void sync()
    await settle()
    landIssue(row('A-1', { summary: 'mine', updated_at: '2026-08-11T00:00:00Z' }))
    landIssue(row('A-2'))
    release()
    await settle()
    expect(app.issues.map((i) => i.summary)).toEqual(['A-2', 'theirs'])
    // A-2 is gone at the origin by the next one.
    serve.version = 9
    await sync()
    expect(keys()).toEqual(['A-1'])
  })

  it('a created issue is in the list at once', async () => {
    await boot()
    await settle()
    landIssue(row('A-2'))
    expect(keys().sort()).toEqual(['A-1', 'A-2'])
  })
})

it('the learned age threshold survives a relaunch on an unchanged mirror', async () => {
  serve.flow = { cycle_p85_hours: 400 }
  await boot()
  await settle()
  await load()
  await boot()
  await settle()
  expect(app.flow).toEqual({ cycle_p85_hours: 400 })
})

describe('what a sync does not ask for again', () => {
  it('an issue deleted without a word is noticed by the count', async () => {
    serve.issues = [row('A-1'), row('A-2')]
    await boot()
    await settle()
    // The serve's cache was deleted and filled again: it no longer knows A-2.
    serve.issues = [row('A-1')]
    serve.was.set('t7', [row('A-1')])
    log = []
    await sync()
    expect(asked(BOOTSTRAP)).toEqual([`${BOOTSTRAP} t7`, `${BOOTSTRAP}`])
    expect(keys()).toEqual(['A-1'])
  })

  it('a serve that does not count is believed', async () => {
    await boot()
    await settle()
    serve.counts = false
    log = []
    await sync()
    expect(asked(BOOTSTRAP)).toEqual([`${BOOTSTRAP} t7`])
  })

  it('everything is read again once a day', async () => {
    await boot()
    await settle()
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(Date.now() + 24 * 3600_000)
    log = []
    await sync()
    await sync()
    expect(asked(BOOTSTRAP)).toEqual([`${BOOTSTRAP}`, `${BOOTSTRAP} t7`])
  })

  it('the page list goes with its tag, also after a relaunch, and stays on a 304', async () => {
    serve.pages = '"sv-3"'
    await boot()
    await settle()
    await sync()
    await load()
    await boot()
    await settle()
    expect(asked('issues/pages/')).toEqual(['issues/pages/', 'issues/pages/ "sv-3"', 'issues/pages/ "sv-3"'])
    expect(app.pages.map((p) => p.key)).toEqual(['p1'])
  })
})

it('changes are stored when the app leaves the screen', async () => {
  await boot()
  await settle()
  serve.version = 8
  serve.issues = [row('A-1', { summary: 'renamed' })]
  await sync()
  const kept = async () => (await readList<{ issues: IssueLite[]; serverTime: string }>('gadak.snapshot'))!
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
