/*
 * One phone, several home servers (GDK-2204, GDK-2207, GDK-2211, GDK-2212).
 *
 * Two serves behind a routed request(): each answers for the endpoint
 * configureApi was last given, the way lib/api.ts dials, and both sit at the
 * same mirror version — the tag is only a version number, so two serves can
 * hand out the same one.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from './api'
import type { IssueLite } from './types'

vi.mock('./api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./api')>()
  return { ...actual, request: vi.fn(), configureApi: vi.fn() }
})
import { configureApi, request } from './api'
import { hostIdForEndpoint, setActiveHostId, upsertHostFromPairing } from './hosts'
import {
  app,
  boot,
  enterDemo,
  exitDemo,
  landIssue,
  markGlanceAllRead,
  openIssue,
  pair,
  switchHost,
  sync,
  SYNC_QUIET_MS,
  unpair,
} from './store.svelte'

const A = 'https://a.example.ts.net'
const B = 'https://b.example.ts.net'
const BOOTSTRAP = 'issues/bootstrap/'

interface Serve {
  version: number
  issues: IssueLite[]
  flow?: unknown
  /** Paths that wait for the promise before they answer. */
  hold: Map<string, Promise<void>>
  fail: Map<string, ApiError>
}

const mem = new Map<string, string>()
let serves: Record<string, Serve>
let endpoint = ''
let log: string[] = []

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

beforeEach(() => {
  mem.clear()
  log = []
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
  vi.mocked(request).mockImplementation((async (path: string, opts: any = {}) => {
    const ep: string = opts.session?.endpoint ?? endpoint
    const s = serves[ep]
    log.push(`${ep.slice(8, 9)} ${path} ${opts.etag ?? ''}`.trim())
    // The answer is what the serve held when it was asked, not when it arrived.
    const issues = s?.issues.map((i) => ({ ...i })) ?? []
    const tag = `"sv-${s?.version}"`
    await s?.hold.get(path)
    if (opts.signal?.aborted) throw new Error('aborted')
    const refusal = s?.fail.get(path)
    if (refusal) throw refusal
    if (path === BOOTSTRAP) {
      if (opts.etag === tag) return { status: 304, etag: tag, body: null }
      const body = { issues, server_time: 'x', field_specs: [], flow: s?.flow }
      return { status: 200, etag: tag, body }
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
    expect(JSON.parse(mem.get(`gadak.snapshot@${b}`)!).issues[0].issue_key).toBe('B-1')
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

describe('the tag names a serve, not only a version', () => {
  it('a snapshot stored without its host is asked for again in full', async () => {
    // What an affected phone holds: A's rows at B's address, with the tag B
    // answers 304 to. Nothing but a full answer repairs it.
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

  it('the same serve is still asked with its tag after a relaunch', async () => {
    const a = await paired(A, 'desk A')
    setActiveHostId(a)
    await boot()
    await settle()
    log = []
    await boot()
    await settle()
    expect(asked(BOOTSTRAP)).toEqual([`a ${BOOTSTRAP} "sv-7"`])
    expect(keys()).toEqual(['A-1'])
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
    expect(asked(BOOTSTRAP)).toEqual([`a ${BOOTSTRAP} "sv-8"`])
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
