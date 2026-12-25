<script lang="ts">
  /*
   * New-issue dialog (write, local-first + personalized defaults).
   *  - Project/type = write.writeMetaProjects (local create-meta, 0ms).
   *    write-meta already asked origin for create-meta. Settled-empty or no
   *    credential is terminal — do not GET. Retry is the only create-meta GET.
   *  - Defaults (quiet suggestions):
   *      Project ① recent create ② current filter source_project ③ selected issue ④ first
   *      Type = per-project recent (else first type from create-meta)
   *      Assignee = empty (no force)
   *  - Labels: autocomplete by project frequency in local pool + recent on top.
   *  - On success: close + selection.select(new key) → detail opens (recency via createIssue).
   *  - What is typed lives in stores/new-issue-form: Esc, X, the backdrop
   *    and a reload keep it; Cancel drops it.
   *  Entry: sidebar "+ New issue" / shortcut c (App.svelte).
   */
  import { t } from '../../lib/i18n'
  import { onMount } from 'svelte'
  import * as api from '../../lib/api'
  import { ApiError } from '../../lib/api'
  import { createUserSearch } from '../../lib/user-search.svelte'
  import { trapFocus } from '../../lib/focus-trap'
  import { ESC_TIER, isEscapeKey, onEscape } from '../../lib/dom-actions'
  import {
    clearNewIssueForm,
    keepNewIssueForm,
    newIssueForm as form,
    restoreNewIssueForm,
  } from '../../stores/new-issue-form.svelte'
  import { write } from '../../stores/write.svelte'
  import { selection } from '../../stores/selection.svelte'
  import { issues } from '../../stores/issues.svelte'
  import { filters } from '../../stores/filters.svelte'
  import { recentOf, whenReady } from '../../lib/recency'
  import { isHostedDemo } from '../../lib/config'
  import {
    CREATE_DIALOG_ALWAYS_SENT,
    fillableCreateFields,
    isCreateFieldRequired,
    unfillableCreateFields,
    createFieldEditorKind,
    type CreateFieldMeta,
  } from '../../lib/create-fields'
  import type { CreateMetaProject, JiraUser, PriorityOption } from '../../lib/types'
  import Icon from '../ui/Icon.svelte'
  import DialogShell from '../ui/DialogShell.svelte'
  import LoadingState from '../ui/LoadingState.svelte'
  import { createSkeletonGrace } from '../../lib/skeleton-grace.svelte'
  import { labelOnEnter } from '../../lib/label-pick'

  type WriteDialogState = 'loading' | 'need-token' | 'meta-failed' | 'form'

  // A native <select> keeps its keyboard model and its OS popup; only the closed
  // state is ours. appearance-none drops the platform arrow, so the chevron has
  // to come back from the icon set — and it must not eat the click.
  const SELECT =
    'h-control w-full appearance-none rounded-md border border-border-strong bg-bg-base pl-2.5 pr-7 text-body text-text-primary outline-none focus:border-accent'
  const SELECT_CHEVRON =
    'pointer-events-none absolute right-2 top-1/2 -translate-y-1/2 rotate-90 text-text-muted'

  let fallbackProjects = $state<CreateMetaProject[]>([])
  let fetchingMeta = $state(false)
  let fetchError = $state<string | null>(null)
  let credRequired = $state(false)
  let recencyReady = $state(false)

  // Local meta first, else fallback.
  const projects = $derived(write.writeMetaProjects.length ? write.writeMetaProjects : fallbackProjects)

  /**
   * Single owner for "can this dialog show the create form".
   * write.ensureWritable already gates opening; this asks the same facts
   * (credential + settled write-meta) instead of a weaker "projects empty?".
   */
  const writeState = $derived.by((): WriteDialogState => {
    if (projects.length > 0) return recencyReady ? 'form' : 'loading'
    if (fetchingMeta) return 'loading'
    if (credRequired) return 'need-token'
    if (!write.credentialLoaded) return 'loading'
    if (!write.configured && !isHostedDemo()) return 'need-token'
    if (fetchError) return 'meta-failed'
    if (write.writeMetaLoaded) return 'meta-failed'
    return 'loading'
  })

  /** The grace delays the skeleton, never the read: recency and the credential
   *  check settle locally, and the Jira meta fetch behind the same flag keeps
   *  showing its wait once the grace elapses (GDK-1481). */
  const loadingGrace = createSkeletonGrace(() => writeState === 'loading')

  let priorities = $state<PriorityOption[]>([])
  let prioritiesError = $state<string | null>(null)
  let prioritiesLoading = $state(true)

  // Assignee (optional)
  let userQuery = $state('')
  let userMenuOpen = $state(false)

  const userSearch = createUserSearch(() => userQuery, {
    debounceMs: 250,
    minLength: 2,
    onResults: () => {
      userMenuOpen = true
    },
  })
  const userResults = $derived(userSearch.results)
  const userSearching = $derived(userSearch.searching)

  // Labels (optional)
  let labelMenuOpen = $state(false)

  let summaryEl: HTMLInputElement | null = $state(null)

  // The project this dialog will actually create: the picked one while it is
  // one of the projects, else the inferred default. Same shape as
  // effectiveTypeId below — the default is a suggestion the select renders
  // until a pick overrides it, which is what the applyDefaults once-latch
  // $effect used to approximate before it folded (GDK-1133).
  const effectiveProjectKey = $derived(
    projects.some((p) => p.key === form.projectKey) ? form.projectKey : inferProject(),
  )
  const selectedProject = $derived(projects.find((p) => p.key === effectiveProjectKey))
  const issueTypes = $derived(selectedProject?.issue_types ?? [])

  function inferProject(): string {
    const keys = projects.map((p) => p.key)
    for (const r of recentOf('create-project')) if (keys.includes(r)) return r
    const fromFilter = filters.filters.jira_project?.[0]
    if (fromFilter && keys.includes(fromFilter)) return fromFilter
    const sel = selection.selectedKey ? issues.get(selection.selectedKey) : undefined
    if (sel) {
      const p = write.projectOf(sel)
      if (keys.includes(p)) return p
    }
    return keys[0] ?? ''
  }

  function inferType(pk: string): string {
    const p = projects.find((x) => x.key === pk)
    if (!p) return ''
    const types = p.issue_types
    // Last-used type id for this project, else create-meta order (never a localized name).
    for (const r of recentOf(`create-type:${pk}`)) if (types.some((t) => t.id === r)) return r
    return types[0]?.id ?? ''
  }

  // The type this dialog will actually create: the picked one while it belongs
  // to the picked project, else the inferred one. Everything reads this —
  // submit, create-fields, and the <select> itself.
  //
  // The <select> cannot `bind:` a $derived, so it takes value= plus onchange.
  // Binding `form.issueTypeId` instead would put the old project's type id on a
  // select that has no such option: the field renders blank while submit sends
  // the inferred type. One frame of that was the $effect this replaced
  // (GDK-692); a blank field that creates something is worse than a flicker.
  const effectiveTypeId = $derived(
    selectedProject && issueTypes.some((t) => t.id === form.issueTypeId)
      ? form.issueTypeId
      : inferType(effectiveProjectKey),
  )

  // Create-fields cache lives for this dialog instance only (GDK-254).
  // Failed fetches are remembered so a 404/409 does not retry in a loop.
  let createFieldsByKey = $state<Record<string, CreateFieldMeta[]>>({})
  let createFieldsFailed = $state<Record<string, true>>({})
  const createFieldsInflight = new Set<string>()

  function createFieldsKey(pk: string, typeId: string): string {
    return pk + '\0' + typeId
  }

  const currentCreateFields = $derived.by((): CreateFieldMeta[] => {
    if (!effectiveProjectKey || !effectiveTypeId) return []
    return createFieldsByKey[createFieldsKey(effectiveProjectKey, effectiveTypeId)] ?? []
  })

  const sentCreateFieldIds = $derived.by(() => {
    const sent = new Set<string>(CREATE_DIALOG_ALWAYS_SENT)
    if (form.description.trim()) sent.add('description')
    if (form.assignee) sent.add('assignee')
    if (form.priority) sent.add('priority')
    if (form.labels.length) sent.add('labels')
    if (form.duedate) sent.add('duedate')
    return sent
  })

  // GDK-533: the extra-required set splits by whether this dialog can fill
  // it. Fillable fields render editors below; unfillable ones keep the
  // footer sentence — and both block the submit while unfilled, because a
  // create the origin is known to reject must never be sent. Blocking needs
  // the list to have loaded: a failed create-fields fetch (404, no
  // credential, older server) leaves the warn-only behavior of GDK-254.
  const fillableRequired = $derived(fillableCreateFields(currentCreateFields, sentCreateFieldIds))
  const unfillableRequired = $derived(
    unfillableCreateFields(currentCreateFields, sentCreateFieldIds),
  )
  const missingFillable = $derived(
    fillableRequired.filter((f) => !(customValues[f.field_id] ?? '').trim()),
  )
  const createBlocked = $derived(
    currentCreateFields.length > 0 && (unfillableRequired.length > 0 || missingFillable.length > 0),
  )

  /** Raw editor values for required custom fields, keyed by field_id. The
   *  server resolves the kind and wraps the value — the client never shapes it. */
  const customValues = $derived(
    form.custom[createFieldsKey(effectiveProjectKey, effectiveTypeId)] ?? {},
  )
  function setCustom(fieldId: string, value: string) {
    form.custom[createFieldsKey(effectiveProjectKey, effectiveTypeId)] = {
      ...customValues,
      [fieldId]: value,
    }
  }

  function fieldRequired(id: string): boolean {
    return isCreateFieldRequired(currentCreateFields, id)
  }

  onMount(() => {
    void whenReady().then(() => {
      recencyReady = true
    })
    void loadPriorities()
  })

  async function loadPriorities() {
    prioritiesLoading = true
    prioritiesError = null
    try {
      const res = await api.getPriorities()
      priorities = res.priorities.filter((p) => p.id)
    } catch {
      priorities = []
      prioritiesError = t('write.prioritiesFailed')
    } finally {
      prioritiesLoading = false
    }
  }

  // write-meta is the owner. Do not GET create-meta just because projects
  // are still empty — that is the in-flight / fake-origin hang. Retry only.
  //
  // Form arrival owns exactly one side effect now: focus. The inferred
  // defaults it used to write are effective-values above (GDK-1133), so
  // this effect writes no state.
  $effect(() => {
    if (writeState === 'form') queueMicrotask(() => summaryEl?.focus())
  })

  // Required-field list is advisory. A miss (404, no credential, origin
  // error) must leave the form as it is today — create is never blocked.
  // I/O stays an $effect; writes live in beginCreateFieldsLoad (GDK-692).
  $effect(() => {
    const pk = effectiveProjectKey
    const typeId = effectiveTypeId
    if (writeState !== 'form' || !pk || !typeId) return
    return beginCreateFieldsLoad(pk, typeId)
  })

  function beginCreateFieldsLoad(pk: string, typeId: string): (() => void) | void {
    const key = createFieldsKey(pk, typeId)
    if (key in createFieldsByKey || key in createFieldsFailed || createFieldsInflight.has(key)) {
      return
    }
    createFieldsInflight.add(key)
    const ac = new AbortController()
    void (async () => {
      try {
        const res = await api.getCreateFields(pk, typeId, { signal: ac.signal })
        if (ac.signal.aborted) return
        createFieldsByKey = { ...createFieldsByKey, [key]: res.fields ?? [] }
      } catch (e) {
        if (ac.signal.aborted) return
        const name = e instanceof Error ? e.name : ''
        if (name === 'AbortError' || name === 'TimeoutError') return
        createFieldsFailed = { ...createFieldsFailed, [key]: true }
      } finally {
        createFieldsInflight.delete(key)
      }
    })()
    return () => ac.abort()
  }

  async function loadFallback() {
    fetchingMeta = true
    fetchError = null
    try {
      const res = await api.getCreateMeta()
      fallbackProjects = res.projects
      if (res.projects.length === 0) fetchError = t('write.metaFailed')
    } catch (e) {
      if (e instanceof ApiError && e.code === 'credential_required') {
        credRequired = true
        return
      }
      fetchError = t('write.metaFailed')
    } finally {
      fetchingMeta = false
    }
  }

  function retryMeta() {
    fetchError = null
    credRequired = false
    void loadFallback()
  }

  function pickUser(u: JiraUser) {
    form.assignee = u
    userQuery = ''
    userMenuOpen = false
  }
  function clearUser() {
    form.assignee = null
  }

  // ── Label autocomplete ── project frequency + recent on top.
  const labelFreq = $derived.by(() => {
    const freq = new Map<string, number>()
    for (const it of issues.allIssues) {
      if (write.projectOf(it) !== effectiveProjectKey) continue
      for (const l of it.labels ?? []) freq.set(l, (freq.get(l) ?? 0) + 1)
    }
    return freq
  })
  const labelSuggestions = $derived.by<string[]>(() => {
    const q = form.labelInput.trim().toLowerCase()
    const recent = recentOf('label')
    const all = new Set<string>([...recent, ...labelFreq.keys()])
    const arr = [...all].filter(
      (l) => !form.labels.includes(l) && (!q || l.toLowerCase().includes(q)),
    )
    arr.sort((a, b) => {
      const ra = recent.indexOf(a)
      const rb = recent.indexOf(b)
      const rra = ra === -1 ? Infinity : ra
      const rrb = rb === -1 ? Infinity : rb
      if (rra !== rrb) return rra - rrb // recent first
      return (labelFreq.get(b) ?? 0) - (labelFreq.get(a) ?? 0) // then by frequency
    })
    return arr.slice(0, 8)
  })

  function addLabel(l: string) {
    const v = l.trim()
    if (!v || form.labels.includes(v)) {
      form.labelInput = ''
      return
    }
    form.labels = [...form.labels, v]
    form.labelInput = ''
  }
  function removeLabel(l: string) {
    form.labels = form.labels.filter((x) => x !== l)
  }
  function onLabelKeydown(e: KeyboardEvent) {
    if (e.isComposing) return
    if (e.key === 'Enter') {
      e.preventDefault()
      addLabel(labelOnEnter(form.labelInput, labelFreq.keys()) ?? '')
    } else if (e.key === 'Backspace' && !form.labelInput && form.labels.length) {
      form.labels = form.labels.slice(0, -1)
    }
  }

  async function submit(e: Event) {
    e.preventDefault()
    if (form.submitting || createBlocked) return
    const { description, assignee, priority, labels, duedate } = form
    const s = form.summary.trim()
    if (!effectiveProjectKey || !effectiveTypeId || !s) {
      form.submitError = t('write.requiredFields')
      return
    }
    const custom_fields: Record<string, string> = {}
    for (const f of fillableRequired) {
      const v = (customValues[f.field_id] ?? '').trim()
      if (v) custom_fields[f.field_id] = v
    }
    form.submitting = true
    form.submitError = null
    const res = await write.createIssue({
      project_key: effectiveProjectKey,
      issue_type: effectiveTypeId,
      summary: s,
      description_text: description.trim() || undefined,
      assignee_account_id: assignee?.account_id ?? undefined,
      priority_id: priority || undefined,
      labels: labels.length ? labels : undefined,
      duedate: duedate || undefined,
      custom_fields: Object.keys(custom_fields).length ? custom_fields : undefined,
    })
    form.submitting = false
    if (res.ok && res.key) {
      clearNewIssueForm()
      write.closeNewIssue()
      selection.select(res.key, 'create')
    } else {
      form.submitError = res.error ?? t('write.createFailed')
      if (!write.newIssueOpen) write.toast(form.submitError, 'error')
    }
  }

  restoreNewIssueForm()
  $effect(keepNewIssueForm)

  function close() {
    // The suggestion follows the selected issue; a text already written stays
    // with the project and type it was written under.
    if (form.summary.trim() || form.description.trim()) {
      form.projectKey = effectiveProjectKey
      form.issueTypeId = effectiveTypeId
    }
    write.closeNewIssue()
  }
  function cancel() {
    clearNewIssueForm()
    write.closeNewIssue()
  }
  // Dialog-tier claim on the Esc stack, acting-and-spending so the surface
  // under it keeps its own Esc (GDK-1565).
  function onEsc(e: KeyboardEvent) {
    if (isEscapeKey(e)) {
      e.preventDefault()
      close()
    }
  }
</script>

{#snippet formFooter()}
  {#if unfillableRequired.length}
    <!-- Same shape as this dialog's other advisory lines (needToken /
         metaFailed above): text-body, not a new size. Fillable-but-empty
         fields are not named here — their editors sit in the form with the
         required marker; this sentence is only for what cannot be filled. -->
    <p class="text-body text-status-reopen" data-testid="new-issue-required-warn">
      {t('write.createRequiresMore', {
        names: unfillableRequired.map((f) => f.name).join(', '),
      })}
    </p>
  {/if}
  <div class="flex items-center justify-end gap-2">
    <button
      type="button"
      onclick={cancel}
      class="inline-flex h-control items-center rounded-md px-3 text-body text-text-secondary transition-colors hover:bg-bg-hover"
      >{t('common.cancel')}</button
    >
    <button
      type="submit"
      disabled={form.submitting || createBlocked}
      class="inline-flex h-control items-center rounded-md bg-accent px-3 text-body font-medium text-white transition-colors hover:bg-accent-hover disabled:opacity-50"
    >
      {form.submitting ? t('common.creating') : t('common.create')}
    </button>
  </div>
{/snippet}

<DialogShell
  title={t('write.newIssue')}
  ariaLabel={t('write.newIssue')}
  data-testid="new-issue-dialog"
  data-write-state={writeState}
  onclose={close}
  trap={trapFocus}
  panelClass="anim-enter max-h-[80vh] max-w-lg"
  backdropClass="items-start overflow-y-auto p-4 pt-[8vh]"
  asForm={writeState === 'form'}
  onSubmit={submit}
  footer={writeState === 'form' ? formFooter : undefined}
  footerClass="mt-1 flex flex-none flex-col gap-2 border-t border-border-subtle px-5 py-3"
>
  <!-- display:contents — this wrapper exists only to anchor the dialog's Esc
       claim in the dialog's own template (actions do not go on components);
       it contributes no box to the form/flex layout it wraps. -->
  <div class="contents" use:onEscape={{ handler: onEsc, priority: ESC_TIER.dialog, label: 'new-issue' }}>
    {#if writeState === 'loading'}
      <div class="h-full" data-skeleton={loadingGrace.attr}>
        {#if loadingGrace.visible}<LoadingState label={t('common.loading')} />{/if}
      </div>
    {:else if writeState === 'need-token'}
      <div class="flex flex-col items-center gap-3 px-5 py-8 text-center">
        <p class="text-body text-status-reopen">{t('write.needToken')}</p>
        <button
          type="button"
          onclick={() => write.openSettings()}
          class="inline-flex h-control items-center rounded-md border border-border-strong px-3 text-body text-text-secondary hover:bg-bg-hover"
          >{t('common.setCredentials')}</button
        >
      </div>
    {:else if writeState === 'meta-failed'}
      <div class="flex flex-col items-center gap-3 px-5 py-8 text-center">
        <p class="text-body text-status-reopen">{t('write.metaFailed')}</p>
        <button
          type="button"
          onclick={retryMeta}
          class="inline-flex h-control items-center rounded-md border border-border-strong px-3 text-body text-text-secondary hover:bg-bg-hover"
          >{t('common.retry')}</button
        >
      </div>
    {:else}
        <div class="scroll-region flex min-h-0 flex-1 flex-col gap-3 px-5 pt-4">
        <!-- Project + type -->
        <div class="flex gap-3">
          <label class="flex min-w-0 flex-1 flex-col gap-1">
            <span class="text-micro text-text-secondary"
              >{t('common.project')}{#if fieldRequired('project')}
                {' '}<span class="text-status-reopen">*</span>{/if}</span
            >
            <span class="relative flex">
              <select
                value={effectiveProjectKey}
                onchange={(e) => (form.projectKey = e.currentTarget.value)}
                class={SELECT}
              >
                {#each projects as p (p.key)}
                  <option value={p.key}>{p.key} · {p.name}</option>
                {/each}
              </select>
              <Icon name="chevron-right" size={13} class={SELECT_CHEVRON} />
            </span>
          </label>
          <label class="flex min-w-0 flex-1 flex-col gap-1">
            <span class="text-micro text-text-secondary"
              >{t('common.type')}{#if fieldRequired('issuetype')}
                {' '}<span class="text-status-reopen">*</span>{/if}</span
            >
            <span class="relative flex">
              <select
                value={effectiveTypeId}
                onchange={(e) => (form.issueTypeId = e.currentTarget.value)}
                class={SELECT}
              >
                {#each issueTypes as t (t.id)}
                  <option value={t.id}>{t.name}</option>
                {/each}
              </select>
              <Icon name="chevron-right" size={13} class={SELECT_CHEVRON} />
            </span>
          </label>
        </div>

        <!-- Title -->
        <label class="flex flex-col gap-1">
          <span class="text-micro text-text-secondary">{t('common.title')} <span class="text-status-reopen">*</span></span>
          <input
            bind:this={summaryEl}
            bind:value={form.summary}
            type="text"
            required
            maxlength="255"
            class="h-control rounded-md border border-border-strong bg-bg-base px-2.5 text-body text-text-primary outline-none focus:border-accent"
            placeholder={t('write.issueTitle')}
          />
        </label>

        <!-- Description -->
        <label class="flex flex-col gap-1">
          <span class="text-micro text-text-secondary"
            >{t('common.description')}{#if fieldRequired('description')}
              {' '}<span class="text-status-reopen">*</span>{/if}</span
          >
          <textarea
            bind:value={form.description}
            rows="4"
            class="resize-y rounded-md border border-border-strong bg-bg-base px-2.5 py-1.5 text-body text-text-primary outline-none focus:border-accent"
            placeholder={t('write.descriptionPlain')}
          ></textarea>
        </label>

        <!-- Assignee + priority -->
        <div class="flex gap-3">
          <div class="relative flex min-w-0 flex-1 flex-col gap-1">
            <span class="text-micro text-text-secondary"
              >{t('common.assignee')}{#if fieldRequired('assignee')}
                {' '}<span class="text-status-reopen">*</span>{/if}</span
            >
            {#if form.assignee}
              <div class="flex h-control items-center gap-2 rounded-md border border-border-strong bg-bg-base px-2 text-body">
                <span class="min-w-0 flex-1 truncate text-text-primary">{form.assignee.display_name}</span>
                <button type="button" onclick={clearUser} class="flex flex-none items-center text-text-muted hover:text-status-reopen"><Icon name="x" size={13} /></button>
              </div>
            {:else}
              <input
                bind:value={userQuery}
                type="text"
                placeholder={t('write.searchPersonOptional')}
                onfocus={() => (userMenuOpen = userResults.length > 0)}
                class="h-control rounded-md border border-border-strong bg-bg-base px-2.5 text-body text-text-primary outline-none focus:border-accent"
              />
              {#if userMenuOpen && (userResults.length > 0 || userSearching)}
                <div class="absolute left-0 right-0 top-full z-20 mt-1 max-h-48 overflow-y-auto rounded-lg border border-border-strong bg-bg-elevated py-1 shadow-overlay">
                  {#if userSearching}
                    <div class="px-3 py-1.5 text-micro text-text-muted">{t('common.searching')}</div>
                  {/if}
                  {#each userResults as u (u.account_id)}
                    <button
                      type="button"
                      onclick={() => pickUser(u)}
                      class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-body text-text-secondary hover:bg-bg-hover hover:text-text-primary"
                    >
                      {#if u.avatar_url}
                        <img src={u.avatar_url} alt={u.display_name} class="h-4 w-4 flex-none rounded-full object-cover" loading="lazy" />
                      {/if}
                      <span class="min-w-0 flex-1 truncate">{u.display_name}</span>
                    </button>
                  {/each}
                </div>
              {/if}
            {/if}
          </div>
          <label class="flex w-32 flex-none flex-col gap-1">
            <span class="text-micro text-text-secondary"
              >{t('common.priority')}{#if fieldRequired('priority')}
                {' '}<span class="text-status-reopen">*</span>{/if}</span
            >
            <span class="relative flex">
              <select
                bind:value={form.priority}
                class={SELECT}
                disabled={!!prioritiesError || prioritiesLoading}
                data-testid="new-issue-priority"
              >
                <option value="">{t('common.defaultParen')}</option>
                {#each priorities as p (p.id)}
                  <option value={p.id}>{p.name}</option>
                {/each}
              </select>
              <Icon name="chevron-right" size={13} class={SELECT_CHEVRON} />
            </span>
            {#if prioritiesError}
              <span class="text-micro text-status-reopen">{prioritiesError}</span>
            {/if}
          </label>
        </div>

        <label class="flex flex-col gap-1">
          <span class="text-micro text-text-secondary"
            >{t('common.due')}{#if fieldRequired('duedate')}
              {' '}<span class="text-status-reopen">*</span>{/if}</span
          >
          <input
            bind:value={form.duedate}
            type="date"
            data-testid="new-issue-duedate"
            class="h-control rounded-md border border-border-strong bg-bg-base px-2.5 text-body text-text-primary outline-none focus:border-accent"
          />
        </label>

        <!-- GDK-533: required custom fields this dialog can fill. Same editor
             idioms the form already uses (native select / text input / date
             input) — no new editor kinds; createFieldEditorKind gates what
             appears, everything else stays in the footer sentence. Text-ish
             inputs commit on `input` (every keystroke), like the bound fields
             above commit on their input events — `change` would only fire on
             blur. -->
        {#each fillableRequired as f (f.field_id)}
          {@const kind = createFieldEditorKind(f)}
          <label class="flex flex-col gap-1">
            <span class="text-micro text-text-secondary"
              >{f.name} <span class="text-status-reopen">*</span></span
            >
            {#if kind === 'option'}
              <span class="relative flex">
                <select
                  value={customValues[f.field_id] ?? ''}
                  onchange={(e) => setCustom(f.field_id, e.currentTarget.value)}
                  class={SELECT}
                  data-testid="create-custom-{f.field_id}"
                >
                  <option value="">{t('write.pickValue')}</option>
                  {#each f.options ?? [] as o (o.id)}
                    <option value={o.id}>{o.value}</option>
                  {/each}
                </select>
                <Icon name="chevron-right" size={13} class={SELECT_CHEVRON} />
              </span>
            {:else}
              <input
                value={customValues[f.field_id] ?? ''}
                oninput={(e) => setCustom(f.field_id, e.currentTarget.value)}
                type={kind === 'date' ? 'date' : 'text'}
                inputmode={kind === 'number' ? 'decimal' : undefined}
                data-testid="create-custom-{f.field_id}"
                class="h-control rounded-md border border-border-strong bg-bg-base px-2.5 text-body text-text-primary outline-none focus:border-accent"
              />
            {/if}
          </label>
        {/each}

        <!-- Labels -->
        <div class="relative flex flex-col gap-1">
          <span class="text-micro text-text-secondary"
            >{t('common.labels')}{#if fieldRequired('labels')}
              {' '}<span class="text-status-reopen">*</span>{/if}</span
          >
          <div class="flex min-h-control flex-wrap items-center gap-1 rounded-md border border-border-strong bg-bg-base px-2 py-1">
            {#each form.labels as l (l)}
              <span class="inline-flex items-center gap-1 rounded bg-bg-elevated px-1.5 py-0.5 text-micro text-text-secondary">
                {l}
                <button type="button" onclick={() => removeLabel(l)} class="flex items-center text-text-muted hover:text-status-reopen"><Icon name="x" size={11} /></button>
              </span>
            {/each}
            <input
              bind:value={form.labelInput}
              onkeydown={onLabelKeydown}
              onfocus={() => (labelMenuOpen = true)}
              onblur={() => setTimeout(() => (labelMenuOpen = false), 120)}
              type="text"
              placeholder={form.labels.length ? '' : t('write.addLabelOptional')}
              class="min-w-24 flex-1 bg-transparent text-body text-text-primary outline-none"
            />
          </div>
          {#if labelMenuOpen && labelSuggestions.length > 0}
            <div class="absolute left-0 right-0 top-full z-20 mt-1 max-h-40 overflow-y-auto rounded-lg border border-border-strong bg-bg-elevated py-1 shadow-overlay">
              {#each labelSuggestions as l (l)}
                <button
                  type="button"
                  onclick={() => addLabel(l)}
                  class="flex w-full items-center justify-between gap-2 px-3 py-1 text-left text-body text-text-secondary hover:bg-bg-hover hover:text-text-primary"
                >
                  <span class="min-w-0 flex-1 truncate">{l}</span>
                  {#if labelFreq.get(l)}<span class="flex-none text-micro text-text-muted">{labelFreq.get(l)}</span>{/if}
                </button>
              {/each}
            </div>
          {/if}
        </div>

        {#if form.submitError}
          <p class="whitespace-pre-wrap text-body text-status-reopen" data-testid="new-issue-error">{form.submitError}</p>
        {/if}
        </div>
    {/if}
  </div>
</DialogShell>
