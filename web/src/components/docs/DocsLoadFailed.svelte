<script lang="ts">
  /*
   * Failure is not emptiness (GDK-1054): the page index answered with an
   * error, so this stands where the empty copy would speak about a mirror
   * that may hold documents. Same shape as DetailPanel's network branch.
   */
  import { t } from '../../lib/i18n'
  import { pages } from '../../stores/pages.svelte'
</script>

<div class="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 px-6 text-center">
  <p class="text-body text-text-secondary" data-testid="docs-load-error">
    {t('docs.loadFailed')}
  </p>
  <button
    type="button"
    onclick={() => void pages.reload()}
    class="rounded-md border border-border-strong px-3 py-1.5 text-body font-medium text-text-secondary transition-colors hover:bg-bg-hover"
  >
    {t('common.retry')}
  </button>
</div>
