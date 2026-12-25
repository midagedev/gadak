/*
 * How many rows of a long list are drawn (GDK-2263). All of them at once held
 * the phone for seconds: 18,000 pages, or 2,000 open issues. The mark that asks
 * for more is `nearEnd` (web/src/lib/draw-more.ts).
 */
const FIRST = 40
const STEP = 80

export interface DrawnSection<T> {
  key: string
  label: string
  /** What the header counts: the whole section, drawn or not. */
  total: number
  issues: T[]
}

/**
 * `owner` names what the list shows (a scope, a query). Another owner starts
 * from the first rows again; the same one keeps its rows, so a scroll position
 * put back after the palette closes finds them.
 */
export function growingRows(owner: () => string) {
  let grown = $state({ owner: '', rows: FIRST })
  const shown = $derived(grown.owner === owner() ? grown.rows : FIRST)
  return {
    get shown(): number {
      return shown
    },
    more(): void {
      grown = { owner: owner(), rows: shown + STEP }
    },
    /** The sections as far as they are drawn. */
    cut<T>(sections: readonly { key: string; label: string; issues: T[] }[]): DrawnSection<T>[] {
      const out: DrawnSection<T>[] = []
      let left = shown
      for (const { key, label, issues } of sections) {
        if (left <= 0) break
        out.push({ key, label, total: issues.length, issues: issues.slice(0, left) })
        left -= issues.length
      }
      return out
    },
  }
}
