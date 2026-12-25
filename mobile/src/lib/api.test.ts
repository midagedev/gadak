import { describe, it, expect, vi } from 'vitest'
import { en } from '../../../web/src/lib/i18n/en'
import {
  apiUrl,
  absoluteApiUrl,
  apiHeaders,
  request,
  setApiActorName,
  ApiError,
  errorMessage,
  isShutOut,
  type FetchLike,
} from './api'

function fakeFetch(status: number, body: unknown, headers: Record<string, string> = {}): {
  fn: FetchLike
  calls: { url: string; init: RequestInit }[]
} {
  const calls: { url: string; init: RequestInit }[] = []
  const fn: FetchLike = async (url, init) => {
    calls.push({ url, init })
    return new Response(body === null ? null : JSON.stringify(body), { status, headers })
  }
  return { fn, calls }
}

it('asks the serve this page came from, and can name it for a link', () => {
  // GDK-1503: a file chip's tap copies the second one. It must resolve where it
  // is pasted, which a bare path does not.
  vi.stubGlobal('location', { origin: 'https://home.example.ts.net' })
  expect(apiUrl('auth/me/')).toBe('/api/v1/auth/me/')
  expect(absoluteApiUrl('auth/me/')).toBe('https://home.example.ts.net/api/v1/auth/me/')
  vi.unstubAllGlobals()
})

describe('apiHeaders', () => {
  it('marks JSON only when a body rides along', () => {
    expect(apiHeaders(true)['Content-Type']).toBe('application/json')
  })
  // GDK-1973: the declared name rides every dial once set, percent-encoded
  // (header values are bytes, the name is text), and absent when unset —
  // the server's workspace-default attribution stands.
  it('carries the declared name, encoded, only when non-empty', () => {
    expect(apiHeaders(false, 'Dana')['X-Gadak-Actor-Name']).toBe('Dana')
    expect(apiHeaders(false, 'Kim Cheolsu')['X-Gadak-Actor-Name']).toBe('Kim%20Cheolsu')
    expect(apiHeaders(false, '김철수')['X-Gadak-Actor-Name']).toBe(
      encodeURIComponent('김철수'),
    )
  })
  it('sends no declared-name header for null, empty, and whitespace', () => {
    expect(apiHeaders(false, null)).toEqual({})
    expect(apiHeaders(false, '')).toEqual({})
    expect(apiHeaders(false, '   ')).toEqual({})
  })
})

describe('request', () => {
  it('threads the pushed declared name onto the dial, and drops it when cleared', async () => {
    // GDK-1973: the store pushes the name through setApiActorName (the store
    // owns persistence), and dial is what
    // carries it onto every request. Clearing with '' must remove it again.
    const { fn, calls } = fakeFetch(200, {})
    setApiActorName('Dana Kim')
    try {
      await request('auth/me/', { fetchFn: fn })
      expect((calls[0]!.init.headers as Record<string, string>)['X-Gadak-Actor-Name']).toBe(
        'Dana%20Kim',
      )
      await request('auth/me/', { fetchFn: fn })
      expect(calls).toHaveLength(2)
    } finally {
      setApiActorName('')
    }
    await request('auth/me/', { fetchFn: fn })
    expect((calls[2]!.init.headers as Record<string, string>)['X-Gadak-Actor-Name']).toBeUndefined()
  })

  it('returns the envelope with the ETag on 200', async () => {
    const { fn } = fakeFetch(200, { issues: [] }, { ETag: '"sv-7"' })
    const res = await request<{ issues: unknown[] }>('issues/bootstrap/', { fetchFn: fn })
    expect(res.status).toBe(200)
    expect(res.etag).toBe('"sv-7"')
    expect(res.body).toEqual({ issues: [] })
  })

  it('sends If-None-Match and passes 304 through with a null body', async () => {
    const { fn, calls } = fakeFetch(304, null)
    const res = await request('issues/bootstrap/', { etag: '"sv-7"', fetchFn: fn })
    expect((calls[0].init.headers as Record<string, string>)['If-None-Match']).toBe('"sv-7"')
    expect(res.status).toBe(304)
    expect(res.body).toBeNull()
  })

  it('maps {"error": code} bodies to ApiError(code)', async () => {
    const { fn } = fakeFetch(401, { error: 'pairing_rejected' })
    await expect(request('auth/me/', { fetchFn: fn })).rejects.toMatchObject({
      code: 'pairing_rejected',
      status: 401,
    })
  })

  it('keeps a generic code for non-JSON error bodies (never echoes them)', async () => {
    const calls: { url: string; init: RequestInit }[] = []
    const fn: FetchLike = async (url, init) => {
      calls.push({ url, init })
      return new Response('<html>proxy said no</html>', { status: 502 })
    }
    await expect(request('auth/me/', { fetchFn: fn })).rejects.toMatchObject({
      code: 'internal_error',
    })
  })

  it('wraps transport failure as ApiError(network)', async () => {
    const fn: FetchLike = async () => {
      throw new TypeError('Load failed')
    }
    await expect(request('auth/me/', { fetchFn: fn })).rejects.toMatchObject({ code: 'network' })
  })

  it('a write nobody answered may have been saved, a read may not (GDK-2202)', async () => {
    const write = { method: 'POST', body: { text: 'x' } }
    const dead: FetchLike = async () => {
      throw new TypeError('Load failed')
    }
    const proxyPage: FetchLike = async () => new Response('<html>502</html>', { status: 502 })
    const cutOff: FetchLike = async () => new Response('{"comm', { status: 201 })
    for (const fetchFn of [dead, proxyPage, cutOff]) {
      const err = await request('issues/STD-1/comment/', { ...write, fetchFn }).catch((e) => e)
      expect(err).toMatchObject({ code: 'write_unanswered' })
      expect(errorMessage(err)).toBe(en['write.unanswered'])
    }
    // Offline before the tap: nothing left the phone, so nothing to check.
    vi.stubGlobal('navigator', { onLine: false })
    const offline = request('issues/STD-1/comment/', { ...write, fetchFn: dead })
    await expect(offline).rejects.toMatchObject({ code: 'network' })
    vi.unstubAllGlobals()
  })

  it('reads 204 as a success with no body', async () => {
    const { fn } = fakeFetch(204, null)
    const res = await request('x/', { method: 'DELETE', fetchFn: fn })
    expect(res).toMatchObject({ status: 204, body: null })
  })

  it('serializes a POST body', async () => {
    const { fn, calls } = fakeFetch(200, { changed: true })
    await request('issues/STD-1/transition/', {
      method: 'POST',
      body: { transition_id: '31' },
      fetchFn: fn,
    })
    const h = calls[0].init.headers as Record<string, string>
    expect(h['Content-Type']).toBe('application/json')
    expect(calls[0].init.body).toBe('{"transition_id":"31"}')
  })

  // GDK-1872 — the multipart branch. One dial, one refusal grammar: the only
  // thing a form body changes is the body and the absent Content-Type.
  it('hands a FormData body to the runtime untouched, with no Content-Type', async () => {
    const { fn, calls } = fakeFetch(200, { attachments: [], origin: 'built-in' })
    const form = new FormData()
    form.append('file', new File(['bytes'], 'field.jpg', { type: 'image/jpeg' }))
    await request('issues/NMB-1/attachments/', { method: 'POST', form, fetchFn: fn })
    const h = calls[0].init.headers as Record<string, string>
    // The boundary is the runtime's to generate (it does so only if
    // we declared none).
    expect(h['Content-Type']).toBeUndefined()
    expect(calls[0].init.body).toBe(form)
  })

  it('refuses a body and a form together before dialing', async () => {
    const { fn, calls } = fakeFetch(200, {})
    await expect(
      request('issues/NMB-1/attachments/', {
          method: 'POST',
        body: { text: 'x' },
        form: new FormData(),
        fetchFn: fn,
      }),
    ).rejects.toMatchObject({ code: 'bad_request', status: 0 })
    expect(calls).toHaveLength(0)
  })

  it('decodes an upload refusal by the code the server sent, not by status', async () => {
    const { fn } = fakeFetch(413, { error: 'file_too_large' })
    await expect(
      request('issues/NMB-1/attachments/', { method: 'POST', form: new FormData(), fetchFn: fn }),
    ).rejects.toMatchObject({ code: 'file_too_large', status: 413 })
  })

  it('surfaces write_applied_mirror_stale, the 502 that means the upload landed', async () => {
    const { fn } = fakeFetch(502, { error: 'write_applied_mirror_stale' })
    await expect(
      request('issues/NMB-1/attachments/', { method: 'POST', form: new FormData(), fetchFn: fn }),
    ).rejects.toMatchObject({ code: 'write_applied_mirror_stale', status: 502 })
  })

  it('carries the message field on 409 placeholder, and errorMessage never echoes it', async () => {
    // write.go:894 failMsg(409, "placeholder", …) — the one error body whose
    // text is meant for the person (the description editor shows it). It
    // rides ApiError.serverMessage, not the generic copy.
    const { fn } = fakeFetch(409, { error: 'placeholder', message: 'the table marker cannot return' })
    const err: unknown = await request('issues/STD-1/description/', {
      method: 'PUT',
      body: { description: 'x' },
      fetchFn: fn,
    }).then(
      () => undefined,
      (e) => e,
    )
    expect(err).toMatchObject({
      code: 'placeholder',
      status: 409,
      serverMessage: 'the table marker cannot return',
    })
    expect(errorMessage(err)).not.toContain('the table marker cannot return')
  })
})

describe('error copy', () => {
  it('says why a write was refused, in the words the desk uses (GDK-2202)', () => {
    expect(errorMessage(new ApiError('jira_unavailable', 502))).toBe(en['write.jiraUnavailable'])
    expect(errorMessage(new ApiError('credential_rejected', 401))).toBe(en['write.tokenRejected'])
    expect(errorMessage(new ApiError('workspace_frozen', 409))).toBe(en['sync.frozen'])
    // The origin's own sentence, with the field it names.
    const prose = new ApiError('Not allowed here.', 400, null, {
      error: 'Not allowed here.',
      jira_errors: { duedate: 'Pick a later date.' },
    })
    expect(errorMessage(prose)).toBe('Not allowed here.; duedate: Pick a later date.')
  })
  it('is a sentence for every code, also one it does not know', () => {
    for (const code of ['pairing_rejected', 'forbidden_host', 'not_found', 'weird_new_code']) {
      const msg = errorMessage(new ApiError(code, 400))
      expect(msg.length).toBeGreaterThan(10)
    }
  })
  it('knows when the serve does not let this browser in', () => {
    expect(isShutOut(new ApiError('pairing_rejected', 401))).toBe(true)
    expect(isShutOut(new ApiError('network', 0))).toBe(false)
  })
})
