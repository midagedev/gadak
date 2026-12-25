/*
 * GDK-2220: what a failed refetch does to the data on screen. Runs without
 * effects (node compiles runes for the server), so `reload()` stands in for
 * both the key change and the watch.
 */
import { describe, expect, test, vi } from 'vitest'

vi.mock('./api', () => ({
  ApiError: class extends Error {
    constructor(public status: number) {
      super(String(status))
    }
  },
}))
vi.mock('./reachability.svelte', () => ({ reachability: { offline: false } }))

import { ApiError } from './api'
import { createResource } from './resource.svelte'

const settle = () => new Promise((r) => setTimeout(r, 0))

function setup() {
  let key: string | null = 'A-1'
  const load = vi.fn<(k: string) => Promise<string>>()
  const res = createResource(() => key, load)
  return {
    res,
    load,
    async go(next: string, answer: Promise<string>) {
      key = next
      load.mockReturnValueOnce(answer)
      res.reload()
      await settle()
    },
  }
}

describe('createResource', () => {
  test('a refetch that fails keeps the data of the same key and says it was not refreshed', async () => {
    const { res, go } = setup()
    await go('A-1', Promise.resolve('one'))
    for (const status of [0, 404]) {
      await go('A-1', Promise.reject(new ApiError(status, '')))
      expect(res.data).toBe('one')
      expect(res.errorKind).toBeNull()
      expect(res.staleKind).toBe(status === 404 ? 'notfound' : 'network')
    }
    await go('A-1', Promise.resolve('two'))
    expect([res.data, res.staleKind]).toEqual(['two', null])
  })

  test('the first load of a key that fails is an error, whatever the previous key left', async () => {
    const { res, go } = setup()
    await go('A-1', Promise.reject(new ApiError(404, '')))
    expect([res.data, res.errorKind, res.staleKind]).toEqual([null, 'notfound', null])
    await go('A-1', Promise.resolve('one'))
    await go('A-2', Promise.reject(new ApiError(0, '')))
    expect([res.data, res.errorKind, res.staleKind]).toEqual([null, 'network', null])
  })

  test('an answer for the previous key, good or bad, changes nothing', async () => {
    const { res, go } = setup()
    for (const late of ['good', 'bad']) {
      let answer!: () => void
      await go('A-1', new Promise((ok, no) => (answer = () => (late === 'good' ? ok('one') : no(new ApiError(404, ''))))))
      await go('A-2', Promise.resolve('two'))
      answer()
      await settle()
      expect([res.data, res.errorKind, res.staleKind, res.loading], late).toEqual(['two', null, null, false])
    }
  })

  test('a failure mark does not follow the reader to the next key', async () => {
    const { res, go } = setup()
    await go('A-1', Promise.resolve('one'))
    await go('A-1', Promise.reject(new ApiError(0, '')))
    let answer!: (v: string) => void
    await go('A-2', new Promise((r) => (answer = r)))
    expect(res.staleKind).toBeNull()
    answer('two')
    await settle()
    expect(res.data).toBe('two')
  })
})
