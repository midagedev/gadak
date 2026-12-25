/*
 * What each list filter lets through (GDK-2237). One small pool, one line per
 * filter; the last test keeps the table complete, so a new filter comes with
 * its line.
 */
import { afterAll, beforeAll, expect, test, vi } from 'vitest'
import type { IssueLite } from '../lib/types'
import { zoneNamed } from '../lib/calendar'
import { emptyFilters, type ViewFilters } from '../lib/view-config'
import { filterIssues } from './filters.svelte'
import { me } from './me.svelte'

const NOW = '2026-04-01T00:00:00Z'

/** Three issues that differ in every field a filter reads; `new` lacks what an
 *  issue can lack. Each date is another month, so no range can read a neighbour's. */
const row = (issue_key: string, over: Partial<IssueLite>): IssueLite =>
  ({
    issue_key, summary: 'login page', status: 'S', issue_type: 'T', priority: 'P', priority_rank: 1, severity: null,
    assignee: null, assignee_email: null, reporter: null, reporter_email: null, labels: [], components: [],
    fix_versions: [], team_group: null, parent_key: null, source_project: null, resolved_at: null, duedate: null,
    reopen_count: 0, ...over,
  }) as unknown as IssueLite

const pool = [
  row('APP-1', {
    status_category: 'new', status_id: '1', priority_id: '1', issue_type_id: '1', reporter_id: 'bo', source_project: 'one',
    created_at: '2026-01-01T09:00:00Z', updated_at: '2026-03-30T09:00:00Z', status_changed_at: '2026-03-30T09:00:00Z',
  }),
  row('APP-2', {
    status_category: 'inprogress', status_id: '2', priority_id: '2', issue_type_id: '2', assignee_id: 'ana', assignee: 'Ana',
    reporter_id: 'me', reporter: 'Me', actor_ids: ['ana'], team_group: 'red', severity: 'high', labels: ['ui'],
    components: ['api'], fix_versions: ['1.0'], sprint_id: 7, sprint_state: 'active', parent_key: 'APP-9',
    source_project: 'two', reopen_count: 1, duedate: '2026-05-02', qa_runs: [{ key: 'r2' }], qa_suites: [{ key: 's2' }],
    qa_impact_state: 'x2', deploy_status: { state: 'qa' }, squad: 'blue', summary: 'export',
    created_at: '2026-01-02T09:00:00Z', updated_at: '2026-02-02T09:00:00Z', started_at: '2026-01-02T09:00:00Z',
  } as unknown as Partial<IssueLite>),
  row('WEB-3', {
    status_category: 'done', status_id: '3', priority_id: '3', issue_type_id: '3', assignee_id: 'me', assignee: 'Me',
    reporter_id: 'cy', reporter: 'Cy', actor_ids: ['cy'], team_group: 'green', severity: 'low', labels: ['db'],
    components: ['web'], fix_versions: ['2.0'], sprint_id: 6, sprint_state: 'closed', parent_key: 'APP-8',
    source_project: 'three', duedate: '2026-05-03', qa_runs: [{ key: 'r3' }], qa_suites: [{ key: 's3' }],
    qa_impact_state: 'x3', deploy_status: { state: 'prod' }, squad: 'grey',
    created_at: '2026-01-03T09:00:00Z', updated_at: '2026-02-03T09:00:00Z', resolved_at: '2026-04-03T09:00:00Z',
  } as unknown as Partial<IssueLite>),
]

/** filter → [value, the issues it lets through]. */
const cases: { [F in keyof ViewFilters]: [ViewFilters[F], string] } = {
  status_category: [['inprogress'], 'APP-2'],
  status_category_not: [['inprogress'], 'APP-1 WEB-3'],
  status: [['2'], 'APP-2'],
  status_not: [['2'], 'APP-1 WEB-3'],
  priority: [['2'], 'APP-2'],
  priority_not: [['2'], 'APP-1 WEB-3'],
  issue_type: [['2'], 'APP-2'],
  issue_type_not: [['2'], 'APP-1 WEB-3'],
  assignee_email: [['ana'], 'APP-2'],
  assignee_email_not: [['ana'], 'APP-1 WEB-3'],
  reporter_email: [['cy'], 'WEB-3'],
  reporter_email_not: [['cy'], 'APP-1 APP-2'],
  actor: [['ana'], 'APP-2'],
  actor_not: [['ana'], 'APP-1 WEB-3'],
  team_group: [['red'], 'APP-2'],
  team_group_not: [['red'], 'APP-1 WEB-3'],
  severity: [['high'], 'APP-2'],
  severity_not: [['high'], 'APP-1 WEB-3'],
  labels: [['ui'], 'APP-2'],
  labels_not: [['ui'], 'APP-1 WEB-3'],
  components: [['api'], 'APP-2'],
  components_not: [['api'], 'APP-1 WEB-3'],
  fix_versions: [['1.0'], 'APP-2'],
  fix_versions_not: [['1.0'], 'APP-1 WEB-3'],
  sprint_ids: [['7'], 'APP-2'],
  sprint_ids_not: [['7'], 'APP-1 WEB-3'],
  sprint_state: [['none', 'closed'], 'APP-1 WEB-3'],
  sprint_state_not: [['none'], 'APP-2 WEB-3'],
  qa_run: [['r2'], 'APP-2'],
  qa_run_not: [['r2'], 'APP-1 WEB-3'],
  qa_suite: [['s2'], 'APP-2'],
  qa_suite_not: [['s2'], 'APP-1 WEB-3'],
  qa_impact: [['x2'], 'APP-2'],
  qa_impact_not: [['x2'], 'APP-1 WEB-3'],
  deploy_state: [['none'], 'APP-1'],
  deploy_state_not: [['qa'], 'APP-1 WEB-3'],
  jira_project: [['APP'], 'APP-1 APP-2'],
  jira_project_not: [['APP'], 'WEB-3'],
  source_project: [['two'], 'APP-2'],
  source_project_not: [['two'], 'APP-1 WEB-3'],
  keys: [['web-3'], 'WEB-3'],
  parent: [['app-9'], 'APP-2'],
  not_empty: [['assignee'], 'APP-2 WEB-3'],
  fields: [{ squad: ['blue'] }, 'APP-2'],
  reopened: [true, 'APP-2'],
  unassigned: [true, 'APP-1'],
  stale: [true, 'APP-2'],
  mine: [true, 'WEB-3'],
  delegated: [true, 'APP-2'],
  created_from: ['2026-01-02', 'APP-2 WEB-3'],
  created_to: ['2026-01-02', 'APP-1 APP-2'],
  updated_from: ['2026-02-03', 'APP-1 WEB-3'],
  updated_to: ['2026-02-02', 'APP-2'],
  due_from: ['2026-05-03', 'WEB-3'],
  due_to: ['2026-05-02', 'APP-2'],
  resolved_from: ['2026-04-03', 'WEB-3'],
  resolved_to: ['2026-04-03', 'WEB-3'],
  q: ['export', 'APP-2'],
}

beforeAll(() => {
  vi.useFakeTimers({ toFake: ['Date'], now: new Date(NOW) })
  me.accountId = 'me'
})
afterAll(() => {
  vi.useRealTimers()
  me.accountId = null
})

test.each(Object.entries(cases))('%s', (axis, [value, keys]) => {
  const f = { ...emptyFilters(), [axis]: value }
  expect(filterIssues(pool, f, zoneNamed('UTC')).map((i) => i.issue_key).join(' ')).toBe(keys)
})

test('every filter a view can hold is above', () => {
  expect(Object.keys(cases).sort()).toEqual(Object.keys(emptyFilters()).sort())
})
