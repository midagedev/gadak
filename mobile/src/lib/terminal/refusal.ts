import type { MessageKey } from '../i18n'

/*
 * One owner for refusal copy (GDK-1121): the server said "no" to *you*, and the
 * reason travels in the HTTP status plus the `error` code. Two readers share
 * this map: the terminal strip (Shell.svelte) and api.ts errorMessage(). Neither
 * may spell a refusal sentence of its own.
 *
 * Honest limit, measured: the REST create path (POST sessions/) carries the
 * status and code, and that is where refusal kinds are decided. The WebSocket
 * upgrade cannot join — a browser close event carries no HTTP status, so a 403
 * on the upgrade itself still reads as 'network'. A shell that dies *after*
 * opening is a dropped session, not a refusal.
 */

/** Which "no" the server said — each kind owns one catalog sentence. */
export type RefusalKind = 'shell' | 'viewer' | 'other'

/** The catalog key per kind. Keyed copy, never literal sentences. */
export const REFUSAL_KEYS: Record<RefusalKind, MessageKey> = {
  // The terminal gate wants a token from whoever does not come through tailscale
  // serve as the owner, and a page has none. The way in is that account
  // (GDK-1972).
  shell: 'terminal.refusal.hosted',
  // 403 viewer_rejected: tailscale serve vouched for the person, but the
  // login is not the account that owns this machine — the shell is the
  // owner's (GDK-1972). Only that proxy can produce this code, so the
  // sentence can name the account situation.
  viewer: 'terminal.refusal.viewer',
  // Any other 401/403, including a body with no code.
  other: 'terminal.refusal.other',
}

/**
 * (status, code) → kind, or null when this is not a refusal. Only 401/403
 * are refusal-class; everything else (network, 5xx, 404) keeps its existing
 * copy and is none of this module's business.
 */
export function classifyRefusal(status: number, code: string | null): RefusalKind | null {
  if (status !== 401 && status !== 403) return null
  if (code === 'pairing_rejected' || code === 'scope_rejected') return 'shell'
  if (code === 'viewer_rejected') return 'viewer'
  return 'other'
}
