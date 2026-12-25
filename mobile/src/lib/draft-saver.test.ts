import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DraftSaver } from './draft-saver'
import { loadDraft } from './drafts'
import { setActiveHostId } from './hosts'

const mem = new Map<string, string>()
const HOST_A = 'paired:0123abcd'
const HOST_B = 'paired:89abcdef'

beforeEach(() => {
  mem.clear()
  vi.useFakeTimers()
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => mem.get(k) ?? null,
    setItem: (k: string, v: string) => void mem.set(k, v),
    removeItem: (k: string) => void mem.delete(k),
  })
  setActiveHostId(HOST_A)
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('DraftSaver', () => {
  it('writes the newest text once typing pauses', () => {
    const saver = new DraftSaver('comment', 'NMA-1')
    saver.queue('he')
    saver.queue('hello')
    expect(loadDraft('comment', 'NMA-1')).toBeNull()
    vi.advanceTimersByTime(250)
    expect(loadDraft('comment', 'NMA-1')).toBe('hello')
  })

  it('a flush after a host switch lands on the host it was typed on (GDK-2204)', () => {
    const saver = new DraftSaver('comment', 'NMA-1')
    saver.queue('for A')
    setActiveHostId(HOST_B)
    saver.flush()
    expect(loadDraft('comment', 'NMA-1')).toBeNull()
    setActiveHostId(HOST_A)
    expect(loadDraft('comment', 'NMA-1')).toBe('for A')
  })

  it('a clear is not undone by what the debounce still owed', () => {
    const saver = new DraftSaver('comment', 'NMA-1')
    saver.queue('sent')
    saver.clear()
    vi.advanceTimersByTime(1000)
    saver.flush()
    expect(loadDraft('comment', 'NMA-1')).toBeNull()
  })
})
