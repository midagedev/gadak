<script lang="ts">
  /*
   * The panel body below this is what an earlier load brought (GDK-2220). It
   * stays, because an open edit stands on it.
   */
  import { t } from '../../lib/i18n'

  let {
    kind,
    notFound,
    busy,
    onretry,
    testid,
  }: {
    kind: 'notfound' | 'network'
    /** The sentence for a source that is gone. */
    notFound: string
    busy: boolean
    onretry: () => void
    testid: string
  } = $props()
</script>

<div
  class="flex flex-none flex-wrap items-center gap-x-3 gap-y-1 border-b border-border-subtle bg-status-stale/10 px-5 py-2 text-micro text-status-stale"
  role="status"
  data-testid={testid}
>
  <span>{kind === 'notfound' ? notFound : t('detail.refreshFailed')}</span>
  {#if kind === 'network'}
    <button
      type="button"
      disabled={busy}
      onclick={onretry}
      class="font-medium text-accent-text hover:underline disabled:opacity-50"
    >
      {t('common.retry')}
    </button>
  {/if}
</div>
