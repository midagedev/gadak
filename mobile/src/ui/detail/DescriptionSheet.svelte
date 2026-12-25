<script lang="ts">
  import { untrack } from 'svelte'
  import Sheet from '../Sheet.svelte'
  import { t } from '../../lib/i18n'
  import { ApiError, errorMessage } from '../../lib/api'
  import { descriptionConflict, land, setDescription, type Landed } from '../../lib/writes'
  import { DraftSaver, flushOnLeave } from '../../lib/draft-saver'
  import { loadDraft, loadDraftBase } from '../../lib/drafts'
  import type { DescriptionWriteResponse } from '../../lib/types'

  /*
   * The description editor, extracted from Detail.svelte when it learned to
   * notice that somebody else changed the text meanwhile (GDK-2201). The same
   * dialect as the other sheets: construction is the reset point, and the
   * screen keeps the two verdicts.
   *
   * `base` is the server's text this one was written over. The server
   * compares it at the save; this sheet compares it with `server` all along,
   * so a change a sync brought in is said before the save, not after.
   */
  let {
    issueKey,
    server,
    fallback,
    writesOff,
    onsaved,
    onmoved,
    onrefused,
    onclose,
  }: {
    issueKey: string
    /** The markdown in the detail as it is now; undefined on an old serve. */
    server: string | undefined
    /** What an old serve offers instead: the flattened text. */
    fallback: string
    writesOff: boolean
    onsaved: (landed: Landed<DescriptionWriteResponse>, text: string) => void
    /** The save was refused because the text at the origin is this now. */
    onmoved: (current: string) => void
    onrefused: (err: unknown, keepSheetOpen?: boolean) => boolean
    onclose: () => void
  } = $props()

  const key = untrack(() => issueKey)
  const opened = untrack(() => server ?? fallback)
  const saver = new DraftSaver('description', key)
  const kept = loadDraft('description', key)

  let draft = $state(kept ?? opened)
  /** One muted line, dismissed by the first keystroke. */
  let restored = $state(kept !== null && kept.trim() !== opened.trim())
  let base = $state(
    untrack(() => (server === undefined ? undefined : (loadDraftBase('description', key) ?? server))),
  )
  /** The other text, once the person asked to see it. */
  let shown = $state<string | null>(null)
  /** Their own text, after they took the other one. */
  let mine = $state<string | null>(null)
  let saving = $state(false)
  let error = $state<string | null>(null)
  /** 409 format_loss answered: the next save re-PUTs with force. */
  let forceAsk = $state(false)

  /** Somebody else's text that this person has neither seen nor taken. */
  const conflict = $derived(
    !saving && base !== undefined && server !== undefined && server !== base && server !== draft
      ? server
      : null,
  )

  $effect(() => flushOnLeave(saver))

  function edit(next: string): void {
    draft = next
    restored = false
    saver.queue(next, base)
  }

  function look(current: string): void {
    shown = current
    base = current
    saver.save(draft, base)
  }

  function take(current: string): void {
    mine = draft
    shown = null
    base = current
    edit(current)
  }

  function takeBack(): void {
    const own = mine ?? draft
    mine = null
    edit(own)
  }

  /** Closing keeps what differs from the server, and forgets what does not. */
  function close(): void {
    if (draft.trim() === (server ?? fallback).trim()) saver.clear()
    else saver.save(draft, base)
    onclose()
  }

  async function save(force: boolean): Promise<void> {
    if (writesOff || saving) return
    saver.save(draft, base)
    saving = true
    error = null
    try {
      const landed = await land(setDescription(key, draft, { base, force }))
      saver.clear()
      onsaved(landed, draft)
    } catch (err) {
      if (onrefused(err)) return
      forceAsk = err instanceof ApiError && err.code === 'format_loss'
      if (forceAsk) return
      const current = descriptionConflict(err)
      if (current !== null) onmoved(current)
      else if (err instanceof ApiError && err.code === 'placeholder' && err.serverMessage) {
        error = t('write.placeholderRefused', { message: err.serverMessage })
      } else error = errorMessage(err)
    } finally {
      saving = false
    }
  }
</script>

<Sheet title={t('write.editDescription')} tall onclose={close}>
  <div class="desc-edit">
    <textarea
      value={draft}
      readonly={saving}
      placeholder={t('write.descriptionPlain')}
      aria-label={t('write.editDescription')}
      oninput={(e) => edit(e.currentTarget.value)}
    ></textarea>
    {#if restored}
      <p class="draft-note">{t('write.draftRestored')}</p>
    {/if}
    {#if shown !== null}
      <div class="theirs" data-testid="description-current">
        {shown.trim() === '' ? t('detail.noDescription') : shown}
      </div>
    {/if}
    {#if conflict !== null}
      <p class="error" role="alert">{t('write.descriptionChanged')}</p>
      <div class="desc-actions">
        <button class="ghost" onclick={() => look(conflict)}>{t('write.descriptionShowCurrent')}</button>
        <button class="ghost" onclick={() => take(conflict)}>{t('write.descriptionTakeCurrent')}</button>
        <button class="ghost" disabled={writesOff} onclick={() => void save(true)}>
          {t('write.descriptionSaveMine')}
        </button>
      </div>
    {:else if forceAsk}
      <p class="error">{t('write.descriptionForceAsk')}</p>
      <div class="desc-actions">
        <button class="save" class:armed={!writesOff} disabled={saving} onclick={() => void save(true)}>
          {t('write.descriptionReplace')}
        </button>
        <button class="ghost" onclick={() => (forceAsk = false)}>{t('common.cancel')}</button>
      </div>
    {:else}
      {#if error}
        <p class="error">{error}</p>
      {/if}
      <!-- One Cancel per sheet: the Sheet header already carries it, so
           this row holds the primary action, in the same armed fill the
           composer's Send wears (GDK-934 tokens). -->
      <div class="desc-actions">
        {#if shown !== null}
          <button class="ghost" onclick={() => take(shown ?? '')}>{t('write.descriptionTakeCurrent')}</button>
        {/if}
        {#if mine !== null}
          <button class="ghost" onclick={takeBack}>{t('app.descriptionTakeBack')}</button>
        {/if}
        <button class="save" class:armed={!writesOff} disabled={saving} onclick={() => void save(false)}>
          {t('common.save')}
        </button>
      </div>
    {/if}
  </div>
</Sheet>

<style>
  .desc-edit {
    display: flex;
    flex-direction: column;
    flex: 1 1 auto;
    min-height: 0;
    padding: 4px 16px 16px;
  }
  textarea {
    flex: 1 1 auto;
    min-height: 180px;
    padding: 10px 12px;
    background: var(--color-bg-base);
    border: 1px solid var(--color-border-subtle);
    border-radius: 6px;
    font: inherit;
    resize: none;
  }
  /* The other text, to read beside the draft: a block, never a field. */
  .theirs {
    flex: 0 1 auto;
    max-height: 30%;
    margin-top: 8px;
    padding: 8px 12px;
    overflow-y: auto;
    border-left: 2px solid var(--color-border-strong);
    font-size: var(--text-micro);
    color: var(--color-text-secondary);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  .desc-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    padding-top: 8px;
  }
  /* also in Detail.svelte — same tokens, GDK-1925 */
  .error {
    margin: 8px 0 0;
    font-size: var(--text-micro);
    color: var(--color-status-reopen);
  }
  .draft-note {
    margin: 0;
    padding: 4px 0 0;
    font-size: var(--text-micro);
    color: var(--color-text-muted);
  }
  .save {
    flex: none;
    min-height: var(--spacing-control);
    padding: 0 16px;
    border-radius: 6px;
    font-weight: 600;
    background: var(--color-bg-elevated);
    color: var(--color-text-primary);
  }
  .ghost {
    flex: none;
    min-height: var(--spacing-control);
    padding: 0 12px;
    border-radius: 6px;
    color: var(--color-accent-text);
  }
</style>
