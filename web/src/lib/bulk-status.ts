/*
 * The bulk bar's "Change status" (GDK-2214): what a selection can move to.
 *
 * The origin answers that per issue, and the same status can hang on another
 * transition id in each workflow. So the menu lists target statuses by their
 * id, never by name (two projects each have their own Done), and an issue's
 * write sends the transition id its own workflow answered with, untouched
 * (GDK-1982).
 */
import { eachLimited } from './each-limited'
import { MenuOriginTimeout, withMenuTimeout } from './menu-loading'
import { categoryOf } from './status-category'
import type { IssueLite, Transition } from './types'

/** Question id → what the origin offers there. */
export type Offers = ReadonlyMap<string, Transition[]>

export interface BulkStatus {
  id: string
  name: string
  category: string
  /** Whose status this is, when another project's has the same name. */
  projects: string[]
  /** How the selection splits. An issue the origin did not answer for is in none. */
  can: number
  already: number
  needsFields: number
  cannot: number
}

const ORDER = ['new', 'inprogress', 'done']
const rank = (s: BulkStatus) => ORDER.indexOf(categoryOf(s.category))

function projectOf(issue: IssueLite): string {
  return issue.issue_key.slice(0, Math.max(0, issue.issue_key.lastIndexOf('-')))
}

/** Project, type and status pick the workflow and the place in it. A row that
 *  lacks one of the ids is a question of its own. */
function questionId(issue: IssueLite): string {
  if (!issue.status_id || issue.issue_type_id === undefined) return issue.issue_key
  return [issue.source, projectOf(issue), issue.issue_type_id, issue.status_id].join('\n')
}

/** What to ask the origin for this selection: question id → an issue to ask it about. */
export function questionsOf(issues: readonly IssueLite[]): Map<string, string> {
  const out = new Map<string, string>()
  for (const issue of issues) {
    const id = questionId(issue)
    if (!out.has(id)) out.set(id, issue.issue_key)
  }
  return out
}

/** The transition that takes `issue` to a status, or why there is none to send. */
export function moveTo(
  issue: IssueLite,
  statusId: string,
  offers: Offers,
): Transition | 'already' | 'fields' | 'no' | 'unread' {
  if (issue.status_id === statusId) return 'already'
  const list = offers.get(questionId(issue))
  if (!list) return 'unread'
  const ways = list.filter((t) => t.to_id === statusId)
  if (ways.length === 0) return 'no'
  return ways.find((t) => !t.fields?.length) ?? 'fields'
}

/** Every status some issue of the selection can go to, in workflow order. */
export function bulkStatuses(issues: readonly IssueLite[], offers: Offers): BulkStatus[] {
  const out = new Map<string, BulkStatus>()
  const owners = new Map<string, Set<string>>()
  for (const issue of issues) {
    for (const t of offers.get(questionId(issue)) ?? []) {
      if (!out.has(t.to_id)) {
        const none = { can: 0, already: 0, needsFields: 0, cannot: 0 }
        out.set(t.to_id, { id: t.to_id, name: t.to_status, category: t.to_category, projects: [], ...none })
        owners.set(t.to_id, new Set())
      }
      owners.get(t.to_id)!.add(projectOf(issue))
    }
  }
  const all = [...out.values()]
  for (const s of all) {
    const mine = [...owners.get(s.id)!].sort()
    const twin = (o: BulkStatus) => o.name === s.name && [...owners.get(o.id)!].sort().join() !== mine.join()
    if (all.some(twin)) s.projects = mine
    for (const issue of issues) {
      const move = moveTo(issue, s.id, offers)
      if (move === 'already') s.already++
      else if (move === 'fields') s.needsFields++
      else if (move === 'no') s.cannot++
      else if (move !== 'unread') s.can++
    }
  }
  return all.sort((a, b) => rank(a) - rank(b) || b.can - a.can)
}

/**
 * Ask the questions, a few at a time, within one menu wait. What came by then
 * is the answer; an origin that let one request run into the cap is not asked
 * the rest.
 */
export async function readOffers(
  questions: ReadonlyMap<string, string>,
  ask: (id: string, key: string) => Promise<Transition[]>,
): Promise<{ offers: Offers; errors: unknown[] }> {
  const offers = new Map<string, Transition[]>()
  const errors: unknown[] = []
  let silent = false
  const all = eachLimited([...questions], async ([id, key]) => {
    if (silent) return
    try {
      offers.set(id, await ask(id, key))
    } catch (e) {
      errors.push(e)
      if (e instanceof MenuOriginTimeout) silent = true
    }
  })
  await withMenuTimeout(all).catch((e) => {
    silent = true
    errors.push(e)
  })
  return { offers: new Map(offers), errors: [...errors] }
}
