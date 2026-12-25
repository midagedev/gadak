import type { DeltaResponse, IssueLite } from './types'

/**
 * `rows` with a delta's changes: known issues in their place, new ones first,
 * as the serve orders them. The same array when nothing changed, so that a quiet
 * minute draws nothing again.
 */
export function mergeDelta(
  rows: IssueLite[],
  delta: Pick<DeltaResponse, 'upserted' | 'deleted_keys'>,
): IssueLite[] {
  if (delta.upserted.length === 0 && delta.deleted_keys.length === 0) return rows
  const gone = new Set(delta.deleted_keys)
  const fresh = new Map(delta.upserted.map((row) => [row.issue_key, row]))
  const known: IssueLite[] = []
  for (const row of rows) {
    if (!gone.has(row.issue_key)) known.push(fresh.get(row.issue_key) ?? row)
    fresh.delete(row.issue_key)
  }
  return [...[...fresh.values()].filter((row) => !gone.has(row.issue_key)), ...known]
}

/** How many issues these are: one key can be in two trackers. */
export function countKeys(rows: IssueLite[]): number {
  return new Set(rows.map((row) => row.issue_key)).size
}
