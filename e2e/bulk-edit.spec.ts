import { type Locator, type Page, type Route } from '@playwright/test'
import { expect, test } from './helpers'
import { attachConsoleErrors, gotoApp, searchInput } from './helpers'
import { en } from '../web/src/lib/i18n/en'

/**
 * List bulk writes (GDK-331 priority, GDK-332 assignee search).
 *
 * Same write-through grammar as write-through.spec.ts: the fixture token is
 * fake, so the test fulfils GET catalog / GET users / PUT the way write.go
 * answers after a healthy Jira + mirror refresh. Server truth is not the
 * optimistic patch, so a UI that kept only its local guess fails.
 */

const KEY = 'NMB-110'
const PRIORITIES = [
  { id: '1', name: 'Highest' },
  { id: '2', name: 'High' },
  { id: '3', name: 'Medium' },
  { id: '4', name: 'Low' },
  { id: '5', name: 'Lowest' },
] as const
const PICK = PRIORITIES[1]
const SERVER_PRIORITY = 'WT-MIRROR-PRIORITY'
const SEARCH_Q = 'zzq'
const OUTSIDER = {
  account_id: 'wt-e2e-outsider',
  display_name: 'WT Outsider',
  email: 'outsider@example.test',
  avatar_url: '',
  active: true,
} as const
const SERVER_ASSIGNEE = 'WT-MIRROR-ASSIGNEE'

type IssueRow = Record<string, unknown> & { issue_key: string }

async function fulfillJSON(route: Route, json: unknown, status = 200): Promise<void> {
  await route.fulfill({ status, contentType: 'application/json', json })
}

async function ignoreFixtureDeltas(page: Page): Promise<void> {
  await page.route((url) => url.pathname.includes('/delta/'), async (route) => {
    const response = await route.fetch()
    const body = (await response.json()) as { upserted?: IssueRow[] }
    body.upserted = (body.upserted ?? []).filter((it) => it.issue_key !== KEY)
    await route.fulfill({ response, json: body })
  })
}

async function captureIssue(page: Page): Promise<IssueRow> {
  const held: { issue: IssueRow | null } = { issue: null }
  await page.route('**/api/v1/issues/bootstrap/', async (route) => {
    const response = await route.fetch()
    const body = (await response.json()) as { issues: IssueRow[] }
    held.issue = body.issues.find((it) => it.issue_key === KEY) ?? null
    await route.fulfill({ response, json: body })
  })
  await ignoreFixtureDeltas(page)
  await gotoApp(page)
  expect(held.issue, 'fixture bootstrap must include NMB-110').toBeTruthy()
  return held.issue!
}

async function selectListRow(page: Page, key: string): Promise<void> {
  const input = searchInput(page)
  await input.fill(key)
  const row = page.locator(`[data-testid="issue-list-scroller"] [data-issue-key="${key}"]`)
  await expect(row).toBeVisible()
  await row.locator('button[aria-pressed]').click()
  await expect(page.getByTestId('bulk-bar')).toBeVisible()
}

test.describe('list bulk edits', () => {
  // GDK-602: a consistency sweep once broke the Deselect <button> tag so its
  // attributes rendered as textContent — svelte-check stays silent on that,
  // and only Esc/palette paths were covered. The exact accessible name plus a
  // working click is what catches the class.
  test('the bulk bar Deselect button is a button, and clicking it clears the selection', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    await captureIssue(page)
    await selectListRow(page, KEY)

    const bar = page.getByTestId('bulk-bar')
    const deselect = bar.getByRole('button', { name: 'Deselect', exact: true })
    await expect(deselect).toBeVisible()
    await expect(deselect).toBeEnabled()
    await deselect.click()
    await expect(bar).not.toBeVisible()

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('p opens the catalog priority menu; picking PUTs the id and updates the row chip', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    await page.route('**/priorities/', (route) => {
      if (route.request().method() !== 'GET') return route.continue()
      return fulfillJSON(route, { priorities: [...PRIORITIES] })
    })
    const issue = await captureIssue(page)

    let posted: { priority_id?: string | null } | null = null
    await page.route(`**/api/v1/issues/${KEY}/priority/`, async (route) => {
      if (route.request().method() !== 'PUT') return route.continue()
      posted = route.request().postDataJSON() as { priority_id?: string | null }
      await fulfillJSON(route, {
        issue: {
          ...issue,
          priority: SERVER_PRIORITY,
          priority_id: PICK.id,
          priority_rank: 2,
        },
      })
    })

    await selectListRow(page, KEY)
    await page.keyboard.press('p')
    const menu = page.getByTestId('bulk-priority-menu')
    await expect(menu).toBeVisible()
    await expect(menu.getByRole('option', { name: 'None' })).toBeVisible()
    await menu.getByRole('option', { name: PICK.name, exact: true }).click()

    await expect.poll(() => posted?.priority_id).toBe(PICK.id)
    expect(posted).not.toHaveProperty('priority')
    const row = page.locator(`[data-testid="issue-list-scroller"] [data-issue-key="${KEY}"]`)
    await expect(row.getByLabel(`Priority ${SERVER_PRIORITY}`)).toBeVisible()

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('a menu finds a user outside members via server search and assigns them', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    const issue = await captureIssue(page)

    let searched: string | null = null
    await page.route('**/api/v1/issues/users/**', async (route) => {
      if (route.request().method() !== 'GET') return route.continue()
      const url = new URL(route.request().url())
      searched = url.searchParams.get('q')
      await fulfillJSON(route, { users: [OUTSIDER] })
    })

    let posted: { account_id?: string | null } | null = null
    await page.route(`**/api/v1/issues/${KEY}/assignee/`, async (route) => {
      if (route.request().method() !== 'PUT') return route.continue()
      posted = route.request().postDataJSON() as { account_id?: string | null }
      await fulfillJSON(route, {
        issue: {
          ...issue,
          assignee: SERVER_ASSIGNEE,
          assignee_id: OUTSIDER.account_id,
          assignee_email: OUTSIDER.email,
        },
      })
    })

    await selectListRow(page, KEY)
    await page.keyboard.press('a')
    const menu = page.getByTestId('bulk-assignee-menu')
    await expect(menu).toBeVisible()
    await expect(menu).toHaveAttribute('data-cand-source', 'local')

    await menu.getByPlaceholder('Search name or email').fill(SEARCH_Q)
    await expect(menu).toHaveAttribute('data-cand-source', 'search')
    const outsider = menu.locator('[data-cand-origin="server"]', { hasText: OUTSIDER.display_name })
    await expect(outsider).toBeVisible()
    await expect.poll(() => searched).toBe(SEARCH_Q)
    await outsider.click()

    await expect.poll(() => posted?.account_id).toBe(OUTSIDER.account_id)

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  // GDK-2214. NMB-110 is in To Do, NMB-38 in progress: two places to ask about,
  // and each workflow has its own id for the same status.
  test('status menu: each issue goes by its own transition, and what could not be read is a failure', async ({
    page,
  }) => {
    const offers: Record<string, unknown[]> = {
      'NMB-110': [
        { id: '3', name: 'Finish', to_status: 'Finished', to_id: '31', to_category: 'done' },
        { id: '7', name: 'Hold', to_status: 'On hold', to_id: '32', to_category: 'inprogress' },
      ],
      'NMB-38': [{ id: '31', name: 'Close', to_status: 'Finished', to_id: '31', to_category: 'done' }],
    }
    let broken = 'NMB-38'
    const sent: Record<string, unknown> = {}
    const keyOf = (route: Route) => new URL(route.request().url()).pathname.split('/').at(-3)!
    await page.route('**/api/v1/issues/*/transitions/', (route) =>
      keyOf(route) === broken
        ? fulfillJSON(route, { error: 'origin is down' }, 502)
        : fulfillJSON(route, { transitions: offers[keyOf(route)] }),
    )
    await page.route('**/api/v1/issues/*/transition/', async (route) => {
      const key = keyOf(route)
      sent[key] = route.request().postDataJSON()
      const pool = (await (await page.request.get('/api/v1/issues/bootstrap/')).json()) as { issues: IssueRow[] }
      const row = pool.issues.find((i) => i.issue_key === key)
      await fulfillJSON(route, { issue: { ...row, status: 'Finished', status_id: '31', status_category: 'done' } })
    })
    await gotoApp(page)
    await page.goto('/#/?ks=NMB-110%2CNMB-38')
    for (const key of ['NMB-110', 'NMB-38']) {
      const row = page.locator(`[data-testid="issue-list-scroller"] [data-issue-key="${key}"]`)
      await row.locator('button[aria-pressed]').click()
    }

    const open = page.getByRole('button', { name: en['bulk.changeStatus'], exact: true })
    const menu = page.getByTestId('bulk-status-menu')
    const finished = menu.locator('[data-status-id="31"]')
    await open.click()
    // One of the two is unread: what is known is offered, and the gap is said.
    await expect(finished).toBeEnabled()
    await expect(menu.getByTestId('menu-load-error')).toHaveText('Could not check 1 of the selected issues.')
    await finished.click()
    await expect(page.getByTestId('toast').filter({ hasText: '1 succeeded · 1 failed' })).toBeVisible()
    expect(sent).toEqual({ 'NMB-110': { transition_id: '3' } })

    // A failure keeps the selection, for the second try.
    await open.click()
    await expect(menu.getByTestId('menu-load-error')).toBeVisible()
    broken = ''
    await menu.getByTestId('menu-load-retry').click()
    await expect(menu.getByTestId('menu-load-error')).toBeHidden()
    await expect(finished).toContainText('1 already there')
    await expect(menu.locator('[data-status-id="32"]')).toContainText('1 cannot go there')
    await finished.click()
    await expect(page.getByTestId('toast').filter({ hasText: '1 succeeded · 0 failed · 1 skipped' })).toBeVisible()
    expect(sent['NMB-38']).toEqual({ transition_id: '31' })
  })

  // GDK-2228: Enter used to add the first suggestion, so "doc" became "docs".
  test('labels menu: Enter adds what was typed, and nothing when nothing was', async ({ page }) => {
    const added: unknown[] = []
    await page.route(`**/api/v1/issues/${KEY}/labels/`, async (route) => {
      added.push(route.request().postDataJSON())
      await fulfillJSON(route, { error: 'recorded' }, 500)
    })
    await gotoApp(page)
    await selectListRow(page, KEY)
    const input = page.getByTestId('bulk-labels-menu').locator('input')

    await page.getByRole('button', { name: en['bulk.changeLabels'], exact: true }).click()
    await input.press('Enter')
    await expect(input).toBeVisible()
    await input.fill('doc')
    await input.press('Enter')
    await expect.poll(() => added.length).toBe(1)
    expect(JSON.stringify(added[0])).toContain('"doc"')
  })
})

test.describe('keyboard bulk selection (GDK-2005)', () => {
  // The row is role=button tabindex=0 (GDK-829), but its keydown used to
  // carry its own decision — always open the detail — so in select mode the
  // keyboard toggled nothing and Shift+Enter could not grab a range. The
  // fix is one decision owner: keydown runs the exact branches the click
  // runs — shift = range (which is also how a keyboard user STARTS a
  // selection: selectRange with no anchor adds the row), selection mode
  // ≥1 = toggle, else open the detail. Bare Enter/Space with nothing
  // selected opening the detail is parity, not the bug.
  test('Shift+Space on a focused row starts bulk selection — the keyboard shift-click', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    await captureIssue(page)

    const input = searchInput(page)
    await input.fill(KEY)
    const row = page.locator(`[data-testid="issue-list-scroller"] [data-issue-key="${KEY}"]`)
    await expect(row).toBeVisible()

    await row.focus()
    await page.keyboard.press('Shift+Space')

    await expect(page.getByTestId('bulk-bar')).toBeVisible()
    await expect(row.locator('button[aria-pressed]')).toHaveAttribute('aria-pressed', 'true')
    await expect(page.getByTestId('issue-layout')).toHaveAttribute('data-detail-open', 'false')

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('Enter toggles a row while a selection is active, and Shift+Enter grabs the range', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    await captureIssue(page)

    const input = searchInput(page)
    await input.fill('NMB-11')
    const first = page.locator('[data-testid="issue-list-scroller"] [data-issue-key="NMB-110"]')
    const second = page.locator('[data-testid="issue-list-scroller"] [data-issue-key="NMB-111"]')
    await expect(first).toBeVisible()
    await expect(second).toBeVisible()

    await first.focus()
    await page.keyboard.press('Shift+Enter')
    await expect(page.getByTestId('bulk-bar')).toBeVisible()
    await expect(page.getByTestId('issue-layout')).toHaveAttribute('data-detail-open', 'false')

    // Shift+Enter from the second row is the range grab shift-click is.
    await second.focus()
    await page.keyboard.press('Shift+Enter')
    await expect(first.locator('button[aria-pressed]')).toHaveAttribute('aria-pressed', 'true')
    await expect(second.locator('button[aria-pressed]')).toHaveAttribute('aria-pressed', 'true')

    // Bare Enter now belongs to select mode — it toggles the row out
    // instead of opening the detail, which is the parity this bug is on.
    await page.keyboard.press('Enter')
    await expect(second.locator('button[aria-pressed]')).toHaveAttribute('aria-pressed', 'false')
    await expect(page.getByTestId('issue-layout')).toHaveAttribute('data-detail-open', 'false')
    // The bar stays: the first row is still selected.
    await expect(page.getByTestId('bulk-bar')).toBeVisible()

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('Enter with nothing selected still opens the detail — the third branch survives the merge', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    await captureIssue(page)

    const input = searchInput(page)
    await input.fill(KEY)
    const row = page.locator(`[data-testid="issue-list-scroller"] [data-issue-key="${KEY}"]`)
    await expect(row).toBeVisible()

    await row.focus()
    await page.keyboard.press('Enter')
    await expect(page.getByTestId('issue-layout')).toHaveAttribute('data-detail-open', 'true')

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })
})

// GDK-2226: the bar ran out of the column at 700 px and its menus out of the
// window; focus going into the hidden part scrolled the whole column sideways.
test.describe('bulk bar and filter menu in a narrow window', () => {
  for (const width of [620, 760, 900]) {
    test(`stay inside a ${width}px window`, async ({ page }) => {
      await page.setViewportSize({ width, height: 800 })
      await page.route('**/api/v1/issues/*/transitions/', (route) => fulfillJSON(route, { transitions: [] }))
      await gotoApp(page)

      const inside = async (what: Locator) => {
        await expect(what).toBeVisible()
        const box = (await what.boundingBox())!
        expect(box.x).toBeGreaterThanOrEqual(0)
        expect(box.x + box.width).toBeLessThanOrEqual(width)
      }
      const scrolled = () =>
        page.locator('.issue-main-column').evaluateAll((els) => els.map((el) => el.scrollLeft).filter(Boolean))

      await page.getByTestId('filter-add').click()
      await inside(page.getByTestId('filter-menu'))
      await page.keyboard.press('Escape')

      // By keyboard: the narrowest row has folded its checkbox away.
      await page.keyboard.press('j')
      await expect(page.locator('[data-cursor="true"]')).toHaveCount(1)
      await page.keyboard.press('x')
      const bar = page.getByTestId('bulk-bar')
      for (const name of ['changeStatus', 'changePriority', 'changeAssignee', 'changeLabels'] as const) {
        const button = bar.getByRole('button', { name: en[`bulk.${name}`], exact: true })
        await inside(button)
        await button.click()
        await inside(bar.getByRole('listbox'))
        await page.keyboard.press('Escape')
      }
      await inside(bar.getByRole('button', { name: en['common.deselect'], exact: true }))
      expect(await scrolled()).toEqual([])
    })
  }
})
