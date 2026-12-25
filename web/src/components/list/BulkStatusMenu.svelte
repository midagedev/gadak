<script lang="ts">
  /*
   * The bulk bar's status menu (GDK-2214): what the origin lets the selected
   * issues move to, asked when it opens and forgotten when it closes, since
   * statuses move in between. The parent mounts it anew when the selection
   * comes to stand elsewhere.
   */
  import { onMount } from 'svelte'
  import { t, formatNumber } from '../../lib/i18n'
  import type { IssueLite, Transition } from '../../lib/types'
  import { ApiError, getTransitions } from '../../lib/api'
  import { bulkStatuses, questionsOf, readOffers, type BulkStatus, type Offers } from '../../lib/bulk-status'
  import { effectiveCategory } from '../../lib/view-config'
  import { keepInWindow } from '../../lib/menu-fit'
  import { LateAnswer } from '../../lib/menu-loading'
  import { createSkeletonGrace } from '../../lib/skeleton-grace.svelte'
  import { write } from '../../stores/write.svelte'
  import LoadingState from '../ui/LoadingState.svelte'

  let {
    selected,
    ensureWritable,
    onpick,
    onclose,
  }: {
    selected: IssueLite[]
    ensureWritable: () => Promise<boolean>
    onpick: (target: BulkStatus, offers: Offers) => void
    onclose: () => void
  } = $props()

  let offers = $state.raw<Offers>(new Map())
  let phase = $state<'loading' | 'error' | 'ready'>('loading')
  let closed = false
  const grace = createSkeletonGrace(() => phase === 'loading')
  /** One per question, so that a slow answer is there for the Retry. */
  const late = new Map<string, LateAnswer<Transition[]>>()

  const options = $derived(bulkStatuses(selected, offers))
  const unread = $derived(selected.filter((it) => [...questionsOf([it]).keys()].some((id) => !offers.has(id))).length)

  async function load(): Promise<void> {
    phase = 'loading'
    if (!(await ensureWritable())) return void (closed || onclose())
    const missing = new Map([...questionsOf(selected)].filter(([id]) => !offers.has(id)))
    const read = await readOffers(missing, (id, key) => {
      const answer = late.get(id) ?? new LateAnswer<Transition[]>()
      late.set(id, answer)
      return answer.ask(id, async () => (await getTransitions(key)).transitions)
    })
    if (closed) return
    const refused = read.errors.find((e) => e instanceof ApiError && e.code?.startsWith('credential_'))
    if (refused) {
      onclose()
      const rejected = (refused as ApiError).code === 'credential_rejected'
      write.toast(t(rejected ? 'write.tokenRejected' : 'write.needToken'), rejected ? 'error' : 'info')
      write.openSettings()
      return
    }
    offers = new Map([...offers, ...read.offers])
    phase = read.errors.length ? 'error' : 'ready'
  }

  onMount(() => {
    void load()
    return () => {
      closed = true
    }
  })

  function catDot(key: string): string {
    const c = effectiveCategory(key)
    return c === 'done' ? 'bg-status-done' : c === 'new' ? 'bg-status-new' : 'bg-status-inprogress'
  }

  /** Why some of the selection will stay where it is, in the row itself. */
  function staysBehind(s: BulkStatus): string {
    return [
      s.cannot && t('bulk.cannotMove', { n: s.cannot }),
      s.needsFields && t('bulk.needsFields', { n: s.needsFields }),
      s.already && t('bulk.alreadyThere', { n: s.already }),
    ]
      .filter(Boolean)
      .join(' · ')
  }
</script>

<div
  use:keepInWindow
  class="anim-enter absolute left-0 top-full z-30 mt-1 max-h-72 w-64 overflow-y-auto rounded-lg border border-border-strong bg-bg-elevated py-1 shadow-overlay"
  role="listbox"
  aria-label={t('bulk.changeStatus')}
  data-testid="bulk-status-menu"
>
  {#each options as opt (opt.id)}
    {@const rest = staysBehind(opt)}
    <!-- aria-selected = the whole selection already at this status, the
         "current value" of a multi-target listbox. -->
    <button
      type="button"
      role="option"
      aria-selected={opt.already === selected.length}
      disabled={opt.can === 0}
      data-status-id={opt.id}
      title={opt.name}
      onclick={() => onpick(opt, offers)}
      class="flex w-full items-baseline gap-2 px-3 py-1.5 text-left text-body text-text-secondary transition-colors enabled:hover:bg-bg-hover enabled:hover:text-text-primary"
    >
      <span class="h-1.5 w-1.5 flex-none self-center rounded-full {catDot(opt.category)}"></span>
      <span class="min-w-0 flex-1">
        <span class="block truncate {opt.can === 0 ? 'text-text-muted' : ''}">
          {opt.name}
          {#if opt.projects.length}
            <span class="text-micro text-text-muted">{opt.projects.join(', ')}</span>
          {/if}
        </span>
        {#if rest}<span class="block text-micro text-text-muted">{rest}</span>{/if}
      </span>
      <span class="flex-none text-micro text-text-muted tabular-nums">{formatNumber(opt.can)}</span>
    </button>
  {/each}
  {#if phase === 'loading'}
    <div data-skeleton={grace.attr}>
      {#if grace.visible}<LoadingState compact />{/if}
    </div>
  {:else if phase === 'error'}
    <div class="flex flex-col gap-1 px-3 py-2">
      <p class="text-micro text-status-reopen" data-testid="menu-load-error">
        {offers.size === 0
          ? t('write.transitionsFailed')
          : t('bulk.statusUnread', { n: unread })}
      </p>
      <button
        type="button"
        data-testid="menu-load-retry"
        onclick={() => void load()}
        class="self-start text-micro font-medium text-accent-text hover:underline"
      >
        {t('common.retry')}
      </button>
    </div>
  {:else if options.length === 0}
    <div class="px-3 py-2 text-micro text-text-muted">{t('write.noTransitions')}</div>
  {/if}
</div>
