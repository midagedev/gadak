import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DraftSaver, flushOnLeave } from './draft-saver'
import { loadDraft, loadDraftBase } from './drafts'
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

  it('writes what it owes, and what that was written over, when the screen may go', () => {
    const page = Object.assign(new EventTarget(), { visibilityState: 'hidden' })
    vi.stubGlobal('window', new EventTarget())
    vi.stubGlobal('document', page)
    const saver = new DraftSaver('description', 'NMA-1')
    const leave = flushOnLeave(saver)
    const ways = {
      reload: () => window.dispatchEvent(new Event('pagehide')),
      background: () => page.dispatchEvent(new Event('visibilitychange')),
      back: leave,
    }
    for (const [way, go] of Object.entries(ways)) {
      saver.queue(way, `over ${way}`)
      go()
      expect([loadDraft('description', 'NMA-1'), loadDraftBase('description', 'NMA-1')]).toEqual([way, `over ${way}`])
    }
  })
})
