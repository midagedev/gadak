import { newIssueDraftKey } from '../lib/storage'
import type { JiraUser } from '../lib/types'

const empty = () => ({
  /** '' = the dialog's own suggestion. */
  projectKey: '',
  issueTypeId: '',
  summary: '',
  description: '',
  priority: '',
  duedate: '',
  assignee: null as JiraUser | null,
  labels: [] as string[],
  labelInput: '',
  /** Required custom fields: project+type → field id → raw editor value. Two
   *  types can carry one field id with different options. */
  custom: {} as Record<string, Record<string, string>>,
  submitting: false,
  submitError: null as string | null,
})

/** The issue being written. It outlives the dialog, so closing that is not
 *  throwing this away; Cancel and a finished create clear it (GDK-2228). Its
 *  text is kept in localStorage as well, for a reload (GDK-2248). */
export const newIssueForm = $state(empty())

const hasText = (f: { summary?: unknown; description?: unknown }): boolean =>
  `${f.summary ?? ''}${f.description ?? ''}`.trim() !== ''

/** Take up the text a reload interrupted, unless one is being written. */
export function restoreNewIssueForm(): void {
  if (hasText(newIssueForm)) return
  try {
    const kept = JSON.parse(localStorage.getItem(newIssueDraftKey()) ?? 'null') as object | null
    if (kept && hasText(kept)) Object.assign(newIssueForm, empty(), kept)
  } catch {
    /* no storage, or not ours to read: start empty */
  }
}

export function keepNewIssueForm(): void {
  // Read outside the guard: these are what an effect that calls this follows.
  const { submitting: _s, submitError: _e, ...kept } = $state.snapshot(newIssueForm)
  try {
    if (hasText(kept)) localStorage.setItem(newIssueDraftKey(), JSON.stringify(kept))
    else localStorage.removeItem(newIssueDraftKey())
  } catch {
    /* no storage: the text lives as long as the page */
  }
}

export function clearNewIssueForm(): void {
  Object.assign(newIssueForm, empty())
  keepNewIssueForm()
}
