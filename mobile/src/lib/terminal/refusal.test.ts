import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { en } from '../../../../web/src/lib/i18n/catalog'
import { ApiError, errorMessage } from '../api'
import { classifyRefusal, REFUSAL_KEYS } from './refusal'

/*
 * Recurrence layer for GDK-1121: each "no" the server can say keeps its own
 * sentence, measured per status+code.
 */

const HERE = dirname(fileURLToPath(import.meta.url))

describe('GDK-1121 classifyRefusal: (status, code) → kind', () => {
  it('a shell asks for a token this page has none of', () => {
    expect(classifyRefusal(401, 'pairing_rejected')).toBe('shell')
    expect(classifyRefusal(403, 'scope_rejected')).toBe('shell')
  })

  it('403 viewer_rejected is the tailnet viewer who is not the owner', () => {
    expect(classifyRefusal(403, 'viewer_rejected')).toBe('viewer')
  })

  it('any other 401/403 — no code, or an unknown one — is the generic refusal', () => {
    expect(classifyRefusal(403, null)).toBe('other')
    expect(classifyRefusal(401, null)).toBe('other')
    expect(classifyRefusal(403, 'not_the_guard')).toBe('other')
  })

  it('non-refusal statuses are none of this module\'s business', () => {
    expect(classifyRefusal(500, 'pairing_rejected')).toBeNull()
    expect(classifyRefusal(404, 'not_found')).toBeNull()
    expect(classifyRefusal(0, 'network')).toBeNull()
    expect(classifyRefusal(409, 'credential_required')).toBeNull()
  })
})

describe('GDK-1121 each refusal kind owns one distinct catalog sentence', () => {
  it('every REFUSAL_KEYS value exists in the catalog', () => {
    for (const key of Object.values(REFUSAL_KEYS)) {
      expect(en[key], key).toBeTruthy()
    }
  })

  it('the refusal sentences are pairwise distinct', () => {
    const values = Object.values(REFUSAL_KEYS).map((k) => en[k])
    expect(new Set(values).size).toBe(values.length)
  })
})

describe('GDK-1121 errorMessage() renders the owner’s sentence per status', () => {
  it('401 pairing_rejected and 403 scope_rejected say how the shell opens', () => {
    for (const err of [new ApiError('pairing_rejected', 401), new ApiError('scope_rejected', 403)]) {
      expect(errorMessage(err)).toBe(en['terminal.refusal.hosted'])
    }
  })

  it('403 viewer_rejected names the account situation (GDK-1972)', () => {
    expect(errorMessage(new ApiError('viewer_rejected', 403))).toBe(en['terminal.refusal.viewer'])
  })

  it('403 with no code stays the generic refusal sentence', () => {
    expect(errorMessage(new ApiError('', 403, null))).toBe(en['terminal.refusal.other'])
  })

  it('non-refusal codes keep their existing copy (spot: network)', () => {
    expect(errorMessage(new ApiError('network', 0))).toBe('Cannot reach the server.')
  })
})

describe('GDK-1121 the terminal strip renders the refusal sentence', () => {
  // Source scan, same family as gdk-908.test.ts: the strip is inside a
  // component this suite does not mount, so the contract is stated against
  // the markup that renders it.
  const shell = readFileSync(join(HERE, '../../screens/Shell.svelte'), 'utf8')

  it('onCreateFail records classifyRefusal’s verdict on the status', () => {
    const onCreate = shell.slice(shell.indexOf('function onCreateFail'), shell.indexOf('function onCreateFail') + 700)
    expect(onCreate).toContain('classifyRefusal(err.status, err.code)')
    expect(onCreate).toMatch(/\{ kind: 'unavailable', cause, \.\.\.\(refusal/)
  })

  it('the unavailable pane renders the refusal key ahead of the cause line', () => {
    const strip = shell.slice(shell.indexOf("status.kind === 'exited'"))
    expect(strip).toContain('{#if status.refusal}')
    expect(strip.indexOf('{#if status.refusal}')).toBeLessThan(
      strip.indexOf("status.cause === 'failed'"),
    )
    expect(strip).toContain('t(REFUSAL_KEYS[status.refusal])')
  })
})
