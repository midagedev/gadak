import { expect, test } from 'vitest'
import { shiftInto } from './menu-fit'

test('a menu moves back only as far as its column needs, and never past the left edge (GDK-2226)', () => {
  const box = { left: 208, right: 760 }
  expect(shiftInto({ left: 300, right: 556 }, box)).toBe(0)
  expect(shiftInto({ left: 605, right: 893 }, box)).toBe(-141)
  expect(shiftInto({ left: 230, right: 900 }, box)).toBe(-14)
})
