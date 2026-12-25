// Phone shell transport (GDK-865). Same split as lib/api.ts, for the same
// reason: a webview WebSocket cannot set Authorization and its origin is
// not the serve's. Dev rides the vite /api proxy (loopback, no bearer).
// Packaged crosses the Rust dial boundary (GDK-897): the websocket plugin
// and its allowlist-free grant are gone, and the shell_ws_* commands in
// src-tauri/src/shell.rs own the URL, the scope verdict and the Bearer —
// this module supplies a session id and parses the events that come back.
//
// Wire vocabulary is web/src/lib/terminal/protocol.ts — not re-spelled.
// The token never appears in a log, an error, or a URL.

import { coerceDroppedReason } from '../../../../web/src/lib/terminal/protocol'
import type { SocketHandle, SocketHandlers } from '../../../../web/src/lib/terminal/protocol'
import { inDialScope, loopbackAllowedHere } from '../dial-scope'
import { runtimeMode } from '../runtime'

const IS_DEV = import.meta.env.DEV

const WS_CONNECTING = 0
const WS_OPEN = 1

const ORIGIN_MISMATCH = 'shell websocket is not the paired origin'

export interface NativeWsMessage {
  type: string
  data?: unknown
}

export interface NativeWs {
  addListener(cb: (msg: NativeWsMessage) => void): () => void
  send(message: string | number[] | NativeWsMessage): Promise<void>
  disconnect(): Promise<void>
}

export type NativeConnect = (sessionId: string) => Promise<NativeWs>

export interface BrowserSocket {
  readyState: number
  binaryType: string
  send(data: string | ArrayBufferLike | Blob | ArrayBufferView): void
  close(): void
  addEventListener(type: string, fn: (ev: { data?: unknown }) => void): void
}

export interface ShellSocketOpts {
  endpoint: string
  token: string | null
  /** Test seam. Defaults to import.meta.env.DEV. */
  dev?: boolean
  /** Test seam: browser WebSocket constructor. */
  webSocket?: new (url: string) => BrowserSocket
  /** Test seam: the packaged dial (the Rust boundary's adapter). */
  connectNative?: NativeConnect
}

function effectivePort(u: URL): string {
  if (u.port !== '') return u.port
  if (u.protocol === 'https:' || u.protocol === 'wss:') return '443'
  if (u.protocol === 'http:' || u.protocol === 'ws:') return '80'
  return ''
}

function wsProtocolFor(httpProtocol: string): string | null {
  if (httpProtocol === 'https:') return 'wss:'
  if (httpProtocol === 'http:') return 'ws:'
  return null
}

const ENDPOINT_OUT_OF_SCOPE = 'shell endpoint is outside the app dialling scope'

/**
 * The endpoint is inside the same scope the platform enforces for HTTP.
 *
 * `http:default` in capabilities/default.json is URL-scoped to
 * `https://*.ts.net:*`, plus loopback where dev-loopback.json's `platforms`
 * admits the target (everywhere but iOS — GDK-2009), so a fetch outside
 * that scope is refused by Tauri itself. The websocket permission carries
 * no such list, which would otherwise let the shell socket reach a host
 * the mirror's own transport cannot. The list itself lives in
 * lib/dial-scope.ts — one owner, ports included (GDK-1048), platform arm
 * included (GDK-2009), shared with the fetch path in lib/api.ts — so the
 * two transports agree on where this app may dial.
 *
 * Read it for what it is: an early refusal, not the boundary. The boundary
 * is built and lives in src-tauri/src/shell.rs (GDK-897): the websocket
 * plugin and its process-wide grant are gone, and the shell_ws_* commands
 * dial from the stored pairing — URL, scope verdict and Bearer decided on
 * the Rust side. This function predicts that same refusal in JS, so
 * obvious garbage dies without an IPC round-trip (the framing
 * openPackagedSocket below already uses).
 */
export function assertAllowedShellEndpoint(endpoint: string): void {
  if (!inDialScope(endpoint, loopbackAllowedHere())) throw new Error(ENDPOINT_OUT_OF_SCOPE)
}

/**
 * Throws unless `url` addresses the paired endpoint's own origin.
 *
 * Defence in depth beside assertAllowedShellEndpoint: that one says "a host
 * this app may dial at all", this one says "the host this phone actually
 * paired with". Neither implies the other — the tailnet has many `.ts.net`
 * names and only one of them is yours.
 */
export function assertPairedWsUrl(endpoint: string, url: string): void {
  let expected: URL
  let actual: URL
  try {
    expected = new URL(endpoint)
    actual = new URL(url)
  } catch {
    throw new Error(ORIGIN_MISMATCH)
  }
  const want = wsProtocolFor(expected.protocol)
  if (want === null || actual.protocol !== want) {
    throw new Error(ORIGIN_MISMATCH)
  }
  if (actual.hostname !== expected.hostname) {
    throw new Error(ORIGIN_MISMATCH)
  }
  if (effectivePort(actual) !== effectivePort(expected)) {
    throw new Error(ORIGIN_MISMATCH)
  }
}

/** `<endpoint>/api/v1/terminal/sessions/<id>/ws/` with http→ws, https→wss. */
export function shellWsUrl(endpoint: string, id: string, dev: boolean = IS_DEV): string {
  const path = `/api/v1/terminal/sessions/${encodeURIComponent(id)}/ws/`
  if (dev) {
    // Dev rides the vite /api proxy, so the WS must target the vite origin —
    // and the page origin only IS that origin when the webview loaded it over
    // http(s). Tauri mobile dev serves the page as tauri://localhost (the
    // scheme handler proxies every request to devUrl), so location.host is a
    // portless 'localhost' and a URL derived from it lands on :80 — whatever
    // happens to be listening there (GDK-1119).
    const web =
      typeof location !== 'undefined' &&
      (location.protocol === 'http:' || location.protocol === 'https:')
    const host = web && location.host ? location.host : 'localhost:5180'
    const scheme = web && location.protocol === 'https:' ? 'wss:' : 'ws:'
    return `${scheme}//${host}${path}`
  }
  let http: URL
  try {
    http = new URL(endpoint)
  } catch {
    throw new Error(ORIGIN_MISMATCH)
  }
  const mapped = wsProtocolFor(http.protocol)
  if (mapped === null) throw new Error(ORIGIN_MISMATCH)
  // host is hostname[:port]; do not slice origin on ':' — that hits the
  // scheme colon and produces wss:://.
  return `${mapped}//${http.host}${path}`
}

/**
 * Server text frames. Malformed JSON is ignored, not thrown — the serve
 * may still be sending PTY bytes on the next frame.
 */
export function applyServerTextFrame(
  raw: string,
  handlers: Pick<SocketHandlers, 'onExit' | 'onDropped'>,
): void {
  let msg: { t?: unknown; code?: unknown; reason?: unknown }
  try {
    msg = JSON.parse(raw) as typeof msg
  } catch {
    return
  }
  if (msg.t === 'exit') {
    handlers.onExit(typeof msg.code === 'number' ? msg.code : 0)
    return
  }
  if (msg.t === 'dropped') handlers.onDropped(coerceDroppedReason(msg.reason))
}

/** Binary frames from the native plugin arrive as a number array. */
export function nativeBinaryToBytes(data: unknown): Uint8Array | null {
  if (data instanceof Uint8Array) return data
  if (data instanceof ArrayBuffer) return new Uint8Array(data)
  if (ArrayBuffer.isView(data)) {
    const view = data as ArrayBufferView
    return new Uint8Array(view.buffer, view.byteOffset, view.byteLength)
  }
  // One allocation, not two: this runs on every server frame, and a build
  // log is a lot of frames.
  if (Array.isArray(data)) return Uint8Array.from(data, (n) => Number(n) & 0xff)
  return null
}

function idleHandle(): SocketHandle {
  return {
    send() {},
    resize() {},
    close() {},
  }
}

export function openShellSocket(
  id: string,
  handlers: SocketHandlers,
  opts: ShellSocketOpts,
): SocketHandle {
  // Hosted rides the browser socket on the page origin — ws/wss by scheme,
  // no Bearer (GDK-1966): the same branch dev takes against the vite
  // proxy, which is why this is a small branch and not a hidden tab.
  const dev = opts.dev ?? (IS_DEV || runtimeMode() === 'hosted')
  return dev ? openDevSocket(id, handlers, opts) : openPackagedSocket(id, handlers, opts)
}

/*
 * The drop seam (GDK-865, GDK-1768): e2e closes the live socket to watch
 * the pane reattach and replay the ring. Same shape as the renderer's
 * __gadakTerm above it — a test seam, not a back door: nothing in the app
 * reads it, and it is only ever a close. The name stays a __gadak* global
 * because that is the idiom every other seam in this app already uses
 * (e2e/shell.spec.ts is the sole consumer).
 */
export const SHELL_DROP_TEST_HOOK = '__gadakShellDrop'

export function exposeShellDrop(close: (() => void) | null): void {
  if (typeof window === 'undefined') return
  if (close) window[SHELL_DROP_TEST_HOOK] = close
  else delete window[SHELL_DROP_TEST_HOOK]
}

declare global {
  interface Window {
    /** Closes the live socket so e2e can watch reattach (GDK-865). */
    __gadakShellDrop?: () => void
  }
}

function openDevSocket(id: string, handlers: SocketHandlers, opts: ShellSocketOpts): SocketHandle {
  const Ctor = opts.webSocket ?? (globalThis.WebSocket as unknown as new (url: string) => BrowserSocket)
  if (typeof Ctor !== 'function') {
    handlers.onClose(true)
    return idleHandle()
  }
  const ws = new Ctor(shellWsUrl(opts.endpoint, id, true))
  ws.binaryType = 'arraybuffer'
  let opened = false
  let closed = false
  const finishClose = () => {
    if (closed) return
    closed = true
    handlers.onClose(!opened)
  }
  ws.addEventListener('open', () => {
    opened = true
    handlers.onOpen()
  })
  ws.addEventListener('message', (ev) => {
    if (typeof ev.data === 'string') {
      applyServerTextFrame(ev.data, handlers)
      return
    }
    if (ev.data instanceof ArrayBuffer) {
      handlers.onBytes(new Uint8Array(ev.data))
    }
  })
  ws.addEventListener('error', () => {
    /* close follows */
  })
  ws.addEventListener('close', finishClose)
  return {
    send(data: Uint8Array) {
      if (ws.readyState === WS_OPEN) ws.send(data)
    },
    resize(cols: number, rows: number) {
      if (ws.readyState === WS_OPEN) {
        ws.send(JSON.stringify({ t: 'resize', cols, rows }))
      }
    },
    close() {
      if (ws.readyState === WS_CONNECTING || ws.readyState === WS_OPEN) {
        ws.close()
      }
    },
  }
}

/**
 * The Rust dial boundary's JS half (GDK-897). shell_ws_connect
 * (src-tauri/src/shell.rs) owns the URL, the scope verdict and the Bearer
 * — the session id below is the only dial input this side ever supplies —
 * and answers with the socket's number, then with `shell-ws` events in the
 * plugin's old message shapes, so the parsing downstream did not move. Every
 * socket speaks through that one event; the number says whose words they are
 * (GDK-2205). Frames that arrive before the first addListener are buffered
 * and flushed on attach: the caller registers its listener after connect
 * resolves, and the serve's ring replay starts the moment the socket opens.
 */
async function rustConnect(sessionId: string): Promise<NativeWs> {
  const { invoke } = await import('@tauri-apps/api/core')
  const { listen } = await import('@tauri-apps/api/event')
  const listeners: Array<(msg: NativeWsMessage) => void> = []
  type Said = NativeWsMessage & { socket: number }
  let queued: Said[] | null = []
  let closed = false
  let socket: number | null = null
  const unlisten = await listen<Said>('shell-ws', (ev) => {
    if (closed || (socket !== null && ev.payload.socket !== socket)) return
    if (listeners.length === 0) {
      queued?.push(ev.payload)
      return
    }
    for (const cb of listeners) cb(ev.payload)
  })
  try {
    socket = await invoke<number>('shell_ws_connect', { sessionId })
  } catch (err) {
    unlisten()
    throw err
  }
  return {
    addListener(cb) {
      listeners.push(cb)
      if (queued) {
        const backlog = queued.filter((msg) => msg.socket === socket)
        queued = null
        for (const msg of backlog) for (const cb2 of listeners) cb2(msg)
      }
      return () => {
        const i = listeners.indexOf(cb)
        if (i >= 0) listeners.splice(i, 1)
      }
    },
    async send(message) {
      if (closed) return
      await invoke('shell_ws_send', { socket, message }).catch(() => {})
    },
    async disconnect() {
      if (closed) return
      closed = true
      // The plugin surfaced its close frame through the same listener; the
      // pane's close path relies on that event, and the native one arrives
      // only after this adapter has already stopped listening.
      for (const cb of listeners) cb({ type: 'Close' })
      unlisten()
      await invoke('shell_ws_close', { socket }).catch(() => {})
    },
  }
}

function openPackagedSocket(
  id: string,
  handlers: SocketHandlers,
  opts: ShellSocketOpts,
): SocketHandle {
  // Pre-flight only (GDK-897): this predicts the same refusal the Rust
  // boundary makes, so obvious garbage dies in JS without an IPC
  // round-trip. The URL build, the paired-origin pin and the Bearer are
  // decided in src-tauri/src/shell.rs — opts.token is deliberately not
  // read here anymore; the native side reads the token out of secure
  // storage itself, so it never rides an invoke argument.
  assertAllowedShellEndpoint(opts.endpoint)

  let native: NativeWs | null = null
  let opened = false
  let closed = false
  let wantClose = false

  const finishClose = () => {
    if (closed) return
    closed = true
    handlers.onClose(!opened)
  }

  const onNativeMessage = (msg: NativeWsMessage) => {
    if (msg.type === 'Text' && typeof msg.data === 'string') {
      applyServerTextFrame(msg.data, handlers)
      return
    }
    if (msg.type === 'Binary') {
      const bytes = nativeBinaryToBytes(msg.data)
      if (bytes) handlers.onBytes(bytes)
      return
    }
    if (msg.type === 'Close') finishClose()
  }

  const connect: NativeConnect = opts.connectNative ?? rustConnect

  void connect(id)
    .then((ws) => {
      if (wantClose || closed) {
        void ws.disconnect().catch(() => {})
        finishClose()
        return
      }
      native = ws
      opened = true
      // Before the listener: the pane clears itself on open, and adding the
      // listener delivers the ring replay that was already waiting.
      handlers.onOpen()
      ws.addListener(onNativeMessage)
    })
    .catch(() => {
      finishClose()
    })

  return {
    send(data: Uint8Array) {
      if (!native) return
      void native.send(Array.from(data)).catch(() => {})
    },
    resize(cols: number, rows: number) {
      if (!native) return
      void native.send(JSON.stringify({ t: 'resize', cols, rows })).catch(() => {})
    },
    close() {
      wantClose = true
      if (native) {
        void native.disconnect().catch(() => {})
        return
      }
      finishClose()
    },
  }
}
