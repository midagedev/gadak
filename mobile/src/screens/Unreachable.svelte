<script lang="ts">
  import Screen from '../ui/Screen.svelte'
  import { t } from '../lib/i18n'
  import { boot } from '../lib/store.svelte'

  // The serve did not answer the page's first question. There is nothing to
  // fill in: the page is that serve's own (GDK-1966).
  let asking = $state(false)

  async function retry(): Promise<void> {
    asking = true
    await boot()
    asking = false
  }
</script>

<Screen>
  <div class="safe-top safe-bottom frame">
    <h1 class="type-subject">gadak</h1>
    <p role="alert">{t('settings.hostedUnreachable')}</p>
    <button disabled={asking} onclick={() => void retry()}>{t('common.retry')}</button>
  </div>
</Screen>

<style>
  .frame {
    min-height: 100%;
    display: flex;
    flex-direction: column;
    justify-content: center;
    padding: 24px;
  }
  h1 {
    margin: 0;
    font-size: 40px;
    line-height: 1.1;
  }
  p {
    margin: 12px 0 0;
    color: var(--color-text-muted);
  }
  button {
    margin-top: 20px;
    min-height: var(--spacing-control);
    border-radius: 6px;
    background: var(--color-accent);
    color: var(--color-bg-base);
    font-weight: 600;
  }
  button:disabled {
    opacity: 0.45;
  }
</style>
