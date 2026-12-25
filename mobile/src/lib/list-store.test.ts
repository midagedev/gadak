import 'fake-indexeddb/auto'
import { beforeEach, expect, it, vi } from 'vitest'
import { dropList, readList, writeList } from './list-store'
import { forgetAllLists } from './list-store.testing'

const mem = new Map<string, string>()

beforeEach(async () => {
  mem.clear()
  globalThis.localStorage = {
    getItem: (k: string) => mem.get(k) ?? null,
    // What the lists of a large workspace met here.
    setItem: () => {
      throw new DOMException('full', 'QuotaExceededError')
    },
    removeItem: (k: string) => void mem.delete(k),
  } as unknown as Storage
  await forgetAllLists()
})

it('keeps a list that localStorage has no room for', async () => {
  const issues = Array.from({ length: 2000 }, (_, i) => ({ issue_key: `A-${i}`, summary: 'x'.repeat(40) }))
  await writeList('k', { issues })
  expect(await readList('k')).toEqual({ issues })
  expect(await readList('other')).toBeNull()
})

it("reads an older build's copy until a newer one is written", async () => {
  mem.set('k', '{"issues":[1]}')
  expect(await readList('k')).toEqual({ issues: [1] })
  await writeList('k', { issues: [2] })
  expect(mem.has('k')).toBe(false)
  mem.set('k', '{"issues":[1]}')
  expect(await readList('k')).toEqual({ issues: [2] })
})

it('drops both copies', async () => {
  await writeList('k', 1)
  mem.set('k', '2')
  await dropList('k')
  expect(await readList('k')).toBeNull()
})

it('a write asked for before a drop does not outlive it', async () => {
  void writeList('k', 1)
  await dropList('k')
  expect(await readList('k')).toBeNull()
})

it('works again after the database was closed under it', async () => {
  await writeList('k', 1)
  await forgetAllLists()
  await writeList('k', 2)
  expect(await readList('k')).toBe(2)
})

it('without a database everything is empty, and nothing throws', async () => {
  await forgetAllLists()
  const real = indexedDB
  vi.stubGlobal('indexedDB', undefined)
  await writeList('k', 1)
  expect(await readList('k')).toBeNull()
  await dropList('k')
  vi.stubGlobal('indexedDB', real)
  await writeList('k', 3)
  expect(await readList('k')).toBe(3)
})
