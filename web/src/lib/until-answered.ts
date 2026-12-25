/** Between two tries of a boot-time read that got no answer. */
const RETRY_MS = 15_000

/**
 * A read the app needs one answer to. The returned function resolves after its
 * first try, answered or not, so boot never waits for a server that is not
 * there; a try that throws is followed by the next one until one returns.
 * Never more than one timer: calling it again starts over.
 */
export function untilAnswered(ask: () => Promise<void>, label: string): () => Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined
  let latest = 0
  return async function attempt(): Promise<void> {
    clearTimeout(timer)
    const mine = ++latest
    try {
      await ask()
    } catch (e) {
      console.warn(`[me] ${label}: no answer, asking again`, e)
      if (mine === latest) timer = setTimeout(() => void attempt(), RETRY_MS)
    }
  }
}
