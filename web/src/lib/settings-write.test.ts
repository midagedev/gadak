import { describe, expect, test } from 'vitest'
import { rebase } from './settings-write'

describe('rebase: only what was changed here is written (GDK-2242)', () => {
  const base = { hours: 24, projects: ['A'], features: { feed: false, qa: false }, labels: { x: 'X', y: 'Y' } }

  test('nothing changed here: the document stays as it is now', () => {
    const now = { ...base, hours: 48, projects: ['A', 'B'] }
    expect(rebase(base, structuredClone(base), now)).toEqual(now)
  })

  test('a change here and one elsewhere both hold, also inside one map', () => {
    const mine = { ...base, features: { feed: true, qa: false }, labels: { x: 'X' } }
    const now = { ...base, hours: 48, features: { feed: false, qa: true }, labels: { x: 'X', y: 'Y', z: 'Z' } }
    expect(rebase(base, mine, now)).toEqual({
      hours: 48,
      projects: ['A'],
      features: { feed: true, qa: true },
      labels: { x: 'X', z: 'Z' },
    })
  })

  test('both changed one value: the person who saves decides', () => {
    expect(rebase(base, { ...base, hours: 12 }, { ...base, hours: 48 }).hours).toBe(12)
    expect(rebase(base, { ...base, projects: [] }, { ...base, projects: ['B'] }).projects).toEqual([])
  })

  test('a block that only one side has', () => {
    const b: Record<string, unknown> = {}
    expect(rebase(b, { actor: { name: 'Dana' } }, {})).toEqual({ actor: { name: 'Dana' } })
    expect(rebase(b, {}, { actor: { name: 'Dana' } })).toEqual({ actor: { name: 'Dana' } })
  })
})
