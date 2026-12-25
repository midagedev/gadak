<script lang="ts">
  /*
   * Detail description: rendered from the ADF the server presents, edited as
   * markdown (docs/decisions/0012, GDK-1385). The server owns both halves:
   * `md` is the markdown the editor opens with — the text as typed for a
   * plain body, an escaped serialization for a rich one, with a placeholder
   * standing where each node markdown cannot carry is (GDK-1396) — and
   * `loss` names those nodes' kinds. The save puts them back where their
   * markers stand; a draft that lost every marker is the plain replace the
   * server refuses (409 format_loss), and the banner then asks before the
   * second save forces it — silent destruction is the thing this file
   * exists to prevent. A save also names the text it started from (`base`):
   * when the origin's is another one, nothing is written and the banner
   * offers to look at it, to take it, or to save this text anyway
   * (GDK-2159). Preview renders the draft through POST preview/ with
   * the body as its base, so the web keeps no markdown parser of its own.
   */
  import { tick } from 'svelte'
  import { t } from '../../lib/i18n'
  import type { AdfNode, DetailAttachment } from '../../lib/types'
  import { ApiError, previewMarkdown } from '../../lib/api'
  import { write } from '../../stores/write.svelte'
  import { can, isHostedDemo } from '../../lib/config'
  import { ESC_TIER, isEscapeKey, onEscape } from '../../lib/dom-actions'
  import Icon from '../ui/Icon.svelte'
  import AdfContent from './AdfContent.svelte'

  let {
    issueKey,
    node = null,
    attachments = [],
    fallback = null,
    md = null,
    loss = [],
  }: {
    issueKey: string
    node?: AdfNode | null
    attachments?: DetailAttachment[]
    fallback?: string | null
    /** Markdown source from the server (description_md). Older servers omit → fallback text. */
    md?: string | null
    /** Node/mark kinds a markdown save would drop (format_loss). */
    loss?: string[]
  } = $props()

  let editing = $state(false)
  let draft = $state('')
  let busy = $state(false)
  let previewing = $state(false)
  let previewNode: AdfNode | null = $state(null)
  let previewRefusal: string | null = $state(null)
  /** The server refused the save: a marker the body cannot honour (its message). */
  let refusal: string | null = $state(null)
  /** 409 format_loss came back: every placeholder is gone; the next save forces. */
  let confirmDrop = $state(false)
  /** The source this draft started from, or the newer one the person has seen since. */
  let base = $state('')
  /** Somebody's newer text, from the refusal; `seen` once it was shown. */
  let conflict: { current: string; seen: boolean } | null = $state(null)
  let showCurrent = $state(false)
  /** The person's own text, kept while the editor holds the taken one. */
  let mine: string | null = $state(null)
  /** What the last save left at the origin, until the detail says so too. */
  let own: { over: string | null; md: string } | null = null
  let ta: HTMLTextAreaElement | null = $state(null)

  const lossFree = $derived(loss.length === 0)
  // GDK-1152: the pencil is an issue-write affordance, so it asks the
  // origin's capability statement. The identity gate it replaces hid the
  // editor on built-in/paired/linear — workspaces that write fine with no
  // auth/me email to show for it.
  const canEdit = $derived(can('issueWrite') || isHostedDemo())
  // The hosted demo has no server to render a preview.
  const canPreview = $derived(!isHostedDemo())
  const conflictButton =
    'inline-flex h-control-sm items-center rounded-md border border-border-strong bg-bg-base px-2 text-body text-text-primary transition-colors hover:bg-bg-hover disabled:opacity-50'

  // No reset effect on issueKey (GDK-692): DetailPanel keys this component on
  // the issue, so a switch remounts it and every local above returns to its
  // initial value — and an in-flight commit's continuation writes to the old
  // instance instead of clobbering the new issue's draft.

  function source(): string {
    if (own && own.over === md) return own.md
    // An empty md is an empty body: the fallback also holds other fields' text.
    return md ?? fallback ?? ''
  }

  $effect(() => {
    const now = md // read first: the effect must follow md even with nothing kept
    if (own && own.over !== now) own = null
  })

  async function start() {
    if (!(await write.ensureWritableFor(issueKey))) return
    reset()
    base = source()
    draft = base
    editing = true
    queueMicrotask(() => {
      if (!ta) return
      ta.focus()
      ta.setSelectionRange(0, 0)
      ta.scrollTop = 0
    })
  }

  function reset() {
    previewing = false
    previewNode = null
    previewRefusal = null
    refusal = null
    confirmDrop = false
    conflict = null
    showCurrent = false
    mine = null
  }

  function cancel() {
    editing = false
    reset()
    draft = ''
  }

  /** Esc must not cost a text a refusal has just kept; Cancel still does. */
  function onEsc(e: KeyboardEvent) {
    e.preventDefault()
    if (showCurrent) showCurrent = false
    else if (!conflict && mine == null) cancel()
  }

  function look() {
    if (!conflict) return
    showCurrent = true
    conflict.seen = true
    base = conflict.current
  }

  /** Replace the editor's text as if typed, so the browser's undo has it. */
  async function replaceDraft(text: string) {
    previewing = false
    await tick()
    if (!ta) return
    ta.focus()
    ta.select()
    const typed = text
      ? document.execCommand('insertText', false, text)
      : document.execCommand('delete')
    if (!typed) draft = text
    ta.setSelectionRange(0, 0)
    ta.scrollTop = 0
  }

  async function takeCurrent() {
    if (!conflict) return
    mine = draft
    base = conflict.current
    conflict = null
    showCurrent = false
    refusal = null
    confirmDrop = false
    await replaceDraft(base)
  }

  async function restoreMine() {
    if (mine == null) return
    const text = mine
    mine = null
    await replaceDraft(text)
  }

  async function showPreview() {
    if (!canPreview) return
    previewing = true
    previewRefusal = null
    try {
      // The body is the base: its placeholders resolve as the save will.
      previewNode = (await previewMarkdown(draft, lossFree ? null : node)).adf
    } catch (e) {
      previewNode = null
      if (e instanceof ApiError && e.code === 'placeholder') previewRefusal = e.message
    }
  }

  function showWrite() {
    previewing = false
    queueMicrotask(() => ta?.focus())
  }

  async function commit() {
    const next = draft
    // Unchanged: nothing to send — with placeholders in place an unchanged
    // save would write the same body back.
    if (next.trimEnd() === base.trimEnd()) {
      cancel()
      return
    }
    busy = true
    refusal = null
    const over = md
    const r = await write.setDescription(issueKey, next, {
      base,
      force: confirmDrop || (conflict != null && !conflict.seen),
    })
    busy = false
    switch (r.kind) {
      case 'ok':
        if (r.md != null) own = { over, md: r.md }
        cancel()
        break
      case 'changed':
        conflict = { current: r.current, seen: false }
        showCurrent = false
        confirmDrop = false
        break
      case 'format_loss':
        // No placeholder survived: the banner names the drop and the save
        // button becomes the explicit confirmation.
        confirmDrop = true
        break
      case 'placeholder':
        refusal = r.message
        break
      case 'failed':
        break
    }
  }

  function onEditorKeydown(e: KeyboardEvent) {
    if (isEscapeKey(e)) {
      onEsc(e)
      return
    }
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
      e.preventDefault()
      // The shortcut is a habit, not an answer: it shows the newer text first.
      if (conflict && !conflict.seen) look()
      else void commit()
    }
  }
</script>

<div
  class="text-body text-text-secondary"
  data-testid="description-editor"
  data-description-editing={editing ? 'true' : 'false'}
  data-description-loss={lossFree ? 'none' : loss.join(',')}
  data-description-confirm-drop={confirmDrop ? 'true' : 'false'}
>
  {#if editing}
    <!-- Esc on the form (textarea or buttons) must preventDefault before
         DetailPanel's window listener closes the panel. -->
    <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
    <form
      class="flex flex-col gap-2"
      onsubmit={(e) => {
        e.preventDefault()
        void commit()
      }}
      onkeydown={onEditorKeydown}
      use:onEscape={{
        handler: onEsc,
        priority: ESC_TIER.menu,
        label: 'description-editor',
      }}
    >
      {#if conflict}
        <div
          class="flex flex-col gap-2 rounded-md border border-status-stale/40 bg-status-stale/10 px-3 py-2"
          data-testid="description-conflict"
        >
          <p class="flex items-start gap-2 text-body text-status-stale" role="alert">
            <Icon name="warning" size={14} class="mt-0.5 flex-none" />
            <span>{t('write.descriptionChanged')}</span>
          </p>
          <div class="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={busy}
              aria-expanded={showCurrent}
              data-testid="description-show-current"
              onclick={() => (showCurrent ? (showCurrent = false) : look())}
              class={conflictButton}
            >
              {showCurrent ? t('write.descriptionHideCurrent') : t('write.descriptionShowCurrent')}
            </button>
            <button
              type="button"
              disabled={busy}
              data-testid="description-take-current"
              onclick={() => void takeCurrent()}
              class={conflictButton}
            >
              {t('write.descriptionTakeCurrent')}
            </button>
          </div>
          {#if showCurrent}
            <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
            <pre
              tabindex="0"
              class="max-h-60 overflow-auto rounded-md border border-border-subtle bg-bg-base px-2.5 py-1.5 font-mono text-body break-words whitespace-pre-wrap text-text-primary"
              data-testid="description-current">{conflict.current || t('detail.noDescription')}</pre>
          {/if}
        </div>
      {:else if mine != null}
        <div
          class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border-subtle bg-bg-panel/60 px-3 py-2 text-body text-text-secondary"
          role="status"
          data-testid="description-taken"
        >
          <span>{t('write.descriptionTaken')}</span>
          <button
            type="button"
            disabled={busy}
            data-testid="description-restore-mine"
            onclick={() => void restoreMine()}
            class={conflictButton}
          >
            {t('write.descriptionRestoreMine')}
          </button>
        </div>
      {/if}
      {#if confirmDrop}
        <p
          class="flex items-start gap-2 rounded-md border border-status-stale/40 bg-status-stale/10 px-3 py-1.5 text-body text-status-stale"
          role="alert"
          data-testid="description-format-warn"
        >
          <Icon name="warning" size={14} class="mt-0.5 flex-none" />
          <span>{t('write.descriptionAllDropped', { loss: loss.join(', ') })}</span>
        </p>
      {:else if !lossFree}
        <p
          class="flex items-start gap-2 rounded-md border border-border-subtle bg-bg-panel/60 px-3 py-1.5 text-body text-text-secondary"
          data-testid="description-format-warn"
        >
          <Icon name="info" size={14} class="mt-0.5 flex-none text-text-muted" />
          <span>{t('write.descriptionFormatWarn', { loss: loss.join(', ') })}</span>
        </p>
      {/if}
      {#if refusal}
        <p
          class="flex items-start gap-2 rounded-md border border-status-reopen/40 bg-status-reopen/10 px-3 py-1.5 text-body text-status-reopen"
          role="alert"
          data-testid="description-refusal"
        >
          <Icon name="warning" size={14} class="mt-0.5 flex-none" />
          <span>{t('write.placeholderRefused', { message: refusal })}</span>
        </p>
      {/if}
      {#if canPreview}
        <div class="flex items-center gap-1" role="tablist" aria-label={t('write.editDescription')}>
          <button
            type="button"
            role="tab"
            aria-selected={!previewing}
            data-testid="description-tab-write"
            onclick={showWrite}
            class="inline-flex h-control-sm flex-none items-center rounded-md px-2 text-body whitespace-nowrap transition-colors {previewing
              ? 'text-text-muted hover:bg-bg-hover hover:text-text-primary'
              : 'bg-bg-hover text-text-primary'}"
          >
            {t('write.tabWrite')}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={previewing}
            data-testid="description-tab-preview"
            onclick={() => void showPreview()}
            class="inline-flex h-control-sm flex-none items-center rounded-md px-2 text-body whitespace-nowrap transition-colors {previewing
              ? 'bg-bg-hover text-text-primary'
              : 'text-text-muted hover:bg-bg-hover hover:text-text-primary'}"
          >
            {t('write.tabPreview')}
          </button>
          <span class="ml-auto min-w-0 truncate text-micro text-text-muted">{t('write.markdownHint')}</span>
        </div>
      {/if}
      {#if previewing}
        <div
          class="min-h-[8rem] rounded-md border border-border-subtle bg-bg-base px-2.5 py-1.5"
          data-testid="description-preview"
        >
          {#if previewRefusal}
            <p class="text-body text-status-reopen" data-testid="description-preview-refusal">
              {t('write.previewRefused', { message: previewRefusal })}
            </p>
          {:else}
            <AdfContent node={previewNode} {issueKey} {attachments} emptyLabel={t('detail.noDescription')} />
          {/if}
        </div>
      {:else}
        <textarea
          bind:this={ta}
          bind:value={draft}
          rows="8"
          disabled={busy}
          data-testid="description-editor-input"
          aria-label={t('write.editDescription')}
          class="w-full resize-y rounded-md border border-border-strong bg-bg-base px-2.5 py-1.5 font-mono text-body text-text-primary outline-none focus:border-accent disabled:opacity-50"
        ></textarea>
      {/if}
      <div class="flex items-center justify-end gap-2">
        <button
          type="button"
          onclick={cancel}
          disabled={busy}
          data-testid="description-cancel"
          class="inline-flex h-control items-center rounded-md px-3 text-body text-text-secondary transition-colors hover:bg-bg-hover disabled:opacity-50"
        >
          {t('common.cancel')}
        </button>
        <button
          type="submit"
          disabled={busy}
          data-testid="description-save"
          class="inline-flex h-control items-center rounded-md bg-accent px-3 text-body font-medium text-white transition-colors hover:bg-accent-hover disabled:opacity-50"
        >
          {busy
            ? t('common.saving')
            : confirmDrop
              ? t('write.saveAsPlain')
              : conflict
                ? t('write.descriptionSaveMine')
                : t('common.save')}
        </button>
      </div>
    </form>
  {:else}
    <div class="flex items-start gap-1">
      <div class="min-w-0 flex-1">
        <!-- commands: the body is the one place a ▶ is offered (GDK-1162).
             Comments and body-role custom fields do not get one — a button
             that puts someone else's line at your prompt belongs where the
             issue states its own reproduction, not in a thread. -->
        <AdfContent
          {node}
          issueKey={issueKey}
          {attachments}
          {fallback}
          emptyLabel={t('detail.noDescription')}
          commands
        />
      </div>
      {#if canEdit}
        <button
          type="button"
          onclick={() => void start()}
          data-testid="description-edit"
          class="flex h-6 w-6 flex-none items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary"
          aria-label={t('write.editDescription')}
          title={t('write.editDescription')}
        >
          <Icon name="pen" size={14} />
        </button>
      {/if}
    </div>
  {/if}
</div>
