/*
 * The packaged socket's JS half (GDK-2205): one `shell-ws` event serves every
 * socket the shell opens, so each listener takes its own socket's words only.
 * The Rust half, that a closed socket really ends, is
 * src-tauri/shell-socket/tests/lifetime.rs.
 */
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { SocketHandlers } from '../../../../web/src/lib/terminal/protocol'

const rust = vi.hoisted(() => ({
  listeners: new Set<(ev: { payload: unknown }) => void>(),
  calls: [] as [string, unknown][],
  next: 0,
  /** Runs between the dial and its answer: the ring replay is that early. */
  beforeAnswer: null as ((socket: number) => void) | null,
}))

vi.mock('@tauri-apps/api/core', () => ({
  invoke: async (cmd: string, args?: unknown) => {
    rust.calls.push([cmd, args])
    if (cmd !== 'shell_ws_connect') return undefined
    const socket = ++rust.next
    rust.beforeAnswer?.(socket)
    return socket
  },
}))
vi.mock('@tauri-apps/api/event', () => ({
  listen: async (_name: string, cb: (ev: { payload: unknown }) => void) => {
    rust.listeners.add(cb)
    return () => rust.listeners.delete(cb)
  },
}))

import { openShellSocket } from './transport'

const emit = (socket: number, type: string, data?: unknown): void => {
  for (const cb of [...rust.listeners]) cb({ payload: { socket, type, data } })
}
const settle = async (): Promise<void> => {
  for (let i = 0; i < 20; i++) await new Promise((r) => setImmediate(r))
}

function pane(id: string) {
  const heard: string[] = []
  const handlers: SocketHandlers = {
    onOpen: () => heard.push('open'),
    onBytes: (b) => heard.push(new TextDecoder().decode(b)),
    onExit: () => heard.push('exit'),
    onDropped: () => heard.push('dropped'),
    onClose: (never) => heard.push(never ? 'never opened' : 'closed'),
  }
  const opts = { endpoint: 'https://home.example.ts.net', token: null, dev: false }
  return { heard, handle: openShellSocket(id, handlers, opts) }
}
const bytes = (s: string): number[] => [...new TextEncoder().encode(s)]

beforeEach(() => {
  rust.listeners.clear()
  rust.calls = []
  rust.next = 0
  rust.beforeAnswer = null
})

describe('the packaged shell socket', () => {
  it('neither prints nor ends on what another socket says', async () => {
    const { heard } = pane('b')
    await settle()
    emit(1, 'Binary', bytes('mine'))
    emit(9, 'Binary', bytes('theirs'))
    emit(9, 'Close') // the last words of the shell this pane left
    expect(heard).toEqual(['open', 'mine'])
    emit(1, 'Close')
    expect(heard).toEqual(['open', 'mine', 'closed'])
  })

  it('sorts what arrived before the dial answered', async () => {
    rust.beforeAnswer = (socket) => {
      emit(socket - 1, 'Close')
      emit(socket, 'Binary', bytes('ring'))
    }
    rust.next = 4
    const { heard } = pane('b')
    await settle()
    expect(heard).toEqual(['open', 'ring'])
  })

  it('writes to and closes its own socket by number', async () => {
    const { handle } = pane('a')
    await settle()
    handle.send(new Uint8Array([97]))
    handle.close()
    await settle()
    expect(rust.calls).toEqual([
      ['shell_ws_connect', { sessionId: 'a' }],
      ['shell_ws_send', { socket: 1, message: [97] }],
      ['shell_ws_close', { socket: 1 }],
    ])
  })
})
