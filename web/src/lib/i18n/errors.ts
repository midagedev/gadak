import type { MessageKey } from './catalog'

/**
 * `fail()` / `failJira` / `failCreate` codes from internal/server/write.go →
 * catalog keys. Only codes whose sentence differs from the operation generic
 * (or is reused from an existing write.* key). Unknown snake_case codes must
 * not appear here — writeErrorMessage falls those back to the caller's generic
 * sentence. failCreate's codes are derived from write.go by catalog.test.ts.
 */
export const WRITE_ERROR_KEYS = {
  // Same latch for pulls and writes (GDK-507): the sentence carries the
  // unfreeze path, so it serves both.
  workspace_frozen: 'sync.frozen',
  credential_required: 'write.needToken',
  credential_rejected: 'write.tokenRejected',
  workspace_busy: 'write.workspaceBusy',
  jira_unavailable: 'write.jiraUnavailable',
  write_unanswered: 'write.unanswered',
  write_applied_mirror_stale: 'write.mirrorStale',
  not_found: 'write.notFound',
  summary_required: 'write.titleRequired',
  summary_too_long: 'write.summaryTooLong',
  project_issue_type_and_summary_required: 'write.requiredFields',
  project_required: 'write.projectRequired',
  issue_type_required: 'write.issueTypeRequired',
  priority_required: 'write.priorityRequired',
  project_not_mirrored: 'write.projectNotMirrored',
  description_changed: 'write.descriptionChanged',
  field_not_editable: 'write.fieldNotEditable',
  site_required: 'write.siteRequired',
  file_too_large: 'write.fileTooLarge',
  invalid_token_expires: 'onboarding.errExpires',
} as const satisfies Record<string, MessageKey>

/**
 * True when a failed write is a finished one: the origin has it and only the
 * copy here could not be re-read. The typed text is done with, as after a
 * success, and the sentence says not to repeat it (GDK-2203).
 */
export function writeLanded(code: string | null | undefined): boolean {
  return code === 'write_applied_mirror_stale'
}

const GADAK_ERROR_CODE = /^[a-z][a-z0-9_]*$/

/**
 * Map a write-endpoint `error` body to a user-facing sentence.
 * Known codes → catalog. Unknown snake_case codes → fallback (never the raw
 * code). Anything else is Jira prose from failJira's APIError.Message() and
 * is returned as-is.
 */
export function writeErrorMessage(
  code: string | null | undefined,
  fallback: string,
  translate: (key: MessageKey) => string,
): string {
  if (!code) return fallback
  if (Object.prototype.hasOwnProperty.call(WRITE_ERROR_KEYS, code)) {
    return translate(WRITE_ERROR_KEYS[code as keyof typeof WRITE_ERROR_KEYS])
  }
  if (GADAK_ERROR_CODE.test(code)) return fallback
  return code
}

/** writeErrorMessage plus what Jira says about single fields (`jira_errors`). */
export function writeRejectionMessage(
  code: string | null | undefined,
  fieldErrors: unknown,
  fallback: string,
  translate: (key: MessageKey) => string,
): string {
  const head = writeErrorMessage(code, fallback, translate)
  if (typeof fieldErrors !== 'object' || fieldErrors === null) return head
  const extras = Object.entries(fieldErrors)
    .filter(([, val]) => typeof val === 'string' && val !== '' && !head.includes(val))
    .map(([field, val]) => `${field}: ${val}`)
  return [head, ...extras].join('; ')
}
