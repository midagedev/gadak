import { type Page } from '@playwright/test'
import { test, expect } from './helpers'
import {
  attachConsoleErrors,
  DEMO_ISSUE_COUNT_EN,
  forceLocale,
  gotoApp,
  gotoAppBeforeStartup,
  holdAuthMe,
} from './helpers'

/**
 * Keyboard triage (v0.7): clearing a sprint without the mouse. The suite runs
 * against the demo mirror with a fake credential, so it stops where a real write
 * would start — the popovers render, nothing is applied.
 */

/** URL + list-count + cursor, for a failure log that does not need a local repro. */
async function triageState(page: Page): Promise<string> {
  const list = await page.getByTestId('list-count').textContent().catch(() => '?')
  const key = await page.evaluate(() => {
    const el = document.querySelector('[data-cursor="true"]')
    return el?.getAttribute('data-issue-key') ?? null
  })
  return `url=${page.url()} list=${list} cursor=${key ?? '-'}`
}

/** Issue key of the row under the cursor, once the row is painted. */
async function cursorKey(page: Page): Promise<string> {
  let key = ''
  await expect
    .poll(async () => {
      key = await page.evaluate(() => {
        const rows = document.querySelectorAll('[data-cursor="true"]')
        if (rows.length !== 1) return ''
        return rows[0].getAttribute('data-issue-key') ?? ''
      })
      return key
    })
    .not.toEqual('')
  return key
}

/** Press a key and wait until the list cursor is an observable row. */
async function pressUntilCursor(page: Page, key: string): Promise<string> {
  await page.keyboard.press(key)
  return cursorKey(page)
}

test.describe('keyboard triage', () => {
  test.afterEach(async ({ page }, info) => {
    if (info.status === info.expectedStatus) return
    console.error(`[triage] ${info.title} ${await triageState(page)}`)
  })

  test('j/k move the cursor, x builds a selection, s opens the status popover', async ({ page }) => {
    const errors = attachConsoleErrors(page)
    await gotoApp(page)

    // ── j/k ──
    const first = await pressUntilCursor(page, 'j')
    expect(first).not.toEqual('')

    const second = await pressUntilCursor(page, 'j')
    expect(second).not.toEqual(first)

    await page.keyboard.press('k')
    expect(await cursorKey(page)).toEqual(first)

    // ── x on two rows ──
    const bar = page.getByTestId('bulk-bar')
    await expect(bar).toBeHidden()

    await page.keyboard.press('x')
    await expect(bar).toBeVisible()
    await expect(bar.getByText('1 selected')).toBeVisible()

    // Assert the cursor actually moved before the second x — otherwise x
    // toggles the same row and "2 selected" never appears (GDK-39).
    const afterFirst = await cursorKey(page)
    const afterMove = await pressUntilCursor(page, 'j')
    expect(afterMove, await triageState(page)).not.toEqual(afterFirst)
    await page.keyboard.press('x')
    await expect(bar.getByText('2 selected')).toBeVisible()

    // ── s opens the status popover over the selection ──
    await page.route('**/transitions/', (route) =>
      route.fulfill({
        json: {
          transitions: [
            { id: '4', name: 'Review', to_status: 'In Review', to_id: '901', to_category: 'inprogress' },
            { id: '5', name: 'Ship', to_status: 'Shipped', to_id: '902', to_category: 'done' },
          ],
        },
      }),
    )
    const statusMenu = page.getByTestId('bulk-status-menu')
    await expect(statusMenu).toBeHidden()
    await page.keyboard.press('s')
    await expect(statusMenu).toBeVisible()
    // GDK-2214: it lists what the origin offers for the selection. This used to
    // accept "No shared transitions." in place of a status, and that was all the
    // menu ever said.
    await expect(statusMenu.getByRole('option', { name: 'In Review' })).toBeEnabled()
    await expect(statusMenu.getByRole('option')).toHaveCount(2)

    // Esc closes the popover but keeps the selection — the batch is still armed.
    await page.keyboard.press('Escape')
    await expect(statusMenu).toBeHidden()
    await expect(bar.getByText('2 selected')).toBeVisible()

    // ── a opens the assignee popover on the same selection ──
    await page.keyboard.press('a')
    const assigneeMenu = page.getByTestId('bulk-assignee-menu')
    await expect(assigneeMenu).toBeVisible()
    await expect(assigneeMenu.getByText('Unassigned')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(page.getByTestId('bulk-assignee-menu')).toBeHidden()

    // ── l opens the labels popover on the same selection ──
    await page.keyboard.press('l')
    const labelsMenu = page.getByTestId('bulk-labels-menu')
    await expect(labelsMenu).toBeVisible()
    await expect(labelsMenu.getByPlaceholder('Type a label')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(page.getByTestId('bulk-labels-menu')).toBeHidden()

    // ── Esc gives the selection back before it closes anything ──
    await page.keyboard.press('Escape')
    await expect(bar).toBeHidden()

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('Esc clears the selection before closing the detail panel', async ({ page }) => {
    await gotoApp(page)

    await pressUntilCursor(page, 'j')
    await page.keyboard.press('Enter')
    const panel = page.getByTestId('issue-detail-panel')
    await expect(panel).toBeVisible()

    // Select a second row while the panel is open.
    const before = await cursorKey(page)
    const moved = await pressUntilCursor(page, 'j')
    expect(moved, await triageState(page)).not.toEqual(before)
    await page.keyboard.press('x')
    await expect(page.getByTestId('bulk-bar')).toBeVisible()

    // First Esc: selection only. The panel must survive it.
    await page.keyboard.press('Escape')
    await expect(page.getByTestId('bulk-bar')).toBeHidden()
    await expect(panel).toBeVisible()

    // Second Esc: now the panel.
    await page.keyboard.press('Escape')
    await expect(panel).toBeHidden()
  })

  test('s on a bare cursor row promotes it into the selection first', async ({ page }) => {
    await gotoApp(page)

    const key = await pressUntilCursor(page, 'j')

    await page.keyboard.press('s')
    const bar = page.getByTestId('bulk-bar')
    await expect(bar).toBeVisible()
    await expect(bar.getByText('1 selected')).toBeVisible()
    await expect(page.getByTestId('bulk-status-menu')).toBeVisible()
    // The promoted row is the one the cursor was on.
    await expect(page.locator(`[data-issue-key="${key}"][aria-pressed="true"]`)).toHaveCount(0)
    await expect(
      page.locator(`[data-issue-key="${key}"] button[aria-pressed="true"]`),
    ).toHaveCount(1)
  })

  test('c composes on the cursor row without opening the detail panel', async ({ page }) => {
    await gotoApp(page)

    const key = await pressUntilCursor(page, 'j')

    await page.keyboard.press('c')
    const dialog = page.getByTestId('quick-comment')
    await expect(dialog).toBeVisible()
    await expect(dialog.getByText(key, { exact: true })).toBeVisible()
    await expect(dialog.getByTestId('comment-composer')).toBeFocused()
    // The list stayed where it was.
    await expect(page.getByTestId('issue-detail-panel')).toBeHidden()

    await page.keyboard.press('Escape')
    await expect(dialog).toBeHidden()
  })

  test('the palette carries the same actions, named for their target', async ({ page }) => {
    await gotoApp(page)

    await pressUntilCursor(page, 'j')
    await page.keyboard.press('x')
    const key = await cursorKey(page)

    await page.keyboard.press('ControlOrMeta+k')
    const palette = page.getByRole('dialog', { name: 'Command palette' })
    await expect(palette).toBeVisible()

    await expect(palette.getByText('Change status · 1 selected')).toBeVisible()
    await expect(palette.getByText('Change assignee · 1 selected')).toBeVisible()
    await expect(palette.getByText('Change labels · 1 selected')).toBeVisible()
    await expect(palette.getByText(`Comment on ${key}`)).toBeVisible()

    // Running it from the palette lands in the same popover the key opens.
    await palette.getByText('Change status · 1 selected').click()
    await expect(palette).toBeHidden()
    await expect(page.getByTestId('bulk-status-menu')).toBeVisible()
  })

  // GDK-2225: closing the row under the cursor used to lose the cursor, and
  // the next j started again at row 0.
  test('closing the cursor row leaves the cursor at its place in the list', async ({ page }) => {
    await gotoApp(page)
    for (let i = 0; i < 3; i++) await pressUntilCursor(page, 'j')
    const closing = await cursorKey(page)
    const next = await pressUntilCursor(page, 'j')
    const afterNext = await pressUntilCursor(page, 'j')
    await page.keyboard.press('k')
    await page.keyboard.press('k')
    expect(await cursorKey(page)).toEqual(closing)

    await page.route('**/transitions/', async (route) => {
      if (route.request().method() === 'GET') {
        const done = { id: '31', name: 'Done', to_status: 'Done', to_category: 'done' }
        return route.fulfill({ json: { transitions: [done] } })
      }
      const doc = await (await page.request.get('/api/v1/issues/bootstrap/')).json()
      const issue = doc.issues.find((r: { issue_key: string }) => r.issue_key === closing)
      return route.fulfill({ json: { issue: { ...issue, status: 'Done', status_category: 'done' } } })
    })
    await page.keyboard.press('Enter')
    await page.getByTestId('issue-detail-panel').getByTestId('status-transition').click()
    await page.getByRole('option', { name: 'Done' }).click()
    await expect(
      page.getByTestId('issue-list-scroller').locator(`[data-issue-key="${closing}"]`),
    ).toHaveCount(0)
    await page.keyboard.press('Escape')

    expect(await cursorKey(page)).toEqual(next)
    expect(await pressUntilCursor(page, 'j')).toEqual(afterNext)
  })

  // GDK-826: the cheat-sheet content test that lived here (the six triage
  // labels re-asserted through an open sheet) moved down — commands.test.ts
  // owns "ShortcutsDialog renders helpSections()" and pins the list-section
  // rows (j k ↵ o x s p a l c Esc). polish.spec.ts remains the one browser
  // path through the sheet.
})

/*
 * GDK-46 — keystrokes during boot vs the startup view commit.
 *
 * Clause → test
 *  keys before the startup commit do not vanish
 *    happy:    j/x before commit still have a cursor and a selection after it
 *    boundary: x alone (no j) before commit does not invent a selection
 *  the startup commit still applies its filter
 *    happy:    after commit the URL has sc= and list-count is no longer the pool
 *    boundary: a URL that already has view params is kept (not overwritten)
 *  a user-initiated view change still resets the cursor
 *    happy:    after ready, j then remove a chip → no cursor
 *    boundary: after ready, no cursor, remove a chip → still no cursor
 *  a cursor on a row the startup filter removes is never placed
 *    happy:    after j+commit the cursor row is still in the filtered list
 *    boundary: x-only (above) — no cursor is fabricated onto a filtered-out row
 *  selection (x) survives the same window
 *    happy:    covered by j/x before commit
 *    boundary: j, x, x before commit → selection empty after commit (toggle)
 *
 * Delay: 1500ms. 80ms reproduced 4/8; 200ms missed when the sequence
 * finished after the commit. 1500ms is longer than fixture bootstrap+paint,
 * and continue() also waits for the test to release, so a slow machine
 * cannot press after the commit. This is a test harness delay, not a
 * product timeout.
 */
const AUTH_ME_DELAY_MS = 1500

function releaseable(): { released: Promise<void>; release: () => void } {
  let release: () => void = () => {}
  const released = new Promise<void>((r) => {
    release = r
  })
  return { released, release }
}

test.describe('keyboard triage during boot (GDK-46)', () => {
  test.afterEach(async ({ page }, info) => {
    if (info.status === info.expectedStatus) return
    console.error(`[triage-boot] ${info.title} ${await triageState(page)}`)
  })

  test('j/x before the startup commit still have a cursor and a selection after it', async ({
    page,
  }) => {
    const { released, release } = releaseable()
    await holdAuthMe(page, { delayMs: AUTH_ME_DELAY_MS, released })
    await gotoAppBeforeStartup(page)

    // Inside the window: list is the unfiltered pool, hash has no sc= yet.
    await expect(page).not.toHaveURL(/[#?&]sc=/)
    await expect(page.getByTestId('list-count')).toHaveText(DEMO_ISSUE_COUNT_EN)

    await page.keyboard.press('j')
    await page.keyboard.press('x')
    release()

    await expect(page).toHaveURL(/[#?&]sc=/, { timeout: 30_000 })
    await expect(page.getByTestId('list-count')).not.toHaveText(DEMO_ISSUE_COUNT_EN)

    await expect(page.locator('html')).toHaveAttribute('data-keys-ready', 'true')

    const key = await cursorKey(page)
    expect(key, await triageState(page)).not.toEqual('')
    await expect(page.getByTestId('bulk-bar')).toBeVisible()
    await expect(page.getByTestId('bulk-bar').getByText('1 selected')).toBeVisible()
    // Cursor landed on a row the committed filter still shows.
    await expect(page.locator(`[data-issue-key="${key}"][data-cursor="true"]`)).toHaveCount(1)
  })

  test('x alone before commit does not invent a selection', async ({ page }) => {
    const { released, release } = releaseable()
    await holdAuthMe(page, { delayMs: AUTH_ME_DELAY_MS, released })
    await gotoAppBeforeStartup(page)

    await expect(page.locator('html')).toHaveAttribute('data-keys-ready', 'false')
    await page.keyboard.press('x')
    await expect(page.locator('html')).toHaveAttribute('data-last-key-cmd', 'hold-boot-key')
    release()

    await expect(page).toHaveURL(/[#?&]sc=/, { timeout: 30_000 })
    await expect(page.getByTestId('list-count')).not.toHaveText(DEMO_ISSUE_COUNT_EN)
    await expect(page.locator('html')).toHaveAttribute('data-keys-ready', 'true')
    await expect(page.locator('[data-cursor="true"]')).toHaveCount(0)
    await expect(page.getByTestId('bulk-bar')).toBeHidden()
  })

  test('j/x/x before commit leaves the selection empty (toggle)', async ({ page }) => {
    const { released, release } = releaseable()
    await holdAuthMe(page, { delayMs: AUTH_ME_DELAY_MS, released })
    await gotoAppBeforeStartup(page)

    await page.keyboard.press('j')
    await page.keyboard.press('x')
    await page.keyboard.press('x')
    release()

    await expect(page).toHaveURL(/[#?&]sc=/, { timeout: 30_000 })
    const key = await cursorKey(page)
    expect(key, await triageState(page)).not.toEqual('')
    await expect(page.getByTestId('bulk-bar')).toBeHidden()
  })

  test('a URL that already has view params is kept through delayed auth', async ({ page }) => {
    const { released, release } = releaseable()
    await holdAuthMe(page, { delayMs: AUTH_ME_DELAY_MS, released })
    await forceLocale(page, 'en')
    await page.goto('/#/?sc=done')
    await expect(page.getByTestId('issue-layout')).toBeVisible({ timeout: 30_000 })
    await expect(page.getByTestId('issue-list-scroller')).toBeVisible()
    await expect(page).toHaveURL(/sc=done/)

    await page.keyboard.press('j')
    await page.keyboard.press('x')
    release()

    await expect(page.locator('html')).toHaveAttribute('data-keys-ready', 'true', { timeout: 30_000 })
    await expect(page).toHaveURL(/sc=done/)
    await expect(page).not.toHaveURL(/sc=new/)
    const key = await cursorKey(page)
    expect(key, await triageState(page)).not.toEqual('')
    await expect(page.getByTestId('bulk-bar').getByText('1 selected')).toBeVisible()
  })

  test('removing a filter chip after ready resets the cursor', async ({ page }) => {
    await gotoApp(page)
    await pressUntilCursor(page, 'j')
    await expect(page.locator('[data-cursor="true"]')).toHaveCount(1)

    // GDK-479: All-open category chips are the view highlight, not chips.
    // A user-added project chip is the removable surface this test names.
    await page.getByTestId('filter-add').click()
    await page.getByTestId('filter-axis-jira_project').click()
    await page.getByRole('button', { name: /^NMB\b/ }).click()
    await page.keyboard.press('Escape')
    await page.getByTestId('filter-chip').filter({ hasText: 'NMB' }).click()
    await expect(page.locator('[data-cursor="true"]')).toHaveCount(0)
  })

  test('removing a filter chip with no cursor leaves none', async ({ page }) => {
    await gotoApp(page)
    await expect(page.locator('[data-cursor="true"]')).toHaveCount(0)

    // GDK-479: same as above — user-added chip, not a view-default category.
    await page.getByTestId('filter-add').click()
    await page.getByTestId('filter-axis-jira_project').click()
    await page.getByRole('button', { name: /^NMB\b/ }).click()
    await page.keyboard.press('Escape')
    await page.getByTestId('filter-chip').filter({ hasText: 'NMB' }).click()
    await expect(page.locator('[data-cursor="true"]')).toHaveCount(0)
  })
})
