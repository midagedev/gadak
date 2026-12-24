/*
 * GDK-1566: one cap for the origin round-trips a dropdown menu waits on.
 *
 * The write-path catalog endpoints (site + per-issue priorities, transitions)
 * proxy straight to the origin. When the origin is unreachable the proxy holds
 * the socket for its own upstream timeout — measured 15.02 s on a 502 — while
 * the menu sits on a bare "Loading…" with no elapsed signal and no way out.
 * The mirror is local and fast; anything still unanswered at this cap is not
 * coming back in time to be useful, so the menu must say something (cached
 * catalog or an error with Retry) instead of nothing.
 *
 * One constant because the three loaders (BulkBar priority, PriorityPicker,
 * StatusTransition) are one defect — the audit found them by their shared
 * shape, and a per-caller number would let the next copy reintroduce the wait.
 * e2e imports the constant so no spec re-derives it (no magic numbers).
 *
 * The cap is a client-side Promise.race — the request itself is not aborted:
 * a late success is kept for the next open or Retry. The priority loaders keep
 * it in the write store; a menu with no store entry uses LateAnswer.
 */

/** How long a menu waits on one origin round-trip before falling back. */
export const MENU_ORIGIN_TIMEOUT_MS = 6000

/** Rejects with this when the race times out. */
export class MenuOriginTimeout extends Error {
  constructor() {
    super(`origin did not answer within ${MENU_ORIGIN_TIMEOUT_MS} ms`)
    this.name = 'MenuOriginTimeout'
  }
}

/**
 * Race a menu's origin call against the shared cap.
 * Resolves with the call's own result; rejects with MenuOriginTimeout at the
 * cap. Store errors (ApiError) pass through unwrapped — credential refusals
 * keep their existing dialog path.
 */
export function withMenuTimeout<T>(call: Promise<T>): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const timer = setTimeout(() => reject(new MenuOriginTimeout()), MENU_ORIGIN_TIMEOUT_MS)
    call.then(
      (v) => {
        clearTimeout(timer)
        resolve(v)
      },
      (e) => {
        clearTimeout(timer)
        reject(e)
      },
    )
  })
}

/**
 * One menu's origin question, asked under the shared cap without losing a slow
 * answer (GDK-2136). On an origin that always needs longer than the cap, a menu
 * that dropped the late answer and asked again on Retry could never open.
 *
 * `id` is what the answer is valid for. A Retry joins the request still in
 * flight, and an answer that arrived after the cap is handed out once. The menu
 * that already shows its failure row is not changed under the reader.
 */
export class LateAnswer<T> {
  #flight: { id: string; call: Promise<T> } | null = null
  #late: { id: string; value: T } | null = null

  async ask(id: string, request: () => Promise<T>): Promise<T> {
    const late = this.#late
    this.#late = null
    if (late?.id === id) return late.value
    if (this.#flight?.id !== id) {
      const flight = { id, call: request() }
      this.#flight = flight
      flight.call.then(
        (value) => {
          if (this.#flight !== flight) return
          this.#flight = null
          this.#late = { id, value }
        },
        () => {
          if (this.#flight === flight) this.#flight = null
        },
      )
    }
    const value = await withMenuTimeout(this.#flight!.call)
    this.#late = null // answered in time: the next open asks the origin again
    return value
  }
}
