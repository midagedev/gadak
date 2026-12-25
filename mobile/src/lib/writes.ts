// Thin typed wrappers over request() for every write the phone sends
// (GDK-1497 A2). Screens hold no request bodies — the method, path, and
// JSON body for each verb live here once, mirroring web/src/lib/api.ts's
// write wrappers so the two companions cannot drift apart silently: the
// assignee PUT means {account_id} on both, null clearing on both.

import { errorMessage, request, ApiError, type FetchLike, type ApiSession, type Envelope } from './api'
import { t, writeLanded } from './i18n'
import { applyLabelEdits, type LabelDelta } from './labels'
import type { CommentBody } from './composer-attach'
import type {
  CommentWriteResponse,
  CreateIssuePayload,
  CreateMetaResponse,
  DescriptionWriteResponse,
  IssueLite,
  IssueWriteResponse,
  PrioritiesResponse,
  UsersResponse,
} from './types'

/** Test seam + search abort, forwarded verbatim into request(). */
export interface WriteOpts {
  session?: ApiSession
  fetchFn?: FetchLike
  signal?: AbortSignal
}

/** A write that is done. `res` is null when the server could not re-read the
 *  issue afterwards; `notice` then says so, and says not to repeat it. */
export interface Landed<T> {
  res: T | null
  notice: string | null
}

/**
 * The one place that decides what a write's end means (GDK-2202, GDK-2203).
 * Resolves: it is saved, so the screen clears the text and closes. Throws: it
 * was refused or nobody knows (errorMessage says which), so the text stays.
 * Nothing here or above it sends a write a second time.
 */
export async function land<T>(write: Promise<T>): Promise<Landed<T>> {
  try {
    return { res: await write, notice: null }
  } catch (err) {
    if (err instanceof ApiError && writeLanded(err.code)) {
      return { res: null, notice: t('write.mirrorStale') }
    }
    throw err
  }
}

/** Unwraps the envelope — a 2xx write always carries its issue back. */
async function unwrap<T>(pending: Promise<Envelope<T>>): Promise<T> {
  const env = await pending
  if (env.body === null) throw new ApiError('bad_response', env.status)
  return env.body
}

/** POST `<key>/transition/` — the id the catalog offered, never a name. */
export function moveStatus(
  issueKey: string,
  transitionId: string,
  opts: WriteOpts = {},
): Promise<IssueWriteResponse> {
  return unwrap(
    request(`issues/${encodeURIComponent(issueKey)}/transition/`, {
      method: 'POST',
      body: { transition_id: transitionId },
      ...opts,
    }),
  )
}

/** POST `<key>/comment/` — the body is composer-attach.ts's commentBody. */
export function postComment(
  issueKey: string,
  body: CommentBody,
  opts: WriteOpts = {},
): Promise<CommentWriteResponse> {
  return unwrap(
    request(`issues/${encodeURIComponent(issueKey)}/comment/`, { method: 'POST', body, ...opts }),
  )
}

/** Which photo did not go up, and why. An unanswered upload names no failure:
 *  the photo may be on the issue. */
export function uploadErrorMessage(name: string, err: unknown): string {
  const why = errorMessage(err)
  if (err instanceof ApiError && err.code === 'write_unanswered') return why
  return `${t('write.attachFailed', { name })}. ${why}`
}

/** POST `pages/<key>/comment/` — a wiki page's comment. */
export async function postPageComment(
  pageKey: string,
  text: string,
  opts: WriteOpts = {},
): Promise<void> {
  await request(`issues/pages/${encodeURIComponent(pageKey)}/comment/`, {
    method: 'POST',
    body: { text },
    ...opts,
  })
}

/** PUT `<key>/assignee/` — `null` clears (the Unassigned row). */
export function setAssignee(
  issueKey: string,
  accountId: string | null,
  opts: WriteOpts = {},
): Promise<IssueWriteResponse> {
  return unwrap(
    request(`issues/${encodeURIComponent(issueKey)}/assignee/`, {
      method: 'PUT',
      body: { account_id: accountId },
      ...opts,
    }),
  )
}

/**
 * The stale-assignee refusal (GDK-2073): what the 409 assignee_changed body
 * carried — the refreshed row naming the holder this cache did not show, and
 * the holder's display name (null when nobody holds it) — or null when err
 * is anything else. Lives here rather than in the sheet so the wire shape
 * has one owner and a test that needs no DOM mount: AssigneeSheet keeps the
 * sheet open on it and says who took the issue; picking again replaces them,
 * because the refusal refreshed the server's cache.
 */
export function assigneeStaleRefusal(err: unknown): { issue: IssueLite; holderName: string | null } | null {
  if (!(err instanceof ApiError) || err.code !== 'assignee_changed' || !err.body) return null
  const issue = err.body.issue as IssueLite | undefined
  if (!issue || !issue.issue_key) return null
  const holder = err.body.current_assignee as { display_name?: string } | null | undefined
  return { issue, holderName: holder?.display_name || null }
}

/** PUT `<key>/priority/` — `null` clears (the None row). Site id, never the name. */
export function setPriority(
  issueKey: string,
  priorityId: string | null,
  opts: WriteOpts = {},
): Promise<IssueWriteResponse> {
  return unwrap(
    request(`issues/${encodeURIComponent(issueKey)}/priority/`, {
      method: 'PUT',
      body: { priority_id: priorityId },
      ...opts,
    }),
  )
}

/** PUT `<key>/summary/` — trim before sending; empty is refused client-side. */
export function setSummary(
  issueKey: string,
  summary: string,
  opts: WriteOpts = {},
): Promise<IssueWriteResponse> {
  return unwrap(
    request(`issues/${encodeURIComponent(issueKey)}/summary/`, {
      method: 'PUT',
      body: { summary },
      ...opts,
    }),
  )
}

/**
 * PUT `<key>/description/` — markdown; null or whitespace clears. `base` is
 * the text the editor was opened with, so a change made since is refused
 * (409 description_changed, see descriptionConflict) and not overwritten.
 * `force` is "save anyway", for that and for 409 format_loss (the phone's
 * plain textarea would drop formatting). 409 placeholder carries the
 * server's sentence in ApiError.serverMessage.
 */
export function setDescription(
  issueKey: string,
  description: string | null,
  opts: WriteOpts & { base?: string; force?: boolean } = {},
): Promise<DescriptionWriteResponse> {
  const { base, force, ...rest } = opts
  return unwrap(
    request(`issues/${encodeURIComponent(issueKey)}/description/`, {
      method: 'PUT',
      body: {
        description,
        ...(base !== undefined ? { base } : {}),
        ...(force ? { force: true } : {}),
      },
      ...rest,
    }),
  )
}

/** The text at the origin when a save was refused because it changed since
 *  `base` (GDK-2201); null for any other failure. */
export function descriptionConflict(err: unknown): string | null {
  if (!(err instanceof ApiError) || err.code !== 'description_changed') return null
  const current = err.body?.current
  return typeof current === 'string' ? current : null
}

/**
 * PUT `<key>/labels/` — what was added and removed, so a label somebody else
 * put on meanwhile stays (GDK-2158). A label with a space in it is a label
 * Jira refuses, so the caller splits before it gets here (lib/labels.ts).
 *
 * A server from before that answers 400 invalid_body, having written nothing,
 * and gets the form it knows: the whole set, made from `freshest()`.
 */
export async function setLabels(
  issueKey: string,
  delta: LabelDelta,
  freshest: () => readonly string[],
  opts: WriteOpts = {},
): Promise<IssueWriteResponse> {
  const put = (body: LabelDelta | { labels: string[] }) =>
    unwrap<IssueWriteResponse>(
      request(`issues/${encodeURIComponent(issueKey)}/labels/`, { method: 'PUT', body, ...opts }),
    )
  try {
    return await put(delta)
  } catch (err) {
    if (!(err instanceof ApiError) || err.status !== 400 || err.code !== 'invalid_body') throw err
    return put({ labels: applyLabelEdits(freshest(), delta) })
  }
}

/** PUT `<key>/duedate/` — `YYYY-MM-DD`, or `null` to clear it. */
export function setDuedate(
  issueKey: string,
  duedate: string | null,
  opts: WriteOpts = {},
): Promise<IssueWriteResponse> {
  return unwrap(
    request(`issues/${encodeURIComponent(issueKey)}/duedate/`, {
      method: 'PUT',
      body: { duedate },
      ...opts,
    }),
  )
}

/** POST `create/` — the server resolves the default issue type; only
 *  summary is required, and the phone sends just what the person filled. */
export function createIssue(
  payload: CreateIssuePayload,
  opts: WriteOpts = {},
): Promise<IssueWriteResponse> {
  return unwrap(request('issues/create/', { method: 'POST', body: payload, ...opts }))
}

/** GET `create-meta/` — more than one project means the sheet asks which. */
export function getCreateMeta(opts: WriteOpts = {}): Promise<CreateMetaResponse> {
  return unwrap(request('issues/create-meta/', opts))
}

/** GET `<key>/priorities/` — per-key: Linear rows answer 0-4, Jira rows the site list. */
export function getPriorities(issueKey: string, opts: WriteOpts = {}): Promise<PrioritiesResponse> {
  return unwrap(request(`issues/${encodeURIComponent(issueKey)}/priorities/`, opts))
}

/** GET `<key>/users/?q=` — the debounced keystrokes' search; abortable. */
export function searchUsers(
  issueKey: string,
  q: string,
  opts: WriteOpts = {},
): Promise<UsersResponse> {
  return unwrap(
    request(`issues/${encodeURIComponent(issueKey)}/users/?q=${encodeURIComponent(q)}`, opts),
  )
}
