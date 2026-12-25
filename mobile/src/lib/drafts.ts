// Composer drafts (GDK-1863) — the single owner of "what you typed on the
// phone survives closing the page". The composers used to keep it in component
// state, so an app switch or a crash dropped it. This module keeps it in one
// localStorage document (storage-keys.ts DRAFTS_KEY).
//
// Every read and write is try/catch-quiet: a draft is a convenience, never a
// requirement. A doc whose schema this build does not speak reads as no drafts
// and is never overwritten by a read; unparseable bytes also read as no drafts,
// and the next save replaces them (one corrupt write must not end drafts for
// good).

import { DRAFTS_KEY } from './storage-keys'

/**
 * The three composers on the issue detail. This union stays exactly three
 * wide: Detail.svelte builds `Record<DraftKind, …>` tables over it, and a
 * fourth member there would be a missing property on that screen, not a
 * feature. A composer on another screen joins StoredDraftKind instead.
 */
export type DraftKind = 'comment' | 'summary' | 'description'

/**
 * Every composer this module stores. `'page-comment'` (GDK-1873) is the
 * comment line on a wiki page detail; its key is the page id the server
 * wants, not an issue key — the same second argument, a different namespace,
 * so a page and an issue that share a string never share a draft.
 *
 * `'create-summary'` / `'create-description'` (GDK-1871) are the two fields
 * of the create sheet, whose subject is not an issue at all: the epic a
 * child is being filed under, or `CREATE_DRAFT_SUBJECT` for the tab's own
 * new issue. Keying the latter on the picked project would strand the text
 * the moment the picker changed, which is the opposite of what a draft is
 * for; keying it on a constant makes it "the new issue you were typing".
 */
export type StoredDraftKind =
  | DraftKind
  | 'page-comment'
  | 'create-summary'
  | 'create-description'

export interface DraftRow {
  kind: StoredDraftKind
  /** The composer's subject: an issue key, or a page id for 'page-comment'. */
  issueKey: string
  text: string
  /** The server's text this one was written over (descriptions). Kept so a
   *  draft restored days later cannot pass for an edit of today's text
   *  (GDK-2201). Absent from the other kinds and from older builds' rows. */
  base?: string
  /** ISO timestamp of the last save; eviction order. */
  updatedAt: string
}

/** Most drafts kept; the oldest by updatedAt is evicted first. */
export const MAX_DRAFTS = 50

const SCHEMA = 1

interface DraftsDoc {
  schema: number
  drafts: DraftRow[]
}

/**
 * The runtime half of StoredDraftKind — `isDraftRow` filters every read
 * through it, so a kind missing here saves and never comes back. A build
 * that does not know a kind drops those rows on its next save; the schema
 * is not bumped for an added kind, because a dropped draft is a lost
 * convenience and a refused document would be a lost one for every kind.
 */
const KINDS: readonly StoredDraftKind[] = [
  'comment',
  'summary',
  'description',
  'page-comment',
  'create-summary',
  'create-description',
]

/**
 * The create sheet's draft subject when nothing is being filed under a
 * parent. Not a key shape any origin issues, so it cannot collide with the
 * epic keys the parent path uses.
 */
export const CREATE_DRAFT_SUBJECT = 'new'

function isDraftRow(value: unknown): value is DraftRow {
  if (typeof value !== 'object' || value === null) return false
  const d = value as Record<string, unknown>
  return (
    typeof d.kind === 'string' &&
    (KINDS as readonly string[]).includes(d.kind) &&
    typeof d.issueKey === 'string' &&
    typeof d.text === 'string' &&
    typeof d.updatedAt === 'string'
  )
}

function emptyDoc(): DraftsDoc {
  return { schema: SCHEMA, drafts: [] }
}

function readDoc(): DraftsDoc {
  try {
    const raw = localStorage.getItem(DRAFTS_KEY)
    if (!raw) return emptyDoc()
    const parsed: unknown = JSON.parse(raw)
    if (typeof parsed !== 'object' || parsed === null) return emptyDoc()
    const doc = parsed as Record<string, unknown>
    if (doc.schema !== SCHEMA || !Array.isArray(doc.drafts)) return emptyDoc()
    return { schema: SCHEMA, drafts: doc.drafts.filter(isDraftRow) }
  } catch {
    return emptyDoc()
  }
}

/**
 * Writes the doc unless a *parseable* doc of a foreign schema sits at the
 * address — an older build must not flatten a newer schema's drafts.
 * Unparseable bytes are replaced: they hold nothing this or any build reads.
 */
function writeDoc(doc: DraftsDoc): void {
  try {
    const raw = localStorage.getItem(DRAFTS_KEY)
    if (raw) {
      let parsed: unknown = null
      try {
        parsed = JSON.parse(raw)
      } catch {
        parsed = null
      }
      if (typeof parsed === 'object' && parsed !== null) {
        if ((parsed as Record<string, unknown>).schema !== SCHEMA) return
      }
    }
    if (doc.drafts.length === 0) localStorage.removeItem(DRAFTS_KEY)
    else localStorage.setItem(DRAFTS_KEY, JSON.stringify(doc))
  } catch {
    // Over-quota or unavailable: a draft is a convenience, never a requirement.
  }
}

function findDraft(kind: StoredDraftKind, issueKey: string): DraftRow | undefined {
  return readDoc().drafts.find((d) => d.kind === kind && d.issueKey === issueKey)
}

/** The saved text for a composer on an issue, or null when there is none. */
export function loadDraft(kind: StoredDraftKind, issueKey: string): string | null {
  return findDraft(kind, issueKey)?.text ?? null
}

/** What that text was written over; null when it was saved without saying. */
export function loadDraftBase(kind: StoredDraftKind, issueKey: string): string | null {
  const base = findDraft(kind, issueKey)?.base
  return typeof base === 'string' ? base : null
}

/**
 * Saves the text for a composer on an issue. Text that trims to nothing is
 * a clear, not a save — an emptied composer has no draft to come back to.
 * Replaces in place for the same (kind, issueKey); past MAX_DRAFTS the
 * oldest by updatedAt (insertion order breaking ties) is evicted.
 */
export function saveDraft(
  kind: StoredDraftKind,
  issueKey: string,
  text: string,
  base?: string,
): void {
  if (text.trim() === '') {
    clearDraft(kind, issueKey)
    return
  }
  const doc = readDoc()
  const drafts = doc.drafts.filter((d) => !(d.kind === kind && d.issueKey === issueKey))
  const updatedAt = new Date().toISOString()
  drafts.push({ kind, issueKey, text, ...(base !== undefined ? { base } : {}), updatedAt })
  while (drafts.length > MAX_DRAFTS) {
    let oldest = 0
    for (let i = 1; i < drafts.length; i++) {
      if (drafts[i].updatedAt < drafts[oldest].updatedAt) oldest = i
    }
    drafts.splice(oldest, 1)
  }
  writeDoc({ schema: SCHEMA, drafts })
}

/** Forgets a composer's draft on an issue. Quiet no-op when there is none. */
export function clearDraft(kind: StoredDraftKind, issueKey: string): void {
  const doc = readDoc()
  const drafts = doc.drafts.filter((d) => !(d.kind === kind && d.issueKey === issueKey))
  if (drafts.length === doc.drafts.length) return
  writeDoc({ schema: SCHEMA, drafts })
}

/** Every draft, newest first. */
export function listDrafts(): { kind: StoredDraftKind; issueKey: string; updatedAt: string }[] {
  return readDoc()
    .drafts.map(({ kind, issueKey, updatedAt }) => ({ kind, issueKey, updatedAt }))
    .sort((a, b) => (a.updatedAt < b.updatedAt ? 1 : a.updatedAt > b.updatedAt ? -1 : 0))
}
