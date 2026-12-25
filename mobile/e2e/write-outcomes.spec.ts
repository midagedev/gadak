/*
 * What the phone says and keeps after a write that did not end cleanly
 * (GDK-2202, GDK-2203, GDK-2208, GDK-2209's sheet half, GDK-2212).
 *
 * lib/api.test.ts and lib/writes.test.ts pin the codes; these pin what a
 * person sees: the typed text is gone exactly when the write is done, the
 * sentence never says "try again" about something that may be saved, and the
 * program sends each write once. The endpoints are routed, as in
 * write-toast.spec.ts and for its reason.
 */
import { type Page, type Route } from '@playwright/test'
import { expect, test } from './helpers'
import { waitPaired } from './nav'

const ISSUE = 'NMB-105'
const STALE = { error: 'write_applied_mirror_stale' }

const json = (route: Route, body: unknown, status = 200) =>
  route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })

const toast = (page: Page, kind: string) => page.locator(`[data-testid="toast"][data-kind="${kind}"]`)

async function openIssue(page: Page): Promise<void> {
  await page.route('**/api/v1/credential/', (r) => json(r, { configured: true }))
  await page.goto('/', { waitUntil: 'domcontentloaded' })
  await waitPaired(page)
  await page.locator('button.search').click()
  await page.locator('.palette-field input').fill(ISSUE)
  await page.locator('.pane:not(.off) button.row', { hasText: ISSUE }).first().click()
  await page.locator('.body h3').first().waitFor()
}

test('a posted comment stays posted when only the re-read fails', async ({ page }) => {
  await openIssue(page)
  let posts = 0
  await page.route('**/issues/*/comment/', (r) => {
    posts++
    return json(r, { origin: 'built-in', issue: null })
  })
  await page.route('**/issues/*/detail/', (r) => (posts > 0 ? r.abort() : r.fallback()))
  await page.locator('.composer input').fill('done on my side')
  await page.locator('.composer .send').click()

  await expect(toast(page, 'success')).toHaveText(`Posted comment on ${ISSUE}`)
  await expect(page.locator('.composer input')).toHaveValue('')
  await expect(page.locator('.send-error')).toHaveCount(0)
  await expect(page.locator('section.body')).toContainText('done on my side')
  expect(posts).toBe(1)
})

test('a comment nobody answered keeps its text and says it may be saved', async ({ page }) => {
  await openIssue(page)
  let posts = 0
  await page.route('**/issues/*/comment/', (r) => {
    posts++
    return r.abort('connectionreset')
  })
  await page.locator('.composer input').fill('done on my side')
  await page.locator('.composer .send').click()

  await expect(page.locator('.send-error')).toHaveText(
    'No answer came back, so this may already be saved. Check before you repeat it.',
  )
  await expect(page.locator('.composer input')).toHaveValue('done on my side')
  expect(posts).toBe(1)
})

test('an issue that was filed closes its sheet although the copy is stale', async ({ page }) => {
  await page.route('**/issues/create-meta/', (r) =>
    json(r, {
      projects: [
        { key: 'NMB', name: 'Nimbus', issue_types: [{ id: '10029', name: 'Bug', subtask: false }] },
      ],
      default_project: 'NMB',
      priorities: [],
    }),
  )
  let posts = 0
  await page.route('**/issues/create/', (r) => {
    posts++
    return json(r, STALE, 502)
  })
  await page.goto('/', { waitUntil: 'domcontentloaded' })
  await waitPaired(page)
  await page.locator('button.new').click()
  await page.locator('#create-summary').fill('Legend is cut off')
  await expect(page.locator('button.go')).toBeEnabled()
  await page.locator('button.go').click()

  await expect(page.locator('#create-summary')).toHaveCount(0)
  await expect(toast(page, 'info')).toContainText('Do not retry')
  // Nothing typed waits in the sheet to be filed a second time.
  await page.locator('button.new').click()
  await expect(page.locator('#create-summary')).toHaveValue('')
  expect(posts).toBe(1)
})

test('create opens again once the credential is back', async ({ page }) => {
  let off = true
  await page.route('**/api/v1/credential/', (r) => json(r, { configured: !off }))
  await page.route('**/issues/create-meta/', (r) =>
    off
      ? json(r, { error: 'credential_required' }, 409)
      : json(r, { projects: [{ key: 'NMB', name: 'Nimbus', issue_types: [] }], priorities: [] }),
  )
  await page.goto('/', { waitUntil: 'domcontentloaded' })
  await waitPaired(page)
  await page.locator('button.new').click()
  await expect(page.locator('.off-note')).toBeVisible()
  await page.locator('.sheet button', { hasText: 'Cancel' }).first().click()

  off = false
  const probed = page.waitForResponse('**/api/v1/credential/')
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
  await probed
  await page.locator('button.new').click()
  await expect(page.locator('#create-summary')).toBeEnabled()
  await expect(page.locator('.off-note')).toHaveCount(0)
})

test('the status sheet opens on the tap, not on the answer, and asks once', async ({ page }) => {
  await openIssue(page)
  let asked = 0
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  await page.route('**/issues/*/transitions/', async (r) => {
    asked++
    await held
    await json(r, {
      transitions: [{ id: '21', name: 'Done', to_status: 'Done', to_id: '5', to_category: 'done' }],
    })
  })
  const status = page.locator('.composer-slab button.status')
  await status.click()
  await expect(page.locator('.sheet .t-current')).toContainText('In Progress')
  await expect(page.locator('.sheet .none')).toBeVisible()
  // Closed and tapped again while the origin is still thinking: same question.
  await page.locator('.sheet button', { hasText: 'Cancel' }).first().click()
  await expect(page.locator('.sheet')).toHaveCount(0)
  await status.click()
  answer()
  await expect(page.locator('.sheet button.t-row', { hasText: 'Done' })).toBeVisible()
  expect(asked).toBe(1)
})

test('a status list that takes too long offers Retry and keeps the late answer', async ({ page }) => {
  await openIssue(page)
  let asked = 0
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  await page.route('**/issues/*/transitions/', async (r) => {
    asked++
    await held
    await json(r, {
      transitions: [{ id: '21', name: 'Done', to_status: 'Done', to_id: '5', to_category: 'done' }],
    })
  })
  await page.locator('.composer-slab button.status').click()
  const retry = page.locator('.sheet button.t-row', { hasText: 'Retry' })
  await expect(retry).toBeVisible()
  const answered = page.waitForResponse('**/transitions/')
  answer()
  await answered
  await retry.click()
  await expect(page.locator('.sheet button.t-row', { hasText: 'Done' })).toBeVisible()
  expect(asked).toBe(1)
})

test('labels are sent as what was tapped', async ({ page }) => {
  await openIssue(page)
  const bodies: unknown[] = []
  await page.route('**/issues/*/labels/', (r) => {
    bodies.push(r.request().postDataJSON())
    return json(r, STALE, 502)
  })
  await page.locator('[data-testid="field-labels"]').click()
  const on = page.locator('.sheet button.t-row[aria-pressed="true"]').first()
  const removed = (await on.innerText()).trim()
  await on.click()
  await page.locator('.sheet .label-add input').fill('from-the-phone')
  await page.locator('.sheet .label-add input').press('Enter')
  await page.locator('.sheet button.save').click()

  await expect(toast(page, 'info')).toContainText('Do not retry')
  await expect(page.locator('.sheet')).toHaveCount(0)
  expect(bodies).toEqual([{ add: ['from-the-phone'], remove: [removed] }])
})

test('a page comment that was posted leaves the box empty when the re-read fails', async ({ page }) => {
  await page.route('**/api/v1/credential/', (r) => json(r, { configured: true }))
  await page.goto('/', { waitUntil: 'domcontentloaded' })
  await waitPaired(page)
  await page.locator('button.search').click()
  await page.locator('button.palette-row', { hasText: 'Updated' }).click()
  await page.locator('[data-testid="doc-row"]').first().click()
  const box = page.locator('.page-detail .composer input')
  await box.waitFor()
  await page.locator('.page-detail .body, .page-detail article').first().waitFor()
  let posts = 0
  await page.route('**/issues/pages/**', (r) => {
    if (r.request().method() === 'POST') {
      posts++
      return json(r, {})
    }
    return posts > 0 ? r.abort() : r.fallback()
  })
  await box.fill('read and agreed')
  await page.locator('.page-detail .composer .send').click()
  await expect(page.locator('.page-detail')).toContainText('read and agreed')
  await expect(box).toHaveValue('')
  await expect(page.locator('.page-detail .send-error')).toHaveCount(0)
  expect(posts).toBe(1)
})
