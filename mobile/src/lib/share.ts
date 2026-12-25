/*
 * Share an issue key from the detail screen (GDK-877).
 *
 * Runes-free: this module builds the payload and picks the road; the screen
 * hands it the platform pieces (navigator.share when the browser has one,
 * the clipboard, the toast callbacks). Two roads, one payload:
 *
 *   navigator.share present → the OS share sheet (text = "<KEY> <summary>",
 *                              url = the origin's own page when the row has
 *                              an absolute one — items.url, GDK-1308's rule:
 *                              the built-in tracker's relative /browse/KEY
 *                              is not an origin page and stays out).
 *   absent                  → clipboard copy of the same words, announced
 *                              on the app toast host with the copy toast
 *                              the link taps already use (GDK-1504).
 */

/** The row fields the share reads. `url` is the origin's own page when
 *  the mirror stored one (items.url, verbatim). */
export interface ShareSubject {
  issue_key: string
  summary: string
  url?: string | null
}

/** Web Share API shape (the subset the phone sends). */
export interface SharePayload {
  title: string
  text: string
  url?: string
}

export class ShareRefused extends Error {}

/** Issue key shape — the same regex adf-links.ts uses:
 *  letters before the dash, digits after. */
const ISSUE_KEY = /^[A-Za-z][A-Za-z0-9]*-[0-9]+$/
const ABSOLUTE_HTTP = /^https?:\/\//i
/** The payload for one issue. Throws ShareRefused when the subject is not an
 *  issue row, or its url is not a page. */
export function buildSharePayload(subject: ShareSubject): SharePayload {
  const key = String(subject.issue_key ?? '').trim()
  if (!ISSUE_KEY.test(key)) throw new ShareRefused('share: refused — not an issue key')
  const summary = String(subject.summary ?? '').trim()
  const url = (subject.url ?? '').trim()
  if (url !== '' && !ABSOLUTE_HTTP.test(url) && !url.startsWith('/')) {
    // A non-http scheme (gadak://, javascript:) is never a share url.
    throw new ShareRefused('share: refused — the url is not an origin page')
  }
  const payload: SharePayload = {
    title: key,
    text: summary === '' ? key : `${key} ${summary}`,
  }
  if (ABSOLUTE_HTTP.test(url)) payload.url = url
  return payload
}

/** The clipboard form of a payload: the words, then the page on its own
 *  line when there is one — the desk's copy-link order. */
export function clipboardText(p: SharePayload): string {
  return p.url ? `${p.text}\n${p.url}` : p.text
}

export type ShareOutcome = 'shared' | 'cancelled' | 'copied' | 'copyFailed'

export interface ShareDeps {
  /** navigator.share bound to navigator, or undefined when the browser
   *  has none — feature detection is the caller's, so a test can stand in
   *  either platform. */
  share?: (data: SharePayload) => Promise<void>
  writeClipboard: (text: string) => Promise<void>
  onCopied: () => void
  onCopyFailed: () => void
}

/**
 * Shares the payload by the best road the platform offers. A share sheet
 * the person dismissed (AbortError) is 'cancelled' and announces nothing;
 * a share that failed for any other reason falls through to the clipboard
 * so the words still land somewhere.
 */
export async function shareIssue(payload: SharePayload, deps: ShareDeps): Promise<ShareOutcome> {
  if (deps.share) {
    try {
      await deps.share(payload)
      return 'shared'
    } catch (err) {
      if (err instanceof Error && err.name === 'AbortError') return 'cancelled'
      // fall through to the clipboard
    }
  }
  try {
    await deps.writeClipboard(clipboardText(payload))
    deps.onCopied()
    return 'copied'
  } catch {
    deps.onCopyFailed()
    return 'copyFailed'
  }
}
