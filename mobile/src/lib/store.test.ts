import 'fake-indexeddb/auto'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from './api'
import type { IssueLite } from './types'

// The store calls request(); the rest of api.ts (ApiError, isShutOut)
// must stay real so refused vs network is the production classifier.
vi.mock('./api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./api')>()
  return {
    ...actual,
    request: vi.fn(),
  }
})

import { request } from './api'
import { readList } from './list-store'
import { forgetAllLists } from './list-store.testing'
import { SCOPE_MY_WORK } from './domain'
import {
  app,
  boot,
  closeTop,
  hasBackTarget,
  issuesBootKind,
  openIssue,
  openPalette,
  openSettings,
  recordVisit,
  resetVisitDebounce,
  searchPaint,
  setOwner,
  showOfflineBanner,
  sync,
} from './store.svelte'

const mem = new Map<string, string>()

function issue(over: Partial<IssueLite> & { issue_key: string }): IssueLite {
  return {
    summary: 'a summary',
    project_key: 'STD',
    issue_type: 'Task',
    issue_type_id: '10001',
    status: 'Open',
    status_id: '1',
    status_category: 'new',
    priority: 'Medium',
    priority_id: '3',
    priority_rank: 3,
    assignee: null,
    assignee_id: null,
    assignee_email: null,
    reporter: null,
    reporter_email: null,
    created_at: '2026-08-01T00:00:00Z',
    updated_at: '2026-08-10T00:00:00Z',
    status_changed_at: null,
    comment_count: 0,
    reopen_count: 0,
    duedate: null,
    // The Fields section's five (GDK-1870): required on the wire, so a
    // fixture that omits them is not a row the phone could ever receive.
    labels: [],
    components: [],
    fix_versions: [],
    parent_key: null,
    epic_key: null,
    ...over,
  }
}

function resetApp(): void {
  app.phase = 'ready'
  app.issues = []
  app.me = null
  app.views = []
  app.sources = []
  app.pages = []
  app.loaded = false
  app.syncing = false
  app.offline = false
  app.lastSyncAt = null
  app.detail = null
  // GDK-902 2026-09-15: the tab became the column's owner, and the palette
  // and the settings layer joined it as resettable navigation state.
  app.owner = 'list'
  app.shellEntered = false
  app.palette = false
  app.layer = null
  app.session = { boundary: null, delta: null, computed: false, dismissed: false }
}

beforeEach(async () => {
  await forgetAllLists()
  mem.clear()
  globalThis.localStorage = {
    getItem: (k: string) => mem.get(k) ?? null,
    setItem: (k: string, v: string) => {
      mem.set(k, v)
    },
    removeItem: (k: string) => {
      mem.delete(k)
    },
    clear: () => mem.clear(),
    key: () => null,
    length: 0,
  } as Storage
  resetApp()
  vi.mocked(request).mockReset()
})

describe('issuesBootKind — failed bootstrap is not a skeleton (GDK-905)', () => {
  it('stays skeleton until the first attempt has settled', () => {
    expect(
      issuesBootKind({
        loaded: false,
        offline: false,
        issueCount: 0,
        pageCount: 0,
        lastSyncAt: null,
      }),
    ).toBe('skeleton')
    expect(
      issuesBootKind({
        loaded: false,
        offline: true,
        issueCount: 0,
        pageCount: 0,
        lastSyncAt: null,
      }),
    ).toBe('skeleton')
  })

  it('is failed when the attempt settled offline with nothing cached', () => {
    expect(
      issuesBootKind({
        loaded: true,
        offline: true,
        issueCount: 0,
        pageCount: 0,
        lastSyncAt: null,
      }),
    ).toBe('failed')
  })

  it('is ready when a snapshot exists, even if the latest sync failed', () => {
    expect(
      issuesBootKind({
        loaded: true,
        offline: true,
        issueCount: 1,
        pageCount: 0,
        lastSyncAt: null,
      }),
    ).toBe('ready')
    expect(
      issuesBootKind({
        loaded: true,
        offline: true,
        issueCount: 0,
        pageCount: 1,
        lastSyncAt: null,
      }),
    ).toBe('ready')
    expect(
      issuesBootKind({
        loaded: true,
        offline: true,
        issueCount: 0,
        pageCount: 0,
        lastSyncAt: new Date('2026-08-01T00:00:00Z'),
      }),
    ).toBe('ready')
    expect(
      issuesBootKind({
        loaded: true,
        offline: false,
        issueCount: 0,
        pageCount: 0,
        lastSyncAt: null,
      }),
    ).toBe('ready')
  })
})

describe('showOfflineBanner — must not claim a snapshot that does not exist', () => {
  it('is silent when offline with nothing cached', () => {
    expect(showOfflineBanner({ offline: true, issueCount: 0, pageCount: 0, lastSyncAt: null })).toBe(
      false,
    )
  })

  it('shows when offline and a snapshot (rows or a prior successful sync) exists', () => {
    expect(showOfflineBanner({ offline: true, issueCount: 2, pageCount: 0, lastSyncAt: null })).toBe(
      true,
    )
    expect(
      showOfflineBanner({
        offline: true,
        issueCount: 0,
        pageCount: 0,
        lastSyncAt: new Date('2026-08-01T00:00:00Z'),
      }),
    ).toBe(true)
  })

  it('is silent when online', () => {
    expect(showOfflineBanner({ offline: false, issueCount: 2, pageCount: 0, lastSyncAt: null })).toBe(
      false,
    )
  })
})

describe('searchPaint — empty, searching, and failed are distinct (GDK-905)', () => {
  it('is idle when the query is empty, regardless of other flags', () => {
    expect(
      searchPaint({ query: '', resultCount: 0, pageCount: 0, searching: false, failed: false }),
    ).toBe('idle')
    expect(
      searchPaint({ query: '  ', resultCount: 0, pageCount: 0, searching: true, failed: true }),
    ).toBe('idle')
  })

  it('paints results whenever a local or server hit exists', () => {
    expect(
      searchPaint({ query: 'ab', resultCount: 1, pageCount: 0, searching: true, failed: false }),
    ).toBe('results')
    expect(
      searchPaint({ query: 'ab', resultCount: 0, pageCount: 1, searching: false, failed: true }),
    ).toBe('results')
  })

  it('does not paint empty while a server request is still out', () => {
    expect(
      searchPaint({ query: 'ab', resultCount: 0, pageCount: 0, searching: true, failed: false }),
    ).toBe('searching')
  })

  it('paints failed, not empty, when the server refused and local is empty', () => {
    expect(
      searchPaint({ query: 'ab', resultCount: 0, pageCount: 0, searching: false, failed: true }),
    ).toBe('failed')
  })

  it('paints empty only after a settled success with no hits', () => {
    expect(
      searchPaint({ query: 'ab', resultCount: 0, pageCount: 0, searching: false, failed: false }),
    ).toBe('empty')
  })
})

describe('sync() — failed bootstrap settles, and does not write the snapshot', () => {
  it('sets loaded on a network failure with nothing cached', async () => {
    vi.mocked(request).mockRejectedValue(new ApiError('network', 0))
    await sync()
    expect(app.loaded).toBe(true)
    expect(app.offline).toBe(true)
    expect(app.phase).toBe('ready')
    expect(app.issues).toEqual([])
  })

  it('does not write gadak.snapshot when bootstrap fails', async () => {
    vi.mocked(request).mockRejectedValue(new ApiError('internal_error', 502))
    await sync()
    expect(await readList('gadak.snapshot')).toBeNull()
    expect(app.issues).toEqual([])
  })

  it('keeps a cached snapshot readable when a later sync fails', async () => {
    const cached = [issue({ issue_key: 'STD-1', summary: 'cached row' })]
    app.issues = cached
    app.loaded = true
    vi.mocked(request).mockRejectedValue(new ApiError('network', 0))
    await sync()
    expect(app.issues).toBe(cached)
    expect(app.issues[0].issue_key).toBe('STD-1')
    expect(app.loaded).toBe(true)
    expect(app.offline).toBe(true)
    expect(await readList('gadak.snapshot')).toBeNull()
  })

  it('does not settle as a painted snapshot when the serve lets nobody in', async () => {
    vi.mocked(request).mockRejectedValue(new ApiError('pairing_rejected', 401))
    await sync()
    expect(app.phase).toBe('unreachable')
    expect(app.loaded).toBe(false)
    expect(await readList('gadak.snapshot')).toBeNull()
  })

  it('writes the snapshot only after a successful bootstrap', async () => {
    const row = issue({ issue_key: 'STD-2' })
    vi.mocked(request).mockImplementation(async (path: string) => {
      // An earlier test's list asks for what changed first; without an answer
      // to that the store reads the whole list.
      if (path.startsWith('issues/delta/')) return { status: 200, etag: null, body: null } as never
      if (path === 'issues/bootstrap/') {
        return {
          status: 200,
          etag: '"sv-1"',
          body: { issues: [row], server_time: '2026-08-01T00:00:00Z', sync_version: 1 },
          sessionBoundary: null,
        }
      }
      if (path === 'auth/me/') return { status: 200, etag: null, body: null, sessionBoundary: null }
      if (path === 'issues/views/') return { status: 200, etag: null, body: { views: [], source: [] }, sessionBoundary: null }
      if (path === 'issues/pages/') return { status: 200, etag: null, body: { pages: [] }, sessionBoundary: null }
      throw new Error(`unexpected path ${path}`)
    })
    await sync()
    expect(app.loaded).toBe(true)
    expect(app.offline).toBe(false)
    expect(app.issues.map((i) => i.issue_key)).toEqual(['STD-2'])
    const kept = await readList<{ issues: { issue_key: string }[] }>('gadak.snapshot')
    expect(kept?.issues[0].issue_key).toBe('STD-2')
  })
})

it('boot() restores a scope id an older build stored (GDK-1542)', async () => {
  // The phone's hardcoded "Assigned to me" was `my-work` asked a second time; a
  // phone updating across that change has `'me'` stored and must land on the row
  // that answers the same question, not on the pool.
  mem.set('gadak.issues.scope', JSON.stringify('me'))
  vi.mocked(request).mockResolvedValue({ status: 200, etag: null, body: null, sessionBoundary: null })
  await boot()
  expect(app.scopeId).toBe(SCOPE_MY_WORK)
})

/*
 * GDK-1537 — the session boundary must survive a 304.
 *
 * A phone that already holds the issue set sends If-None-Match and gets a
 * bodiless 304. The boundary rode that body, so the strip went missing on the
 * one morning nothing had changed — the cold start against an unchanged
 * mirror. It now rides X-Gadak-Session-Boundary, which a 304 carries, and the
 * store claims it outside the 304 guard.
 *
 * FAIL-first: on the pre-change store the first case leaves
 * app.session.boundary null (the claim sat inside `if (res.status !== 304)`)
 * — mobile-1537-prechange.out in this round's scratchpad.
 */
describe('sync() — the session boundary rides a header, so a 304 still carries it (GDK-1537)', () => {
  const BOUNDARY = '2026-09-06T22:00:00.000Z'

  /** bootstrap answers `boot`; every other path answers empty. */
  function serve(boot: Record<string, unknown>): void {
    vi.mocked(request).mockImplementation(async (path: string) => {
      // An earlier test's list asks for what changed first; without an answer
      // to that the store reads the whole list.
      if (path.startsWith('issues/delta/')) return { status: 200, etag: null, body: null } as never
      if (path === 'issues/bootstrap/') return boot as never
      if (path === 'auth/me/') return { status: 200, etag: null, body: null } as never
      if (path === 'issues/views/') return { status: 200, etag: null, body: { views: [], source: [] } } as never
      if (path === 'issues/pages/') return { status: 200, etag: null, body: { pages: [] } } as never
      throw new Error(`unexpected path ${path}`)
    })
  }

  it('claims the boundary from a 304, where there is no body to read it from', async () => {
    // The cold start's shape: a cached pool already painted, an ETag that
    // still matches, and nothing new on the mirror.
    app.issues = [issue({ issue_key: 'STD-1' })]
    app.loaded = true
    serve({ status: 304, etag: '"sv-1"', body: null, sessionBoundary: BOUNDARY })

    await sync()

    expect(app.session.boundary).toBe(BOUNDARY)
    // And the latch fired: the strip has an answer, not just a boundary.
    expect(app.session.computed).toBe(true)
  })

  it('ignores the body field 0.22 dropped — the header is the only seat (GDK-1548)', async () => {
    // A serve still sending last_session_ended_at in the body (pre-0.22
    // bytes, or a stale proxy) must not set the boundary from it: the
    // field rode 0.21 as a one-release overlap and is gone. FAIL-first:
    // before the drop this case's twin asserted the exact opposite.
    serve({
      status: 200,
      etag: '"sv-1"',
      body: {
        issues: [issue({ issue_key: 'STD-2' })],
        server_time: '2026-09-07T00:00:00Z',
        sync_version: 1,
        last_session_ended_at: BOUNDARY,
      },
    })

    await sync()

    expect(app.session.boundary).toBeNull()
  })

  it('does not overwrite a re-latch: the first claim wins for the session', async () => {
    // relatchSession() set a boundary the serve cannot know about, and the
    // return itself triggers this sync.
    const relatched = '2026-09-07T08:00:00.000Z'
    app.session = { boundary: relatched, delta: null, computed: false, dismissed: false }
    app.issues = [issue({ issue_key: 'STD-3' })]
    serve({ status: 304, etag: '"sv-1"', body: null, sessionBoundary: BOUNDARY })

    await sync()

    expect(app.session.boundary).toBe(relatched)
  })

  it('a serve that sends no boundary at all leaves the strip silent', async () => {
    app.issues = [issue({ issue_key: 'STD-4' })]
    serve({ status: 304, etag: '"sv-1"', body: null, sessionBoundary: null })

    await sync()

    expect(app.session.boundary).toBeNull()
    expect(app.session.delta).toBeNull()
  })
})

describe('recently viewed — the idle plate’s ledger (GDK-875)', () => {
  /** bootstrap + the visited ledger; every other path answers empty. */
  function serve(visits: { key: string; viewed_at: string }[]): void {
    vi.mocked(request).mockImplementation(async (path: string) => {
      // An earlier test's list asks for what changed first; without an answer
      // to that the store reads the whole list.
      if (path.startsWith('issues/delta/')) return { status: 200, etag: null, body: null } as never
      if (path === 'issues/bootstrap/')
        return {
          status: 200,
          etag: '"sv-1"',
          body: { issues: [issue({ issue_key: 'STD-2' })], server_time: '2026-09-11T00:00:00Z', sync_version: 1 },
        } as never
      if (path === 'issues/history/visited/?kind=issue')
        return { status: 200, etag: null, body: { items: visits } } as never
      if (path === 'auth/me/') return { status: 200, etag: null, body: null } as never
      if (path === 'issues/views/') return { status: 200, etag: null, body: { views: [], source: [] } } as never
      if (path === 'issues/pages/') return { status: 200, etag: null, body: { pages: [] } } as never
      throw new Error(`unexpected path ${path}`)
    })
  }

  it('sync() claims the ledger the serve folded, newest first', async () => {
    app.recentVisits = []
    serve([
      { key: 'STD-7', viewed_at: '2026-09-10T00:00:00Z' },
      { key: 'STD-8', viewed_at: '2026-09-09T00:00:00Z' },
    ])
    await sync()
    expect(app.recentVisits.map((v) => v.key)).toEqual(['STD-7', 'STD-8'])
  })

  it('leaves the ledger empty when the serve has no history route — absent, not broken', async () => {
    app.recentVisits = [{ key: 'STD-1', viewed_at: null }]
    vi.mocked(request).mockRejectedValue(new ApiError('network', 0))
    await sync()
    // A failed probe keeps what was painted (offline stance, like pages).
    expect(app.recentVisits).toEqual([{ key: 'STD-1', viewed_at: null }])
  })

  it('recordVisit folds the opened key to the front locally, no re-fetch', async () => {
    app.recentVisits = []
    vi.mocked(request).mockImplementation(async () => ({ status: 200, etag: null, body: {} }) as never)
    resetVisitDebounce()
    recordVisit('issue', 'STD-5')
    expect(app.recentVisits[0]?.key).toBe('STD-5')
    expect(app.recentVisits[0]?.viewed_at).toBeTruthy()
    // The fold is synchronous — the POST is the fire-and-forget half.
    expect(vi.mocked(request).mock.calls.filter((c) => c[0] === 'issues/history/visits/')).toHaveLength(1)
  })
})

/*
 * GDK-902 2026-09-15 — system back while the shell owns the column.
 *
 * DESIGN.md §2's entry/exit table gives the shell one exit ("← back in its
 * header → the last scope") and gives the *list* the root's no-exit. Back was
 * a no-op from the shell because closeTop only knew the three surfaces that
 * stack above the column — detail, the settings layer, the palette — and the
 * shell is not above it, it IS it. The same table also says system back is
 * "the same edge" as the visible control, and the visible control here is the
 * header's back. So the owner is the last back target, after the three.
 */
describe('back from the shell owner (GDK-902)', () => {
  it('owner=shell is a back target — the shell is not the root', () => {
    setOwner('shell')
    expect(hasBackTarget()).toBe(true)
  })

  it('closeTop returns the column to the list, and the mount latch survives', () => {
    setOwner('shell')
    expect(app.shellEntered).toBe(true)
    closeTop()
    expect(app.owner).toBe('list')
    // The pane stays mounted (App.svelte reads the latch), so the PTY is not
    // torn down by a back gesture.
    expect(app.shellEntered).toBe(true)
  })

  it('the owner is the LAST target: detail, then the layer, then the palette', () => {
    // openIssue folds a visit and fires the ledger POST; the mocked request
    // must answer something awaitable for that fire-and-forget half.
    vi.mocked(request).mockImplementation(async () => ({ status: 200, etag: null, body: {} }) as never)
    resetVisitDebounce()
    setOwner('shell')
    openPalette()
    openSettings()
    openIssue('STD-1')

    closeTop()
    expect(app.detail).toBeNull()
    expect(app.owner).toBe('shell')

    closeTop()
    expect(app.layer).toBeNull()
    expect(app.owner).toBe('shell')

    closeTop()
    expect(app.palette).toBe(false)
    expect(app.owner).toBe('shell')

    closeTop()
    expect(app.owner).toBe('list')
  })

  it('back from the list is still the root no-op', () => {
    expect(hasBackTarget()).toBe(false)
    closeTop()
    expect(app.owner).toBe('list')
  })
})
