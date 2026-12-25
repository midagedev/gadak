import { beforeEach, expect, test, vi } from 'vitest'

const order = vi.hoisted(() => ({ keys: [] as string[] }))
vi.mock('../lib/visible-order', () => ({ visibleKeys: () => order.keys }))
vi.mock('../lib/keymap.svelte', () => ({ replayHeldListKeys: () => {} }))
vi.mock('./bulk.svelte', () => ({ bulk: {} }))

import { triage } from './triage.svelte'

const show = (...keys: string[]) => {
  order.keys = keys
  triage.keepCursor(keys)
}

beforeEach(() => {
  triage.resetCursor()
  show('A', 'B', 'C', 'D')
  triage.setCursor('B')
})

test('the row after a closed one takes the cursor, and j goes on from there', () => {
  show('A', 'C', 'D')
  expect(triage.cursorKey).toBe('C')
  expect(triage.movedTo).toBe('B') // no scroll of its own
  expect(triage.move(1)).toBe('D')
})

test('rows that arrive in the same update do not shift the place', () => {
  show('X', 'Y', 'A', 'D')
  expect(triage.cursorKey).toBe('D')
})

test('at the end of the list the row before takes it; an empty list has none', () => {
  triage.setCursor('D')
  show('A', 'B')
  expect(triage.cursorKey).toBe('B')
  show()
  expect(triage.cursorKey).toBe(null)
})

test('a row that only moved keeps the cursor', () => {
  show('C', 'D', 'A', 'B')
  expect(triage.cursorKey).toBe('B')
})
