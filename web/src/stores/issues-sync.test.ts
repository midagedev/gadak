/*
 * What an open tab learns from the server, and what a reload finds in the
 * browser's own cache (GDK-2237). The real store over the real api and
 * IndexedDB modules; only the server is a stand-in.
 */
import 'fake-indexeddb/auto'
import { IDBFactory } from 'fake-indexeddb'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

const row = (issue_key: string, summary = issue_key) => ({
  issue_key, summary, status: 'To Do', status_id: '1', status_category: 'new', issue_type: 'Task',
  updated_at: '2026-01-01T00:00:00Z', labels: [], components: [], fix_versions: [],
})
const spec = (alias: string) => ({ alias, label: alias, role: 'facet' })
const health = { overall: 'ok', sources: [] }

let down = false
let bootstrap: Record<string, unknown>
let deltas: Record<string, unknown>[]
let asked: string[]

/** A tab: the modules anew, over the IndexedDB the last one left. */
async function openTab() {
  vi.resetModules()
  const { issues } = await import('./issues.svelte')
  await issues.init()
  return issues
}
const shown = (tab: Awaited<ReturnType<typeof openTab>>) =>
  Object.fromEntries([...tab.pool.values()].map((i) => [i.issue_key, i.summary]))

beforeEach(() => {
  vi.stubGlobal('indexedDB', new IDBFactory())
  vi.stubGlobal('window', { location: { pathname: '/' } })
  vi.stubGlobal('document', { visibilityState: 'hidden', addEventListener() {}, documentElement: { dataset: {} } })
  // No polling: the test asks when it wants an answer.
  vi.useFakeTimers({ toFake: ['setInterval', 'setTimeout'] })
  down = false
  asked = []
  deltas = []
  bootstrap = {
    issues: [row('A-1'), row('A-2')], members: [], members_version: 'm1', server_time: 'T1', sync_version: 1,
    sync_health: health, field_specs: [spec('team')], field_usage: { A: { team: 1 } }, flow: { cycle_p85_hours: 400 },
  }
  vi.stubGlobal('fetch', async (url: string) => {
    const path = url.replace(/^.*issues\//, '')
    if (down) throw new TypeError('Failed to fetch')
    asked.push(path)
    if (path === 'bootstrap/') return Response.json(bootstrap)
    if (path.startsWith('delta/')) return Response.json(deltas.shift())
    return Response.json({ error: 'not_found' }, { status: 404 })
  })
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

test('an open tab follows the origin, and a reload keeps what it learned', async () => {
  const tab = await openTab()
  expect(shown(tab)).toEqual({ 'A-1': 'A-1', 'A-2': 'A-2' })
  expect(tab.flow).toEqual({ cycle_p85_hours: 400 })

  const quiet = { upserted: [], deleted_keys: [], sync_health: health }
  deltas = [
    {
      ...quiet, server_time: 'T2', upserted: [row('A-1', 'renamed')], deleted_keys: ['A-2'], members_version: 'm2',
      field_specs: [spec('team'), spec('squad')], field_usage: { A: { squad: 2 } },
    },
    { ...quiet, server_time: 'T3' },
    { ...quiet, server_time: 'T4' },
  ]
  await tab.refresh()
  await tab.refresh()
  // Each delta starts where the last one ended, and names the members it has.
  expect(asked).toEqual(['bootstrap/', 'delta/?since=T1&mv=m1', 'delta/?since=T2&mv=m2'])
  const learned = (t: typeof tab) => [shown(t), t.fieldSpecs.map((f) => f.alias), t.fieldUsage]
  const now = [{ 'A-1': 'renamed' }, ['team', 'squad'], { A: { squad: 2 } }]
  expect(learned(tab)).toEqual(now)
  // No threshold in the answer means that there is none any more.
  expect(tab.flow).toBeNull()

  down = true
  expect(learned(await openTab())).toEqual(now)
  down = false
  await openTab()
  expect(asked.at(-1)).toBe('delta/?since=T3&mv=m2')
})

test('a cache that was cut off half way is replaced, not added to', async () => {
  vi.resetModules()
  // Rows without the cursor that says they are complete.
  await (await import('../lib/db')).putIssues([row('GONE-1')] as never)
  down = true
  expect(shown(await openTab())).toEqual({ 'GONE-1': 'GONE-1' })
  down = false
  expect(shown(await openTab())).toEqual({ 'A-1': 'A-1', 'A-2': 'A-2' })
  down = true
  expect(shown(await openTab())).toEqual({ 'A-1': 'A-1', 'A-2': 'A-2' })
})
