/*
 * GDK-2221: the list's body search answers the question that is asked now.
 */
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

const api = vi.hoisted(() => ({ search: vi.fn(), setNetworkDownHandler: vi.fn() }))
vi.mock('../lib/api', () => api)
const me = vi.hoisted(() => ({ recordSearch: vi.fn(), clearSearchLink: vi.fn(), accountId: null, email: null }))
vi.mock('./me.svelte', () => ({ me }))
vi.mock('./write.svelte', () => ({ write: { toast: vi.fn() } }))
const url = vi.hoisted(() => ({ params: new URLSearchParams() }))
vi.mock('../lib/router.svelte', () => ({
  router: url,
  setParams: (next: Record<string, string | null>) => {
    for (const [k, v] of Object.entries(next)) v ? url.params.set(k, v) : url.params.delete(k)
  },
}))

import { filters } from './filters.svelte'

type Answer = { keys: string[]; pages: { key: string }[]; matches: Record<string, unknown> }
const answers = new Map<string, { ok(a: Answer): void; fail(): void }>()
const hit = (key: string): Answer => ({ keys: [key], pages: [{ key: `p-${key}` }], matches: { [key]: { snippet: key } } })

function ask(q: string) {
  filters.setQuery(q)
  return filters.runServerSearch()
}
const shown = () => [filters.serverMatchQuery, filters.serverMatchKeys, Object.keys(filters.serverMatches)]

beforeEach(() => {
  answers.clear()
  api.search.mockImplementation(
    (q: string) => new Promise((ok, no) => answers.set(q, { ok, fail: () => no(new Error('down')) })),
  )
})
afterEach(() => {
  filters.setQuery('')
  filters.clearServerSearch()
  vi.clearAllMocks()
})

describe('two searches in flight', () => {
  test('the earlier answer, coming last, is dropped: rows, reasons, pages and history', async () => {
    const [upload, webhook] = [ask('upload'), ask('webhook')]
    answers.get('webhook')!.ok(hit('B'))
    expect(await webhook).toEqual({ status: 'ok', pages: [{ key: 'p-B' }] })
    answers.get('upload')!.ok(hit('A'))
    expect((await upload).status).toBe('superseded')
    expect(shown()).toEqual(['webhook', ['B'], ['B']])
    expect(me.recordSearch).toHaveBeenCalledTimes(1)
  })

  test('the earlier one failing says nothing about the one asked now', async () => {
    const [upload, webhook] = [ask('upload'), ask('webhook')]
    answers.get('upload')!.fail()
    expect((await upload).status).toBe('superseded')
    expect([filters.searchQuery, filters.searching]).toEqual([null, true])
    answers.get('webhook')!.ok(hit('B'))
    await webhook
    expect(filters.searching).toBe(false)
  })

  test('results on screen keep their own question until the next answer is here', async () => {
    const upload = ask('upload')
    answers.get('upload')!.ok(hit('A'))
    await upload
    const webhook = ask('webhook')
    expect(shown()).toEqual(['upload', ['A'], ['A']])
    answers.get('webhook')!.ok(hit('B'))
    await webhook
    expect(shown()).toEqual(['webhook', ['B'], ['B']])
  })

  test('an answer to a cleared search does not come back', async () => {
    const upload = ask('upload')
    filters.setQuery('')
    expect(filters.searching).toBe(false)
    answers.get('upload')!.ok(hit('A'))
    expect((await upload).status).toBe('superseded')
    expect(shown()).toEqual(['', [], []])
  })
})
