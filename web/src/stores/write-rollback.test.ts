/*
 * GDK-2222: a failed optimistic write takes back its own change and nothing
 * else. Drives the real write store over the real pool; only the network is a
 * stand-in.
 */
import { beforeEach, describe, expect, test, vi } from 'vitest'
import type { IssueLite } from '../lib/types'

const api = vi.hoisted(() => ({
  setPriority: vi.fn(),
  setSummary: vi.fn(),
  doTransition: vi.fn(),
  setNetworkDownHandler: vi.fn(),
  ApiError: class extends Error {
    status = 502
    code = null
    body = null
  },
}))
vi.mock('../lib/api', () => api)
vi.mock('../lib/db', () => ({ putIssues: async () => {}, putMeta: async () => {}, deleteIssues: async () => {} }))

import { issues } from './issues.svelte'
import { write } from './write.svelte'

const KEY = 'A-1'
const base = {
  issue_key: KEY,
  summary: 'before',
  status: 'To Do',
  status_id: '1',
  status_category: 'new',
  priority: 'Low',
  priority_rank: 4,
  labels: [],
} as unknown as IssueLite
const high = { id: '2', name: 'High' }

function held() {
  let fail!: () => void
  let answer!: (issue: IssueLite) => void
  const call = new Promise((resolve, reject) => {
    fail = () => reject(new api.ApiError())
    answer = (issue) => resolve({ issue })
  })
  return { call, fail, answer }
}
/** The write store gates on the credential first; let it reach the request. */
const sent = (fn: ReturnType<typeof vi.fn>, n = 1) => vi.waitFor(() => expect(fn).toHaveBeenCalledTimes(n))
const row = () => issues.pool.get(KEY)

beforeEach(() => {
  vi.clearAllMocks()
  issues.pool.clear()
  issues.pool.set(KEY, base)
  write.credentialLoaded = true
  write.configured = true
})

describe('a write that fails', () => {
  test('puts its own field back', async () => {
    const w = held()
    api.setPriority.mockReturnValue(w.call)
    const done = write.setPriority(KEY, high)
    await sent(api.setPriority)
    expect(row()?.priority).toBe('High')
    w.fail()
    expect(await done).toBe(false)
    expect(row()).toEqual(base)
  })

  test('leaves what a sync brought meanwhile', async () => {
    const w = held()
    api.setPriority.mockReturnValue(w.call)
    const done = write.setPriority(KEY, high)
    await sent(api.setPriority)
    // The sync's row is the origin's word, the written field included: the
    // origin may have taken the write although its answer never came.
    const synced = { ...base, summary: 'renamed by a colleague', priority: 'High', priority_rank: 2 }
    await issues.applyDelta([synced], [], 'now')
    w.fail()
    await done
    expect(row()).toEqual(synced)
  })

  test('does not bring back an issue that was deleted meanwhile', async () => {
    const w = held()
    api.setPriority.mockReturnValue(w.call)
    const done = write.setPriority(KEY, high)
    await sent(api.setPriority)
    await issues.applyDelta([], [KEY], 'now')
    w.fail()
    await done
    expect(row()).toBeUndefined()
  })

  test('leaves another write on the same issue alone', async () => {
    const [p, s] = [held(), held()]
    api.setPriority.mockReturnValue(p.call)
    api.setSummary.mockReturnValue(s.call)
    const first = write.setPriority(KEY, high)
    await sent(api.setPriority)
    const second = write.setSummary(KEY, 'after')
    await sent(api.setSummary)
    p.fail()
    await first
    expect([row()?.priority, row()?.summary]).toEqual(['Low', 'after'])
    s.fail()
    await second
    expect(row()).toEqual(base)
  })

  test('two failed writes of one field end at the value before both', async () => {
    const [a, b] = [held(), held()]
    api.setSummary.mockReturnValueOnce(a.call).mockReturnValueOnce(b.call)
    const first = write.setSummary(KEY, 'one')
    await sent(api.setSummary)
    const second = write.setSummary(KEY, 'two')
    await sent(api.setSummary, 2)
    a.fail()
    await first
    expect(row()?.summary).toBe('two')
    b.fail()
    await second
    expect(row()?.summary).toBe('before')
  })

  test('takes nothing back once another write brought a newer row', async () => {
    const [p, s] = [held(), held()]
    api.setPriority.mockReturnValue(p.call)
    api.setSummary.mockReturnValueOnce(s.call).mockReturnValueOnce(held().call)
    const failing = write.setPriority(KEY, high)
    await sent(api.setPriority)
    const saved = write.setSummary(KEY, 'after')
    await sent(api.setSummary)
    s.answer({ ...base, summary: 'after', priority: 'Highest', priority_rank: 1 })
    await saved
    void write.setSummary(KEY, 'later')
    await sent(api.setSummary, 2)
    p.fail()
    await failing
    expect([row()?.priority, row()?.summary]).toEqual(['Highest', 'later'])
  })
})
