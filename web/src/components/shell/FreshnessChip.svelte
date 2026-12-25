<script lang="ts">
  /*
   * Freshness chip — the server↔Jira leg, the one nothing else on screen shows.
   *  The 15s delta poll already keeps browser↔server current, so a list that
   *  looks live can still be a live view of a mirror that stopped an hour ago.
   *  Source: the worst of sync_health's issue sources (issues.mirrorHealth),
   *  whose synced_at is the last sync run that finished without an error, and
   *  whose status carries the server's own staleness rule (10 missed watch
   *  ticks). GDK-460: this chip is the only
   *  surface that speaks that sentence; the sidebar row is the history entry
   *  and does not repeat it.
   *  Click runs the same sync-now the palette does.
   */
  import { onMount } from 'svelte'
  import { issues } from '../../stores/issues.svelte'
  import { t, relativeTime, absTime } from '../../lib/i18n'
  import { config, isHostedDemo, isBuiltIn, originTrackerName } from '../../lib/config'
  import { mirrorLabel } from '../../lib/mirror-status'
  import { issueSources } from '../../lib/source-health'
  import { subscribeWallClock } from '../../lib/clock.svelte'

  /** Relabel cadence rides the app's one wall clock (GDK-1584) — its 10s
      tick is this chip's own cadence and the module's shortest consumer.
      relativeTime is minute-granular below the hour, so a 1s tick would
      re-render 59 times to print the same string. */
  let tick = $state(0)
  onMount(() => subscribeWallClock(() => (tick += 1)))

  const health = $derived(issues.mirrorHealth)
  const syncedAt = $derived(health?.synced_at ?? null)
  const token = $derived(issues.syncHealth?.token_expiry)

  type Level = 'fresh' | 'stale' | 'failed' | 'never' | 'expiring' | 'expired'
  const level = $derived.by<Level>(() => {
    const status = health?.status
    if (status === 'failed') return 'failed'
    if (token?.state === 'expired') return 'expired'
    if (status === 'missing' || !syncedAt) return 'never'
    if (token?.state === 'expiring') return 'expiring'
    if (status === 'stale') return 'stale'
    return 'fresh'
  })

  const label = $derived.by(() => {
    void tick // re-read the wall clock every tick
    if (!issues.mirrorBusy && token?.state === 'expired') return t('sync.tokenExpired')
    if (!issues.mirrorBusy && token?.state === 'expiring') {
      const n = token.days_left
      if (n === 0) return t('sync.tokenExpiringToday')
      if (n != null) return t('sync.tokenExpiring', { n })
    }
    // One wording for the mirror on this chip. A pass the background loop
    // started shows here too. The sidebar history row no longer repeats it
    // (GDK-460) — two click targets cannot share a sentence.
    return mirrorLabel()
  })

  /** GDK-1325: the tracker is named by its single owner, never assumed to be
      Jira. That owner names the workspace's main one; Linear beside it goes by
      the label its own row carries. */
  const tracker = $derived(health?.key === 'linear' ? health.label : originTrackerName())
  /** With two trackers the line is about one of them, so it says which. */
  const about = $derived(issueSources(issues.syncHealth?.sources).length > 1 ? `${tracker}\n` : '')

  const title = $derived.by(() => {
    void tick
    const failed = () => about + t('sync.failedTitle', { message: health?.message ?? '' })
    if (token?.message) {
      return level === 'failed' && health?.message ? `${token.message}\n${failed()}` : token.message
    }
    if (level === 'failed') return failed()
    if (level === 'never') return about + t('sync.neverTitle')
    const when = relativeTime(syncedAt, 'long')
    const line =
      level === 'stale'
        ? t('sync.staleTitle', { when })
        : isBuiltIn(config())
          ? t('sync.freshLocalTitle', { when })
          : t('sync.freshTitle', { when, tracker })
    const abs = absTime(syncedAt)
    return `${about}${line}${abs ? `\n${abs}` : ''}`
  })

  // Same semantic tones as the sidebar sync badge — no new colors. While a pull
  // runs the old state has stopped being the message, so it drops back to muted.
  // Expired reuses the failed (reopen) tone; expiring reuses stale.
  const tone = $derived(
    issues.mirrorBusy
      ? 'text-text-muted'
      : level === 'failed' || level === 'expired'
        ? 'text-status-reopen'
        : level === 'stale' || level === 'never' || level === 'expiring'
          ? 'text-status-stale'
          : 'text-text-muted',
  )
  const dot = $derived(
    level === 'failed' || level === 'expired'
      ? 'bg-status-reopen'
      : level === 'stale' || level === 'never' || level === 'expiring'
        ? 'bg-status-stale'
        : 'bg-status-done',
  )

  // Hidden where there is nothing to sync: the hosted demo is a static snapshot,
  // and a server that reports no source has no mirror age to show.
  const visible = $derived(!isHostedDemo() && health !== null)
</script>

{#if visible}
  <button
    type="button"
    class="inline-flex h-control-sm flex-none items-center gap-1.5 rounded-md px-1.5 text-micro {tone} transition-colors {issues.mirrorBusy
      ? 'cursor-progress'
      : 'hover:bg-bg-hover hover:text-text-primary'}"
    data-testid="freshness-chip"
    data-state={issues.mirrorBusy ? 'syncing' : level}
    disabled={issues.mirrorBusy}
    aria-label={t('sync.freshLabel')}
    {title}
    onclick={() => void issues.pullMirror()}
  >
    {#if issues.mirrorBusy}
      <svg
        class="h-3 w-3 flex-none animate-spin"
        viewBox="0 0 12 12"
        fill="none"
        aria-hidden="true"
      >
        <circle cx="6" cy="6" r="4.5" stroke="currentColor" stroke-width="1.5" opacity="0.3" />
        <path
          d="M10.5 6A4.5 4.5 0 0 0 6 1.5"
          stroke="currentColor"
          stroke-width="1.5"
          stroke-linecap="round"
        />
      </svg>
    {:else}
      <span class="h-1.5 w-1.5 flex-none rounded-full {dot}" aria-hidden="true"></span>
    {/if}
    {label}
  </button>
{/if}
