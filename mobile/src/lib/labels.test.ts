import { describe, it, expect } from 'vitest'
import { applyLabelEdits, knownLabels, labelDelta, splitLabelInput, toggleLabel } from './labels'

/*
 * The label picker's rows (GDK-1871). The serve has no labels catalog, so
 * the rows are read off the snapshot the phone already holds — which makes
 * this the module that decides what a person can tap, and these the cases a
 * capture cannot reach.
 */

describe('knownLabels — the distinct set across the snapshot', () => {
  it('dedupes across rows and sorts', () => {
    expect(
      knownLabels([
        { labels: ['regression', 'papercut'] },
        { labels: ['papercut'] },
        { labels: ['accessibility'] },
      ]),
    ).toEqual(['accessibility', 'papercut', 'regression'])
  })

  it('trims, drops blanks, and skips a row cached before labels were parsed', () => {
    // `labels` is non-optional on the owner, but a snapshot an older phone
    // wrote predates the field — every read here coalesces, exactly as
    // fields.ts does.
    expect(
      knownLabels([
        { labels: ['  spaced  ', '   ', ''] },
        {},
        { labels: null },
        { labels: undefined },
      ]),
    ).toEqual(['spaced'])
  })

  it('keeps case apart: Jira treats Papercut and papercut as two labels', () => {
    expect(knownLabels([{ labels: ['Papercut', 'papercut'] }])).toHaveLength(2)
  })

  it('answers nothing for nothing', () => {
    expect(knownLabels([])).toEqual([])
    expect(knownLabels(null)).toEqual([])
    expect(knownLabels(undefined)).toEqual([])
  })
})

describe('splitLabelInput — whitespace separates labels, it does not sit inside one', () => {
  it('splits a typed line into labels rather than one Jira will refuse', () => {
    expect(splitLabelInput('quick win')).toEqual(['quick', 'win'])
  })
  it('trims the ends and collapses runs', () => {
    expect(splitLabelInput('  a \t\n b  ')).toEqual(['a', 'b'])
  })
  it('answers nothing for a line of whitespace', () => {
    expect(splitLabelInput('   ')).toEqual([])
    expect(splitLabelInput('')).toEqual([])
  })
})

describe('label edits — what the person did, over a row that may move (GDK-2158)', () => {
  it('a toggle on and off again is no edit', () => {
    const on = toggleLabel(new Map(), ['a'], 'b')
    expect(labelDelta(on)).toEqual({ add: ['b'], remove: [] })
    expect(toggleLabel(on, ['a'], 'b').size).toBe(0)
    const off = toggleLabel(new Map(), ['a'], 'a')
    expect(labelDelta(off)).toEqual({ add: [], remove: ['a'] })
    expect(toggleLabel(off, ['a'], 'a').size).toBe(0)
  })

  it('a label somebody else put on meanwhile shows, and is not in the delta', () => {
    const edits = toggleLabel(new Map(), ['a'], 'b')
    expect(applyLabelEdits(['a', 'theirs'], labelDelta(edits))).toEqual(['a', 'theirs', 'b'])
    expect(labelDelta(edits)).toEqual({ add: ['b'], remove: [] })
  })
})
