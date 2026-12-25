/*
 * The keyboard cursor's life on a screen of issues, for the list and the board
 * alike (GDK-2262). The board had none of this, and j, k, x and Enter did
 * nothing there.
 */
import { onMount, untrack } from 'svelte'
import { filters } from '../stores/filters.svelte'
import { triage } from '../stores/triage.svelte'
import { startupViewTick } from './startup-view'
import { visibleKeys } from './visible-order'

/**
 * Call during a component's init: while it is mounted, the triage keys act on
 * the issues it shows.
 *
 * `onViewChange` runs when the view (filter, group, sort) is another one, never
 * for data that arrived.
 */
export function ownIssueCursor(onViewChange?: () => void): void {
  /** Last viewKey handled. A re-run for another reason must not reset. */
  let lastHandledViewKey = ''

  // The boot-time first commit is not a user view change: wait until App has
  // applied the startup view, then mark keys ready (replay held j/k/x) instead
  // of wiping a cursor that never belonged to this view.
  $effect(() => {
    const vk = filters.viewKey
    const applied = triage.startupViewApplied
    untrack(() => {
      onViewChange?.()
      // Read untracked: markKeysReady flips it, and a re-run would reset the
      // cursor the replayed keys just set.
      const tick = startupViewTick(applied, triage.keysReady, vk, lastHandledViewKey)
      if (tick === 'wait' || tick === 'same-view') return
      lastHandledViewKey = vk
      if (tick === 'mark-ready') triage.markKeysReady()
      else triage.resetCursor()
    })
  })

  // After the reset above: a new view has no cursor to keep.
  $effect(() => {
    const order = visibleKeys()
    untrack(() => triage.keepCursor(order))
  })

  // Feed, onboarding and empty states render instead of these screens, and the
  // keys do nothing there.
  onMount(() => triage.takeKeys())
}
