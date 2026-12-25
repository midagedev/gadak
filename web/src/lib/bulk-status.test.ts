import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'
import { bulkStatuses, moveTo, questionsOf, readOffers, type Offers } from './bulk-status'
import { MENU_ORIGIN_TIMEOUT_MS } from './menu-loading'
import type { IssueLite, Transition } from './types'

const issue = (issue_key: string, status_id: string | undefined, over: Partial<IssueLite> = {}) =>
  ({ issue_key, status_id, issue_type_id: '10', source: 'jira', ...over }) as IssueLite
const to = (id: string, to_id: string, to_status: string, to_category = 'inprogress', fields?: Transition['fields']) =>
  ({ id, name: `go ${to_status}`, to_status, to_id, to_category, fields }) as Transition
const FIELD = [{ id: 'resolution', name: 'Resolution', type: 'resolution', options: [] }] as Transition['fields']

/** What each issue's own question was answered. */
function offersFor(...rows: [IssueLite, Transition[]][]): Offers {
  return new Map(rows.map(([it, list]) => [[...questionsOf([it]).keys()][0]!, list]))
}

describe('which issues are asked about', () => {
  test('one of those that stand at the same place of the same workflow', () => {
    const asked = questionsOf([
      issue('A-1', '1'),
      issue('A-2', '1'),
      issue('A-3', '2'),
      issue('A-4', '1', { issue_type_id: '11' }),
      issue('B-1', '1'),
    ])
    expect([...asked.values()]).toEqual(['A-1', 'A-3', 'A-4', 'B-1'])
  })

  test('a row without the ids speaks for itself only', () => {
    const asked = questionsOf([issue('A-1', undefined), issue('A-2', undefined), issue('A-3', '1', { issue_type_id: undefined })])
    expect([...asked.values()]).toEqual(['A-1', 'A-2', 'A-3'])
  })
})

describe('the statuses the menu lists', () => {
  test('one status by its id, though each issue offers it under another transition id', () => {
    const [a, b] = [issue('A-1', '1'), issue('B-1', '7')]
    // B's transition id 3 is A's status id for something else (GDK-1982): ids of
    // the two kinds never meet here.
    const offers = offersFor([a, [to('31', '3', 'Done', 'done')]], [b, [to('3', '3', 'Fertig', 'done')]])
    expect(bulkStatuses([a, b], offers)).toMatchObject([{ id: '3', name: 'Done', can: 2, cannot: 0 }])
    expect((moveTo(a, '3', offers) as Transition).id).toBe('31')
    expect((moveTo(b, '3', offers) as Transition).id).toBe('3')
  })

  test('two statuses of one name stay two, and say whose each is', () => {
    const [a, b] = [issue('A-1', '1'), issue('B-1', '1')]
    const offers = offersFor([a, [to('1', '3', 'Done', 'done')]], [b, [to('1', '9', 'Done', 'done'), to('2', '8', 'Doing')]])
    expect(bulkStatuses([a, b], offers).map((s) => [s.id, s.projects, s.can, s.cannot])).toEqual([
      ['8', [], 1, 1],
      ['3', ['A'], 1, 1],
      ['9', ['B'], 1, 1],
    ])
  })

  test('the ones that will not move are counted by reason', () => {
    const [goes, there, asks, stuck, unread] = [
      issue('A-1', '1'),
      issue('A-2', '3'),
      issue('A-3', '2'),
      issue('A-4', '4'),
      issue('A-5', '5'),
    ]
    const offers = offersFor(
      [goes, [to('1', '3', 'Done', 'done')]],
      [there, [to('1', '3', 'Done', 'done')]], // Jira can offer a status to itself
      [asks, [to('1', '3', 'Done', 'done', FIELD)]],
      [stuck, []],
    )
    const all = [goes, there, asks, stuck, unread]
    expect(bulkStatuses(all, offers)).toMatchObject([{ id: '3', can: 1, already: 1, needsFields: 1, cannot: 1 }])
    expect(all.map((i) => moveTo(i, '3', offers)).slice(1)).toEqual(['already', 'fields', 'no', 'unread'])
  })

  test('of two ways to one status, the one that asks nothing', () => {
    const a = issue('A-1', '1')
    const offers = offersFor([a, [to('1', '3', 'Done', 'done', FIELD), to('2', '3', 'Done', 'done')]])
    expect((moveTo(a, '3', offers) as Transition).id).toBe('2')
  })
})

describe('reading them', () => {
  beforeEach(() => void vi.useFakeTimers())
  afterEach(() => void vi.useRealTimers())
  const questions = (n: number) => new Map(Array.from({ length: n }, (_, i) => [`q${i}`, `A-${i}`]))

  test('a few at a time, however many there are', async () => {
    let [now, most] = [0, 0]
    const done = readOffers(questions(20), async () => {
      most = Math.max(most, ++now)
      await new Promise((r) => setTimeout(r, 10))
      now--
      return []
    })
    await vi.runAllTimersAsync()
    expect((await done).offers.size).toBe(20)
    expect(most).toBeLessThanOrEqual(4)
  })

  test('one that fails leaves the others, and is reported', async () => {
    const boom = new Error('502')
    const done = readOffers(questions(3), async (id) => {
      if (id === 'q1') throw boom
      return []
    })
    const { offers, errors } = await done
    expect([[...offers.keys()], errors]).toEqual([['q0', 'q2'], [boom]])
  })

  test('the whole wait is one menu wait, and a silent origin is not asked the rest', async () => {
    const ask = vi.fn((id: string) => (id === 'q0' ? Promise.resolve([]) : new Promise<Transition[]>(() => {})))
    const done = readOffers(questions(20), ask)
    await vi.advanceTimersByTimeAsync(MENU_ORIGIN_TIMEOUT_MS)
    const { offers } = await done
    expect([...offers.keys()]).toEqual(['q0'])
    const asked = ask.mock.calls.length
    await vi.advanceTimersByTimeAsync(MENU_ORIGIN_TIMEOUT_MS * 3)
    expect(ask.mock.calls.length).toBe(asked)
  })
})
