<script module lang="ts">
  /** Titles whose save failed after the reader had left, by issue. In memory:
   *  the next visit to the issue opens with the text back in the field. */
  const unsent = new Map<string, string>()
</script>

<script lang="ts">
  /*
   * Detail-header title. Idle is the same subject line as before; click turns
   * it into a field that looks like the heading. Enter saves, Esc restores,
   * and leaving saves — the field on a blur, and the issue the same way: the
   * text goes to the issue it was typed for (GDK-2216). Jira's summary is a
   * single line (255).
   */
  import { onDestroy, untrack } from 'svelte'
  import { t } from '../../lib/i18n'
  import type { IssueLite } from '../../lib/types'
  import { can, isHostedDemo } from '../../lib/config'
  import { write } from '../../stores/write.svelte'
  import { ESC_TIER, isEscapeKey, onEscape } from '../../lib/dom-actions'

  /** Mounted per issue ({#key} in DetailHeader): `key` holds for its lifetime. */
  let { issue }: { issue: IssueLite } = $props()
  const key = untrack(() => issue.issue_key)

  const waiting = unsent.get(key)
  unsent.delete(key)
  let editing = $state(waiting !== undefined)
  let draft = $state(waiting ?? '')
  /** The title the edit started from: text nobody changed is not a write. */
  let from = untrack(() => issue.summary)
  let busy = $state(false)
  let mounted = true
  /** Not $state: a teardown reads those as they were before it, and the blur
   *  and the destroy of one edit would both save. */
  let saving = false
  let inputEl: HTMLInputElement | null = $state(null)

  const canEdit = $derived(can('issueWrite') || isHostedDemo())

  async function start() {
    if (!(await write.ensureWritableFor(key)) || !mounted) return
    draft = from = issue.summary
    editing = true
    queueMicrotask(() => {
      inputEl?.focus()
      inputEl?.select()
    })
  }

  function cancel() {
    editing = false
    draft = ''
  }

  async function commit() {
    if (saving) return
    const next = draft.trim()
    if (!next) {
      if (mounted) write.toast(t('write.titleRequired'), 'info')
      return
    }
    if (next === from) {
      cancel()
      return
    }
    saving = busy = true
    const ok = await write.setSummary(key, next)
    saving = busy = false
    if (ok) cancel()
    else if (!mounted) unsent.set(key, next)
  }

  // A field that is taken off the screen may or may not get a blur first.
  onDestroy(() => {
    mounted = false
    if (editing) void commit()
  })

  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'Enter') {
      e.preventDefault()
      void commit()
    } else if (isEscapeKey(e)) {
      e.preventDefault()
      cancel()
    }
  }
</script>

<h2 class="type-subject mb-3 text-heading text-text-primary">
  {#if editing}
    <input
      bind:this={inputEl}
      bind:value={draft}
      use:onEscape={{
        handler: (e) => {
          e.preventDefault()
          cancel()
        },
        priority: ESC_TIER.menu,
        label: 'title-editor',
      }}
      onkeydown={onKeydown}
      onblur={() => {
        if (editing) void commit()
      }}
      type="text"
      maxlength="255"
      disabled={busy}
      data-testid="title-editor-input"
      aria-label={t('write.editTitle')}
      class="w-full bg-transparent text-heading text-text-primary outline-none ring-1 ring-accent/40 rounded-sm px-0.5 -mx-0.5 disabled:opacity-50"
    />
  {:else}
    <button
      type="button"
      data-testid="title-editor"
      onclick={() => void start()}
      class="group w-full rounded-sm px-0.5 -mx-0.5 text-left transition-colors hover:bg-bg-hover/60"
      title={canEdit ? t('write.editTitle') : issue.summary}
    >
      {issue.summary}
    </button>
  {/if}
</h2>
