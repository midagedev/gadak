import { describe, it, expect, vi } from 'vitest'
import { buildSharePayload, clipboardText, shareIssue, ShareRefused, type SharePayload } from './share'

describe('buildSharePayload', () => {
  it('shares key + summary, and the origin page when the row has an absolute one', () => {
    const p = buildSharePayload({
      issue_key: 'NMA-12',
      summary: 'Digest duplicates after retry',
      url: 'https://example.atlassian.net/browse/NMA-12',
    })
    expect(p).toEqual({
      title: 'NMA-12',
      text: 'NMA-12 Digest duplicates after retry',
      url: 'https://example.atlassian.net/browse/NMA-12',
    })
    expect(clipboardText(p)).toBe(
      'NMA-12 Digest duplicates after retry\nhttps://example.atlassian.net/browse/NMA-12',
    )
  })

  it('omits the url for the built-in tracker (relative /browse/KEY) and for rows without one', () => {
    expect(buildSharePayload({ issue_key: 'GDK-1', summary: 'x', url: '/browse/GDK-1' }).url).toBeUndefined()
    expect(buildSharePayload({ issue_key: 'GDK-1', summary: 'x', url: null }).url).toBeUndefined()
    expect(buildSharePayload({ issue_key: 'GDK-1', summary: 'x' })).toEqual({ title: 'GDK-1', text: 'GDK-1 x' })
    expect(clipboardText(buildSharePayload({ issue_key: 'GDK-1', summary: '' }))).toBe('GDK-1')
  })

  it('refuses a subject that is not an issue key', () => {
    expect(() => buildSharePayload({ issue_key: 'not a key', summary: 'x' })).toThrow(ShareRefused)
    expect(() => buildSharePayload({ issue_key: '', summary: 'x' })).toThrow(ShareRefused)
  })

  it('refuses a non-http url scheme', () => {
    expect(() => buildSharePayload({ issue_key: 'GDK-1', summary: 'x', url: 'gadak://issue/GDK-1' })).toThrow(
      ShareRefused,
    )
  })
})

describe('shareIssue', () => {
  const payload: SharePayload = { title: 'GDK-1', text: 'GDK-1 x', url: 'https://j.example.com/browse/GDK-1' }

  function deps(share?: (d: SharePayload) => Promise<void>, clip = vi.fn(async () => {})) {
    return { share, writeClipboard: clip, onCopied: vi.fn(), onCopyFailed: vi.fn() }
  }

  it('takes the share sheet when the platform has one', async () => {
    const share = vi.fn(async () => {})
    const d = deps(share)
    await expect(shareIssue(payload, d)).resolves.toBe('shared')
    expect(share).toHaveBeenCalledWith(payload)
    expect(d.writeClipboard).not.toHaveBeenCalled()
    expect(d.onCopied).not.toHaveBeenCalled()
  })

  it('a dismissed sheet announces nothing', async () => {
    const abort = Object.assign(new Error('dismissed'), { name: 'AbortError' })
    const d = deps(vi.fn(async () => Promise.reject(abort)))
    await expect(shareIssue(payload, d)).resolves.toBe('cancelled')
    expect(d.writeClipboard).not.toHaveBeenCalled()
    expect(d.onCopied).not.toHaveBeenCalled()
    expect(d.onCopyFailed).not.toHaveBeenCalled()
  })

  it('a sheet that failed falls through to the clipboard', async () => {
    const d = deps(vi.fn(async () => Promise.reject(new TypeError('no permission'))))
    await expect(shareIssue(payload, d)).resolves.toBe('copied')
    expect(d.writeClipboard).toHaveBeenCalledWith(clipboardText(payload))
    expect(d.onCopied).toHaveBeenCalledOnce()
  })

  it('no share API → clipboard, with the copied toast', async () => {
    const d = deps(undefined)
    await expect(shareIssue(payload, d)).resolves.toBe('copied')
    expect(d.writeClipboard).toHaveBeenCalledWith('GDK-1 x\nhttps://j.example.com/browse/GDK-1')
    expect(d.onCopied).toHaveBeenCalledOnce()
  })

  it('a refused clipboard gets its own sentence', async () => {
    const d = deps(undefined, vi.fn(async () => Promise.reject(new Error('denied'))))
    await expect(shareIssue(payload, d)).resolves.toBe('copyFailed')
    expect(d.onCopied).not.toHaveBeenCalled()
    expect(d.onCopyFailed).toHaveBeenCalledOnce()
  })
})
