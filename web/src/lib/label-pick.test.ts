import { describe, expect, test } from 'vitest'
import { labelOnEnter, normalizeLabel } from './label-pick'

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
