import { describe, expect, test, vi } from 'vitest'
import { labelFrequency, labelOnEnter, normalizeLabel, suggestLabels } from './label-pick'

const recent = vi.hoisted(() => ({ labels: [] as string[] }))
vi.mock('./recency', () => ({ recentOf: () => recent.labels }))

describe('Enter in a label field (GDK-2228)', () => {
  const known = ['docs', 'documentation', 'API']

  test('nothing typed adds nothing', () => {
    expect(labelOnEnter('', known)).toBeNull()
    expect(labelOnEnter('  ', known)).toBeNull()
  })

  test('a part of a known label is a label of its own, not that one', () => {
    expect(labelOnEnter('doc', known)).toBe('doc')
  })

  test('a known label is taken in the spelling it has', () => {
    expect(labelOnEnter('docs', known)).toBe('docs')
    expect(labelOnEnter('api', known)).toBe('API')
    // Both spellings are in use: the typed one is meant.
    expect(labelOnEnter('api', ['API', 'api'])).toBe('api')
  })

  test('spaces become the hyphen the origin asks for', () => {
    expect(normalizeLabel(' needs  review ')).toBe('needs-review')
    expect(labelOnEnter('needs review', known)).toBe('needs-review')
  })
})

describe('label suggestions', () => {
  const rows = [{ labels: ['docs', 'API'] }, { labels: ['docs'] }, { labels: null }, { labels: ['x'] }]
  const freq = labelFrequency(rows, (r) => r !== rows[3])

  test('counts only the accepted rows', () => {
    expect([...freq]).toEqual([['docs', 2], ['API', 1]])
  })

  test('recent ones first, then the most used; taken and unmatched ones never', () => {
    recent.labels = ['old', 'API']
    expect(suggestLabels('', freq, () => false)).toEqual(['old', 'API', 'docs'])
    expect(suggestLabels('', freq, (l) => l === 'old')).toEqual(['API', 'docs'])
    expect(suggestLabels('Ap', freq, () => false)).toEqual(['API'])
  })

  test('never more than eight', () => {
    recent.labels = Array.from({ length: 20 }, (_, i) => `l${i}`)
    expect(suggestLabels('', freq, () => false)).toEqual(recent.labels.slice(0, 8))
  })
})
