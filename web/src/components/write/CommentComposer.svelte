<script lang="ts">
  /*
   * Comment composer (write). Anchored under the comments section.
   *  - Auto-height textarea; ⌘/Ctrl+Enter to submit.
   *  - @mention autocomplete: token after '@' searches Jira users → insert `@DisplayName`
   *      and record account_id in mentions (backend turns it into an ADF mention).
   *  - Attachments: button/paste/drop upload → preview chips → inline embed in body.
   *  - Reply: effect consumes write.replyRequest (insert author mention).
   *  - Submit via write.submitComment() optimistic; the text itself, its mentions and
   *      files belong to the issue's draft (stores/comment-draft), not to this component.
   */
  import { t } from '../../lib/i18n'
  import { onDestroy, onMount, tick } from 'svelte'
  import { ESC_TIER, isEscapeKey, onEscape } from '../../lib/dom-actions'
  import { issueDraft } from '../../stores/comment-draft.svelte'
  import { write } from '../../stores/write.svelte'
  import { me } from '../../stores/me.svelte'
  import { createUserSearch } from '../../lib/user-search.svelte'
  import type { CommentPostOptions, JiraUser } from '../../lib/types'
  import { can, config, isHostedDemo, originWritable } from '../../lib/config'
  import { isJiraFamily } from '../../lib/workspace'
  import { commentReady } from '../../lib/comment-ready'
  import { DETAIL_TESTID } from '../../lib/commands'
  import { asKeyTarget } from '../../lib/key-targets'
  import Icon from '../ui/Icon.svelte'
  import CommentSubmitFooter from './CommentSubmitFooter.svelte'
  import AdfContent from '../detail/AdfContent.svelte'
  import { previewMarkdown } from '../../lib/api'
  import type { AdfNode } from '../../lib/types'

  /** Mounted per issue ({#key} where the issue can change under it).
   *  onsubmitted fires after a comment commits — the quick-comment dialog closes on it. */
  let { issueKey, onsubmitted }: { issueKey: string; onsubmitted?: () => void } = $props()

  const draft = $derived(issueDraft(issueKey))
  const busy = $derived(draft.sending !== null)
  $effect(() => draft.hold())
  $effect(() => draft.save())
  let mounted = true
  onMount(autosize)
  onDestroy(() => (mounted = false))

  /* ── Restriction (GDK-528) ──
   * Jira-family origins only: the built-in and Linear origins have no comment
   * visibility, so they draw nothing. The branch asks the origin type the
   * server stated — never identity or workspace kind (GDK-1152). An untouched
   * control set is a public comment: submit then sends the exact pre-GDK-528
   * body (api.postComment omits unset keys). */
  const canRestrict = $derived(isJiraFamily(config().originType))
  /** A chosen kind with no name cannot be sent (the server refuses it) and
   *  must not be silently dropped either — dropping would post a comment the
   *  writer believes is restricted. Submit waits; the hint says why. */
  const restrictionIncomplete = $derived(
    canRestrict && draft.visibilityKind !== '' && !draft.visibilityValue.trim(),
  )

  let ta: HTMLTextAreaElement | null = $state(null)
  let fileInput: HTMLInputElement | null = $state(null)

  /** Parents bind this instance (DetailPanel Esc, QuickComment open) instead of a global testid lookup. */
  export function composerEl(): HTMLTextAreaElement | null {
    return ta
  }
  let dragOver = $state(false)
  // GDK-462: one Esc already spent on this draft (blur, or unfocused consume).
  let escConsumed = $state(false)

  /* ── Mention autocomplete ── */
  let mOpen = $state(false)
  let mStart = $state(-1) // index of '@' in body
  let mQuery = $state('') // drives createUserSearch; set from onInput
  let mIndex = $state(0)

  const mentionSearch = createUserSearch(() => mQuery, {
    debounceMs: 180,
    minLength: 1,
    onResults: () => {
      mIndex = 0
    },
  })
  // Preserve prior filter: active users with account_id, top 8.
  const mResults = $derived(
    mentionSearch.results.filter((u) => u.active && u.account_id).slice(0, 8),
  )

  function autosize() {
    if (!ta) return
    ta.style.height = 'auto'
    ta.style.height = `${Math.min(ta.scrollHeight, 200)}px`
  }

  function closeMention() {
    mOpen = false
    mStart = -1
    mQuery = ''
    mIndex = 0
  }

  /** Active '@token' relative to the caret; null if none. */
  function detectMention(): { start: number; query: string } | null {
    if (!ta) return null
    const cur = ta.selectionStart ?? draft.text.length
    const before = draft.text.slice(0, cur)
    const at = before.lastIndexOf('@')
    if (at === -1) return null
    // '@' must be at start or after whitespace (avoid email a@b false positives).
    if (at > 0 && !/\s/.test(before[at - 1])) return null
    const token = before.slice(at + 1)
    if (!/^[^\s@]*$/.test(token)) return null // space/extra @ ends the token
    return { start: at, query: token }
  }

  function onInput() {
    autosize()
    const m = detectMention()
    if (!m) {
      closeMention()
      return
    }
    mStart = m.start
    mOpen = true
    mQuery = m.query
  }

  async function pickMention(u: JiraUser) {
    if (mStart < 0 || !ta) {
      closeMention()
      return
    }
    const cur = ta.selectionStart ?? draft.text.length
    const insert = `@${u.display_name} `
    draft.text = draft.text.slice(0, mStart) + insert + draft.text.slice(cur)
    if (!draft.mentions.some((m) => m.account_id === u.account_id)) {
      draft.mentions = [...draft.mentions, { account_id: u.account_id, display_name: u.display_name }]
    }
    const caret = mStart + insert.length
    closeMention()
    await tick()
    if (ta) {
      ta.focus()
      ta.setSelectionRange(caret, caret)
    }
    autosize()
  }

  /* ── Attachments ── */

  async function handleFiles(list: FileList | File[] | null | undefined) {
    const files = Array.from(list ?? [])
    await Promise.all(files.map((f) => draft.attach(write.uploadAttachment(issueKey, f))))
  }

  function onPaste(e: ClipboardEvent) {
    const files = e.clipboardData?.files
    if (files && files.length) {
      e.preventDefault()
      void handleFiles(files)
    }
  }

  function onDrop(e: DragEvent) {
    dragOver = false
    const files = e.dataTransfer?.files
    if (files && files.length) {
      e.preventDefault()
      void handleFiles(files)
    }
  }

  function removeAttachment(id: string) {
    draft.attachments = draft.attachments.filter((a) => a.id !== id)
  }

  /* ── Preview (GDK-1385): the draft rendered the way a save stores it ── */
  let previewing = $state(false)
  let previewNode: AdfNode | null = $state(null)
  async function togglePreview() {
    if (previewing) {
      previewing = false
      queueMicrotask(() => ta?.focus())
      return
    }
    previewing = true
    try {
      previewNode = (await previewMarkdown(draft.text)).adf
    } catch {
      previewNode = null
    }
  }

  /* ── Submit ── */

  async function submit() {
    const body = draft.text.trim()
    if (!canSubmit || busy) return
    if (restrictionIncomplete) return
    // Only mentions still present in the body (user may have deleted them). Backend matches strings.
    const used = draft.mentions.filter((m) => body.includes(`@${m.display_name}`))
    const files = draft.attachments
    // The restriction rides only when it says something: unset controls stay
    // off the wire (byte-identical public body).
    let opts: CommentPostOptions | undefined
    if (canRestrict) {
      const value = draft.visibilityValue.trim()
      if (draft.visibilityKind !== '' && value) {
        opts = { visibility: { type: draft.visibilityKind, value } }
      }
      if (draft.internal) opts = { ...opts, internal: true }
    }
    closeMention()
    queueMicrotask(autosize)
    const ok = await draft.send(() => write.submitComment(issueKey, body, used, files, opts))
    // The draft has settled itself; a box that left the screen has no say.
    if (!mounted) return
    queueMicrotask(autosize)
    if (!ok) return
    previewing = false
    previewNode = null
    onsubmitted?.()
  }

  function onKeydown(e: KeyboardEvent) {
    if (mOpen && mResults.length) {
      if (e.key === 'ArrowDown') {
        e.preventDefault()
        mIndex = (mIndex + 1) % mResults.length
        return
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault()
        mIndex = (mIndex - 1 + mResults.length) % mResults.length
        return
      }
      if (e.key === 'Enter' || e.key === 'Tab') {
        e.preventDefault()
        void pickMention(mResults[mIndex])
        return
      }
      if (isEscapeKey(e)) {
        e.preventDefault()
        closeMention()
        return
      }
    }
    if (isEscapeKey(e)) {
      // GDK-462: a destructive default is forbidden. Esc blurs; it does not
      // close the panel or clear the draft. DetailPanel / keymap honour
      // defaultPrevented.
      e.preventDefault()
      escConsumed = true
      ta?.blur()
      return
    }
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
      e.preventDefault()
      void submit()
    }
  }

  /* ── Handle reply request (write.replyRequest) ── */
  let lastReplyNonce = -1
  $effect(() => {
    const req = write.replyRequest
    if (!req || req.issueKey !== issueKey || req.nonce === lastReplyNonce) return
    lastReplyNonce = req.nonce
    const insert = `@${req.user.display_name} `
    // Prefix the body with the mention (or leave if already there).
    draft.text = draft.text.startsWith(insert) ? draft.text : insert + draft.text
    if (!draft.mentions.some((m) => m.account_id === req.user.account_id)) {
      draft.mentions = [...draft.mentions, { ...req.user }]
    }
    void tick().then(() => {
      if (ta) {
        ta.focus()
        const caret = insert.length
        ta.setSelectionRange(caret, caret)
      }
      autosize()
    })
  })

  /* GDK-1877: one owner for "may this comment be submitted". Both seats read
   * it — the footer button's disabled= and submit()'s early return — because
   * a greyed-out button does not stop ⌘/Ctrl+Enter. Text is required: the
   * server refuses a blank body before it reads attachment_ids, so arming on
   * attachments alone offered a control whose only outcome was a toast. */
  const canSubmit = $derived(commentReady(draft.text, draft.attachments.length, draft.uploading))

  // A capture claim (draft tier, the lowest) so an unfocused non-empty draft
  // spends Esc before the shell keymap (registered on bubble at App mount)
  // closes the panel. The spend, not a close: the first Esc just arms — the
  // draft's own two-Esc contract (GDK-462).
  function onDraftEsc(e: KeyboardEvent) {
    if (!isEscapeKey(e) || e.defaultPrevented) return
    if (ta && document.activeElement === ta) return
    if (!draft.text.trim() || escConsumed) return
    e.preventDefault()
    escConsumed = true
  }
</script>

<div
  class="mt-3 flex flex-col gap-1.5"
  role="group"
  use:onEscape={{ handler: onDraftEsc, phase: 'capture', priority: ESC_TIER.draft, label: 'comment-draft' }}
  ondragover={(e) => {
    e.preventDefault()
    dragOver = true
  }}
  ondragleave={() => (dragOver = false)}
  ondrop={onDrop}
>
  <div class="relative">
    <!-- GDK-1148: a built-in/paired workspace is anonymous yet its writes
         pass through the origin (originWritable) — the credential placeholder
         would tell a working writer to go get a token. -->
    {#if previewing}
      <div
        class="min-h-[3.5rem] rounded-md border border-border-subtle bg-bg-base px-2.5 py-1.5 text-body text-text-secondary"
        data-testid="comment-preview"
      >
        <AdfContent node={previewNode} {issueKey} emptyLabel={t('write.commentPlaceholder')} />
      </div>
    {/if}
    <textarea
      bind:this={ta}
      bind:value={draft.text}
      oninput={onInput}
      onfocus={() => (escConsumed = false)}
      onkeydown={onKeydown}
      onpaste={onPaste}
      rows="2"
      hidden={previewing}
      use:asKeyTarget={DETAIL_TESTID.comment}
      data-testid={DETAIL_TESTID.comment}
      placeholder={me.identified || isHostedDemo() || originWritable()
        ? t('write.commentPlaceholder')
        : t('write.commentNeedCredentials')}
      class="w-full resize-none rounded-md border bg-bg-base px-2.5 py-1.5 text-body text-text-primary outline-none transition-colors focus:border-accent {dragOver
        ? 'border-accent border-dashed'
        : 'border-border-strong'}"
    ></textarea>

    <!-- Mention autocomplete dropdown -->
    {#if mOpen && mResults.length}
      <div
        class="absolute bottom-full left-0 z-30 mb-1 max-h-56 w-72 overflow-y-auto rounded-lg border border-border-strong bg-bg-elevated p-1 shadow-overlay"
      >
        {#each mResults as u, i (u.account_id)}
          <button
            type="button"
            class="flex min-h-control-sm w-full items-center gap-2 rounded px-2 py-1 text-left text-body transition-colors {i ===
            mIndex
              ? 'bg-bg-hover'
              : 'hover:bg-bg-hover'}"
            onmousedown={(e) => {
              e.preventDefault()
              void pickMention(u)
            }}
          >
            {#if u.avatar_url}
              <img src={u.avatar_url} alt="" class="h-5 w-5 flex-none rounded-full" />
            {:else}
              <span
                class="flex h-5 w-5 flex-none items-center justify-center rounded-full bg-accent-subtle text-micro text-accent-text"
                >{(u.display_name || '?')[0]}</span
              >
            {/if}
            <span class="truncate text-text-primary">{u.display_name}</span>
            {#if u.email}<span class="ml-auto truncate text-micro text-text-muted">{u.email}</span
              >{/if}
          </button>
        {/each}
      </div>
    {/if}
  </div>

  <!-- Attachment preview chips -->
  {#if draft.attachments.length || draft.uploading > 0}
    <div class="flex flex-wrap items-center gap-1.5">
      {#each draft.attachments as a (a.id)}
        <span
          class="inline-flex items-center gap-1.5 rounded-md border border-border-strong bg-bg-elevated py-0.5 pl-1 pr-1.5 text-micro text-text-secondary"
        >
          {#if a.is_image}
            <img src={a.content_url} alt="" class="h-5 w-5 rounded object-cover" />
          {:else}
            <Icon name={a.is_video ? 'film' : 'paperclip'} size={14} class="text-text-muted" />
          {/if}
          <span class="max-w-[160px] truncate">{a.filename}</span>
          <button
            type="button"
            class="flex items-center text-text-muted transition-colors hover:text-status-reopen"
            onclick={() => removeAttachment(a.id)}
            title={t('write.removeAttachment')}><Icon name="x" size={12} /></button
          >
        </span>
      {/each}
      {#if draft.uploading > 0}
        <span class="text-micro text-text-muted">{t('write.uploading', { n: draft.uploading })}</span>
      {/if}
    </div>
  {/if}

  <!-- GDK-528: restriction controls. Drawn only on the Jira family — the
       built-in and Linear origins have no comment visibility to choose. The
       row sits above the submit footer at the same control height; the
       incomplete case (kind chosen, name empty) keeps submit disabled rather
       than silently posting public. -->
  {#if canRestrict}
    <div class="flex flex-wrap items-center justify-end gap-2" data-testid="comment-restriction">
      <label class="inline-flex items-center gap-1.5 text-micro text-text-secondary">
        {t('write.commentVisibilityLabel')}
        <select
          value={draft.visibilityKind}
          onchange={(e) => (draft.visibilityKind = e.currentTarget.value as '' | 'role' | 'group')}
          data-testid="comment-visibility-kind"
          class="h-control rounded-md border border-border-strong bg-bg-base px-2 text-body text-text-primary outline-none focus:border-accent"
        >
          <option value="">{t('write.commentVisibilityEveryone')}</option>
          <option value="role">{t('write.commentVisibilityRole')}</option>
          <option value="group">{t('write.commentVisibilityGroup')}</option>
        </select>
      </label>
      {#if draft.visibilityKind !== ''}
        <input
          value={draft.visibilityValue}
          oninput={(e) => (draft.visibilityValue = e.currentTarget.value)}
          placeholder={t('write.commentVisibilityPlaceholder')}
          data-testid="comment-visibility-value"
          class="h-control w-40 rounded-md border bg-bg-base px-2.5 text-body text-text-primary outline-none transition-colors focus:border-accent {restrictionIncomplete
            ? 'border-status-reopen'
            : 'border-border-strong'}"
        />
      {/if}
      <label
        class="inline-flex items-center gap-1.5 text-micro text-text-secondary"
        title={t('write.commentInternalTitle')}
      >
        <input
          type="checkbox"
          checked={draft.internal}
          onchange={(e) => (draft.internal = e.currentTarget.checked)}
          data-testid="comment-internal"
          class="flex-none accent-[var(--color-accent,#3b82f6)]"
        />
        {t('write.commentInternal')}
      </label>
    </div>
    {#if restrictionIncomplete}
      <p class="text-right text-micro text-status-reopen">{t('write.commentVisibilityHint')}</p>
    {/if}
  {/if}

  <CommentSubmitFooter
    busy={busy}
    disabled={busy || !canSubmit || restrictionIncomplete}
    onclick={submit}
    previewing={previewing}
    onpreview={isHostedDemo() ? undefined : togglePreview}
  >
    {#snippet leading()}
      <input
        bind:this={fileInput}
        type="file"
        multiple
        class="hidden"
        onchange={(e) => {
          void handleFiles((e.currentTarget as HTMLInputElement).files)
          ;(e.currentTarget as HTMLInputElement).value = ''
        }}
      />
      <button
        type="button"
        onclick={() => fileInput?.click()}
        disabled={!can('issueWrite') || busy}
        class="mr-auto inline-flex h-control items-center gap-1.5 rounded-md border border-border-strong px-2 text-body text-text-secondary transition-colors hover:border-border-strong hover:text-text-primary disabled:opacity-40"
        title={t('write.attachFile')}
      >
        <Icon name="paperclip" size={13} />
        {t('write.attachLabel')}
      </button>
    {/snippet}
  </CommentSubmitFooter>
</div>
