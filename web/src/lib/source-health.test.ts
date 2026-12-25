import { describe, expect, test } from 'vitest'
import { issueSources, worstIssueSource } from './source-health'
import type { SyncSourceHealth } from './types'

const row = (key: SyncSourceHealth['key'], status: SyncSourceHealth['status'], at: string | null = '2026-08-17T12:00:00Z') =>
  ({ key, label: key, status, synced_at: at, message: '' }) satisfies SyncSourceHealth

describe('the health the freshness chip shows', () => {
  test('a workspace with Jira and Linear shows the worse of the two, whichever it is', () => {
    const order = ['healthy', 'stale', 'missing', 'failed'] as const
    for (const [i, better] of order.entries()) {
      for (const worse of order.slice(i + 1)) {
        expect(worstIssueSource([row('jira', better), row('linear', worse)])?.key, `${better} < ${worse}`).toBe('linear')
        expect(worstIssueSource([row('jira', worse), row('linear', better)])?.key, `${better} < ${worse}`).toBe('jira')
      }
    }
  })

  test('two sources in the same state: the one that is further behind', () => {
    const old = '2026-08-17T11:00:00Z'
    expect(worstIssueSource([row('jira', 'healthy'), row('linear', 'healthy', old)])?.key).toBe('linear')
    expect(worstIssueSource([row('jira', 'healthy', old), row('linear', 'healthy')])?.key).toBe('jira')
    expect(worstIssueSource([row('jira', 'healthy'), row('linear', 'healthy')])?.key).toBe('jira')
  })

  test('the wiki is not an issue source', () => {
    const sources = [row('linear', 'healthy'), row('confluence', 'failed')]
    expect(worstIssueSource(sources)?.key).toBe('linear')
    expect(issueSources(sources)).toHaveLength(1)
    expect(worstIssueSource([row('confluence', 'stale')])?.key, 'an age is better than none').toBe('confluence')
    expect(worstIssueSource([])).toBeNull()
    expect(worstIssueSource(undefined)).toBeNull()
  })
})
