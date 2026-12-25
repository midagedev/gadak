<script lang="ts">
  /*
   * Inline field editor (write, local-first). Kind branching lives here only.
   *  - option        : single select (+ clear "none").
   *  - option-array / multi_option / version_array / component_array : multi checkbox + Apply.
   *  - user          : local members (personalized sort) + ≥2-char server search (+ clear).
   *  - text / number : inline input; Enter/blur commits; Esc cancels.
   *  - date          : the same, and a day picked with the mouse commits at once
   *                    (+ clear). field=duedate uses PUT /duedate/.
   *  - parent        : local issue-key typeahead from issues.allIssues (+ clear).
   *  - On pick: write.setField / setDuedate optimistic; failure rolls back.
   * Falls back to read-only when editmeta is missing (not editable / no credential),
   * except the system duedate row which has its own endpoint.
   */
  import { onDestroy, untrack } from 'svelte'
  import { t, collator } from '../../lib/i18n'
  import { calendarDay } from '../../lib/calendar'
  import type { EditMetaOption, IssueLite, Member } from '../../lib/types'
  import { createUserSearch } from '../../lib/user-search.svelte'
  import { issues } from '../../stores/issues.svelte'
  import { write } from '../../stores/write.svelte'
  import { me } from '../../stores/me.svelte'
  import { can } from '../../lib/config'
  import { ESC_TIER, isEscapeKey, onEscape, onOutsideClick } from '../../lib/dom-actions'
  import Avatar from '../list/Avatar.svelte'
  import Icon from '../ui/Icon.svelte'

  export type EditorKind =
    | 'option'
    | 'user'
    | 'version_array'
    | 'component_array'
    | 'multi_option'
    | 'option-array'
    | 'text'
    | 'number'
    | 'date'
    | 'parent'

  let {
    issue,
    field,
    kind,
    values,
  }: {
    issue: IssueLite
    field: string
    kind: EditorKind
    values: string[]
  } = $props()

  /** Mounted per issue ({#key} in IssueFields): `key` holds for its lifetime. */
  const key = untrack(() => issue.issue_key)

  let open = $state(false)
  let busy = $state(false)
  let inputEl = $state<HTMLInputElement | null>(null)
  let triggerEl = $state<HTMLButtonElement | null>(null)
  let menuEl = $state<HTMLDivElement | null>(null)
  let rootEl = $state<HTMLDivElement | null>(null)
  let draftText = $state('')
  /** The value the edit started from. */
  let from = ''
  /** Chromium fires `change` on every keystroke that completes a date, so a
   *  typed one waits for Enter or for leaving (GDK-2215). */
  let typed = false
  /** Not $state: a teardown reads those as they were before it, and the blur
   *  and the destroy of one edit would both save. */
  let saving = false
  let menuTop = $state(0)
  let menuLeft = $state(0)

  function placeMenu() {
    const r = triggerEl?.getBoundingClientRect()
    if (!r) return
    menuTop = r.bottom + 4
    menuLeft = r.left
  }

  /** Lift the menu onto document.body so a transformed/overflow ancestor
   *  cannot trap its stacking context under the next detail section. */
  function portal(node: HTMLElement) {
    document.body.appendChild(node)
    return {
      destroy() {
        node.remove()
      },
    }
  }

  function close() {
    // A closed picker hands focus back to its trigger, as dialogs do to their
    // opener (focus-trap) — but only when the picker still holds it, so
    // closing on an outside click never steals focus from where the user
    // moved it. The menu is portaled to document.body, so "inside this
    // picker" spans two subtrees: the root (trigger) and the menu.
    const active = document.activeElement
    // Closed first: the focus call blurs the input, and a blur saves.
    open = false
    if (rootEl?.contains(active) || menuEl?.contains(active)) triggerEl?.focus()
  }

  // Menu-tier claim on the Esc stack (GDK-1565): the open editor outranks
  // the surface it sits on, and acting spends the key so the detail panel
  // keeps its own Esc. The menu is portaled to document.body, so onkeydown
  // rides BOTH containers a focused Esc can walk — the root (trigger) and
  // the menu itself.
  function onEsc(e: KeyboardEvent) {
    if (!isEscapeKey(e) || !open) return
    e.preventDefault()
    e.stopPropagation()
    close()
  }

  // Outside click lives on the same action the other pickers use, with the
  // portaled menu as a second "inside" node (onOutsideClick's alsoInside —
  // GDK-1585). By reference, never by a global selector: the same testid
  // mounted twice (two editors open at once) would have a selector answer
  // for the other one's menu.

  let query = $state('')
  let parentQuery = $state('')
  const userSearch = createUserSearch(() => query, {
    debounceMs: 180,
    minLength: 2,
  })
  const serverUsers = $derived(userSearch.results)
  const searching = $derived(userSearch.searching)

  let draft = $state<Set<string>>(new Set())
  /** The selection the multi editor opened with: the save sends the difference. */
  let opened = new Set<string>()
  let vquery = $state('')

  const isMulti = $derived(
    kind === 'version_array' ||
      kind === 'component_array' ||
      kind === 'multi_option' ||
      kind === 'option-array',
  )
  const isScalar = $derived(kind === 'text' || kind === 'number' || kind === 'date')
  const isSystemDue = $derived(field === 'duedate')

  const versionOptions = $derived.by<EditMetaOption[]>(() => {
    const q = vquery.trim().toLowerCase()
    const filtered = q ? options.filter((o) => o.value.toLowerCase().includes(q)) : options
    return [...filtered].sort((a, b) => {
      const sa = draft.has(a.id) ? 0 : 1
      const sb = draft.has(b.id) ? 0 : 1
      if (sa !== sb) return sa - sb
      return b.value.localeCompare(a.value)
    })
  })

  const meta = $derived(write.editFieldMeta(key, field))
  const options = $derived<EditMetaOption[]>(meta?.options ?? [])

  function resultClass(value: string): string {
    const v = value.toLowerCase()
    if (v === 'pass') return 'bg-status-done/15 text-status-done'
    if (v === 'fail') return 'bg-status-reopen/15 text-status-reopen'
    return 'bg-bg-elevated text-text-secondary'
  }
  const chipClass = (v: string) =>
    field === 'development_test_result' ? resultClass(v) : 'bg-bg-elevated text-text-secondary'

  function chipLabel(v: string): string {
    if (kind === 'date') return calendarDay(v, 'date') ?? v
    return v
  }

  function parseNumberInput(raw: string): string | null | 'invalid' {
    const s = raw.trim()
    if (!s) return null
    if (!/^-?\d+(\.\d+)?$/.test(s)) return 'invalid'
    return s
  }

  async function toggle() {
    if (open) {
      close()
      return
    }
    if (!isSystemDue && !(await write.ensureEditMeta(key))) return
    if (!isSystemDue && !write.editFieldMeta(key, field)) return
    query = ''
    vquery = ''
    parentQuery = ''
    draftText = from = values[0] ?? ''
    typed = false
    if (isMulti) {
      opened = new Set(currentSelectedIds())
      draft = new Set(opened)
    }
    open = true
    queueMicrotask(() => {
      placeMenu()
      if (kind === 'user' || kind === 'parent' || isMulti || isScalar) inputEl?.focus()
    })
  }

  async function pickOption(opt: EditMetaOption | null) {
    busy = true
    const ok = await write.setField(key, field, opt ? opt.id : null, {
      [field]: opt ? opt.value : null,
    } as Partial<IssueLite>)
    busy = false
    if (ok) close()
  }

  function currentSelectedIds(): string[] {
    const byName = new Map(options.map((o) => [o.value, o.id]))
    return values.map((n) => byName.get(n)).filter((x): x is string => !!x)
  }

  function toggleVersion(id: string) {
    const next = new Set(draft)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    draft = next
  }

  async function applyMulti() {
    const ids = [...draft]
    const add = ids.filter((id) => !opened.has(id))
    const remove = [...opened].filter((id) => !draft.has(id))
    if (!add.length && !remove.length) {
      close()
      return
    }
    const names = options.filter((o) => draft.has(o.id)).map((o) => o.value)
    busy = true
    const ok = await write.setField(
      key,
      field,
      ids,
      { [field]: names } as Partial<IssueLite>,
      { add, remove },
    )
    busy = false
    if (ok) close()
  }

  interface Cand {
    account_id: string
    display_name: string
    email: string | null
    avatar_url?: string | null
    label?: string
  }

  const meMember = $derived(me.identified && me.email ? issues.members.get(me.email) : undefined)
  const reporterMember = $derived(
    issues.memberOfAccountId(issue.reporter_id) ?? issues.memberOf(issue.reporter_email),
  )

  const localCands = $derived.by<Cand[]>(() => {
    const withId = [...issues.members.values()].filter((m) => m.jira_account_id)
    const byName = (a: Member, b: Member) =>
      collator().compare(a.display_name || a.name, b.display_name || b.name)
    const seen = new Set<string>()
    const out: Cand[] = []
    const push = (m: Member | undefined, label?: string) => {
      if (!m || !m.jira_account_id || seen.has(m.jira_account_id)) return
      seen.add(m.jira_account_id)
      out.push({
        account_id: m.jira_account_id,
        display_name: m.display_name || m.name,
        email: m.email,
        label,
      })
    }
    push(meMember, t('common.me'))
    push(reporterMember, t('qaEditor.reporter'))
    for (const m of withId.sort(byName)) push(m)
    return out
  })

  const cands = $derived.by<Cand[]>(() => {
    const q = query.trim().toLowerCase()
    const base = q
      ? localCands.filter(
          (c) =>
            c.display_name.toLowerCase().includes(q) || (c.email ?? '').toLowerCase().includes(q),
        )
      : localCands
    if (!q) return base.slice(0, 40)
    const seen = new Set(base.map((c) => c.account_id))
    const merged = [...base]
    for (const u of serverUsers) {
      if (u.account_id && !seen.has(u.account_id)) {
        merged.push({
          account_id: u.account_id,
          display_name: u.display_name,
          email: u.email || null,
          avatar_url: u.avatar_url,
        })
      }
    }
    return merged.slice(0, 40)
  })

  function userSelected(c: Cand): boolean {
    if (field === 'development_test_assignee') {
      return c.email != null && c.email === issue.development_test_assignee_email
    }
    return values.includes(c.display_name)
  }

  async function pickUser(c: Cand | null) {
    busy = true
    const patch: Partial<IssueLite> =
      field === 'development_test_assignee'
        ? {
            development_test_assignee: c ? c.display_name : null,
            development_test_assignee_email: c ? c.email : null,
          }
        : ({ [field]: c ? c.display_name : null } as Partial<IssueLite>)
    const ok = await write.setField(key, field, c ? c.account_id : null, patch)
    busy = false
    if (ok) close()
  }

  /** The typed value: null clears, undefined is not a value of this kind. */
  function scalarValue(): string | null | undefined {
    if (kind === 'number') {
      const parsed = parseNumberInput(draftText)
      return parsed === 'invalid' ? undefined : parsed
    }
    if (kind === 'date') {
      // Half a date reads as '' with badInput, and in an empty field it fires
      // no input event; half a year reads as 0002.
      if (inputEl?.validity.badInput) return undefined
      if (draftText && Number(draftText.slice(0, 4)) < 1000) return undefined
      return draftText || null
    }
    return draftText.trim() === '' ? null : draftText
  }

  /** Enter keeps an editor open that holds no value yet; `leaving` cannot. */
  async function commitScalar(leaving = false) {
    if (saving) return
    const next = scalarValue()
    if (next === undefined) {
      write.toast(t('fieldEditor.notSaved'), 'info')
      if (leaving) close()
      return
    }
    if ((next ?? '') === from) {
      close()
      return
    }
    saving = busy = true
    const ok = isSystemDue
      ? await write.setDuedate(key, next)
      : await write.setField(key, field, next, { [field]: next } as Partial<IssueLite>)
    saving = busy = false
    if (ok) close()
  }

  /** Clicking elsewhere saves a typed value, as the blur does. */
  function leave() {
    if (isScalar) void commitScalar(true)
    else close()
  }

  function onScalarBlur(e: FocusEvent) {
    // Tab to "none" stays in the editor; another window or the browser's own
    // calendar takes the focus without anybody leaving.
    if (!open || menuEl?.contains(e.relatedTarget as Node | null)) return
    if (kind === 'date' && document.activeElement === inputEl) return
    void commitScalar(true)
  }

  // Leaving the issue is leaving the field: the value goes to `key`.
  onDestroy(() => {
    if (open && isScalar) void commitScalar(true)
  })

  async function clearDate() {
    saving = busy = true
    const ok = isSystemDue
      ? await write.setDuedate(key, null)
      : await write.setField(key, field, null, { [field]: null } as Partial<IssueLite>)
    saving = busy = false
    if (ok) close()
  }

  function onScalarKeydown(e: KeyboardEvent) {
    if (e.key === 'Enter') {
      e.preventDefault()
      void commitScalar()
    } else if (e.key !== 'Tab' && !e.altKey) {
      typed = true
    }
  }

  const parentCands = $derived.by(() => {
    if (kind !== 'parent') return []
    const q = parentQuery.trim().toLowerCase()
    const self = issue.issue_key
    const out: IssueLite[] = []
    for (const it of issues.allIssues) {
      if (it.issue_key === self) continue
      if (q) {
        const keyHit = it.issue_key.toLowerCase().startsWith(q)
        const summaryHit = (it.summary ?? '').toLowerCase().startsWith(q)
        if (!keyHit && !summaryHit) continue
      }
      out.push(it)
      if (out.length >= 8) break
    }
    return out
  })

  function isSelfParent(raw: string): boolean {
    return raw.trim().toUpperCase() === issue.issue_key.toUpperCase()
  }

  async function pickParent(raw: string | null) {
    const next = raw == null ? null : raw.trim() === '' ? null : raw.trim()
    if (next && isSelfParent(next)) {
      write.toast(t('fieldEditor.parentSelf'), 'error')
      return
    }
    const current = values[0] ?? ''
    if ((next ?? '') === current) {
      close()
      return
    }
    busy = true
    const ok = await write.setField(key, field, next, { parent_key: next })
    busy = false
    if (ok) close()
  }

  function onParentKeydown(e: KeyboardEvent) {
    if (e.key !== 'Enter') return
    e.preventDefault()
    const next = parentQuery.trim()
    if (!next) return
    void pickParent(next)
  }

  // GDK-1152: a field edit is an issue write — ask the origin, not identity
  // (empty on built-in/paired/linear even though all three write fine).
  const canEdit = $derived(can('issueWrite'))
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
  class="relative inline-block w-full"
  bind:this={rootEl}
  onkeydown={onEsc}
  use:onEscape={{ handler: onEsc, priority: ESC_TIER.menu, label: 'field-editor' }}
  use:onOutsideClick={{ handler: leave, enabled: open, alsoInside: () => menuEl }}
>
  <button
    type="button"
    bind:this={triggerEl}
    onclick={toggle}
    class="group flex w-full min-w-0 items-center gap-1 rounded px-1 -mx-1 py-0.5 text-left transition-colors hover:bg-bg-hover"
    aria-haspopup="listbox"
    aria-expanded={open}
    data-testid="field-editor-trigger"
    title={canEdit ? t('common.change') : undefined}
  >
    {#if values.length === 0}
      <span class="text-text-muted">{t('qaEditor.none')}</span>
    {:else}
      <span class="flex min-w-0 flex-wrap gap-1">
        <!-- Keyed by position, not by the value: the same display name can
             appear twice (#117, see IssueFields). -->
        {#each values as v, i (i)}
          <span class="max-w-full break-words rounded px-1.5 py-0.5 {chipClass(v)}">{chipLabel(v)}</span>
        {/each}
      </span>
    {/if}
    <svg
      width="9"
      height="9"
      viewBox="0 0 10 10"
      fill="none"
      aria-hidden="true"
      class="ml-auto flex-none text-text-muted opacity-0 transition-opacity group-hover:opacity-100"
    >
      <path
        d="M2.5 4l2.5 2.5L7.5 4"
        stroke="currentColor"
        stroke-width="1.3"
        stroke-linecap="round"
        stroke-linejoin="round"
      />
    </svg>
  </button>

  {#if open}
    <div
      bind:this={menuEl}
      use:portal
      onkeydown={onEsc}
      tabindex="-1"
      class="anim-enter fixed z-40 max-h-72 w-60 overflow-y-auto rounded-lg border border-border-strong bg-bg-elevated py-1 shadow-overlay"
      style="top: {menuTop}px; left: {menuLeft}px"
      role="listbox"
      data-testid="field-editor-menu"
    >
      {#if kind === 'option'}
        <button
          type="button"
          role="option"
          aria-selected={values.length === 0}
          onclick={() => pickOption(null)}
          disabled={busy}
          class="flex w-full items-center px-3 py-1.5 text-left text-body text-text-muted transition-colors hover:bg-bg-hover focus:bg-bg-hover focus:outline-none disabled:opacity-50"
        >
          {t('qaEditor.none')}
        </button>
        {#each options as opt (opt.id)}
          {@const selected = values.includes(opt.value)}
          <button
            type="button"
            role="option"
            aria-selected={selected}
            onclick={() => pickOption(opt)}
            disabled={busy}
            class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-body transition-colors hover:bg-bg-hover focus:bg-bg-hover focus:outline-none disabled:opacity-50 {selected
              ? 'text-text-primary'
              : 'text-text-secondary'}"
          >
            <span class="min-w-0 flex-1 truncate">{opt.value}</span>
            {#if selected}<Icon name="check" size={13} class="text-accent" />{/if}
          </button>
        {/each}
      {:else if isMulti}
        {#if options.length === 0}
          <div class="px-3 py-2 text-micro text-text-muted">
            {kind === 'version_array' ? t('qaEditor.noVersions') : t('fieldEditor.noOptions')}
          </div>
        {:else}
          <div class="px-2 pb-1">
            <input
              bind:this={inputEl}
              bind:value={vquery}
              type="text"
              placeholder={kind === 'version_array'
                ? t('qaEditor.searchVersion')
                : t('fieldEditor.searchOptions')}
              class="w-full rounded border border-border-subtle bg-bg-base px-2 py-1 text-body text-text-primary placeholder:text-text-muted focus:border-accent focus:outline-none"
            />
          </div>
          <div class="max-h-52 overflow-y-auto">
            {#each versionOptions as opt (opt.id)}
              {@const checked = draft.has(opt.id)}
              <button
                type="button"
                onclick={() => toggleVersion(opt.id)}
                disabled={busy}
                class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-body transition-colors hover:bg-bg-hover focus:bg-bg-hover focus:outline-none disabled:opacity-50 {checked
                  ? 'text-text-primary'
                  : 'text-text-secondary'}"
              >
                <span
                  class="flex h-3.5 w-3.5 flex-none items-center justify-center rounded-sm border {checked
                    ? 'border-accent bg-accent text-white'
                    : 'border-border-subtle'}"
                >
                  {#if checked}<Icon name="check" size={10} />{/if}
                </span>
                <span class="min-w-0 flex-1 truncate">{opt.value}</span>
              </button>
            {/each}
            {#if versionOptions.length === 0}
              <div class="px-3 py-1.5 text-micro text-text-muted">{t('common.noResults')}</div>
            {/if}
          </div>
          <div class="mt-1 flex items-center justify-end gap-2 border-t border-border-subtle px-2 pt-1.5">
            <button
              type="button"
              onclick={close}
              disabled={busy}
              class="rounded px-2 py-1 text-micro text-text-muted hover:bg-bg-hover disabled:opacity-50"
            >
              {t('common.cancel')}
            </button>
            <button
              type="button"
              onclick={applyMulti}
              disabled={busy}
              class="rounded bg-accent px-2 py-1 text-micro font-medium text-white hover:opacity-90 disabled:opacity-50"
            >
              {t('common.apply')}
            </button>
          </div>
        {/if}
      {:else if kind === 'user'}
        <div class="px-2 pb-1">
          <input
            bind:this={inputEl}
            bind:value={query}
            type="text"
            placeholder={t('write.searchNameEmail')}
            class="w-full rounded border border-border-subtle bg-bg-base px-2 py-1 text-body text-text-primary placeholder:text-text-muted focus:border-accent focus:outline-none"
          />
        </div>
        <button
          type="button"
          onclick={() => pickUser(null)}
          disabled={busy}
          class="flex w-full items-center px-3 py-1.5 text-left text-body text-text-muted transition-colors hover:bg-bg-hover focus:bg-bg-hover focus:outline-none disabled:opacity-50"
        >
          {t('qaEditor.clearAssignee')}
        </button>
        {#each cands as c (c.account_id)}
          <button
            type="button"
            role="option"
            aria-selected={userSelected(c)}
            onclick={() => pickUser(c)}
            disabled={busy}
            class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-body text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary focus:bg-bg-hover focus:outline-none disabled:opacity-50"
          >
            <Avatar email={c.email ?? null} name={c.display_name} size={18} />
            <span class="min-w-0 flex-1 truncate">{c.display_name}</span>
            {#if c.label}<span class="flex-none text-micro text-text-muted">{c.label}</span>{/if}
          </button>
        {/each}
        {#if searching}
          <div class="px-3 py-1.5 text-micro text-text-muted">{t('common.searching')}</div>
        {:else if cands.length === 0}
          <div class="px-3 py-1.5 text-micro text-text-muted">{t('common.noResults')}</div>
        {/if}
      {:else if isScalar}
        <div class="px-2 py-1">
          {#if kind === 'date'}
            <input
              bind:this={inputEl}
              bind:value={draftText}
              type="date"
              disabled={busy}
              data-testid="field-editor-date"
              class="w-full rounded border border-border-subtle bg-bg-base px-2 py-1 text-body text-text-primary focus:border-accent focus:outline-none disabled:opacity-50"
              onkeydown={onScalarKeydown}
              onpointerdown={() => (typed = false)}
              onchange={() => {
                if (!typed) void commitScalar()
              }}
              onblur={onScalarBlur}
            />
            <button
              type="button"
              onmousedown={(e) => e.preventDefault()}
              onclick={() => void clearDate()}
              disabled={busy}
              data-testid="field-editor-date-clear"
              class="mt-1 flex w-full items-center px-1 py-1 text-left text-body text-text-muted transition-colors hover:bg-bg-hover disabled:opacity-50"
            >
              {t('qaEditor.none')}
            </button>
          {:else}
            <input
              bind:this={inputEl}
              bind:value={draftText}
              type="text"
              inputmode={kind === 'number' ? 'decimal' : 'text'}
              disabled={busy}
              data-testid="field-editor-text"
              class="w-full rounded border border-border-subtle bg-bg-base px-2 py-1 text-body text-text-primary focus:border-accent focus:outline-none disabled:opacity-50"
              onkeydown={onScalarKeydown}
              onblur={onScalarBlur}
            />
          {/if}
        </div>
      {:else if kind === 'parent'}
        <div class="px-2 pb-1">
          <input
            bind:this={inputEl}
            bind:value={parentQuery}
            type="text"
            placeholder={t('fieldEditor.searchOptions')}
            disabled={busy}
            data-testid="field-editor-parent"
            class="w-full rounded border border-border-subtle bg-bg-base px-2 py-1 text-body text-text-primary placeholder:text-text-muted focus:border-accent focus:outline-none disabled:opacity-50"
            onkeydown={onParentKeydown}
          />
        </div>
        <button
          type="button"
          onclick={() => void pickParent(null)}
          disabled={busy}
          data-testid="field-editor-parent-clear"
          class="flex w-full items-center px-3 py-1.5 text-left text-body text-text-muted transition-colors hover:bg-bg-hover focus:bg-bg-hover focus:outline-none disabled:opacity-50"
        >
          {t('qaEditor.none')}
        </button>
        {#each parentCands as it (it.issue_key)}
          <button
            type="button"
            role="option"
            aria-selected={values[0] === it.issue_key}
            onclick={() => void pickParent(it.issue_key)}
            disabled={busy}
            class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-body text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary focus:bg-bg-hover focus:outline-none disabled:opacity-50"
          >
            <span class="flex-none font-mono">{it.issue_key}</span>
            {#if it.summary}
              <span class="min-w-0 flex-1 truncate">{it.summary}</span>
            {/if}
          </button>
        {/each}
        {#if parentCands.length === 0}
          <div class="px-3 py-1.5 text-micro text-text-muted">{t('common.noResults')}</div>
        {/if}
      {/if}
    </div>
  {/if}
</div>
