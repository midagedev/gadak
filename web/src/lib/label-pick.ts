import { recentOf } from './recency'

/** Jira refuses a space in a label. */
export function normalizeLabel(raw: string): string {
  return raw.trim().replace(/\s+/g, '-')
}

/**
 * What Enter adds in a label field (GDK-2228): what was typed, or the label in
 * use that spells it, whatever the case. A label that only contains the text
 * is a suggestion, and the reader takes one by going to it. Null when nothing
 * was typed.
 */
export function labelOnEnter(typed: string, inUse: Iterable<string>): string | null {
  const label = normalizeLabel(typed)
  if (!label) return null
  const known = [...inUse]
  if (known.includes(label)) return label
  return known.find((l) => l.toLowerCase() === label.toLowerCase()) ?? label
}

/** How often each label is used on the issues `counts` accepts. */
export function labelFrequency<T extends { labels?: readonly string[] | null }>(
  rows: readonly T[],
  counts: (row: T) => boolean,
): Map<string, number> {
  const freq = new Map<string, number>()
  for (const row of rows) {
    if (!counts(row)) continue
    for (const l of row.labels ?? []) freq.set(l, (freq.get(l) ?? 0) + 1)
  }
  return freq
}

/** Up to eight labels that contain `query` and are not taken: the recent ones
 *  first, then the most used. The one ranking of every label field. */
export function suggestLabels(
  query: string,
  freq: ReadonlyMap<string, number>,
  taken: (label: string) => boolean,
): string[] {
  const q = query.toLowerCase()
  const recent = recentOf('label')
  const rank = (l: string) => (recent.includes(l) ? recent.indexOf(l) : Infinity)
  return [...new Set([...recent, ...freq.keys()])]
    .filter((l) => !taken(l) && l.toLowerCase().includes(q))
    .sort((a, b) =>
      rank(a) === rank(b) ? (freq.get(b) ?? 0) - (freq.get(a) ?? 0) : rank(a) - rank(b),
    )
    .slice(0, 8)
}
