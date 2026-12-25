<script lang="ts">
  /*
   * One column (GDK-1175) — a group of `filters.groups`, stood on its end.
   *
   * The header is the list's own `GroupHeader`, unchanged: the board is a
   * second reading of one view, not a second app, and a header drawn twice is
   * a header that drifts. It already carries the label, the total and the
   * category tallies, which is every aggregate a column wants.
   *
   * A column draws its first cards and adds more as its end comes near
   * (GDK-2261). It used to draw them all, on the reasoning that a board too big
   * for that needs a filter; but the board nobody has filtered yet is the big
   * one, and 17,000 cards froze the window for two seconds. Cards are only ever
   * added: their heights differ, so taking some away above would move the rest.
   */
  import { tick, untrack } from 'svelte'
  import { t } from '../../lib/i18n'
  import { boardDrag } from '../../lib/board-drag.svelte'
  import { externalMoves } from '../../lib/board-moves.svelte'
  import type { IssueGroup } from '../../stores/filters.svelte'
  import { triage } from '../../stores/triage.svelte'
  import type { TerminalSessionState } from '../../lib/terminal/strip'
  import GroupHeader from '../list/GroupHeader.svelte'
  import BoardCard from './BoardCard.svelte'

  let {
    group,
    showCategoryCounts = true,
    shellOf,
  }: {
    group: IssueGroup
    showCategoryCounts?: boolean
    /** The shell state for one issue, decided by the board (one poll, one pass). */
    shellOf: (key: string) => TerminalSessionState | null
  } = $props()

  /** Fills a tall window; a board grouped by person has a hundred columns. */
  const FIRST = 24
  const STEP = 48
  /** How far down a card moved from outside is still drawn for its ring. */
  const REVEAL_MAX = 480

  let scroller = $state<HTMLElement | null>(null)
  let shown = $state(FIRST)

  // The ring and the scroll to it (BoardView) need the card to be there.
  $effect.pre(() => {
    const items = group.items
    untrack(() => {
      const moved = externalMoves.fresh()
      if (moved.size === 0) return
      const at = items.findLastIndex((it, i) => i < REVEAL_MAX && moved.has(it.issue_key))
      if (at >= shown) shown = at + 1
    })
  })

  // Follow the keyboard cursor, as the list does. Only the move is tracked: data
  // that arrives must not scroll the column.
  $effect(() => {
    const key = triage.movedTo
    if (!key) return
    untrack(() => {
      const at = group.items.findIndex((it) => it.issue_key === key)
      if (at === -1) return
      if (at >= shown) shown = at + 1
      void tick().then(() => {
        scroller
          ?.querySelector(`[data-board-key="${CSS.escape(key)}"]`)
          ?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
      })
    })
  })

  /** At the end of the drawn cards. Made anew after every step, so that one that
   *  is still in view asks again. */
  function more(el: HTMLElement) {
    const seen = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) shown += STEP
      },
      { root: scroller, rootMargin: '1200px 0px' },
    )
    seen.observe(el)
    return { destroy: () => seen.disconnect() }
  }
</script>

<section
  data-testid="board-column"
  data-board-column={group.key}
  data-drop={boardDrag.dropStateFor(group.key) ?? undefined}
  class="flex h-full min-w-[288px] max-w-[400px] flex-[1_0_288px] flex-col border-r border-border-subtle/70 last:border-r-0"
>
  <div class="flex-none"><GroupHeader {group} {showCategoryCounts} /></div>
  <div bind:this={scroller} class="scroll-region flex min-h-0 flex-1 flex-col gap-1.5 px-2 pt-1">
    {#each group.items.slice(0, shown) as issue (issue.issue_key)}
      <BoardCard {issue} shell={shellOf(issue.issue_key)} />
    {:else}
      <!-- An empty column is still a place a card can land, so it says so
           rather than collapsing into a gap between two other columns. -->
      <p class="px-1 pt-2 text-micro text-text-muted">{t('board.columnEmpty')}</p>
    {/each}
    {#if shown < group.items.length}
      {#key shown}<div use:more aria-hidden="true" class="h-px flex-none"></div>{/key}
    {/if}
  </div>
</section>
