// The one transport module (DESIGN.md §5). Two branches, split here and
// nowhere else:
//   dev      — the vite dev server proxies /api to the serve on
//              127.0.0.1:7899 (same origin, browser fetch). The endpoint in
//              the pairing meta is ignored; loopback needs no bearer but we
//              attach one when present, which the gate tolerates.
//   packaged — @tauri-apps/plugin-http (native reqwest: no Origin header,
//              no CORS) against the paired endpoint with the Keychain token.
//
// Error bodies are `{"error": code}`. errorMessage() maps the code to copy;
// the one text it passes on is the origin's own reason for refusing a write.
// The token never appears in an error, a log line, or a URL.

import { demoRequest, isDemoSession } from './demo'
import { inDialScope, loopbackAllowedHere } from './dial-scope'
import { runtimeMode } from './runtime'
import { t, writeRejectionMessage } from './i18n'
import { classifyRefusal, REFUSAL_KEYS } from './terminal/refusal'
import type { ApiError as WebApiError } from '../../../web/src/lib/api'

const IS_DEV = import.meta.env.DEV

export interface ApiSession {
  endpoint: string
  token: string | null
}

let session: ApiSession = { endpoint: '', token: null }

/** The session as it is now, for a flow of several requests that must all go
 *  to the serve the first one went to (GDK-2204). */
export function apiSession(): ApiSession {
  return session
}

export function configureApi(s: ApiSession): void {
  session = s
}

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

/** Joins the API base with a relative path — exported for tests. */
export function apiUrl(endpoint: string, path: string, dev: boolean = IS_DEV): string {
  const base = dev ? '' : endpoint.replace(/\/+$/, '')
  return `${base}${API_V1}${path}`
}

/**
 * The same join, resolved so the result still means something outside this
 * WebView (GDK-1503). apiUrl() answers "what do I dial", and in dev that is
 * a bare path because the vite proxy is same-origin — but a *copied* link is
 * pasted somewhere else, where a path resolves against the wrong host or
 * nothing at all. Dev resolves it against the page origin (the proxy is the
 * serve), packaged against the paired endpoint apiUrl already joined.
 *
 * The session is module-private, which is why this lives here and not in the
 * one caller; endpoint/dev/origin are test seams, same as apiUrl's `dev`.
 */
export function absoluteApiUrl(
  path: string,
  opts: { endpoint?: string; dev?: boolean; origin?: string } = {},
): string {
  const dev = opts.dev ?? IS_DEV
  const url = apiUrl(opts.endpoint ?? session.endpoint, path, dev)
  if (!url.startsWith('/')) return url
  const origin = opts.origin ?? (typeof location === 'undefined' ? '' : location.origin)
  return `${origin.replace(/\/+$/, '')}${url}`
}

/**
 * Builds request headers — exported for tests. Bearer only when a token
 * exists. The flag is about a *JSON* body on purpose (GDK-1872): a multipart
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
  token: string | null,
  hasJsonBody: boolean,
  actorName?: string | null,
): Record<string, string> {
  const h: Record<string, string> = {}
  if (token) h['Authorization'] = `Bearer ${token}`
  if (hasJsonBody) h['Content-Type'] = 'application/json'
  const name = actorName?.trim() ?? ''
  if (name !== '') h[ACTOR_NAME_HEADER] = encodeURIComponent(name)
  return h
}

/** The declared-name header (GDK-1973) — the value is percent-encoded text. */
export const ACTOR_NAME_HEADER = 'X-Gadak-Actor-Name'

export type FetchLike = (url: string, init: RequestInit) => Promise<Response>

/**
 * What the packaged transport is told beside the request (plugin-http's
 * ClientOptions; window.fetch ignores both). It has no limits of its own: a
 * host that is down would hold a request for the OS's own minute, and a
 * redirect would be followed with the token to wherever it points. Only the
 * connect is limited. A write that got through has no limit, because giving
 * up on it would not undo it (GDK-2207).
 */
const NATIVE_LIMITS = { connectTimeout: 10_000, maxRedirections: 0 }

/** A request that changes something, so "no answer" is not "not done". */
function isWrite(opts: RequestOpts): boolean {
  return (opts.method ?? 'GET') !== 'GET'
}

async function pickFetch(): Promise<FetchLike> {
  // Dev rides the page's own fetch through the vite proxy; hosted does the
  // same against the serve origin it was loaded from (GDK-1966) — the
  // plugin would be the one native dial a hosted page must never make.
  if (IS_DEV || runtimeMode() === 'hosted') return (url, init) => window.fetch(url, init)
  const mod = await import('@tauri-apps/plugin-http')
  return mod.fetch as FetchLike
}

/**
 * The session strip's boundary — where the previous session of person reads
 * ended (GDK-1537). It rides a header, not the bootstrap body, because the
 * body is exactly what a conditional GET does not get: a phone that already
 * holds the issue set sends If-None-Match, receives a bodiless 304, and used
 * to learn nothing — so the strip went missing on the one morning nothing had
 * changed. Absent (undefined/null) on a demo bundle and on a serve older than
 * 0.21.
 */
export const SESSION_BOUNDARY_HEADER = 'X-Gadak-Session-Boundary'

export interface Envelope<T> {
  status: number
  etag: string | null
  body: T | null
  /** SESSION_BOUNDARY_HEADER, when the answer carried one. Optional: the
   *  demo branch synthesizes envelopes with no headers to read. */
  sessionBoundary?: string | null
}

interface RequestOpts {
  method?: string
  body?: unknown
  etag?: string | null
  /** Overrides the configured session — the pairing probe uses this. */
  session?: ApiSession
  /**
   * A multipart body, the one kind that is not JSON (GDK-1872: attach a photo
   * from the field). Mutually exclusive with `body`. It is handed to the
   * runtime untouched and NO Content-Type is set, because the boundary is
   * generated by whichever fetch answers: the WebView's own, or
   * plugin-http's, which builds a `new Request(input, init)` and copies the
   * header that Request stamped only when the caller declared none
   * (@tauri-apps/plugin-http/dist-js/index.js:66-75). Declaring one here
   * would send a boundary-less multipart type and the server's FormFile
   * would refuse it.
   */
  form?: FormData
  /** Test seam: same role as apiUrl's `dev` parameter. */
  dev?: boolean
  /** Test seam. */
  fetchFn?: FetchLike
  /** Caller-initiated abort (the assignee search's debounced keystrokes). */
  signal?: AbortSignal
}

/**
 * Shared transport core: URL, scope refusal, headers, dial, error mapping.
 * Everything except the body parse, which differs by kind — request() reads
 * JSON, requestBlob() reads bytes. Throwing is the same in both: see request.
 */
async function dial(path: string, opts: RequestOpts): Promise<Response> {
  // Two bodies is a programming error, not a server verdict: refused here,
  // before the scope check and before a fetch is even chosen, so no caller
  // can ship a request whose Content-Type contradicts its bytes.
  if (opts.body !== undefined && opts.form !== undefined) {
    throw new ApiError('bad_request', 0)
  }
  const s = opts.session ?? session
  const dev = opts.dev ?? IS_DEV
  const url = apiUrl(s.endpoint, path, dev)
  // The scope check is the Tauri capability list's shadow (dial-scope.ts),
  // platform arm included (GDK-2009): on iOS the shadow is default.json
  // alone, so a loopback pairing is refused HERE — named below — instead of
  // passing the check and folding the plugin's own refusal into 'network'.
  // A hosted page's URL is the bare same-origin path `/api/v1/…`, which
  // `new URL` cannot parse — there is no Tauri scope in a browser tab, so
  // hosted skips the check rather than fail on its own address book
  // (GDK-1966). Dev already skips it (the proxy is the boundary).
  if (!dev && runtimeMode() !== 'hosted' && !inDialScope(url, loopbackAllowedHere())) {
    throw new ApiError('endpoint_out_of_scope', 0)
  }
  const doFetch = opts.fetchFn ?? (await pickFetch())
  const headers = apiHeaders(s.token, opts.body !== undefined, actorName)
  if (opts.etag) headers['If-None-Match'] = opts.etag
  // Known before the tap: such a request never leaves the phone.
  const offline = typeof navigator !== 'undefined' && navigator.onLine === false
  let res: Response
  try {
    const init: RequestInit & typeof NATIVE_LIMITS = {
      ...NATIVE_LIMITS,
      method: opts.method ?? 'GET',
      headers,
      // The FormData goes through untouched — serializing it is the
      // runtime's job, and so is the Content-Type that names its boundary.
      body: opts.form ?? (opts.body !== undefined ? JSON.stringify(opts.body) : undefined),
      signal: opts.signal,
    }
    res = await doFetch(url, init)
  } catch (err) {
    // A caller-initiated abort is not a network verdict; the caller already
    // knows (it aborted) and drops the result by sequence, not by error.
    if (opts.signal?.aborted) throw err
    throw new ApiError(isWrite(opts) && !offline ? 'write_unanswered' : 'network', 0)
  }
  // No route of the server answers one: this is not the server talking.
  if (res.status >= 300 && res.status < 400 && res.status !== 304) {
    throw new ApiError('bad_response', res.status)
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
 * Core request. Throws ApiError('endpoint_out_of_scope') before dialing
 * when the packaged session endpoint sits outside the `http:default`
 * capability scope — the refusal the plugin would make anyway, named
 * instead of swallowed (GDK-1048: this used to surface as 'network', with
 * zero requests in the serve log to tell the two apart). ApiError('network')
 * when the server is unreachable, ApiError(code) for `{"error": code}`
 * bodies; returns the envelope otherwise (304 comes back with body null).
 */
export async function request<T>(path: string, opts: RequestOpts = {}): Promise<Envelope<T>> {
  // The demo session's whole transport branch (GDK-1051): demo.ts owns it.
  if (isDemoSession()) return demoRequest<T>(path, opts)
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
 * scope refusals and error codes are identical for both kinds. The demo
 * session has no attachment bytes — its bundle is JSON only — so it refuses
 * rather than pretending.
 */
export async function requestBlob(path: string, opts: RequestOpts = {}): Promise<Blob> {
  if (isDemoSession()) throw new ApiError('not_found', 404)
  const res = await dial(path, opts)
  try {
    return await res.blob()
  } catch {
    throw new ApiError('network', 0)
  }
}

/** Server codes → copy. Never the raw code, and never the token. */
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
    case 'endpoint_out_of_scope':
      // Names a cause the generic 'network' line cannot ("the server is
      // down" vs "this app never sent the request") — GDK-1048.
      return t('app.endpointScope')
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

/** True when the failure means the pairing itself is dead (re-pair needed). */
export function isPairingDead(err: unknown): boolean {
  return (
    err instanceof ApiError &&
    (err.code === 'pairing_rejected' || err.code === 'scope_rejected' || err.code === 'forbidden_host')
  )
}
