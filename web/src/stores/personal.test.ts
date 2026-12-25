/*
 * The personal stores when the server is slow or not there for a moment:
 * one failure is not a mode (GDK-2219), a late answer is not the current one
 * (GDK-2221), and an identity nobody answered is asked for again (GDK-2227).
 */
import { afterEach, beforeAll, beforeEach, describe, expect, test, vi } from 'vitest'
import type { HistoryItem } from '../lib/types'

const api = vi.hoisted(() => ({
  getFavorites: vi.fn(),
  addFavorite: vi.fn(),
  removeFavorite: vi.fn(),
  getHistory: vi.fn(),
  getVisited: vi.fn(async () => []),
  getWatches: vi.fn(async () => ({ keys: [] })),
  getFeed: vi.fn(async () => ({ items: [], unread_counts: {} })),
  setNetworkDownHandler: vi.fn(),
}))
vi.mock('../lib/api', () => api)
const toast = vi.hoisted(() => vi.fn())
vi.mock('./write.svelte', () => ({ write: { toast } }))

import { loadConfig } from '../lib/config'
import { STORAGE_KEYS } from '../lib/storage'
import { favorites } from './favorites.svelte'
import { history } from './history.svelte'
import { me } from './me.svelte'

const disk = new Map<string, string>()
const down = () => Promise.reject(new TypeError('Failed to fetch'))

beforeAll(async () => {
  vi.stubGlobal('window', { location: { pathname: '/' } })
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => disk.get(k) ?? null,
    setItem: (k: string, v: string) => void disk.set(k, v),
    removeItem: (k: string) => void disk.delete(k),
  })
  vi.stubGlobal('fetch', async () => new Response('{}', { status: 200 }))
  await loadConfig()
})
beforeEach(() => {
  vi.useFakeTimers()
  disk.clear()
})
afterEach(() => {
  vi.useRealTimers()
  vi.clearAllMocks()
})

describe('favorites', () => {
  test('a write that fails is undone and said, and the next one goes to the server', async () => {
    api.getFavorites.mockResolvedValueOnce({ keys: ['A-1', 'A-2', 'A-3'] })
    await favorites.load()

    api.removeFavorite.mockImplementationOnce(down)
    await favorites.toggle('A-2')
    expect([...favorites.keys]).toEqual(['A-1', 'A-2', 'A-3'])
    await vi.waitFor(() => expect(toast).toHaveBeenCalledTimes(1))

    api.addFavorite.mockResolvedValueOnce({})
    await favorites.toggle('B-1')
    expect(api.addFavorite).toHaveBeenCalledWith('B-1')
    // Nothing is left on this browser for a later boot to "migrate" back.
    expect(disk.has(STORAGE_KEYS.favorites)).toBe(false)
  })

  test('a load that fails is asked again, and does not empty the list or start a local one', async () => {
    api.getFavorites.mockResolvedValueOnce({ keys: ['A-1'] })
    await favorites.load()
    api.getFavorites.mockImplementationOnce(down)
    await favorites.load()
    expect([...favorites.keys]).toEqual(['A-1'])
    api.addFavorite.mockResolvedValueOnce({})
    await favorites.toggle('B-1')
    expect(api.addFavorite).toHaveBeenCalledWith('B-1')

    api.getFavorites.mockResolvedValueOnce({ keys: ['A-1', 'B-1', 'C-1'] })
    await vi.advanceTimersByTimeAsync(60_000)
    expect([...favorites.keys]).toEqual(['A-1', 'B-1', 'C-1'])
  })

  test('a star the server did not take goes out again', async () => {
    api.getFavorites.mockResolvedValueOnce({ keys: ['A-1'] })
    await favorites.load()
    api.addFavorite.mockImplementationOnce(down)
    await favorites.toggle('B-1')
    expect([...favorites.keys]).toEqual(['A-1'])
    await vi.waitFor(() => expect(toast).toHaveBeenCalledTimes(1))
  })

  test('a star set while the list is being read is not lost to the older answer', async () => {
    api.getFavorites.mockResolvedValueOnce({ keys: [] })
    await favorites.load()
    let answer = (_: unknown) => {}
    let taken = (_: unknown) => {}
    api.getFavorites.mockImplementationOnce(() => new Promise((r) => (answer = r)))
    const loading = favorites.load()
    await vi.advanceTimersByTimeAsync(0)
    api.addFavorite.mockImplementationOnce(() => new Promise((r) => (taken = r)))
    const starred = favorites.toggle('B-1')
    api.getFavorites.mockResolvedValueOnce({ keys: ['A-1', 'B-1'] })
    answer({ keys: ['A-1'] })
    await vi.advanceTimersByTimeAsync(0)
    expect([...favorites.keys]).toEqual(['B-1'])
    taken({})
    await Promise.all([starred, loading])
    expect([...favorites.keys]).toEqual(['A-1', 'B-1'])
  })

  test('the order they were dragged into outlives a load; one starred elsewhere comes last', async () => {
    api.getFavorites.mockResolvedValueOnce({ keys: ['A-1', 'A-2', 'A-3'] })
    await favorites.load()
    favorites.reorder('A-3', 'A-1')
    api.getFavorites.mockResolvedValueOnce({ keys: ['A-1', 'A-2', 'A-3', 'N-1'] })
    await favorites.load()
    expect([...favorites.keys]).toEqual(['A-3', 'A-1', 'A-2', 'N-1'])
  })

  test('a load that fails after a later one was answered asks for nothing more', async () => {
    let fail = (_: Error) => {}
    api.getFavorites.mockImplementationOnce(() => new Promise((_, r) => (fail = r)))
    const early = favorites.load()
    api.getFavorites.mockResolvedValueOnce({ keys: ['A-1'] })
    await favorites.load()
    fail(new Error('timeout'))
    await early
    await vi.advanceTimersByTimeAsync(60_000)
    expect(api.getFavorites).toHaveBeenCalledTimes(2)
    expect([...favorites.keys]).toEqual(['A-1'])
  })

  test('a migration that stops half way keeps only what is still to do', async () => {
    disk.set(STORAGE_KEYS.favorites, JSON.stringify(['L-1', 'L-2']))
    api.getFavorites.mockResolvedValueOnce({ keys: [] })
    api.addFavorite.mockResolvedValueOnce({}).mockImplementationOnce(down)
    await favorites.load()
    expect(JSON.parse(disk.get(STORAGE_KEYS.favorites)!)).toEqual(['L-2'])
  })
})

describe('history', () => {
  const row = (id: number) => ({ type: 'visit', id, kind: 'issue' }) as unknown as HistoryItem

  test('the answer to an earlier filter does not replace the current one', async () => {
    let late = (_: unknown) => {}
    api.getHistory.mockImplementationOnce(() => new Promise((r) => (late = r)))
    const first = history.reload()
    api.getHistory.mockResolvedValueOnce({ items: [row(2)], next_cursor: 'now' })
    history.setKind('issue')
    await vi.advanceTimersByTimeAsync(0)
    late({ items: [row(1)], next_cursor: 'then' })
    await first
    expect(history.items).toEqual([row(2)])
    expect(history.nextCursor).toBe('now')
    expect(history.loading).toBe(false)
  })

  test('a page of the earlier filter is not appended, and its failure is not ours', async () => {
    let late = (_: unknown) => {}
    api.getHistory.mockImplementationOnce(() => new Promise((r) => (late = r)))
    const more = history.loadMore()
    api.getHistory.mockResolvedValueOnce({ items: [row(3)], next_cursor: '' })
    history.setKind('page')
    await vi.advanceTimersByTimeAsync(0)
    late({ items: [row(9)], next_cursor: 'old' })
    await more
    expect(history.items).toEqual([row(3)])
    expect(history.nextCursor).toBe('')

    let fail = (_: unknown) => {}
    api.getHistory.mockImplementationOnce(() => new Promise((_, r) => (fail = r)))
    const doomed = history.reload()
    api.getHistory.mockResolvedValueOnce({ items: [row(4)], next_cursor: '' })
    history.setKind('')
    await vi.advanceTimersByTimeAsync(0)
    fail(new Error('timeout'))
    await doomed
    expect(history.loadFailed).toBe(false)
    expect(history.items).toEqual([row(4)])
  })
})

test('identity is asked for until it is answered, one request at a time', async () => {
  api.getFavorites.mockResolvedValue({ keys: [] })
  let answer = () => new Response('', { status: 503 })
  const ask = vi.fn(async () => answer())
  vi.stubGlobal('fetch', ask)
  await me.init()
  // The first view is not held back by a server that is not there.
  expect(me.authChecked).toBe(true)
  expect(ask).toHaveBeenCalledTimes(1)

  await vi.advanceTimersByTimeAsync(60_000)
  expect(ask.mock.calls.length).toBeGreaterThan(1)
  expect(ask.mock.calls.length).toBeLessThanOrEqual(7)
  expect(me.identified).toBe(false)

  answer = () => new Response(JSON.stringify({ email: 'dev@example.net' }), { status: 200 })
  await vi.advanceTimersByTimeAsync(30_000)
  expect(me.email).toBe('dev@example.net')
  // The same person again: what is theirs is loaded already.
  await me.refreshIdentity()
  expect(api.getWatches).toHaveBeenCalledTimes(1)
  const asked = ask.mock.calls.length
  await vi.advanceTimersByTimeAsync(300_000)
  expect(ask).toHaveBeenCalledTimes(asked)
})
