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
 *  throwing this away; Cancel and a finished create clear it (GDK-2228). In
 *  memory: a reload or another workspace starts empty. */
export const newIssueForm = $state(empty())

export function clearNewIssueForm(): void {
  Object.assign(newIssueForm, empty())
}
