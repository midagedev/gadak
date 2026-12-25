import { describe, expect, test } from 'vitest'
import type { IssueLite } from '../lib/types'
import { inRange, zoneNamed } from '../lib/calendar'
import { compareIssues, type SortableIssue } from '../lib/issue-sort'
import { nothingApplied } from '../lib/jql'
import { configToParams, emptyConfig, emptyFilters, NOT_EMPTY_FIELDS, parseConfig } from '../lib/view-config'
import { buildChips, filterIssues } from './filters.svelte'

/*
 * The web half of what a JQL clause means (internal/jql/promise_test.go is the
 * other): the same view has to list the same rows on both.
 */

function issue(partial: Partial<IssueLite>): IssueLite {
  return {
    issue_key: 'A-1', summary: 's', status: 'To Do', status_category: 'new', issue_type: 'Bug', priority: null,
    priority_rank: 0, assignee: null, assignee_email: null, reporter: null, reporter_email: null, labels: [],
    fix_versions: [], components: [], ...partial,
  } as IssueLite
}

describe('JQL in the web matcher', () => {
  test('not_empty leaves out the rows whose field is empty; an exclude chip alone keeps them', () => {
    const full = issue({
      issue_key: 'A-1', assignee: 'Dana', reporter: 'Dana', priority: 'High', labels: ['b'], components: ['b'],
      fix_versions: ['b'], sprint_id: 7, sprint_state: 'closed',
    })
    const bare = issue({ issue_key: 'A-2' })
    for (const axis of Object.keys(NOT_EMPTY_FIELDS)) {
      const f = { ...emptyFilters(), not_empty: [axis] }
      expect(filterIssues([full, bare], f).map((i) => i.issue_key), axis).toEqual(['A-1'])
    }
    expect(filterIssues([full, bare], { ...emptyFilters(), labels_not: ['a'] })).toHaveLength(2)
  })

  test('not_empty rides the view link as ne', () => {
    const c = emptyConfig()
    c.filters.not_empty = ['labels', 'sprint']
    expect(configToParams(c).ne).toBe('labels,sprint')
    expect(parseConfig(new URLSearchParams('ne=labels,sprint')).filters.not_empty).toEqual(['labels', 'sprint'])
  })

  test('a bound finer than a day compares as a time', () => {
    const seoul = zoneNamed('Asia/Seoul')
    const at = '2026-12-25T00:20:00.000Z' // 09:20 in Seoul
    expect(inRange(at, 'instant', '2026-12-25T00:20:00.000Z', null, seoul)).toBe(true)
    expect(inRange(at, 'instant', '2026-12-25T00:20:00.001Z', null, seoul)).toBe(false)
    expect(inRange(at, 'instant', '2026-12-25', '2026-12-25T00:19:59.999Z', seoul)).toBe(false)
    expect(inRange(at, 'instant', null, '2026-12-25', seoul)).toBe(true)
  })

  test('a due date that is missing sorts last in either direction', () => {
    const row = (issue_key: string, duedate: string | null): SortableIssue => ({
      issue_key, duedate, created_at: null, updated_at: '2026-01-01', status_changed_at: null, reopen_count: 0,
      priority_rank: 0,
    })
    const rows = [row('NONE', null), row('LATE', '2026-03-01'), row('SOON', '2026-02-01')]
    const keys = (dir: 'asc' | 'desc') => [...rows].sort((a, b) => compareIssues(a, b, 'due', dir)).map((r) => r.issue_key)
    expect(keys('asc')).toEqual(['SOON', 'LATE', 'NONE'])
    expect(keys('desc')).toEqual(['LATE', 'SOON', 'NONE'])
  })

  test('a query of which nothing applies is not a filter', () => {
    expect(nothingApplied({ applied: [], unsupported: ['assignee = Zed (not in the mirror)'] })).toBe(true)
    expect(nothingApplied({ applied: ['ORDER BY'], unsupported: ['x'] })).toBe(true)
    expect(nothingApplied({ applied: ['project'], unsupported: ['x'] })).toBe(false)
    expect(nothingApplied({ applied: ['ORDER BY'], unsupported: [] })).toBe(false)
  })

  test('chips say that a field must be set, and read a time in the local zone', () => {
    const f = { ...emptyFilters(), not_empty: ['labels'], updated_from: '2026-12-25T00:20:00.000Z' }
    const labels = buildChips(f, new Map(), [], new Map()).map((c) => c.label)
    expect(labels.some((l) => /label/i.test(l) && /set/i.test(l))).toBe(true)
    expect(labels.join(' ')).not.toContain('T00:20')
  })
})
