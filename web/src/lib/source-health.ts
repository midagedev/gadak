import type { SyncSourceHealth, SyncSourceStatus } from './types'

/** Where issues come from; the wiki reports its health beside them. */
const ISSUE_SOURCES: readonly string[] = ['jira', 'linear']

const SEVERITY: Partial<Record<SyncSourceStatus, number>> = { stale: 1, missing: 2, failed: 3 }
const severity = (s: SyncSourceHealth) => SEVERITY[s.status] ?? 0

export function issueSources(sources: SyncSourceHealth[] | undefined): SyncSourceHealth[] {
  return (sources ?? []).filter((s) => ISSUE_SOURCES.includes(s.key))
}

/**
 * The source the issue list is only as good as: the one in the worst state, and
 * of two in the same state the one further behind. A server that names no issue
 * source still has an age to show, its first.
 */
export function worstIssueSource(sources: SyncSourceHealth[] | undefined): SyncSourceHealth | null {
  return (
    issueSources(sources).reduce<SyncSourceHealth | null>((worst, s) => {
      if (!worst) return s
      const by = severity(s) - severity(worst)
      return by > 0 || (by === 0 && (s.synced_at ?? '') < (worst.synced_at ?? '')) ? s : worst
    }, null) ??
    sources?.[0] ??
    null
  )
}
