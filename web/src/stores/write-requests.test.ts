/*
 * What a write sends, and what its answer leaves on screen (GDK-2237). The
 * real write store over the real api and pool; only the server is a stand-in.
 * write-rollback.test.ts has the failed optimistic write.
 */
import { beforeEach, expect, test, vi } from 'vitest'
import type { IssueLite } from '../lib/types'

vi.mock('../lib/db', () => ({ putIssues: async () => {}, putMeta: async () => {}, deleteIssues: async () => {} }))

import { getDetailCached } from '../lib/detail-cache.svelte'
import { issues } from './issues.svelte'
import { write } from './write.svelte'

const KEY = 'A-1'
const base = { issue_key: KEY, summary: 's', status: 'To Do', assignee: null, labels: ['a', 'b'] } as unknown as IssueLite
const row = () => issues.pool.get(KEY)!

/** What the server was sent, and its next answers. */
let sent: { path: string; body: unknown }[]
let answers: [body: unknown, status?: number][]
/** The server's answers wait for this. */
let ready: Promise<void>

function hold(): () => void {
  let release!: () => void
  ready = new Promise((r) => (release = r))
  return release
}

beforeEach(() => {
  sent = []
  answers = []
  ready = Promise.resolve()
  vi.stubGlobal('window', { location: { pathname: '/' } })
  vi.stubGlobal('localStorage', { getItem: () => null, setItem() {}, removeItem() {} })
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    sent.push({ path: url.replace(/^.*issues\//, ''), body: init?.body ? JSON.parse(String(init.body)) : undefined })
    await ready
    const [body, status] = answers.shift()!
    return Response.json(body, { status: status ?? 200 })
  })
  issues.pool.clear()
  issues.pool.set(KEY, base)
  write.credentialLoaded = true
  write.configured = true
  write.toasts = []
})

test('labels: the change is painted at once and sent as the change; the answer has the last word', async () => {
  answers = [[{ issue: { ...base, labels: ['b', 'c', 'theirs'] } }]]
  const release = hold()
  const done = write.changeLabels(KEY, { add: ['c'], remove: ['a'] })
  await vi.waitFor(() => expect(row().labels).toEqual(['b', 'c']))
  release()
  await done
  expect(sent[0]).toEqual({ path: 'A-1/labels/', body: { add: ['c'], remove: ['a'] } })
  expect(row().labels).toEqual(['b', 'c', 'theirs'])
})

test('a multi-value field sends the set and what changed in it', async () => {
  answers = [[{ issue: base }]]
  await write.setField(KEY, 'components', ['2', '3'], {}, { add: ['3'], remove: ['1'] })
  expect(sent[0].body).toEqual({ field: 'components', value: ['2', '3'], add: ['3'], remove: ['1'] })
})

test('a description names the text it was written over, and forces only when told to', async () => {
  answers = [
    [{ error: 'description_changed', message: 'changed', current: 'theirs' }, 409],
    [{ error: 'format_loss' }, 409],
    [{ issue: base, description_md: 'mine' }],
  ]
  expect(await write.setDescription(KEY, 'mine', { base: 'old' })).toEqual({ kind: 'changed', current: 'theirs' })
  expect(await write.setDescription(KEY, 'mine', { base: 'theirs' })).toEqual({ kind: 'format_loss' })
  expect(write.toasts).toEqual([])
  expect(await write.setDescription(KEY, 'mine', { base: 'theirs', force: true })).toEqual({ kind: 'ok', md: 'mine' })
  expect(sent.map((s) => s.body)).toEqual([
    { description: 'mine', base: 'old' },
    { description: 'mine', base: 'theirs' },
    { description: 'mine', base: 'theirs', force: true },
  ])
})

test('an issue somebody else took meanwhile shows who has it', async () => {
  const theirs = { ...base, assignee: 'Bo', assignee_id: 'bo' }
  answers = [[{ error: 'assignee_changed', issue: theirs, current_assignee: { display_name: 'Bo' } }, 409]]
  expect(await write.assign(KEY, { account_id: 'ana', display_name: 'Ana' } as never)).toBe(false)
  expect(row()).toEqual(theirs)
  expect(write.toasts.map((t) => t.message)).toEqual([expect.stringContaining('Bo')])
})

test('a saved write makes the open detail read again', async () => {
  answers = [[{ v: 1 }], [{ issue: { ...base, summary: 'new' } }], [{ v: 2 }]]
  await getDetailCached(KEY)
  await write.setSummary(KEY, 'new')
  expect(await getDetailCached(KEY)).toEqual({ v: 2 })
})

test('a refused comment leaves the thread and is said', async () => {
  answers = [[{ error: 'forbidden' }, 403]]
  const release = hold()
  const done = write.submitComment(KEY, 'hello')
  await vi.waitFor(() => expect(write.pending(KEY)).toHaveLength(1))
  release()
  expect(await done).toBe(false)
  expect(write.pending(KEY)).toEqual([])
  expect(write.toasts).toHaveLength(1)
})
