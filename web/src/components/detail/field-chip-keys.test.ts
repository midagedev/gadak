/*
 * GitHub #117: a field's display values are not identities. Jira lets two
 * accounts share a display name, so a multi-user field can hold the same
 * string twice — and a keyed {#each} that uses the value as its own key then
 * throws each_key_duplicate, which blanks the whole detail panel.
 *
 * There is no component-mount harness on the unit project (see
 * EpicProgress.test.ts), so this reads the compiler's AST instead: every
 * {#each} over a field's `values` list must not be keyed by its own item.
 */
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { parse } from 'svelte/compiler'
import { describe, expect, test } from 'vitest'

const HERE = dirname(fileURLToPath(import.meta.url))

type AnyNode = { type: string } & Record<string, unknown>

function isNode(value: unknown): value is AnyNode {
  return (
    typeof value === 'object' &&
    value !== null &&
    typeof (value as { type?: unknown }).type === 'string'
  )
}

function walk(node: unknown, visit: (n: AnyNode) => void): void {
  if (Array.isArray(node)) {
    for (const child of node) walk(child, visit)
    return
  }
  if (!isNode(node)) return
  visit(node)
  for (const key of Object.keys(node)) {
    if (key === 'type' || key === 'loc') continue
    walk(node[key], visit)
  }
}

function text(source: string, node: unknown): string {
  if (!isNode(node)) return ''
  const { start, end } = node
  if (typeof start !== 'number' || typeof end !== 'number') return ''
  return source.slice(start, end)
}

/** Every {#each} whose list expression ends in `values`, as [list, item, key]. */
function valueLoops(file: string): { list: string; item: string; key: string }[] {
  const source = readFileSync(join(HERE, file), 'utf8')
  const ast = parse(source, { modern: true, filename: file }) as unknown as AnyNode
  const out: { list: string; item: string; key: string }[] = []
  walk(ast, (n) => {
    if (n.type !== 'EachBlock') return
    const list = text(source, n.expression)
    if (!/(^|\.)values$/.test(list)) return
    out.push({ list, item: text(source, n.context), key: text(source, n.key) })
  })
  return out
}

describe('field value chips are not keyed by their own value (#117)', () => {
  for (const file of ['IssueFields.svelte', 'FieldEditor.svelte']) {
    test(file, () => {
      const loops = valueLoops(file)
      // A vacuous pass would hide a rename of the list this test looks for.
      expect(loops.length, `${file}: no {#each} over a values list found`).toBeGreaterThan(0)
      for (const loop of loops) {
        expect(
          loop.key,
          `${file}: {#each ${loop.list} as ${loop.item}} is keyed by its own item`,
        ).not.toBe(loop.item)
      }
    })
  }
})
