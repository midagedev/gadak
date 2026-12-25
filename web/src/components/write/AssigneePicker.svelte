<script lang="ts">
  /*
   * Assignee display + assign popover (write, local-first + personalized sort).
   *  - Idle: "Assignee [avatar] name" (gray when unassigned). Edit affordance on hover.
   *  - Click → popover. Empty query: local members (with jira_account_id) in personal order:
   *      ① me ② reporter ③ recent ④ same team ⑤ rest (name). Subtle gaps between groups.
   *  - Typing switches to full search (local filter + ≥2-char GET users/, outside-team fallback).
   *  - Assign: local members with jira_account_id call write.assign() immediately; members
   *    without account_id (backend lag etc.) re-resolve via users/ by email/name.
   */
  import { untrack } from 'svelte'
  import { t, collator } from '../../lib/i18n'
  import { EMPTY_VALUE } from '../../lib/chrome'
  import type { IssueLite, JiraUser } from '../../lib/types'
  import { ApiError, searchUsersFor } from '../../lib/api'
  import {
    groupedAssigneeCands,
    resolveAssigneeCand,
    typedAssigneeCands,
    type AssigneeCand,
  } from '../../lib/assignee-cands'
  import { createUserSearch } from '../../lib/user-search.svelte'
  import { can, isHostedDemo } from '../../lib/config'
  import { issues } from '../../stores/issues.svelte'
  import { write } from '../../stores/write.svelte'
  import { me } from '../../stores/me.svelte'
  import { recentOf } from '../../lib/recency'
  import { ESC_TIER, isEscapeKey, onEscape, onOutsideClick } from '../../lib/dom-actions'
  import { DETAIL_TESTID } from '../../lib/commands'
  import { asKeyTarget } from '../../lib/key-targets'
  // The list's Avatar: a person wears the same name-derived color here that
  // they wear in every row behind this popover.
  import Avatar from '../list/Avatar.svelte'

  /** bare: no inline label — the caller's <dt> names the row (GDK-1337). */
  let { issue, bare = false }: { issue: IssueLite; bare?: boolean } = $props()

  /** Mounted per issue ({#key} in IssueFields): a pick that has to look the
   *  person up first still assigns the issue it was made on. */
  const key = untrack(() => issue.issue_key)

  let open = $state(false)
  let query = $state('')
  let busy = $state(false)

  const userSearch = createUserSearch(() => query, {
    debounceMs: 250,
    minLength: 2,
    search: (q) => searchUsersFor(key, q),
    onError: (e) => {
      if (e instanceof ApiError && e.code === 'credential_required') {
        close()
        write.openSettings()
      }
    },
  })
  // Template keeps `searching` / derived reads of server results.
  const searching = $derived(userSearch.searching)
  const serverUsers = $derived(userSearch.results)
  let inputEl: HTMLInputElement | null = $state(null)
  let triggerEl: HTMLButtonElement | null = $state(null)
  let rootEl: HTMLDivElement | null = $state(null)

  const hasAssignee = $derived(Boolean(issue.assignee_id || issue.assignee || issue.assignee_email))

  const meMember = $derived(me.identified && me.email ? issues.members.get(me.email) : undefined)

  /** Personalized groups (no query). Subtle gaps = "quiet suggestions". */
  const groups = $derived.by(() =>
    groupedAssigneeCands({
      members: issues.members.values(),
      me: meMember,
      context: {
        reporter:
          issues.memberOfAccountId(issue.reporter_id) ?? issues.memberOf(issue.reporter_email),
        teamGroup: issue.team_group,
      },
      recentAccountIds: recentOf('assignee'),
      assignToMeLabel: t('write.assignToMe'),
      compare: (a, b) => collator().compare(a, b),
    }),
  )

  /** Search mode (typing): flat candidates = local filter + server fallback. */
  const typed = $derived.by(() =>
    typedAssigneeCands({
      query,
      members: issues.members.values(),
      serverUsers,
    }),
  )

  function close() {
    // A closed picker hands focus back to its trigger, as dialogs do to their
    // opener (focus-trap) — but only when the picker still holds it, so
    // closing on an outside click never steals focus from where the user
    // moved it.
    if (rootEl?.contains(document.activeElement)) triggerEl?.focus()
    open = false
  }

  // Menu-tier claim on the Esc stack (GDK-1565): the picker outranks the
  // surface it sits on, and acting spends the key so the detail panel keeps
  // its own Esc. The delegated onkeydown below is the same handler one
  // phase early — it sees the key while it still walks the picker, where its
  // stopPropagation shields the shell keymap without the tier's help.
  function onEsc(e: KeyboardEvent) {
    if (!isEscapeKey(e) || !open) return
    e.preventDefault()
    e.stopPropagation()
    close()
  }

  async function openPicker() {
    if (!(await write.ensureWritableFor(key))) return
    open = true
    query = ''
    queueMicrotask(() => inputEl?.focus())
  }

  async function doAssign(user: JiraUser | null) {
    busy = true
    const ok = await write.assign(key, user)
    busy = false
    if (ok) close()
  }

  async function pickCand(c: AssigneeCand) {
    if (issue.source === 'linear') {
      const q = (c.email || c.display_name).trim()
      busy = true
      let match: JiraUser | undefined
      try {
        const res = await searchUsersFor(key, q)
        match =
          res.users.find(
            (u) => u.email && c.email && u.email.toLowerCase() === c.email.toLowerCase(),
          ) ?? res.users[0]
      } catch {
        write.toast(t('write.assignSpecifyFailed'), 'error')
        busy = false
        return
      }
      busy = false
      if (!match) {
        write.toast(t('write.userNotFound'), 'error')
        return
      }
      return doAssign(match)
    }
    if (c.account_id) {
      const resolved = await resolveAssigneeCand(c)
      if (!resolved.ok) return
      return doAssign(resolved.user)
    }
    // Local member without account_id → resolve via email/name then assign (fallback)
    busy = true
    const resolved = await resolveAssigneeCand(c)
    if (!resolved.ok) {
      write.toast(
        resolved.reason === 'not-found' ? t('write.userNotFound') : t('write.assignSpecifyFailed'),
        'error',
      )
      busy = false
      return
    }
    busy = false
    return doAssign(resolved.user)
  }

  const isSearching = $derived(query.trim().length > 0)
</script>

{#snippet candRow(c: AssigneeCand)}
  <button
    type="button"
    onclick={() => pickCand(c)}
    disabled={busy}
    class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-body text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-50"
  >
    <!-- One 20px circle whichever branch renders: a 16px circle could not hold a
         legible initial, and the three branches have to line up in one column. -->
    {#if c.member}
      <Avatar name={c.display_name} email={c.email} size={20} />
    {:else if c.avatar_url}
      <img src={c.avatar_url} alt={c.display_name} class="h-5 w-5 flex-none rounded-full object-cover" loading="lazy" />
    {:else}
      <span class="flex h-5 w-5 flex-none items-center justify-center rounded-full bg-bg-active text-micro text-text-secondary">{c.display_name.slice(0, 1)}</span>
    {/if}
    <span class="min-w-0 flex-1 truncate {c.label ? 'text-text-primary' : ''}">{c.label ?? c.display_name}</span>
    {#if c.email}<span class="flex-none text-micro text-text-muted">{c.email.split('@')[0]}</span>{/if}
  </button>
{/snippet}

<!-- Outside click closes. The boundary is this root rather than the panel
     below, so the trigger counts as inside — otherwise the mousedown that
     closes and the click that reopens would cancel each other out. -->
<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
  class="relative flex items-center gap-1.5"
  bind:this={rootEl}
  onkeydown={onEsc}
  use:onEscape={{ handler: onEsc, priority: ESC_TIER.menu, label: 'assignee-picker' }}
  use:onOutsideClick={{ handler: close, enabled: open }}
>
  {#if !bare}<span class="w-12 flex-none text-text-muted">{t('write.assigneeLabel')}</span>{/if}
  <button
    type="button"
    onclick={openPicker}
    bind:this={triggerEl}
    use:asKeyTarget={DETAIL_TESTID.assignee}
    data-testid={DETAIL_TESTID.assignee}
    class="group flex items-center gap-1.5 rounded-md px-1 py-0.5 text-left transition-colors hover:bg-bg-hover"
    title={can('issueWrite') || isHostedDemo() ? t('write.changeAssignee') : (issue.assignee ?? t('common.unassigned'))}
    aria-expanded={open}
    disabled={busy}
  >
    {#if hasAssignee}
      <Avatar name={issue.assignee} email={issue.assignee_email} accountId={issue.assignee_id} size={16} />
      <span class="text-text-secondary">{issue.assignee ?? issue.assignee_email}</span>
    {:else}
      <span class={EMPTY_VALUE}>{t('common.unassigned')}</span>
    {/if}
    <svg
      width="9"
      height="9"
      viewBox="0 0 10 10"
      fill="none"
      aria-hidden="true"
      class="text-text-muted opacity-0 transition-opacity group-hover:opacity-100"
    >
      <path d="M2.5 4l2.5 2.5L7.5 4" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  </button>

  {#if open}
    <div
      class="anim-enter absolute left-12 top-full z-30 mt-1 w-64 rounded-lg border border-border-strong bg-bg-elevated shadow-overlay"
      role="dialog"
      aria-label={t('write.pickAssignee')}
    >
      <div class="border-b border-border-subtle p-2">
        <input
          bind:this={inputEl}
          bind:value={query}
          type="text"
          placeholder={t('write.searchNameEmail')}
          class="h-control-sm w-full rounded border border-border-strong bg-bg-base px-2 text-body text-text-primary outline-none focus:border-accent"
        />
      </div>
      <div class="max-h-72 overflow-y-auto py-1">
        <!-- Unassign -->
        <button
          type="button"
          onclick={() => doAssign(null)}
          disabled={busy}
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-body text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-50"
        >
          <span class="flex h-5 w-5 flex-none items-center justify-center rounded-full border border-dashed border-border-strong text-micro">–</span>
          {t('common.unassigned')}
        </button>

        {#if isSearching}
          <!-- Search mode: flat list -->
          {#each typed as c (c.key)}
            {@render candRow(c)}
          {/each}
          {#if searching}
            <div class="px-3 py-1.5 text-micro text-text-muted">{t('common.searching')}</div>
          {:else if typed.length === 0}
            <div class="px-3 py-1.5 text-micro text-text-muted">{t('common.noResults')}</div>
          {/if}
        {:else}
          <!-- Personalized groups: subtle gaps between groups -->
          {#each groups as g, gi (gi)}
            <div class={gi > 0 ? 'mt-1 border-t border-border-subtle pt-1' : ''}>
              {#each g as c (c.key)}
                {@render candRow(c)}
              {/each}
            </div>
          {/each}
          {#if groups.length === 0}
            <div class="px-3 py-1.5 text-micro text-text-muted">{t('write.typeToSearch')}</div>
          {/if}
        {/if}
      </div>
    </div>
  {/if}
</div>
