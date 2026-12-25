/*
 * Visible issue keys in the order the screen paints them (groups flattened; on
 * the board, column after column).
 * Shared by the cursor (j/k) and by shift-range multi-select so the two can
 * never disagree about what "the next row" is.
 */

import { filters } from '../stores/filters.svelte'
import { orderBoardColumns } from './issue-group'

export function visibleKeys(): string[] {
  const out: string[] = []
  const { layout, group_by } = filters.display
  const groups = layout === 'board' ? orderBoardColumns(filters.groups, group_by) : filters.groups
  for (const g of groups) for (const it of g.items) out.push(it.issue_key)
  return out
}
