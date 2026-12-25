// The one transport module (DESIGN.md §5). The page comes from the serve it
// talks to, so every request is a same-origin fetch: no address to choose and no
// token to carry. In dev, vite's proxy stands in for that serve.
//
// Error bodies are `{"error": code}`. errorMessage() maps the code to copy;
// the one text it passes on is the origin's own reason for refusing a write.

import { t, writeRejectionMessage } from './i18n'
import { classifyRefusal, REFUSAL_KEYS } from './terminal/refusal'
import type { ApiError as WebApiError } from '../../../web/src/lib/api'

/**
 * The declared name (GDK-1973) rides every request once set — pushed here by
 * the store, which owns its persistence, because this module must not import
 * the store: the store imports this module, and the reverse edge would be a
 * cycle. Null (or empty) sends no header, which is the workspace-default
 * attribution the server falls back to.
 */
let actorName: string | null = null

export function setApiActorName(name: string | null): void {
  const trimmed = name?.trim() ?? ''
  actorName = trimmed !== '' ? trimmed : null
}

/**
 * The shared pair (code, status) is pinned to the desk's declaration
 * (GDK-1132): `implements Pick<WebApiError, …>` is type-only, so nothing of
 * the desktop's module loads here, but a rename on the desk breaks this
 * build instead of drifting. The extras differ on purpose — the desk carries
 * jiraErrors, the phone carries serverMessage (the placeholder refusal's own
 * words) and, since GDK-2073, the parsed refusal body the desk's ApiError
 * already carried (its `body`, GDK-1713): a 4xx is an answer, and the
 * assignee-stale 409 hands over the holder and the refreshed row. The
 * phone's `code` stays required where the desk's is nullable: this
 * constructor always has one.
 */
export class ApiError extends Error implements Pick<WebApiError, 'code' | 'status'> {
  /**
   * The `message` field of a `{"error": code, "message": text}` body, when
   * the server sent one. Only the placeholder refusal (409) carries text a
   * person should read; errorMessage() never echoes it, and the one caller
   * that shows it (the description editor) marks it as the server's words.
   */
  constructor(
    public code: string,
    public status: number,
    public serverMessage: string | null = null,
    /** The parsed refusal body, when the server sent JSON. Read by the
     * caller that knows which code it is waiting for, never echoed. */
    public body: Record<string, unknown> | null = null,
  ) {
    super(code)
  }
}

/**
 * The versioned prefix every request path hangs off — the same one the
 * server builds its attachment content_urls on (internal/server). Exported
 * so AdfBody can turn a rendered attachment URL back into a requestBlob
 * path without a second literal.
 */
export const API_V1 = '/api/v1/'

/** The path a request goes to. */
export function apiUrl(path: string): string {
  return `${API_V1}${path}`
}

/** The same with its host, for a link that is pasted somewhere else (GDK-1503). */
export function absoluteApiUrl(path: string): string {
  return `${location.origin}${apiUrl(path)}`
}

/**
 * Builds request headers — exported for tests. The flag is about a *JSON* body on purpose (GDK-1872): a multipart
 * upload rides `RequestOpts.form`, and its Content-Type cannot be written
 * here because only the runtime knows the boundary it generated.
 *
 * `actorName` (GDK-1973) is the declared name a person typed in Settings:
 * percent-encoded because header values are bytes and the name is text —
 * the server decodes before matching it against the tracker's actor block.
 * Absent (null/empty/whitespace) sends no header at all, so the server's
 * workspace-default attribution stands.
 */
export function apiHeaders(
  hasJsonBody: boolean,
  actorName?: string | null,
): Record<string, string> {
  const h: Record<string, string> = {}
  if (hasJsonBody) h['Content-Type'] = 'application/json'
  const name = actorName?.trim() ?? ''
  if (name !== '') h[ACTOR_NAME_HEADER] = encodeURIComponent(name)
  return h
}

/** The declared-name header (GDK-1973) — the value is percent-encoded text. */
export const ACTOR_NAME_HEADER = 'X-Gadak-Actor-Name'

export type FetchLike = (url: string, init: RequestInit) => Promise<Response>

/** A request that changes something, so "no answer" is not "not done". */
function isWrite(opts: RequestOpts): boolean {
  return (opts.method ?? 'GET') !== 'GET'
}

/**
 * The session strip's boundary — where the previous session of person reads
 * ended (GDK-1537). It rides a header, not the bootstrap body, because the
 * body is exactly what a conditional GET does not get: a phone that already
 * holds the issue set sends If-None-Match, receives a bodiless 304, and used
 * to learn nothing — so the strip went missing on the one morning nothing had
 * changed. Absent (undefined/null) on a serve older than 0.21.
 */
export const SESSION_BOUNDARY_HEADER = 'X-Gadak-Session-Boundary'

export interface Envelope<T> {
  status: number
  etag: string | null
  body: T | null
  /** SESSION_BOUNDARY_HEADER, when the answer carried one. */
  sessionBoundary: string | null
}

interface RequestOpts {
  method?: string
  body?: unknown
  etag?: string | null
  /**
   * A multipart body, the one kind that is not JSON (GDK-1872: attach a photo
   * from the field). Mutually exclusive with `body`. It is handed to the
   * browser untouched and NO Content-Type is set, because only the browser knows
   * the boundary it generated.
   */
  form?: FormData
  /** Test seam. */
  fetchFn?: FetchLike
  /** Caller-initiated abort (the assignee search's debounced keystrokes). */
  signal?: AbortSignal
}

/**
 * Shared transport core: URL, headers, dial, error mapping.
 * Everything except the body parse, which differs by kind — request() reads
 * JSON, requestBlob() reads bytes. Throwing is the same in both: see request.
 */
async function dial(path: string, opts: RequestOpts): Promise<Response> {
  // Two bodies is a programming error, not a server verdict: refused here,
  // so no caller
  // can ship a request whose Content-Type contradicts its bytes.
  if (opts.body !== undefined && opts.form !== undefined) {
    throw new ApiError('bad_request', 0)
  }
  const headers = apiHeaders(opts.body !== undefined, actorName)
  if (opts.etag) headers['If-None-Match'] = opts.etag
  // Known before the tap: such a request never leaves the phone.
  const offline = typeof navigator !== 'undefined' && navigator.onLine === false
  let res: Response
  try {
    const init: RequestInit = {
      method: opts.method ?? 'GET',
      headers,
      // The FormData goes through untouched — serializing it is the
      // runtime's job, and so is the Content-Type that names its boundary.
      body: opts.form ?? (opts.body !== undefined ? JSON.stringify(opts.body) : undefined),
      signal: opts.signal,
    }
    const url = apiUrl(path)
    res = await (opts.fetchFn ? opts.fetchFn(url, init) : window.fetch(url, init))
  } catch (err) {
    // A caller-initiated abort is not a network verdict; the caller already
    // knows (it aborted) and drops the result by sequence, not by error.
    if (opts.signal?.aborted) throw err
    throw new ApiError(isWrite(opts) && !offline ? 'write_unanswered' : 'network', 0)
  }
  if (res.status !== 304 && !res.ok) {
    // A 5xx without the server's own document is a proxy's: the write behind
    // it may have gone through.
    let code = isWrite(opts) && res.status >= 500 ? 'write_unanswered' : 'internal_error'
    let serverMessage: string | null = null
    let body: Record<string, unknown> | null = null
    try {
      const doc = (await res.json()) as { error?: unknown; message?: unknown }
      body = doc as Record<string, unknown>
      if (typeof doc.error === 'string' && doc.error !== '') code = doc.error
      if (typeof doc.message === 'string' && doc.message !== '') serverMessage = doc.message
    } catch {
      // Non-JSON error body (a proxy page, an empty reply): keep the generic code.
    }
    throw new ApiError(code, res.status, serverMessage, body)
  }
  return res
}

/**
 * Core request. Throws ApiError('network') when the server is unreachable (for
 * a write 'write_unanswered'), ApiError(code) for `{"error": code}`
 * bodies; returns the envelope otherwise (304 comes back with body null).
 */
export async function request<T>(path: string, opts: RequestOpts = {}): Promise<Envelope<T>> {
  const res = await dial(path, opts)
  const sessionBoundary = res.headers.get(SESSION_BOUNDARY_HEADER)
  if (res.status === 304) {
    return { status: 304, etag: res.headers.get('ETag'), body: null, sessionBoundary }
  }
  if (res.status === 204) return { status: 204, etag: null, body: null, sessionBoundary }
  let body: T
  try {
    body = (await res.json()) as T
  } catch {
    throw new ApiError(isWrite(opts) ? 'write_unanswered' : 'bad_response', res.status)
  }
  return { status: res.status, etag: res.headers.get('ETag'), body, sessionBoundary }
}

/**
 * Attachment bytes through the same road as JSON (GDK-1497): one dial, so
 * the error codes are identical for both kinds.
 */
export async function requestBlob(path: string, opts: RequestOpts = {}): Promise<Blob> {
  const res = await dial(path, opts)
  try {
    return await res.blob()
  } catch {
    throw new ApiError('network', 0)
  }
}

/** Server codes → copy. Never the raw code. */
export function errorMessage(err: unknown): string {
  if (!(err instanceof ApiError)) return t('app.errorNetwork')
  const { code, status, body, serverMessage } = err
  // Refusals (401/403) go through the one owner (GDK-1121) — the same map
  // the terminal strip renders, so a refusal reads identically everywhere
  // and forbidden_origin is never the generic line again. 'other' is no
  // answer yet: the tracker's own refusals wear those statuses too.
  const refusal = classifyRefusal(status, code)
  if (refusal && refusal !== 'other') return t(REFUSAL_KEYS[refusal])
  // Every arm is a catalog key (GDK-1150). This function was the last
  // English-sentence table in the app: the template gate could not see it
  // (a .ts file ships no markup), and these lines reach the reader on the
  // same screens the cataloged ones do — a Korean detail screen whose
  // error line is English is the defect, wherever the string was authored.
  switch (code) {
    case 'network':
      return t('app.errorNetwork')
    case 'not_found':
      return t('app.errorNotFound')
    case 'credential_required':
      return t('app.errorNoCredential')
    case 'bad_response':
      return t('app.errorBadResponse')
    case 'origin_rejected':
      // The wiki's refusals carry the origin's words beside the code.
      return serverMessage ?? t(REFUSAL_KEYS.other)
    default:
      // The desk's table, so a refused write reads the same on both.
      return writeRejectionMessage(code, body?.jira_errors, t(REFUSAL_KEYS.other), t)
  }
}

/** True when the serve does not let this browser in at all. */
export function isShutOut(err: unknown): boolean {
  return (
    err instanceof ApiError &&
    (err.code === 'pairing_rejected' || err.code === 'scope_rejected' || err.code === 'forbidden_host')
  )
}
