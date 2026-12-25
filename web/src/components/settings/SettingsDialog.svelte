<script module lang="ts">
  import { config, isDesktop, ORIGIN_GADAK } from '../../lib/config'
  import { isVisibleSettingsTab, visibleSettingsTabs } from '../../lib/integrations'
  import { SETTINGS_TABS, type SettingsTab } from '../../lib/settings-tabs'

  /** The settings tabs, in header order. Re-exported so App can validate an
   *  incoming `settings=` place param (lib/url-state) against the real tab
   *  list instead of a second copy; TABS below attaches labels to these ids. */
  export type Tab = SettingsTab
  export { SETTINGS_TABS }

  /** Type guard for URL values: an unknown tab name (a link from before this
   *  build renamed or added tabs) must land on the default, not a blank
   *  dialog. `integrations` counts as unknown outside the desktop app, whose
   *  mux is the only place its `/desktop/*` routes exist — a link pasted out
   *  of the app must not open a tab that can only fail here. */
  export function isSettingsTab(v: string): v is Tab {
    return isVisibleSettingsTab(v, SETTINGS_TABS, isDesktop())
  }
</script>

<script lang="ts">
  /*
   * Server settings editor dialog (`~/.gadak/config.json`, loopback-only API).
   *  - Open → GET settings/; save → PUT settings/ (full replace) → location.reload() on ok.
   *    config.json, bootstrap members, and group inject are all server-derived — full
   *    reload is the honest path.
   *  - One `draft` object is the whole form; the tabs bind into it and `draft.ts`
   *    owns the two translations to and from the wire shape.
   *  - Advanced JSON textarea vs form: last edit wins (successful parse rehydrates form).
   *  Personal Jira token is JiraKeySettings' job — only a link here.
   *  Same modal pattern as JiraKeySettings (Esc / backdrop close).
   */
  import { t, locale, setLocale, type Locale } from '../../lib/i18n'
  import {
    THEME_MODES,
    parseThemePreference,
    persistThemePreference,
    readThemePreference,
    type ThemePreference,
  } from '../../lib/theme'
  import { onMount } from 'svelte'
  import * as api from '../../lib/api'
  import type { GadakSettings, SettingsRuntime } from '../../lib/api'
  import { write } from '../../stores/write.svelte'
  import type { ScopeOption } from './ScopePicker.svelte'
  import { emptyDraft, toDraft, toSettings, type SettingsDraft } from './draft'
  import { queueSettingsPatch, rebase } from '../../lib/settings-write'
  import { SELECT_BARE, SELECT_CHEVRON } from './controls'
  import SyncTab from './SyncTab.svelte'
  import SourcesTab from './SourcesTab.svelte'
  import FeaturesTab from './FeaturesTab.svelte'
  import TerminalTab from './TerminalTab.svelte'
  import GroupsTab from './GroupsTab.svelte'
  import MembersTab from './MembersTab.svelte'
  import FieldsTab from './FieldsTab.svelte'
  import IntegrationsTab from './IntegrationsTab.svelte'
  import DevicesTab from './DevicesTab.svelte'
  import WorkspacesTab from './WorkspacesTab.svelte'
  import AboutTab from './AboutTab.svelte'
  import { trapFocus } from '../../lib/focus-trap'
  import { ESC_TIER, isEscapeKey, onEscape } from '../../lib/dom-actions'
  import Icon from '../ui/Icon.svelte'
  import DialogShell from '../ui/DialogShell.svelte'
  import EmptyState from '../list/EmptyState.svelte'
  import LoadingState from '../ui/LoadingState.svelte'
  import { createSkeletonGrace } from '../../lib/skeleton-grace.svelte'

  // `tab` is bindable so the `settings=` URL binding in App can read which tab
  // is open and set one on arrival; the default matches every open before the
  // prop existed. Closing resets it (App's closeServerSettings), which is what
  // the dialog's unmount used to do for free.
  let { onclose, tab = $bindable('sync') }: { onclose: () => void; tab?: Tab } = $props()

  const LABELS: Record<Tab, string> = $derived({
    sync: t('settings.tabSync'),
    sources: t('settings.tabSources'),
    features: t('settings.tabFeatures'),
    terminal: t('settings.tabTerminal'),
    groups: t('settings.tabTeams'),
    members: t('settings.tabMembers'),
    fields: t('settings.tabFields'),
    workspaces: t('settings.tabWorkspaces'),
    integrations: t('settings.tabIntegrations'),
    devices: t('settings.tabDevices'),
    about: t('settings.tabAbout'),
  })
  /* Header order is SETTINGS_TABS order, minus the tabs this surface has no
     server for (Integrations and Devices are desktop-only). One list, so the
     header and the `settings=` URL guard can never disagree about what
     exists. */
  const TABS: [Tab, string][] = $derived(
    visibleSettingsTabs(SETTINGS_TABS, isDesktop()).map((id) => [id, LABELS[id]]),
  )
  /* One panel, swapped in place: every tab's aria-controls points here and
     the panel names the tab that filled it. Only the selected panel exists,
     which is why aria-labelledby is computed rather than nine ids. */
  const TAB_PANEL_ID = 'settings-tabpanel'

  /* The tablist's keyboard contract (WAI-ARIA APG): Left/Right wrap around
     the visible tabs, Home/End jump to the ends. Selection follows focus —
     the panels are already mounted-on-demand and switching is the same
     history-replacing write a click makes, so there is nothing an extra
     Enter would buy. stopPropagation because these arrows belong to the
     tablist, not to the list keymap behind the dialog. */
  function onTabKeydown(e: KeyboardEvent): void {
    const delta = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0
    const last = TABS.length - 1
    let next: number | null = null
    if (delta !== 0) {
      const at = TABS.findIndex(([id]) => id === tab)
      next = (at + delta + TABS.length) % TABS.length
    } else if (e.key === 'Home') next = 0
    else if (e.key === 'End') next = last
    if (next === null) return
    e.preventDefault()
    e.stopPropagation()
    tab = TABS[next][0]
    // Focus follows selection, or the roving tabindex would strand it on a
    // tab that is no longer the one Tab returns to.
    ;(e.currentTarget as HTMLElement)
      .closest('[role="tablist"]')
      ?.querySelector<HTMLElement>(`#settings-tab-${TABS[next][0]}`)
      ?.focus()
  }

  const showIntegrations = $derived(TABS.some(([id]) => id === 'integrations'))
  const showDevices = $derived(TABS.some(([id]) => id === 'devices'))

  /** The identity field's editability (GDK-1973): the same predicate the
   *  Workspaces tab's block uses to show itself. Read once at setup —
   *  config.json is awaited before the app mounts, and switching origin is a
   *  new workspace, not a settings edit. */
  const actorEditable = config().originType === ORIGIN_GADAK

  let loading = $state(true)
  /** Settings reads the local config over loopback; inside the grace it must
   *  paint nothing at all, the same as every column view (GDK-1481). */
  const loadingGrace = createSkeletonGrace(() => loading)
  let saving = $state(false)
  /** The identity field's Save runs on its own — not the footer's `saving`,
   *  which ends in a reload this save must not trigger. */
  let identitySaving = $state(false)
  let error = $state<string | null>(null)

  /** Everything the form edits. Replaced wholesale by a load, mutated in place
   *  by the tabs, and turned back into a payload by `toSettings`. */
  let draft = $state(emptyDraft())
  /** The draft as it arrived, or as it was last saved: what is different from
   *  it is what the person changed here. */
  let arrived: SettingsDraft = emptyDraft()
  /** Which member row is expanded — view state, so it stays out of the draft. */
  let openMember = $state<number | null>(null)

  let defaultSyncSec = $state(60)
  let defaultReconcileSec = $state(3600)
  let runtime = $state<SettingsRuntime | null>(null)

  /* ── Sources tab (what the mirror pulls) ──
   * Both lists come from the live site, so they are fetched when the tab is
   * first opened rather than with the dialog: settings gets opened for plenty of
   * reasons that should not cost a Jira round-trip. They live here rather than
   * in the tab because the tab unmounts on every tab switch.
   */
  // One guard per list, not one for the pair (GDK-1061): a failed
  // Confluence space list must be retryable without re-requesting the
  // project list that already answered, and a successful list stays
  // exactly-once for the dialog's lifetime — the guard's original job.
  let projectsRequested = false
  let spacesRequested = false
  let projectOptions = $state<ScopeOption[]>([])
  /** Site list unreachable (no credential, Jira down) → keep the old text box,
   *  which is the only way to configure a scope without asking the site. */
  let projectsPickerReady = $state(false)
  let projectsLoading = $state(false)
  /** Hand-edited the manual keys — the list must not replace the field under a
   *  typing user, however late it arrives. */
  let projectsTouched = $state(false)
  let spaceOptions = $state<ScopeOption[]>([])
  let spacesLoading = $state(false)
  let spacesError = $state<string | null>(null)
  let showPersonalSpaces = $state(false)

  let jsonText = $state('')
  let jsonError = $state<string | null>(null)

  /** Expand server response (or JSON textarea) into form state. */
  function load(s: GadakSettings) {
    draft = toDraft(s, draft.features)
    openMember = null
    if (s.runtime) {
      runtime = s.runtime
      defaultSyncSec = s.runtime.defaultSyncIntervalSec || 60
      defaultReconcileSec = s.runtime.defaultReconcileIntervalSec || 3600
    }
  }

  /** Form state → PUT payload (full replace). Do not send runtime/site. The
   *  blocks that are sent only when touched follow the form's own flags, or
   *  two drafts could not be compared. */
  function build(d: SettingsDraft = draft): GadakSettings {
    const { uiTouched, specsTouched } = draft
    return toSettings({ ...d, uiTouched, specsTouched }, projectsPickerReady, actorEditable)
  }

  /** The changes made here, on the document as it is now. */
  function saveChanges(): Promise<void> {
    const mine = build()
    return queueSettingsPatch((now) =>
      rebase(build(arrived), mine, build(toDraft(now, draft.features))),
    )
  }

  /** The document this form edits has arrived. A save replaces it whole, so
   *  without it there is no form and nothing to save (GDK-2213). */
  let loaded = $state(false)

  async function loadSettings() {
    loading = true
    error = null
    try {
      load(await api.getSettings())
      arrived = $state.snapshot(draft)
      loaded = true
    } catch (e) {
      console.warn('[settings] load failed', e) // the panel says it to the reader
    }
    loading = false
  }
  onMount(loadSettings)

  /*
   * Jira-unreachable holds these until the site TCP gives up, which left the
   * Sources tab on "Loading the list…" for the whole wait (GDK-476). Aborting
   * here is a client timeout, not a new poll — the manual-key fallback is
   * already on screen for projects.
   */
  const SCOPE_LIST_MS = 8_000

  function scopeListTimeoutMs(): number {
    if (typeof window !== 'undefined') {
      const v = (window as unknown as { __gadakTestFetchTimeoutMs?: unknown })
        .__gadakTestFetchTimeoutMs
      if (typeof v === 'number' && Number.isFinite(v) && v > 0) return v
    }
    return SCOPE_LIST_MS
  }

  function scopeListSignal(): AbortSignal {
    const ms = scopeListTimeoutMs()
    if (typeof AbortSignal.timeout === 'function') return AbortSignal.timeout(ms)
    const c = new AbortController()
    setTimeout(() => c.abort(), ms)
    return c.signal
  }

  /*
   * Two independent lists, two independent requests (and since GDK-1061,
   * two independent guards). They used to run in sequence, so an
   * unreachable Jira held the Confluence picker at "loading" for as long
   * as the socket took to give up — one dead source hiding the other's
   * controls, on the screen whose job is to configure both.
   */

  /** Fetch the project list once, the first time the Sources tab is shown.
   *  Manual entry is on screen from the first frame: asking the site for its
   *  projects can take many seconds when it is unreachable, and a spinner over
   *  the one field that works without the site is the wrong trade. */
  function loadProjects() {
    if (projectsRequested) return
    projectsRequested = true
    projectsLoading = true
    void (async () => {
      try {
        const res = await api.getAvailableProjects({ signal: scopeListSignal() })
        projectOptions = res.projects.map((p) => ({
          value: p.key,
          label: p.name,
          hint: p.projectTypeKey,
        }))
        if (!projectsTouched) {
          projectsPickerReady = true
          // The picker is now the field of record; drop the text mirror so a
          // stale string can never win the next build().
          draft.projectsText = ''
        }
      } catch {
        // No credential (409) or the site is unreachable — the manual list stays.
        projectsPickerReady = false
      }
      projectsLoading = false
    })()
  }

  /** Fetch the Confluence space list once. Loaded whether or not the source
   *  is on: picking spaces is how you decide to turn it on, so the list has
   *  to arrive first. */
  function loadSpaces() {
    if (spacesRequested) return
    spacesRequested = true
    spacesLoading = true
    void (async () => {
      try {
        const res = await api.getSettingsSpaces({ signal: scopeListSignal() })
        // `pages` is optional on the wire and stays optional here: an origin
        // that could not count leaves the row without a count (GDK-965).
        spaceOptions = res.spaces.map((s) => ({
          value: s.key,
          label: s.name,
          hint: s.type,
          count: s.pages,
        }))
        // res.all_global_when_empty is the saved state's version of the same
        // rule; the picker reads the pending switch instead, or the label would
        // contradict the warning above it between a toggle and its save.
      } catch {
        spacesError = t('settings.spacesUnavailable')
      }
      spacesLoading = false
    })()
  }

  /** The two lists, each through its own once-guard. */
  function loadSources() {
    loadProjects()
    loadSpaces()
  }

  /** GDK-1061: a failed space list is retryable in place — re-arm this
   *  list's guard and ask again. Only the failed state re-arms; reopening
   *  the dialog (fresh instance, fresh guards) remains the other path. */
  function retrySpaces() {
    spacesRequested = false
    spacesError = null
    loadSpaces()
  }

  $effect(() => {
    if (tab === 'sources' && loaded) loadSources()
  })

  function refreshJson() {
    jsonText = JSON.stringify(build(), null, 2)
    jsonError = null
  }

  function applyJson(text: string) {
    jsonText = text
    try {
      load(JSON.parse(text) as GadakSettings)
      jsonError = null
    } catch {
      jsonError = t('settings.jsonParseError')
    }
  }

  async function save() {
    if (!loaded || saving || jsonError) return
    saving = true
    error = null
    try {
      await saveChanges()
      write.toast(t('settings.savedReload'), 'success')
      setTimeout(() => location.reload(), 600)
    } catch (e) {
      error = e instanceof Error ? e.message : t('settings.saveFailed')
      saving = false
    }
  }

  /** The identity field's own Save (GDK-1973): the same full-document PUT as
   *  the footer — the endpoint is a full replace, so a targeted `{actor}`
   *  payload would wipe everything else — but applied without the reload:
   *  the field's held value is its own confirmation, and a reload would
   *  throw away unsaved edits sitting in other tabs. The draft's kind is
   *  corrected in place so a later footer Save sends the same verb. */
  async function saveIdentity() {
    if (!loaded || identitySaving) return
    identitySaving = true
    error = null
    try {
      await saveChanges()
      const name = draft.actorName.trim()
      draft.actorKind = name ? 'person' : ''
      arrived = $state.snapshot(draft)
      // The toast names the name; a clear has none to name — the emptied
      // field is its own confirmation there.
      if (name) write.toast(t('settings.identitySaved', { name }), 'success')
    } catch (e) {
      error = e instanceof Error ? e.message : t('settings.saveFailed')
    } finally {
      identitySaving = false
    }
  }

  function openJiraKey() {
    onclose()
    write.openSettings()
  }

  // Dialog-tier claim on the Esc stack, acting-and-spending so the surface
  // under it keeps its own Esc (GDK-1565). ScopePicker and WorkspacesTab's
  // confirm still outrank it where they must — element-level handlers beat
  // window claims, and the confirm's capture claim runs first by phase.
  function onKeydown(e: KeyboardEvent) {
    if (isEscapeKey(e)) {
      e.preventDefault()
      onclose()
    }
  }

  // Instant apply + write-through to this workspace's settings. Not the
  // dialog draft — persist reads the server document so an unsaved form
  // is not flushed by a theme click.
  let themePref = $state<ThemePreference>(readThemePreference())

  function onThemeChange(event: Event): void {
    const next = parseThemePreference((event.currentTarget as HTMLSelectElement).value)
    void persistThemePreference(next)
    themePref = next
  }
</script>

<!-- 92vh, not 88: the Sync tab runs THIS MIRROR plus four groups plus the
     personal-token entry point, and at 88vh the entry point sat 35px below
     the fold — an action nobody scrolls to find, because nothing above it
     suggests there is more. The alternative was to compress the groups, but
     they are already at 16px apart with 4px between label and control, at or
     under the floor that fix was given, so the height had to come from the
     dialog instead. 8vh still leaves 40px of backdrop above and below at a
     1000px viewport. (2026-08-06) -->
<DialogShell
  title={t('settings.title')}
  ariaLabel={t('settings.title')}
  data-testid="settings-dialog"
  {onclose}
  trap={trapFocus}
  panelClass="anim-pop max-h-[92vh] w-full max-w-3xl"
  headerClass="flex flex-none flex-col border-b border-border-subtle px-5 pt-4"
  titleRowClass="mb-0.5 flex items-center justify-between"
  footerClass="flex flex-none flex-wrap items-center gap-2 border-t border-border-subtle px-5 py-3"
>
  {#snippet headerExtra()}
    <p class="mb-3 text-micro text-text-muted" data-testid="settings-intro">
      {t('settings.intro')}
    </p>
    <!-- Nine tabs at 13px fit the dialog's width on one row with short
         labels (GDK-1357 added Terminal; "Teams / groups" and "Field
         mapping" wrapped inside their own buttons). Should a tenth arrive,
         the row wraps between tabs, never inside a label. -->
    <!--
      A tablist, because that is what it is (GDK-138). Nine plain buttons told
      a screen reader nothing about which one is showing: aria-selected read
      null on every tab, and aria-current — added by GDK-613 — is the
      sidebar's "you are here" vocabulary, not the tablist's "this is the
      panel you are in". Both are carried now: aria-selected is the semantic
      the role promises, and aria-current stays because it rides the same
      condition as the accent border and e2e reads it (url-state.spec.ts,
      integrations.spec.ts).

      Roving tabindex + arrow keys is the rest of the role's contract: a
      tablist is one Tab stop, and Left/Right (Home/End) move between tabs.
      Without it a keyboard reader would pay nine Tab presses to leave the
      header, which is the cost the role exists to remove.
    -->
    <div class="flex flex-wrap gap-1" role="tablist" aria-label={t('settings.title')}>
      {#each TABS as [id, label] (id)}
        <button
          type="button"
          role="tab"
          id="settings-tab-{id}"
          aria-controls={TAB_PANEL_ID}
          aria-selected={tab === id}
          aria-current={tab === id ? 'true' : undefined}
          tabindex={tab === id ? 0 : -1}
          class="-mb-px flex h-control items-center border-b-2 px-2.5 text-body whitespace-nowrap transition-colors {tab === id
            ? 'border-accent text-text-primary'
            : 'border-transparent text-text-secondary hover:text-text-primary'}"
          onclick={() => (tab = id)}
          onkeydown={onTabKeydown}
        >
          {label}
        </button>
      {/each}
    </div>
  {/snippet}

  <div
    class="scroll-region min-h-0 flex-1 px-5 pt-4 text-body"
    style="--scroll-pad-bottom: 1rem"
    data-testid="settings-scroll"
    role="tabpanel"
    id={TAB_PANEL_ID}
    aria-labelledby="settings-tab-{tab}"
    use:onEscape={{ handler: onKeydown, priority: ESC_TIER.dialog, label: 'settings' }}
  >
      {#if loading}
        <div class="h-full" data-skeleton={loadingGrace.attr}>
          {#if loadingGrace.visible}<LoadingState />{/if}
        </div>
      {:else if !loaded}
        <div class="h-full" data-testid="settings-load-error">
          <EmptyState
            icon=""
            title={t('settings.loadFailed')}
            actionLabel={t('common.retry')}
            onAction={loadSettings}
          />
        </div>
      {:else}
        <!-- The runtime mirror (read-only instance facts) is the Sync tab's
             own footer now, not a block above every tab: repeated on all seven
             it pushed each tab's subject down — far enough on Integrations to
             put all three install cards below the fold (vision verdict
             2026-08-17) — to state facts about the sync. (GDK-188) -->
        {#if tab === 'sync'}
          <SyncTab
            bind:draft
            {defaultSyncSec}
            {defaultReconcileSec}
            {runtime}
            onOpenJiraKey={openJiraKey}
          />
        {:else if tab === 'sources'}
          <SourcesTab
            bind:draft
            {projectOptions}
            {projectsPickerReady}
            {projectsLoading}
            bind:projectsTouched
            {spaceOptions}
            {spacesLoading}
            {spacesError}
            onRetrySpaces={retrySpaces}
            bind:showPersonalSpaces
          />
        {:else if tab === 'features'}
          <FeaturesTab bind:draft osNotifySupported={runtime?.osNotifySupported ?? true} />
        {:else if tab === 'terminal'}
          <TerminalTab bind:draft />
        {:else if tab === 'groups'}
          <GroupsTab bind:draft />
        {:else if tab === 'members'}
          <MembersTab bind:draft bind:openMember />
        {:else if tab === 'integrations' && showIntegrations}
          <IntegrationsTab />
        {:else if tab === 'devices' && showDevices}
          <DevicesTab />
        {:else if tab === 'workspaces'}
          <WorkspacesTab bind:draft onSaveIdentity={saveIdentity} {identitySaving} />
        {:else if tab === 'about'}
          <AboutTab {runtime} />
        {:else}
          <FieldsTab bind:draft />
        {/if}

        <!-- Advanced: raw JSON -->
        <details
          class="mt-5 border-t border-border-subtle pt-3"
          ontoggle={(e) => {
            if (e.currentTarget.open) refreshJson()
          }}
        >
          <summary class="cursor-pointer text-micro text-text-secondary hover:text-text-primary">
            {t('settings.advancedJson')}
          </summary>
          <textarea
            class="mt-2 h-56 w-full rounded-md border border-border-strong bg-bg-base p-2 font-mono text-micro text-text-primary outline-none focus:border-accent"
            spellcheck="false"
            value={jsonText}
            oninput={(e) => applyJson(e.currentTarget.value)}
          ></textarea>
          {#if jsonError}
            <p class="mt-1 text-micro text-status-reopen">{jsonError}</p>
          {:else}
            <p class="mt-1 text-micro text-text-muted">
              {t('settings.jsonHint')}
            </p>
          {/if}
        </details>
      {/if}
    </div>


  {#snippet footer()}
    <!-- One pinned footer: theme/locale write-throughs (theme immediately; locale
         stays per-browser) sit with Close/Save so they cannot stack over the body. -->
    <label class="flex items-center gap-2 text-body text-text-secondary">
      <span>{t('theme.label')}</span>
      <span class="relative flex">
        <select
          class="{SELECT_BARE} w-auto"
          data-testid="theme-picker"
          value={themePref}
          onchange={onThemeChange}
        >
          {#each THEME_MODES as mode (mode.name)}
            <option value={mode.name}>{t(mode.labelKey)}</option>
          {/each}
        </select>
        <Icon name="chevron-right" size={13} class={SELECT_CHEVRON} />
      </span>
    </label>
    <label class="flex items-center gap-2 text-body text-text-secondary">
      <span>{t('settings.locale')}</span>
      <span class="relative flex">
        <select
          class="{SELECT_BARE} w-auto"
          value={locale()}
          onchange={(e) => setLocale(e.currentTarget.value as Locale)}
        >
          <option value="en">{t('settings.localeEn')}</option>
          <option value="ko">{t('settings.localeKo')}</option>
          <option value="ja">{t('settings.localeJa')}</option>
        </select>
        <Icon name="chevron-right" size={13} class={SELECT_CHEVRON} />
      </span>
    </label>
    <span class="min-w-0 flex-1 truncate text-body text-status-reopen">{error ?? ''}</span>
    <button
      type="button"
      onclick={onclose}
      class="inline-flex h-control items-center rounded-md px-3 text-body text-text-secondary transition-colors hover:bg-bg-hover"
    >
      {t('common.cancel')}
    </button>
    <button
      type="button"
      onclick={save}
      disabled={!loaded || saving || !!jsonError}
      class="inline-flex h-control items-center rounded-md bg-accent px-3 text-body font-medium text-white transition-colors hover:bg-accent-hover disabled:opacity-50"
    >
      {saving ? t('common.saving') : t('common.save')}
    </button>
  {/snippet}
</DialogShell>
