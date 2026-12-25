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
