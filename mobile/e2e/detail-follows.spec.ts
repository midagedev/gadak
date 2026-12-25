/*
 * An open issue is as current as the list behind it (GDK-2201). The chip
 * already followed the row; the description and the comments under it were
 * those of the moment the screen opened, and a description edited from them
 * replaced what somebody had written since. The save now says which text it
 * was written over (CONTRACT: 409 description_changed), and this pins what
 * the person sees of that.
 */
import { type Page, type Route } from '@playwright/test'
import { expect, test } from './helpers'
import { waitPaired } from './nav'

const ISSUE = 'NMB-105'

const json = (route: Route, body: unknown, status = 200) =>
  route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })

/** What the desk does while the phone looks: the row moves, the text changes. */
interface Desk {
  text: string
  /** Moves the row in the list, so the phone's next sync sees it. */
  bump(): void
}

async function openIssue(page: Page): Promise<Desk> {
  let minute = 0
  const desk: Desk = { text: 'As it was.', bump: () => void minute++ }
  await page.route('**/api/v1/credential/', (r) => json(r, { configured: true }))
  let row: Record<string, unknown>
  await page.route('**/issues/bootstrap/', async (r) => {
    const doc = await (await r.fetch()).json()
    row = doc.issues.find((i: { issue_key: string }) => i.issue_key === ISSUE)
    await json(r, doc)
  })
  await page.route('**/issues/delta/**', async (r) => {
    if (minute === 0) return r.fallback()
    const doc = await (await r.fetch()).json()
    const updated_at = new Date(Date.UTC(2027, 0, 1, 0, minute)).toISOString()
    await json(r, { ...doc, upserted: [{ ...row, updated_at }] })
  })
  await page.route(`**/issues/${ISSUE}/detail/`, async (r) => {
    const doc = await (await r.fetch()).json()
    await json(r, { ...doc, description_md: desk.text, description_text: desk.text, description_adf: null })
  })
  await page.goto('/', { waitUntil: 'domcontentloaded' })
  await waitPaired(page)
  await page.locator('button.search').click()
  await page.locator('.palette-field input').fill(ISSUE)
  await page.locator('.pane:not(.off) button.row', { hasText: ISSUE }).first().click()
  await expect(page.locator('section.body')).toContainText(desk.text)
  return desk
}

const wake = (page: Page) => page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))

test('a sync that moves the row brings the open text along, and leaves a half-typed comment', async ({
  page,
}) => {
  const desk = await openIssue(page)
  await page.locator('.composer input').fill('half a thought')
  desk.text = 'Written at the desk.'
  desk.bump()
  await wake(page)
  await expect(page.locator('section.body')).toContainText('Written at the desk.')
  await expect(page.locator('.composer input')).toHaveValue('half a thought')
})

test('a text changed under the editor is said, shown and never replaced unasked', async ({ page }) => {
  const desk = await openIssue(page)
  const bodies: Record<string, unknown>[] = []
  await page.route(`**/issues/${ISSUE}/description/`, (r) => {
    const body = r.request().postDataJSON()
    bodies.push(body)
    if (body.base !== desk.text) {
      return json(r, { error: 'description_changed', message: 'changed', current: desk.text }, 409)
    }
    desk.text = body.description
    return json(r, { origin: 'built-in', issue: null, description_md: desk.text })
  })
  await page.locator('.h-row button.edit').click()
  const box = page.locator('.desc-edit textarea')
  await expect(box).toHaveValue('As it was.')
  await box.fill('As it was. And mine.')
  // Nobody told the phone: the save is the first to hear of it.
  desk.text = 'Written at the desk.'
  await page.locator('.desc-actions .save').click()

  await expect(page.locator('.desc-edit [role="alert"]')).toHaveText(
    'Somebody changed this description in the meantime. Nothing was saved; your text is still here.',
  )
  await expect(box).toHaveValue('As it was. And mine.')
  await page.locator('.desc-actions button', { hasText: 'Show the current text' }).click()
  await expect(page.locator('[data-testid="description-current"]')).toHaveText('Written at the desk.')
  await expect(box).toHaveValue('As it was. And mine.')

  // Seen now, so the merged text goes over exactly that one.
  await box.fill('Written at the desk. And mine.')
  await page.locator('.desc-actions .save').click()
  await expect(page.locator('.desc-edit')).toHaveCount(0)
  await expect(page.locator('section.body')).toContainText('Written at the desk. And mine.')
  expect(bodies.map((b) => b.base)).toEqual(['As it was.', 'Written at the desk.'])
  expect(bodies.some((b) => b.force === true)).toBe(false)
})

test('a sync while the editor is open says it before the save', async ({ page }) => {
  const desk = await openIssue(page)
  await page.locator('.h-row button.edit').click()
  const box = page.locator('.desc-edit textarea')
  await box.fill('As it was. And mine.')
  desk.text = 'Written at the desk.'
  desk.bump()
  await wake(page)
  await expect(page.locator('.desc-edit [role="alert"]')).toBeVisible()
  await expect(box).toHaveValue('As it was. And mine.')
  // Taking the other text does not lose one's own.
  await page.locator('.desc-actions button', { hasText: 'Use the current text' }).click()
  await expect(box).toHaveValue('Written at the desk.')
  await page.locator('.desc-edit button', { hasText: 'Back to my text' }).click()
  await expect(box).toHaveValue('As it was. And mine.')
})
