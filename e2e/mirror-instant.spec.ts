import { type Page } from '@playwright/test'
import { test, expect } from './helpers'
import {
  DEMO_ISSUE_COUNT,
  appConsoleErrors,
  attachConsoleErrors,
  gotoApp,
} from './helpers'
import { FOCUS_POLL_MS } from '../web/src/lib/ui-focus'

/*
 * GDK-1170 — a write made somewhere else reaches an open board on the 500ms
 * ui-focus poll, not on the issue store's 15s backstop.
 *
 * The product's claim is that the CLI moves the board. Before this, `gadak
 * claim` was up to fifteen seconds from true on screen: the mirror had already
 * changed and only the window did not know. The server now carries the
 * mirror's disk identity on the poll that already ran twice a second, and the
 * board pulls a delta when it moves.
 *
 * What this spec drives is that signal, not the mirror: the ui-focus response
 * is rewritten so mirrorVersion moves on command, and the delta is rewritten
 * so the pull has something visible to carry. The mirror-side half — that the
 * value moves when and only when the mirror does, WAL included — is pinned in
 * Go (internal/store/version_test.go, internal/server/focus_test.go).
 *
 * One test, both halves of the contract (GDK-1702 cost ladder merged the
 * two: each paid a full boot + anchor to drive the same rig, and the
 * windows combine cleanly):
 *  - a still mirror must not pull (the control window before the burst);
 *  - moves reach the pool within INSTANT_MS — not on the backstop;
 *  - moves inside one 500ms tick coalesce into exactly one pull, and a
 *    mirror that settles does not pull again (the settle window doubles
 *    as the still-mirror control on the post-pull state).
 *
 * FAIL-first: with the client ignoring mirrorVersion, the injected issue
 * appears only on the backstop tick, and this stops on
 * 'the board must pull within 3s of the mirror moving'.
 */

type IssueRow = Record<string, unknown> & { issue_key: string }

/** Injected key: not in demo.db, so its arrival is unambiguous. */
const INJECTED_KEY = 'NMB-991170'

/** POLL_MS in web/src/stores/issues.svelte.ts. The bar this must clear. */
const BACKSTOP_MS = 15_000
/** The window a pull has to land in to be this signal and not the backstop. */
const INSTANT_MS = 3_000
/** 2026-09-15: two consecutive ticks that do not pull is the contract, not
 *  six. The per-tick judgment (still → ignore, bumped → pull, in-flight →
 *  wait) is fixed by the decideMirrorPull table in ui-focus.test.ts; this
 *  window only has to span one settled tick after the deciding one, so it
 *  derives from the imported tick — move the poll's cadence and this window
 *  follows, with no comment anyone has to remember to grep. */
const SETTLE = FOCUS_POLL_MS * 2

interface Rig {
  /** Move the mirror identity the poll reports. */
  bump(): void
  /** Start injecting a new issue into every delta response. */
  arm(): void
  /** How many delta requests the page has made. */
  deltas(): number
}

async function installRig(page: Page): Promise<Rig> {
  const state = { version: 'v0', armed: false, deltas: 0, template: null as IssueRow | null }

  // Keep one real issue to clone: the store's row shape is the API's, and a
  // hand-written literal would drift from it silently.
  await page.route('**/api/v1/issues/bootstrap/**', async (route) => {
    const response = await route.fetch()
    const body = (await response.json()) as { issues: IssueRow[] }
    state.template = body.issues[0] ?? null
    await route.fulfill({ response, json: body })
  })

  await page.route(
    (url) => url.pathname.includes('/ui-focus/'),
    async (route) => {
      const response = await route.fetch()
      const body = (await response.json()) as Record<string, unknown>
      body.mirrorVersion = state.version
      await route.fulfill({ response, json: body })
    },
  )

  await page.route(
    (url) => url.pathname.includes('/delta/'),
    async (route) => {
      state.deltas++
      const response = await route.fetch()
      const body = (await response.json()) as { upserted?: IssueRow[]; total?: number }
      if (state.armed && state.template) {
        const injected: IssueRow = {
          ...state.template,
          issue_key: INJECTED_KEY,
          key: INJECTED_KEY,
          summary: 'written while the board was open',
        }
        body.upserted = [...(body.upserted ?? []), injected]
        // Absent while a first sync runs, and an earlier spec's settings save
        // can have started one: `undefined++` is NaN, which arrives as null and
        // makes the store read everything again, without the injected issue.
        if (body.total !== undefined) body.total++
      }
      await route.fulfill({ response, json: body })
    },
  )

  return {
    bump: () => {
      state.version = `v${Number(state.version.slice(1)) + 1}`
    },
    arm: () => {
      state.armed = true
    },
    deltas: () => state.deltas,
  }
}

test.describe('GDK-1170 a write elsewhere reaches an open board', () => {
  test('the board pulls on a move, within the instant window, exactly once — never on ticks or stacked', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    const rig = await installRig(page)
    await gotoApp(page)

    const poolCount = page.getByText(new RegExp(`${DEMO_ISSUE_COUNT} issues`)).first()
    await expect(poolCount).toBeVisible({ timeout: 30_000 })

    // Anchor on a backstop tick. The next one is BACKSTOP_MS away, so a pool
    // that grows within INSTANT_MS of the bump cannot be its doing — and
    // waiting for it also proves the poll this must beat is actually running.
    await page.waitForResponse((r) => r.url().includes('/delta/'), { timeout: 30_000 })
    const anchored = rig.deltas()

    // Control: 500ms ticks with an unmoved mirror must not pull. The duration
    // IS the contract here (absence over two ticks, SETTLE above), and it
    // ends well before the next backstop.
    await page.waitForTimeout(SETTLE) // duration is the contract: no pull while the mirror sits still
    expect(rig.deltas(), 'a still mirror must not pull a delta on the 500ms tick').toBe(anchored)

    // Three moves inside one 500ms tick. The tab must not fire three deltas —
    // a poll that stacks requests is a new defect, not a fixed one — and it
    // must not fire zero either (the pre-fix client ignored the version and
    // waited for the backstop).
    rig.arm()
    rig.bump()
    rig.bump()
    rig.bump()

    await expect
      .poll(() => rig.deltas(), { timeout: INSTANT_MS })
      .toBeGreaterThan(anchored)

    // Settle, then count. Still short of the backstop at anchored + 15s:
    // the burst coalesced into one pull, and a mirror that went still again
    // does not pull a follow-up — the same still-mirror control, on the
    // post-pull state.
    await page.waitForTimeout(SETTLE) // duration is the contract: no follow-up pull after the burst settles
    expect(rig.deltas(), 'three moves inside one tick are one pull').toBe(anchored + 1)

    // The assertion waits on the state itself: the injected issue is in the
    // pool, which is only true after a delta landed and was applied.
    await expect(
      page.getByText(new RegExp(`${DEMO_ISSUE_COUNT + 1} issues`)).first(),
      'the move must reach the pool within 3s',
    ).toBeVisible({ timeout: INSTANT_MS })

    expect(BACKSTOP_MS).toBeGreaterThan(2 * INSTANT_MS)
    expect(appConsoleErrors(errors)).toEqual([])
  })
})
