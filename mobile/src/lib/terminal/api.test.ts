import { describe, expect, it } from 'vitest'
import type { FetchLike } from '../api'
import {
  createShellSession,
  deleteShellSession,
  listShellSessions,
  shellSessionGone,
  TERMINAL_CURSOR_BLINK_FALLBACK,
  TERMINAL_SCROLLBACK_FALLBACK,
} from './api'

function fakeFetch(
  status: number,
  body: unknown,
): { fn: FetchLike; calls: { url: string; init: RequestInit }[] } {
  const calls: { url: string; init: RequestInit }[] = []
  const fn: FetchLike = async (url, init) => {
    calls.push({ url, init })
    if (status === 204) return new Response(null, { status })
    return new Response(body === null ? null : JSON.stringify(body), { status })
  }
  return { fn, calls }
}

describe('createShellSession', () => {
  it('POSTs geometry', async () => {
    const { fn, calls } = fakeFetch(200, { id: 'sess-1', cols: 80, rows: 24 })
    const doc = await createShellSession(80, 24, fn)
    // No behavior fields in this response, so normalize fills the
    // fallbacks (GDK-896 R3) — the deeper cases live in session-doc.test.ts.
    expect(doc).toEqual({
      id: 'sess-1',
      cols: 80,
      rows: 24,
      scrollback: TERMINAL_SCROLLBACK_FALLBACK,
      cursorBlink: TERMINAL_CURSOR_BLINK_FALLBACK,
    })
    expect(calls[0].url).toContain('/api/v1/terminal/sessions/')
    expect(calls[0].init.method).toBe('POST')
    expect(calls[0].init.body).toBe('{"cols":80,"rows":24}')
  })
})

describe('listShellSessions', () => {
  it('returns the sessions array and treats a missing field as empty', async () => {
    const listed = fakeFetch(200, {
      sessions: [{ id: 'sess-1', cols: 80, rows: 24, pid: 9 }],
    })
    expect(await listShellSessions(listed.fn)).toEqual([
      { id: 'sess-1', cols: 80, rows: 24, pid: 9 },
    ])
    const empty = fakeFetch(200, {})
    expect(await listShellSessions(empty.fn)).toEqual([])
  })

  it('percent-encodes the id on delete', async () => {
    const { fn, calls } = fakeFetch(204, null)
    await deleteShellSession('sess/a b', fn)
    expect(calls[0].init.method).toBe('DELETE')
    expect(calls[0].url).toContain('/api/v1/terminal/sessions/sess%2Fa%20b/')
  })
})

describe('deleteShellSession', () => {
  it('treats 204 No Content as success', async () => {
    const { fn } = fakeFetch(204, null)
    await expect(deleteShellSession('sess-1', fn)).resolves.toBeUndefined()
  })

  it('still surfaces a real error body', async () => {
    const { fn } = fakeFetch(404, { error: 'not_found' })
    await expect(deleteShellSession('sess-1', fn)).rejects.toMatchObject({
      code: 'not_found',
      status: 404,
    })
  })
})

describe('shellSessionGone', () => {
  it('is what the serve lists, and nothing it did not say', async () => {
    const rows = { sessions: [{ id: 'a' }] }
    await expect(shellSessionGone('a', fakeFetch(200, rows).fn)).resolves.toBe(false)
    await expect(shellSessionGone('b', fakeFetch(200, rows).fn)).resolves.toBe(true)
    await expect(shellSessionGone('a', fakeFetch(401, { error: 'x' }).fn)).resolves.toBe(true)
    await expect(shellSessionGone('a', fakeFetch(502, { error: 'x' }).fn)).rejects.toThrow()
  })
})
