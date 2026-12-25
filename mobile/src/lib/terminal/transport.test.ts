import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { applyServerTextFrame, openShellSocket, shellWsUrl, type BrowserSocket } from './transport'
import type { SocketHandlers } from '../../../../web/src/lib/terminal/protocol'

const KNOWN_DROPPED = [
  'slow_client',
  'token_revoked',
  'idle_timeout',
  'server_shutdown',
  'closed',
] as const

function recorder() {
  return {
    opens: 0,
    bytes: [] as Uint8Array[],
    exits: [] as number[],
    dropped: [] as string[],
    closes: [] as boolean[],
    handlers(): SocketHandlers {
      return {
        onOpen: () => {
          this.opens += 1
        },
        onBytes: (data: Uint8Array) => {
          this.bytes.push(data)
        },
        onExit: (code: number) => {
          this.exits.push(code)
        },
        onDropped: (reason) => {
          this.dropped.push(reason)
        },
        onClose: (neverOpened: boolean) => {
          this.closes.push(neverOpened)
        },
      }
    },
  }
}

class FakeWS implements BrowserSocket {
  static instances: FakeWS[] = []
  readyState = 0
  binaryType = ''
  readonly url: string
  readonly sent: (string | ArrayBufferLike | Blob | ArrayBufferView)[] = []
  private readonly listeners = new Map<string, Array<(ev: { data?: unknown }) => void>>()

  constructor(url: string) {
    this.url = url
    FakeWS.instances.push(this)
  }

  addEventListener(type: string, fn: (ev: { data?: unknown }) => void): void {
    const list = this.listeners.get(type) ?? []
    list.push(fn)
    this.listeners.set(type, list)
  }

  send(data: string | ArrayBufferLike | Blob | ArrayBufferView): void {
    this.sent.push(data)
  }

  close(): void {
    this.readyState = 3
    this.emit('close')
  }

  open(): void {
    this.readyState = 1
    this.emit('open')
  }

  emit(type: string, ev: { data?: unknown } = {}): void {
    for (const fn of this.listeners.get(type) ?? []) fn(ev)
  }
}

beforeEach(() => {
  vi.stubGlobal('location', { protocol: 'https:', host: 'home.example.ts.net' })
})

afterEach(() => {
  vi.unstubAllGlobals()
  FakeWS.instances = []
})

it('the socket goes to the serve that the page came from', () => {
  expect(shellWsUrl('sess/a b')).toBe('wss://home.example.ts.net/api/v1/terminal/sessions/sess%2Fa%20b/ws/')
  vi.stubGlobal('location', { protocol: 'http:', host: '127.0.0.1:7899' })
  expect(shellWsUrl('s')).toBe('ws://127.0.0.1:7899/api/v1/terminal/sessions/s/ws/')
})

describe('applyServerTextFrame', () => {
  it('delivers exit with a code, defaulting a missing code to 0', () => {
    const rec = recorder()
    applyServerTextFrame('{"t":"exit","code":7}', rec.handlers())
    applyServerTextFrame('{"t":"exit"}', rec.handlers())
    expect(rec.exits).toEqual([7, 0])
  })

  it('delivers each known dropped reason', () => {
    const rec = recorder()
    const h = rec.handlers()
    for (const reason of KNOWN_DROPPED) {
      applyServerTextFrame(JSON.stringify({ t: 'dropped', reason }), h)
    }
    expect(rec.dropped).toEqual([...KNOWN_DROPPED])
  })

  it('coerces an unknown dropped reason to closed', () => {
    const rec = recorder()
    applyServerTextFrame('{"t":"dropped","reason":"not-a-reason"}', rec.handlers())
    expect(rec.dropped).toEqual(['closed'])
  })

  it('ignores malformed JSON instead of throwing', () => {
    const rec = recorder()
    expect(() => applyServerTextFrame('not-json', rec.handlers())).not.toThrow()
    expect(() => applyServerTextFrame('{', rec.handlers())).not.toThrow()
    expect(rec.exits).toEqual([])
    expect(rec.dropped).toEqual([])
    expect(rec.closes).toEqual([])
  })
})

describe('openShellSocket', () => {
  function openFake(id = 'sess-1') {
    const rec = recorder()
    const handle = openShellSocket(id, rec.handlers(), FakeWS)
    const sock = FakeWS.instances[0]
    return { rec, handle, sock }
  }

  it('reports onClose(true) when the socket dies before opening', () => {
    const { rec, sock } = openFake()
    sock.close()
    expect(rec.opens).toBe(0)
    expect(rec.closes).toEqual([true])
  })

  it('reports onClose(false) after it has opened', () => {
    const { rec, sock } = openFake()
    sock.open()
    sock.close()
    expect(rec.opens).toBe(1)
    expect(rec.closes).toEqual([false])
  })

  it('decodes text frames the same way as the web transport', () => {
    const { rec, sock } = openFake()
    sock.open()
    sock.emit('message', { data: '{"t":"exit","code":3}' })
    sock.emit('message', { data: '{"t":"dropped","reason":"idle_timeout"}' })
    sock.emit('message', { data: 'nope' })
    const payload = new Uint8Array([0x61, 0x0a])
    sock.emit('message', { data: payload.buffer })
    expect(rec.exits).toEqual([3])
    expect(rec.dropped).toEqual(['idle_timeout'])
    expect(Array.from(rec.bytes[0])).toEqual([0x61, 0x0a])
  })

  it('sends bytes and resize only while open', () => {
    const { handle, sock } = openFake()
    handle.send(new Uint8Array([0x61]))
    handle.resize(80, 24)
    expect(sock.sent).toHaveLength(0)
    sock.open()
    handle.send(new Uint8Array([0x61]))
    handle.resize(132, 43)
    expect(sock.sent[0]).toEqual(new Uint8Array([0x61]))
    expect(sock.sent[1]).toBe('{"t":"resize","cols":132,"rows":43}')
  })
})
