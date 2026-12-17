<script lang="ts">
  /*
   * Personal Jira API token settings dialog (write).
   *  - Copy + Atlassian API-token issue link.
   *  - jira_email (default me.email) + api_token → server validates via /myself on save.
   *  - A self-hosted Jira (write.server) has no email: the token is the whole form.
   *  - When already set: display_name / token_hint / verified_at + delete.
   *  Modal pattern: Esc / backdrop click closes.
   */
  import { t } from '../../lib/i18n'
  import { me } from '../../stores/me.svelte'
  import { write } from '../../stores/write.svelte'
  import { absoluteTime } from '../detail/format'
  import { trapFocus } from '../../lib/focus-trap'
  import { ESC_TIER, isEscapeKey, onEscape } from '../../lib/dom-actions'
  import DialogShell from '../ui/DialogShell.svelte'

  const API_TOKEN_URL = 'https://id.atlassian.com/manage-profile/security/api-tokens'

  let jiraEmail = $state(write.jiraEmail || me.email || '')
  let apiToken = $state('')
  let tokenExpires = $state('')
  let error = $state<string | null>(null)
  let busy = $state(false)
  let deleteArmed = $state(false)
  let emailEl: HTMLInputElement | null = $state(null)
  let tokenEl: HTMLInputElement | null = $state(null)

  $effect(() => {
    ;(write.server ? tokenEl : emailEl)?.focus()
  })

  async function submit(e: Event) {
    e.preventDefault()
    if (busy) return
    error = null
    busy = true
    const res = await write.saveCredential(write.server ? '' : jiraEmail.trim(), apiToken.trim(), tokenExpires)
    busy = false
    if (res.ok) {
      apiToken = ''
      tokenExpires = ''
    } else {
      error = res.error ?? t('write.credSaveFailed')
    }
  }

  async function remove() {
    if (busy) return
    if (!deleteArmed) {
      deleteArmed = true
      return
    }
    busy = true
    await write.deleteCredential()
    busy = false
    apiToken = ''
    deleteArmed = false
  }

  function close() {
    deleteArmed = false
    write.closeSettings()
  }

  // A dialog-tier claim on the Esc stack: this dialog outranks the surface
  // under it, and acting spends the key so the detail panel below keeps its
  // own Esc (GDK-1565 — the old window listener ran after the panel's and
  // left the key unspent, closing both on one keystroke).
  function onEsc(e: KeyboardEvent) {
    if (isEscapeKey(e)) {
      e.preventDefault()
      close()
    }
  }
</script>

<DialogShell
  title={t('jiraSettings.heading')}
  ariaLabel={t('jiraSettings.title')}
  onclose={close}
  trap={trapFocus}
  panelClass="anim-enter max-h-[80vh] max-w-sm"
  asForm={true}
  onSubmit={submit}
  footerClass="mt-1 flex flex-none items-center justify-between gap-2 border-t border-border-subtle px-5 py-3"
>
  <div
    class="scroll-region flex min-h-0 flex-1 flex-col gap-3 px-5 pt-4"
    use:onEscape={{ handler: onEsc, priority: ESC_TIER.dialog, label: 'jira-key-settings' }}
  >
    <p class="text-body leading-relaxed text-text-muted">
      <!-- intro3 already ends in "Atlassian"; the line break below is the space
           before the link, so no literal belongs here. -->
      {t('jiraSettings.intro1')} <span class="text-text-secondary">{t('jiraSettings.intro2')}</span>{#if write.server}{t('jiraSettings.serverIntro')}{:else}{t('jiraSettings.intro3')}
      <a
        href={API_TOKEN_URL}
        target="_blank"
        rel="noopener noreferrer"
        class="text-accent-text hover:underline">{t('jiraSettings.intro4')}</a
      >{t('jiraSettings.intro5')}{/if}
    </p>

    {#if write.configured}
      <!-- Configured summary -->
      <div class="rounded-md border border-border-subtle bg-bg-elevated px-3 py-2.5 text-body">
        <div class="flex items-center justify-between gap-2">
          <span class="text-text-secondary">{write.displayName || write.jiraEmail}</span>
          <span class="rounded bg-status-done/15 px-1.5 py-0.5 text-micro font-medium text-status-done"
            >{t('jiraSettings.connected')}</span
          >
        </div>
        <div class="mt-1 flex flex-col gap-0.5 text-micro text-text-muted">
          {#if write.tokenHint}<span class="font-mono">{t('jiraSettings.tokenDots', { hint: write.tokenHint })}</span>{/if}
          {#if write.verifiedAt}<span>{t('jiraSettings.verified', { when: absoluteTime(write.verifiedAt) })}</span>{/if}
        </div>
      </div>
    {/if}
      {#if !write.server}
      <label class="flex flex-col gap-1">
        <span class="text-micro text-text-secondary">{t('jiraSettings.email')}</span>
        <input
          bind:this={emailEl}
          bind:value={jiraEmail}
          type="email"
          autocomplete="username"
          required
          class="h-control rounded-md border border-border-strong bg-bg-base px-2.5 text-body text-text-primary outline-none focus:border-accent"
          placeholder="you@example.com"
        />
      </label>
      {/if}
      <label class="flex flex-col gap-1">
        <span class="text-micro text-text-secondary">
          {write.server ? t('onboarding.serverToken') : t('jiraSettings.intro4')} {#if write.configured}<span class="text-text-muted">{t('jiraSettings.tokenReplace')}</span>{/if}
        </span>
        <input
          bind:this={tokenEl}
          bind:value={apiToken}
          type="password"
          autocomplete="off"
          required={!write.configured || write.server}
          class="h-control rounded-md border border-border-strong bg-bg-base px-2.5 font-mono text-body text-text-primary outline-none focus:border-accent"
          placeholder={write.server ? '' : 'ATATT3x…'}
        />
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-micro text-text-secondary">{write.server ? t('onboarding.serverTokenExpires') : t('jiraSettings.tokenExpires')}</span>
        <input
          bind:value={tokenExpires}
          type="date"
          class="h-control rounded-md border border-border-strong bg-bg-base px-2.5 text-body text-text-primary outline-none focus:border-accent"
        />
        <span class="text-micro text-text-muted">{write.server ? t('onboarding.serverTokenExpiresHint') : t('jiraSettings.tokenExpiresHint')}</span>
      </label>

      {#if error}
        <p class="text-body text-status-reopen">{error}</p>
      {/if}
  </div>

  {#snippet footer()}
    {#if write.configured}
      <button
        type="button"
        onclick={remove}
        disabled={busy}
        class="inline-flex h-control items-center rounded-md px-3 text-body text-status-reopen transition-colors hover:bg-status-reopen/10 disabled:opacity-50"
      >
        {deleteArmed ? t('jiraSettings.deleteConfirm') : t('common.delete')}
      </button>
    {:else}
      <span></span>
    {/if}
    <div class="flex items-center gap-2">
      <button
        type="button"
        onclick={close}
        class="inline-flex h-control items-center rounded-md px-3 text-body text-text-secondary transition-colors hover:bg-bg-hover"
      >
        {t('common.cancel')}
      </button>
      <button
        type="submit"
        disabled={busy}
        class="inline-flex h-control items-center rounded-md bg-accent px-3 text-body font-medium text-white transition-colors hover:bg-accent-hover disabled:opacity-50"
      >
        {busy ? t('common.verifying') : write.configured ? t('jiraSettings.replaceToken') : t('common.save')}
      </button>
    </div>
  {/snippet}
</DialogShell>
