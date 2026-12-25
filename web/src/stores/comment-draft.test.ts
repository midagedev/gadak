import { beforeAll, beforeEach, describe, expect, test, vi } from 'vitest'
import type { UploadedAttachment } from '../lib/types'
import { issueDraft, pageDraft } from './comment-draft.svelte'

const disk = new Map<string, string>()
beforeAll(() => {
  vi.stubGlobal('window', { location: { pathname: '/' } })
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => disk.get(k) ?? null,
    setItem: (k: string, v: string) => void disk.set(k, v),
    removeItem: (k: string) => void disk.delete(k),
  })
})
beforeEach(() => disk.clear())

const robin = { account_id: 'acc-1', display_name: 'Robin Vale' }
const file = { id: '7', filename: 'log.txt' } as UploadedAttachment

/** What the composer does while it is mounted. */
function open(key: string) {
  const draft = issueDraft(key)
  return { draft, leave: (release => () => (draft.save(), release()))(draft.hold()) }
}
function answer() {
  let settle = (_: boolean) => {}
  const wait = new Promise<boolean>((r) => (settle = r))
  return { wait, settle }
}

test('a draft comes back with its mentions, files and restriction', () => {
  const a = open('A-1')
  Object.assign(a.draft, {
    text: '@Robin Vale look',
    mentions: [robin],
    attachments: [file],
    visibilityKind: 'role',
    visibilityValue: 'Developers',
  })
  a.leave()
  const again = issueDraft('A-1')
  expect(again.mentions).toEqual([robin])
  expect(again.attachments).toEqual([file])
  expect(again.visibilityValue).toBe('Developers')
  expect(issueDraft('A-2').text).toBe('')
  expect(pageDraft('A-1').text).toBe('')
})

test('a stored text without extras, or with ones that cannot be read, is still a draft', () => {
  const a = open('A-1')
  a.draft.text = 'plain'
  a.draft.mentions = [robin]
  a.leave()
  for (const k of disk.keys()) if (k.includes('extras')) disk.set(k, '{not json')
  expect(issueDraft('A-1').text).toBe('plain')
  expect(issueDraft('A-1').mentions).toEqual([])
})

describe('a send that is answered after the reader left', () => {
  test('refused: the text is on its issue, before what was typed since', async () => {
    const a = open('A-1')
    a.draft.text = 'first'
    a.draft.mentions = [robin]
    a.draft.visibilityKind = 'role'
    a.draft.visibilityValue = 'Developers'
    const post = answer()
    const sent = a.draft.send(() => post.wait)
    expect(a.draft.text).toBe('')
    a.leave()
    // Closing the tab now would lose nothing either.
    expect([...disk.values()]).toContain('first')

    const back = open('A-1')
    expect(back.draft).toBe(a.draft)
    back.draft.text = 'second'
    back.draft.visibilityKind = ''
    post.settle(false)
    expect(await sent).toBe(false)
    expect(back.draft.text).toBe('first\n\nsecond')
    expect(back.draft.mentions).toEqual([robin])
    // The restricted half must not go out in public.
    expect(back.draft.visibilityKind).toBe('role')
    back.leave()
    expect(issueDraft('A-1').text).toBe('first\n\nsecond')
  })

  test('refused: what went with the text is back too, once, and still internal', async () => {
    const a = open('A-1')
    const other = { id: '8', filename: 'shot.png' } as UploadedAttachment
    Object.assign(a.draft, { text: 'first', mentions: [robin], attachments: [file], internal: true })
    const post = answer()
    const sent = a.draft.send(() => post.wait)
    expect([a.draft.mentions, a.draft.attachments]).toEqual([[], []])
    Object.assign(a.draft, { text: 'second', mentions: [robin], attachments: [other], internal: false })
    post.settle(false)
    await sent
    expect(a.draft).toMatchObject({ mentions: [robin], attachments: [file, other], internal: true })
    a.leave()
  })

  test('taken: only what was sent is gone', async () => {
    const a = open('A-1')
    a.draft.text = 'first'
    const post = answer()
    const sent = a.draft.send(() => post.wait)
    a.draft.text = 'second'
    a.leave()
    post.settle(true)
    await sent
    expect(issueDraft('A-1').text).toBe('second')
  })

  test('nothing typed since: nothing is stored', async () => {
    const a = open('A-1')
    a.draft.text = 'only'
    await a.draft.send(async () => true)
    a.leave()
    expect(disk.size).toBe(0)
  })

  test('a post that throws keeps the text', async () => {
    const a = open('A-1')
    a.draft.text = 'kept'
    await expect(a.draft.send(() => Promise.reject(new Error('boom')))).rejects.toThrow('boom')
    a.leave()
    expect(issueDraft('A-1').text).toBe('kept')
  })
})

test('a file that finishes uploading later is on the issue it was dropped on', async () => {
  const a = open('A-1')
  a.draft.text = 'see the log'
  let done = (_: UploadedAttachment[]) => {}
  const up = a.draft.attach(new Promise((r) => (done = r)))
  a.leave()
  done([file])
  await up
  expect(issueDraft('A-1').attachments).toEqual([file])
})
