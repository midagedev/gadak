import { clearDraft, saveDraft, type StoredDraftKind } from './drafts'

/*
 * When a composer's text reaches storage (GDK-1863); drafts.ts owns where.
 * One per composer, made with the composer.
 */

const DEBOUNCE_MS = 250

export class DraftSaver {
  #timer: ReturnType<typeof setTimeout> | null = null
  #owed: (() => void) | null = null

  constructor(
    readonly kind: StoredDraftKind,
    /** An issue key, a page id, or the create sheet's subject. */
    readonly subject: string,
  ) {}

  /** One keystroke. `base`: see DraftRow.base. */
  queue(text: string, base?: string): void {
    this.#drop()
    this.#owed = () => this.save(text, base)
    this.#timer = setTimeout(() => this.flush(), DEBOUNCE_MS)
  }

  /** Writes what the debounce still owes, now. */
  flush(): void {
    this.#owed?.()
  }

  save(text: string, base?: string): void {
    this.#drop()
    saveDraft(this.kind, this.subject, text, base)
  }

  clear(): void {
    this.#drop()
    clearDraft(this.kind, this.subject)
  }

  #drop(): void {
    if (this.#timer) clearTimeout(this.#timer)
    this.#timer = null
    this.#owed = null
  }
}

/**
 * Flushes when the composer goes away; the returned function is an $effect's
 * teardown. An app switch is not a teardown: iOS freezes the page with the
 * screen still mounted, so a 250 ms debt would die there. pagehide is the one
 * event the page is guaranteed before that (and before a reload);
 * visibilitychange catches the background that never unloads. Storage is
 * synchronous, so the write completes inside the handler. Measured
 * (e2e/drafts.spec.ts, a reload inside the window): without this the last
 * keystroke was lost. The iOS background is reasoned, not measured on a device.
 */
export function flushOnLeave(...savers: DraftSaver[]): () => void {
  const flush = () => savers.forEach((s) => s.flush())
  const onHidden = () => {
    if (document.visibilityState === 'hidden') flush()
  }
  window.addEventListener('pagehide', flush)
  document.addEventListener('visibilitychange', onHidden)
  return () => {
    window.removeEventListener('pagehide', flush)
    document.removeEventListener('visibilitychange', onHidden)
    flush()
  }
}
