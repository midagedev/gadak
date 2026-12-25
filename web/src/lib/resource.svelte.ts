/*
 * Shared async resource rune factory.
 *
 * Panel loaders (issue detail, document detail, …) share the same pattern:
 * key change → async reload, generation race guard, errorKind mapping, clear
 * when the key is empty. Optional `watch` re-triggers without changing the key
 * (e.g. write.detailNonce after a comment lands in the detail cache).
 *
 * A refetch that fails leaves the key's data where it is and marks it stale
 * (GDK-2220): the reader did not ask for it, and an editor may stand on it.
 */

import { ApiError } from './api'
import { reachability } from './reachability.svelte'

export type ResourceErrorKind = 'notfound' | 'network'

export interface ResourceOptions {
  /** Extra reactive deps that force a reload while the key is unchanged. */
  watch?: () => unknown
}

export interface Resource<T> {
  readonly data: T | null
  /** There is no data for this key, because its load failed. */
  readonly errorKind: null | ResourceErrorKind
  /** `data` is this key's, but the last refetch failed: say so beside it. */
  readonly staleKind: null | ResourceErrorKind
  /**
   * The rejection itself, kept alongside the coarse kind (GDK-1713). Some
   * refusals are answers a surface has to act on — a 409 that hands over the
   * boards to choose between — and `errorKind` deliberately flattens those to
   * "network". Callers that know the endpoint read this; the rest ignore it.
   */
  readonly error: unknown
  readonly loading: boolean
  reload(): void
}

export function createResource<T>(
  getKey: () => string | null | undefined,
  loader: (key: string) => Promise<T>,
  opts?: ResourceOptions,
): Resource<T> {
  let data = $state<T | null>(null)
  /** What `data` was loaded for. A new key shows the old data until it loads. */
  let dataKey: string | null = null
  let errorKind = $state<null | ResourceErrorKind>(null)
  let staleKind = $state<null | ResourceErrorKind>(null)
  let error = $state<unknown>(null)
  let loading = $state(false)
  let gen = 0

  async function load(k: string): Promise<void> {
    const my = ++gen
    errorKind = null
    error = null
    // The same key's mark stays until an answer, or a Retry would blink.
    if (k !== dataKey) staleKind = null
    loading = true
    try {
      const d = await loader(k)
      if (my !== gen) return
      data = d
      dataKey = k
      staleKind = null
    } catch (e) {
      if (my !== gen) return
      const status = e instanceof ApiError ? e.status : 0
      const kind = status === 404 ? 'notfound' : 'network'
      if (k === dataKey) {
        staleKind = kind
        return
      }
      errorKind = kind
      error = e
      data = null
      dataKey = null
    } finally {
      if (my === gen) loading = false
    }
  }

  function reload(): void {
    const k = getKey()
    if (k) void load(k)
  }

  $effect(() => {
    const k = getKey()
    // Subscribe to optional extra deps (detailNonce, etc.).
    opts?.watch?.()
    if (!k) {
      gen++ // invalidate in-flight
      data = null
      dataKey = null
      errorKind = null
      staleKind = null
      error = null
      loading = false
      return
    }
    void load(k)
  })

  // GDK-477: when the offline banner clears, retry a network-failed panel once.
  // 404 stays put — the issue is gone, the server is not.
  let wasOffline = false
  $effect(() => {
    const down = reachability.offline
    if (wasOffline && !down && (errorKind ?? staleKind) === 'network') reload()
    wasOffline = down
  })

  return {
    get data() {
      return data
    },
    get errorKind() {
      return errorKind
    },
    get staleKind() {
      return staleKind
    },
    get error() {
      return error
    },
    get loading() {
      return loading
    },
    reload,
  }
}
