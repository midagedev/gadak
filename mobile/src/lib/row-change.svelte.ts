import { untrack } from 'svelte'

/**
 * Calls `changed` whenever a sync or a write puts a different row in the
 * list, not on the first one: a detail that is open follows its row
 * (GDK-2201). By content, because a sync replaces every row object. Call it
 * from a component's setup.
 */
export function onRowChange(row: () => unknown, changed: () => void): void {
  const now = $derived(JSON.stringify(row() ?? null))
  let seen: string | undefined
  $effect(() => {
    const next = now
    if (seen !== undefined && seen !== next) untrack(changed)
    seen = next
  })
}
