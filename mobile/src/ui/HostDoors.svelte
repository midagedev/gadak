<script lang="ts">
  import { t } from '../lib/i18n'
  import { getActiveHostId, listHosts } from '../lib/hosts'
  import { switchHost } from '../lib/store.svelte'

  /*
   * The hosts this phone is still paired with, on the gate (GDK-2210). One
   * host refusing its token, or being removed, used to hide every other one
   * behind a form that only takes a new offer. The one that just refused is
   * left out: it needs that form.
   */
  const refused = getActiveHostId()
  const hosts = listHosts().filter((h) => h.id !== refused)

  let failedId = $state<string | null>(null)

  async function open(id: string): Promise<void> {
    failedId = null
    if (!(await switchHost(id))) failedId = id
  }

  const address = (endpoint: string) => endpoint.replace(/^https?:\/\//, '')
</script>

{#if hosts.length > 0}
  <section data-testid="gate-hosts">
    <h2>{t('app.hosts.title')}</h2>
    {#each hosts as h (h.id)}
      <button onclick={() => void open(h.id)}>
        <span class="label">{h.label || address(h.endpoint)}</span>
        <span class="where">{address(h.endpoint)}</span>
      </button>
      {#if failedId === h.id}
        <p role="alert">{t('app.hosts.repairHint')}</p>
      {/if}
    {/each}
  </section>
{/if}

<style>
  section {
    margin-bottom: 24px;
  }
  /* The gate's own label register, and Settings' host row: a ledger row
     under a hairline, not a card (GDK-879). */
  h2 {
    margin: 0;
    font-size: var(--text-micro);
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--color-text-muted);
  }
  button {
    display: flex;
    width: 100%;
    flex-direction: column;
    justify-content: center;
    gap: 2px;
    min-height: var(--spacing-control);
    padding: 8px 0;
    border-bottom: 1px solid var(--color-border-subtle);
    text-align: left;
  }
  .label,
  .where {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .label {
    font-weight: 600;
  }
  .where {
    font-family: var(--font-mono);
    font-size: var(--text-micro);
    color: var(--color-text-muted);
  }
  p {
    margin: 4px 0 0;
    font-size: var(--text-micro);
    color: var(--color-status-reopen);
  }
</style>
