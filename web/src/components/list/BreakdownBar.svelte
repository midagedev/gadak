<script lang="ts">
  /* Section the list by a chosen field and summarize top distribution in one line. */
  import { fieldLabel, formatNumber, t } from '../../lib/i18n'
  import { filters } from '../../stores/filters.svelte'
  import { categoryMetaOf } from '../../lib/format'
  import { ESC_TIER, isEscapeKey, onEscape, onOutsideClick } from '../../lib/dom-actions'
  import { groupByEnabled, type GroupBy } from '../../lib/view-config'
  import { orderBreakdownGroups } from '../../lib/issue-group'
  import Icon, { type IconName } from '../ui/Icon.svelte'
  import { labelWidthEm } from './breakdown-menu-width'

  // An axis that is a field wears the field's name — fieldLabel(), the same
  // owner the filter properties and the columns read. A field that said
  // "Category" in the filter and "Progress" here read as missing to a user
  // looking for it (GDK-1399); one owner cannot drift. Only axes with no
  // field twin (product, epic, none) carry a label of their own.
  const GROUP_LABEL: Record<GroupBy, () => string> = {
    status_category: () => fieldLabel('status_category'),
    status: () => fieldLabel('status'),
    product: () => t('group.byProduct'),
    team_group: () => fieldLabel('team_group'),
    assignee: () => fieldLabel('assignee'),
    actor: () => fieldLabel('actor'),
    priority: () => fieldLabel('priority'),
    severity: () => fieldLabel('severity'),
    issue_type: () => fieldLabel('issue_type'),
    development_test_result: () => fieldLabel('development_test_result'),
    qa_impact: () => fieldLabel('qa_impact'),
    source_project: () => fieldLabel('source_project'),
    epic: () => t('group.byEpic'),
    none: () => t('group.sectionNone'),
  }
  // Menu order is editorial, not the declaration order of GROUP_BY_VALUES:
  // 'status' sits right after the three-bucket axis (GDK-1390) and 'none' is
  // last. GDK-832: the order is the only hand list left, and the exhaustiveness
  // check below makes a missing axis a compile error, not a silent omission.
  const MENU_ORDER = [
    'status_category',
    'status',
    'product',
    'team_group',
    'assignee',
    'actor',
    'priority',
    'severity',
    'issue_type',
    'development_test_result',
    'qa_impact',
    'source_project',
    'epic',
    'none',
  ] as const satisfies readonly GroupBy[]
  // Compile error naming the axis when GROUP_BY_VALUES grows and MENU_ORDER
  // does not. `never` = every axis is placed.
  type MissingFromMenu = Exclude<GroupBy, (typeof MENU_ORDER)[number]>
  const _menuOrderCoversEveryAxis: [MissingFromMenu] extends [never] ? true : MissingFromMenu =
    true
  void _menuOrderCoversEveryAxis

  const ALL_OPTIONS: { key: GroupBy; label: string }[] = $derived(
    MENU_ORDER.map((key) => ({
      key,
      label: GROUP_LABEL[key](),
    })),
  )
  // Disabled-feature axes (team/product/QA impact) are omitted from the options.
  const OPTIONS = $derived(ALL_OPTIONS.filter((o) => groupByEnabled(o.key)))

  let open = $state(false)

  const currentLabel = $derived(
    OPTIONS.find((option) => option.key === filters.display.group_by)?.label ??
      fieldLabel('status_category'),
  )
  const rankedGroups = $derived.by(() =>
    filters.display.group_by === 'none'
      ? []
      : filters.display.group_by === 'development_test_result' ||
          filters.display.group_by === 'qa_impact'
        ? filters.groups
        : orderBreakdownGroups(
            filters.groups,
            filters.display.group_by,
            filters.display.layout === 'board' ? 'board' : 'list',
          ),
  )
  // GDK-1348: how many chips the strip shows is a width budget, not a fixed
  // six. Six chips squeezed into a 350px strip (docked detail, 1024 viewport)
  // left every label a one-letter sliver — the dot and count survived, the
  // name did not, and a legend without names is not a summary. ~130px is a
  // chip with a readable label; what does not fit folds into "+N more".
  // GDK-1938: labels have a floor now (see the chip below), so the budget
  // must also reserve the fold marker's own width — a floored chip can no
  // longer shrink to make room for "+N more", and without the reserve the
  // pair could push the strip into scrolling, which is the GDK-1057 cut.
  // 72px covers the widest locale's marker ("ほか 12件") plus its gap.
  const CHIP_BUDGET_PX = 130
  const MORE_RESERVE_PX = 72
  let stripWidth = $state(0)
  const maxChips = $derived(
    stripWidth > 0
      ? Math.max(1, Math.min(6, Math.floor((stripWidth - MORE_RESERVE_PX) / CHIP_BUDGET_PX)))
      : 6,
  )
  const shownGroups = $derived(rankedGroups.slice(0, maxChips))
  const hiddenGroupCount = $derived(Math.max(0, rankedGroups.length - shownGroups.length))

  // Menu-tier claim on the Esc stack (GDK-1565): the open chip menu
  // outranks the surface under it, and acting spends the key so one Esc
  // cannot also clear the selection below. The delegated onkeydown sees the
  // key first while it walks the focused trigger, and preventDefault (what
  // the shell keymap honors) plus stopPropagation say "spent here" to
  // everything above.
  function onEsc(e: KeyboardEvent) {
    if (!isEscapeKey(e) || !open) return
    e.preventDefault()
    e.stopPropagation()
    open = false
  }

  function select(key: GroupBy) {
    filters.setGroupBy(key)
    open = false
  }

  function groupColor(key: string, index: number): string {
    if (filters.display.group_by === 'status_category' && (key === 'new' || key === 'inprogress' || key === 'done')) {
      return categoryMetaOf(key).color
    }
    if (filters.display.group_by === 'development_test_result') {
      if (key.toLowerCase() === 'fail') return 'var(--color-status-reopen)'
      if (key === 'none') return 'var(--color-status-stale)'
      if (key.toLowerCase() === 'pass') return 'var(--color-status-done)'
    }
    if (filters.display.group_by === 'qa_impact') {
      if (key === 'blocking') return 'var(--color-status-reopen)'
      if (key === 'retest') return 'var(--color-status-stale)'
      if (key === 'verified') return 'var(--color-status-done)'
      if (key === 'linked') return 'var(--color-accent)'
    }
    if (index === 0) return 'var(--color-accent)'
    if (index === 1) return 'var(--color-status-inprogress)'
    return 'var(--color-text-muted)'
  }

  /* 6px swatches cannot carry a hatch or border. Pass/fail (and the same
     done/reopen pair on QA impact) get a legend glyph instead. */
  function groupGlyph(key: string): IconName | null {
    if (filters.display.group_by === 'development_test_result') {
      const k = key.toLowerCase()
      if (k === 'fail') return 'warning'
      if (k === 'pass') return 'check-circle'
    }
    if (filters.display.group_by === 'qa_impact') {
      if (key === 'blocking') return 'warning'
      if (key === 'verified') return 'check-circle'
    }
    return null
  }
</script>

<div
  class="flex min-h-9 flex-none items-center gap-3 border-b border-border-subtle bg-bg-panel/55 px-3 py-1"
>
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="relative flex-none"
    onkeydown={onEsc}
    use:onEscape={{ handler: onEsc, priority: ESC_TIER.menu, label: 'breakdown-bar' }}
    use:onOutsideClick={{ handler: () => (open = false), enabled: open }}
  >
    <button
      type="button"
      class="inline-flex h-control-sm items-center gap-1.5 rounded-md px-2 text-micro font-medium text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary"
      onclick={() => (open = !open)}
      aria-expanded={open}
    >
      <span class="text-text-muted">{t('group.breakdown')}</span>
      <span class="text-text-primary">{currentLabel}</span>
      <Icon
        name="chevron-right"
        size={13}
        class="text-text-muted transition-transform duration-150 {open ? '-rotate-90' : 'rotate-90'}"
      />
    </button>

    {#if open}
      <div
        class="anim-enter absolute left-0 top-full z-30 mt-1 grid w-80 grid-cols-2 gap-1 rounded-lg border border-border-strong bg-bg-elevated p-1.5 shadow-overlay"
      >
        {#each OPTIONS as option (option.key)}
          <button
            type="button"
            class="flex min-h-control-sm items-center whitespace-nowrap truncate rounded px-2.5 py-1 text-left text-body transition-colors {filters.display
              .group_by === option.key
              ? 'bg-accent text-white'
              : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
            title={option.label}
            onclick={() => select(option.key)}
          >
            {option.label}
          </button>
        {/each}
      </div>
    {/if}
  </div>

  {#if shownGroups.length > 0}
    <div class="h-4 w-px flex-none bg-border-strong/70"></div>
    <!-- GDK-1057: no w-max. At their natural width the chips used to keep
         scrolling past the container edge, so a narrowed list column (docked
         panel) cut a chip mid-word with no affordance. Now the chips shrink
         and their labels ellipsize — the full name stays in the accessible
         name and the title — while dot and count are flex-none, so a
         squeezed chip keeps the parts that made it a summary. -->
    <div class="min-w-0 flex-1 overflow-x-auto" data-testid="breakdown-strip" bind:clientWidth={stripWidth}>
      <div class="flex min-w-0 items-center gap-3 whitespace-nowrap text-micro">
        {#each shownGroups as group, i (group.key || `empty-${i}`)}
          {@const glyph = groupGlyph(group.key)}
          <!-- A chip names a section of the list below, so it is the way to
               that section (the list owns where it sits — see filters.revealGroup). -->
          <button
            type="button"
            class="inline-flex min-w-0 items-center gap-1.5 text-text-secondary transition-colors hover:text-text-primary"
            title={group.label || t('common.all')}
            onclick={() => filters.revealGroup(group.key)}
          >
            <span
              class="h-1.5 w-1.5 flex-none rounded-full"
              style:background={groupColor(group.key, i)}
            ></span>
            {#if glyph}
              <Icon name={glyph} size={12} />
            {/if}
            <!-- GDK-1938: flexbox shares shrink out in proportion to each
                 item's base size, so every chip loses a similar fraction of
                 itself — and a short chip's fraction comes almost entirely
                 out of its label, the dot and count being flex-none.
                 Measured at 1280 (epic axis): "No epic" fell 40→24px ("No…")
                 while its 138-165px neighbours kept 104-121px. The shortest
                 name is the one most worth keeping whole, so a name up to
                 7em never shrinks (ja エピックなし = 6em is the widest
                 none-word) and a longer one ellipsizes no further than 7em
                 (GDK-1057). GDK-2056: the 7em is not a width for short names.
                 As one it padded "New" until the gap inside a chip matched
                 the gap between chips. -->
            <span
              class={[
                'truncate',
                labelWidthEm(group.label) <= 7 ? 'flex-none' : 'min-w-[7em] max-w-36',
              ]}>{group.label || t('common.all')}</span
            >
            <span class="flex-none font-mono text-micro text-text-muted">{formatNumber(group.counts.total)}</span>
          </button>
        {/each}
        {#if hiddenGroupCount > 0}
          <span class="flex-none text-micro text-text-muted">{t('list.moreCount', { n: hiddenGroupCount })}</span>
        {/if}
      </div>
    </div>
  {/if}
</div>
