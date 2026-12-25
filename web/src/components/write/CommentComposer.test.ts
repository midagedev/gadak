/*
 * GDK-528: the composer's restriction controls. There is no component-mount
 * harness (vitest is node, no svelte plugin), so this reads the source the
 * way NewIssueDialog.test.ts does. The request shape itself is pinned in
 * lib/api.comment-restriction.test.ts; the journey (controls → POST body →
 * badge) is Playwright's job (e2e/comment-visibility.spec.ts).
 */
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, test } from 'vitest'

const HERE = dirname(fileURLToPath(import.meta.url))
const SRC = readFileSync(join(HERE, 'CommentComposer.svelte'), 'utf8')

describe('CommentComposer restriction (GDK-528)', () => {
  test('controls are keyed on the origin type the server stated, never identity or kind', () => {
    // GDK-1152: the branch asks isJiraFamily(config().originType). The
    // capability gate scans for the banned vocabulary globally; this pins
    // the positive side — the expression that owns the branch.
    expect(SRC).toContain('isJiraFamily(config().originType)')
  })

  test('controls exist with stable testids and live inside the canRestrict branch', () => {
    const ifAt = SRC.indexOf('{#if canRestrict}')
    expect(ifAt).toBeGreaterThan(-1)
    const block = SRC.slice(ifAt)
    for (const tid of ['comment-restriction', 'comment-visibility-kind', 'comment-visibility-value', 'comment-internal']) {
      expect(SRC.includes(`data-testid="${tid}"`), tid).toBe(true)
      expect(block.includes(`data-testid="${tid}"`), `${tid} must sit inside the branch`).toBe(true)
    }
  })

  test('a chosen kind with no name blocks submit instead of posting public', () => {
    // Two seats, both required: the footer button and submit()'s own guard —
    // the footer alone would still let ⌘↵ through.
    expect(SRC).toContain('!canSubmit || restrictionIncomplete')
    expect(SRC).toContain('if (restrictionIncomplete) return')
    // And the block is derivable only while a kind is chosen with an empty
    // name — an untouched composer must never be blocked.
    expect(SRC).toContain("draft.visibilityKind !== '' && !draft.visibilityValue.trim()")
  })

  test('an empty visibility value never rides the request', () => {
    // opts carries visibility only when a kind is chosen AND a name is
    // filled; the api layer would send whatever it is given, so the guard
    // lives here.
    expect(SRC).toContain("visibilityKind !== '' && value")
  })

  /*
   * GDK-1877: the composer used to arm Submit on attachments alone, and the
   * server refuses a text-less comment before it reads attachment_ids. The
   * predicate moved out to lib/comment-ready.ts (its own suite owns the
   * truth table); what this file owns is that BOTH seats read that one
   * answer — a disabled button alone never stopped ⌘↵.
   */
  test('one predicate owns "may this be submitted", and both seats read it', () => {
    expect(SRC).toContain("import { commentReady } from '../../lib/comment-ready'")
    expect(SRC).toContain('commentReady(draft.text, draft.attachments.length, draft.uploading)')
    // Seat 1: the footer button.
    expect(SRC).toContain('!canSubmit || restrictionIncomplete')
    // Seat 2: submit()'s early return. It used to re-derive the rule by
    // hand — `(!body && attachments.length === 0) || busy || uploading > 0` —
    // which is exactly how the two answers drifted apart.
    expect(SRC).toContain('if (!canSubmit || busy) return')
    expect(SRC).not.toContain('attachments.length === 0')
  })

  test('submit hands the opts to the store', () => {
    expect(SRC).toMatch(/write\.submitComment\(issueKey, body, used, files, opts\)/)
  })
})
