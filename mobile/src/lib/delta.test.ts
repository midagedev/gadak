import { expect, it } from 'vitest'
import { countKeys, mergeDelta } from './delta'
import type { IssueLite } from './types'

const row = (issue_key: string, summary = '') => ({ issue_key, summary }) as IssueLite
const held = [row('A-1'), row('A-2'), row('A-3')]

it('puts changes in place, new issues first, and leaves the deleted out', () => {
  const next = mergeDelta(held, { upserted: [row('A-2', 'renamed'), row('A-9')], deleted_keys: ['A-3'] })
  expect(next).toEqual([row('A-9'), row('A-1'), row('A-2', 'renamed')])
})

it('is the same array when nothing changed', () => {
  expect(mergeDelta(held, { upserted: [], deleted_keys: [] })).toBe(held)
})

it('counts a key that two trackers have once', () => {
  expect(countKeys([row('A-1'), row('A-1'), row('B-1')])).toBe(2)
})
