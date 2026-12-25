// Phone shell transport (GDK-865): a WebSocket to the serve that this page came
// from. In dev, vite's proxy stands in for that serve.
//
// Wire vocabulary is web/src/lib/terminal/protocol.ts — not re-spelled.

import { coerceDroppedReason } from '../../../../web/src/lib/terminal/protocol'
import type { SocketHandle, SocketHandlers } from '../../../../web/src/lib/terminal/protocol'

const WS_CONNECTING = 0
const WS_OPEN = 1

export interface BrowserSocket {
  readyState: number
  binaryType: string
  send(data: string | ArrayBufferLike | Blob | ArrayBufferView): void
  close(): void
  addEventListener(type: string, fn: (ev: { data?: unknown }) => void): void
}

type SocketCtor = new (url: string) => BrowserSocket

/** The page's own host, http→ws and https→wss. */
export function shellWsUrl(id: string): string {
  const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${scheme}//${location.host}/api/v1/terminal/sessions/${encodeURIComponent(id)}/ws/`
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

function idleHandle(): SocketHandle {
  return {
    send() {},
    resize() {},
    close() {},
  }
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

export function openShellSocket(
  id: string,
  handlers: SocketHandlers,
  /** Test seam. */
  Ctor: SocketCtor = globalThis.WebSocket as unknown as SocketCtor,
): SocketHandle {
  if (typeof Ctor !== 'function') {
    handlers.onClose(true)
    return idleHandle()
  }
  const ws = new Ctor(shellWsUrl(id))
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
