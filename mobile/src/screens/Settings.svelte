<script lang="ts">
  import Screen from '../ui/Screen.svelte'
  import { t } from '../lib/i18n'
  import { app, closeSettings, setActorName, setTerminalFontSize, sync } from '../lib/store.svelte'
  import { TERMINAL_FONT_SIZES } from '../lib/termprefs'
  import { relTime, hasIdentity } from '../lib/domain'
  import { request } from '../lib/api'
  import { showToast } from '../lib/toast.svelte'
  import type { ViewerDoc } from '../lib/types'

  // Rarely visited, always honest: which serve this is, how fresh its copy is,
  // who it thinks I am.
  //
  // Home-screen install hint (GDK-1970): a standalone web app has no
  // browser chrome and none of the edge-swipe history navigation that can
  // walk a hosted page off the tailnet. Read once — display-mode changes
  // with how the page was launched, not while it runs.
  const standalone =
    typeof matchMedia !== 'undefined' && matchMedia('(display-mode: standalone)').matches

  // Dev-only viewport telemetry: the phone has no console, and vertical
  // geometry bugs (§4.2) need numbers, not guesses.
  const DEV = import.meta.env.DEV
  let viewportProbe = $state('')
  $effect(() => {
    if (!DEV) return
    const update = () => {
      const vv = window.visualViewport
      viewportProbe =
        `inner ${window.innerWidth}x${window.innerHeight}` +
        (vv ? ` · vv ${Math.round(vv.width)}x${Math.round(vv.height)} @${Math.round(vv.offsetTop)}` : '') +
        ` · screen ${screen.width}x${screen.height}` +
        ` · safe-t ${getComputedStyle(document.documentElement).getPropertyValue('--probe-safe-top') || '?'}` +
        ` · safe-b ${getComputedStyle(document.documentElement).getPropertyValue('--probe-safe-bottom') || '?'}`
    }
    update()
    const id = setInterval(update, 1000)
    return () => clearInterval(id)
  })

  /* ── the connection (GDK-1966) ──
     Who the serve says is reading, when the page arrived through
     tailscale serve. A missing route (a serve older than viewer/) or a
     failed probe reads exactly like a direct connection: the no-viewer
     sentence, never error chrome on an optional fact. */
  let viewer = $state<ViewerDoc | null>(null)
  $effect(() => {
    let alive = true
    void request<ViewerDoc>('viewer/')
      .then((res) => {
        if (alive && res.body) viewer = res.body
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  })

  /* ── declared name (GDK-1973) ──
     The field says who writes from this phone. Its verb is local:
     setActorName trims, caps at the server's rune limit, persists, and pushes
     the header onto every request from here on — no round-trip to await, so the
     toast is the whole confirmation. Shown only without a verified tailscale
     viewer (the markup gates it): with one, the serve knows who this is. */
  let actorField = $state(app.actorName)

  function saveIdentity(): void {
    setActorName(actorField)
    actorField = app.actorName
    if (app.actorName !== '') {
      showToast(t('settings.identitySaved', { name: app.actorName }), 'success')
    }
  }

</script>

<Screen>
  {#snippet header()}
    <div class="head">
      <!-- Settings is a push layer now, not a tab (GDK-902, DESIGN.md §2):
           every screen has an explicit way out, and for a layer that way is
           a back control in its own header — the same one Detail wears, in
           the same corner, from the same catalog word. -->
      <button class="back" onclick={closeSettings} aria-label={t('app.back')}>
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M15 18l-6-6 6-6" />
        </svg>
        <span>{t('app.back')}</span>
      </button>
      <h1 class="type-subject">{t('settings.title')}</h1>
    </div>
  {/snippet}

  <div class="page">
    <section data-testid="hosted-connection">
      <h3>{t('settings.hostedTitle')}</h3>
      <p class="big mono">{location.host}</p>
      {#if viewer?.source === 'tailscale'}
        <p class="sub">
          {t('settings.hostedViewer', {
            name: viewer.name || viewer.login || '',
            login: viewer.login || '',
          })}
        </p>
      {:else if app.actorName}
        <!-- The no-viewer sentence, replaced by what the declared name
             made true: writes are recorded under a name chosen here, and
             the sentence says itself that it is not verified. -->
        <p class="sub" data-testid="hosted-declared">
          {t('settings.hostedDeclared', { name: app.actorName })}
        </p>
      {:else}
        <p class="sub">{t('settings.hostedNoViewer')}</p>
      {/if}
      {#if !standalone}
        <p class="sub" data-testid="hosted-add-home">{t('settings.hostedAddHome')}</p>
      {/if}
    </section>
    {#if viewer?.source !== 'tailscale'}
      <!-- Hidden through tailscale serve: the viewer there IS the identity,
           verified — a declared name beside it would be a second, weaker name
           for the same person. -->
      <section data-testid="identity">
        <h3>{t('settings.identityTitle')}</h3>
        <input
          class="name"
          bind:value={actorField}
          placeholder={t('settings.identityPlaceholder')}
          aria-label={t('settings.identityTitle')}
          data-testid="identity-name"
          autocomplete="off"
          autocapitalize="words"
          enterkeyhint="done"
          spellcheck="false"
        />
        <p class="sub">{t('settings.identityHint')}</p>
        <button class="act" data-testid="identity-save" onclick={saveIdentity}>
          {t('common.save')}
        </button>
      </section>
    {/if}

    <section>
      <h3>{t('sidebar.terminal')}</h3>
      <!-- The first real terminal option (GDK-901): the grid's size.
           Four buttons, the numbers themselves in the mono face — a
           number is not copy (§3.6). The label is the desk's catalog
           key; nothing here is phone-authored prose. -->
      <!-- A row label, not a section heading (vision verdict, GDK-901). -->
      <p class="sub opt">{t('settings.terminalFontSize')}</p>
      <div
        class="sizes"
        role="radiogroup"
        aria-label={t('settings.terminalFontSize')}
        data-testid="terminal-font-size"
      >
        {#each TERMINAL_FONT_SIZES as px (px)}
          <button
            class="size"
            class:on={app.terminalFontSize === px}
            role="radio"
            aria-checked={app.terminalFontSize === px}
            onclick={() => setTerminalFontSize(px)}>{px}</button
          >
        {/each}
      </div>
    </section>

    <section>
      <h3>{t('app.mirrorSection')}</h3>
      <p class="line">
        <span>{t('app.mirrorIssues', { n: app.issues.length })}</span>
        <span class="quiet">
          {#if app.offline}
            {t('app.offlineLastSync', {
              when: app.lastSyncAt
                ? relTime(app.lastSyncAt.toISOString(), app.now)
                : t('app.syncNever'),
            })}
          {:else if app.syncing}
            {t('sync.busy')}
          {:else if app.lastSyncAt}
            {t('sync.settledOk', { when: relTime(app.lastSyncAt.toISOString(), app.now) })}
          {:else}
            {t('app.notSyncedYet')}
          {/if}
        </span>
      </p>
      <button class="act" onclick={() => void sync()} disabled={app.syncing}>{t('sync.now')}</button>
    </section>

    <section>
      <h3>{t('app.identitySection')}</h3>
      {#if hasIdentity(app.me)}
        <p class="big">{app.me?.name || app.me?.email}</p>
        {#if app.me?.email && app.me?.name}
          <p class="sub">{app.me.email}</p>
        {/if}
        <p class="sub">{t('app.identityFilterNote', { view: t('view.myWork.name') })}</p>
      {:else}
        <p class="line">
          <span class="quiet"
            >{t('pairing.noIdentityLocal', {
              tracker: t('settings.workspaceBuiltIn'),
              issues: t('doc.issues'),
              view: t('view.allOpen.name'),
            })}</span
          >
        </p>
      {/if}
    </section>

    {#if DEV}
      <p class="probe" data-testid="viewport-probe" hidden>DEV {viewportProbe}</p>
    {/if}
  </div>
</Screen>

<style>
  .head {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    padding: 4px 0 10px;
  }
  h1 {
    margin: 0;
    font-size: var(--text-heading);
    line-height: var(--text-heading--line-height);
  }
  /* The layer's exit, in the corner Detail puts it and at the same 44pt.
     Above the heading rather than beside it: the ledger heading is 26px and
     a back control on its baseline would push the title into an ellipsis on
     a 402px screen. */
  .back {
    display: flex;
    align-items: center;
    gap: 2px;
    min-height: var(--spacing-control);
    padding-right: 12px;
    margin-left: -6px;
    color: var(--color-accent-text);
  }
  .back svg {
    width: 22px;
    height: 22px;
  }
  .page {
    position: relative;
    padding: 4px 16px 24px;
    display: flex;
    flex-direction: column;
  }
  section {
    padding: 4px 0 12px;
    border-bottom: 1px solid var(--color-border-subtle);
  }
  h3 {
    margin: 0 0 6px;
    padding: 10px 0 4px;
    font-size: var(--text-micro);
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--color-text-muted);
  }
  .big {
    margin: 0;
    font-weight: 600;
  }
  .sub {
    margin: 0;
    font-size: var(--text-micro);
    color: var(--color-text-muted);
  }
  .mono {
    font-family: var(--font-mono);
  }
  .line {
    margin: 0;
    display: flex;
    justify-content: space-between;
    align-items: baseline;
    gap: 8px;
    min-width: 0;
  }
  .quiet {
    font-size: var(--text-micro);
    color: var(--color-text-muted);
  }
  .act {
    align-self: flex-start;
    margin-top: 4px;
    margin-left: -4px;
    padding: 0 4px;
    color: var(--color-accent-text);
    font-size: var(--text-micro);
    font-weight: 600;
  }
  .act:disabled {
    opacity: 0.45;
  }
  /* The declared-name field (GDK-1973): the same control dialect as
     CreateSheet's inputs — hairline border, panel
     background, body text in the sans face (a name is not code) — over the
     44pt floor. */
  .name {
    min-height: var(--spacing-control);
    padding: 6px 12px;
    background: var(--color-bg-panel);
    border: 1px solid var(--color-border-subtle);
    border-radius: 6px;
    font: inherit;
  }
  .name:focus {
    outline: none;
    border-color: var(--color-border-strong);
  }
  .name::placeholder {
    color: var(--color-text-muted);
  }
  /* The size row (GDK-901): four equal tappable segments over the 44pt
     floor, numbers in the identifier face, the chosen one carrying the
     accent thread — the same dialect as every other control here (hairline
     border, no fills). */
  .opt {
    margin: 12px 0 6px;
  }
  .sizes {
    display: flex;
    gap: 8px;
    margin: 2px 0 6px;
  }
  .size {
    flex: 1;
    min-height: var(--spacing-control);
    border-radius: 6px;
    border: 1px solid var(--color-border-subtle);
    color: var(--color-text-muted);
    font-family: var(--font-mono);
    font-size: var(--text-body);
    background: transparent;
  }
  .size.on {
    color: var(--color-accent-text);
    border-color: var(--color-accent-text);
    font-weight: 600;
  }
  .probe {
    position: absolute;
    width: 1px;
    height: 1px;
    overflow: hidden;
    clip: rect(0, 0, 0, 0);
  }
</style>
