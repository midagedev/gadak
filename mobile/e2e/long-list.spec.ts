/*
 * GDK-2263: a long list draws its first rows and adds more as its end comes
 * near. All rows at once is what the phone did: 18,000 pages in a real cache.
 */
import { expect, test } from './helpers'
import type { Page } from '@playwright/test'

const ROWS = '.pane:not(.off) button.row'

async function open(page: Page, scope: string): Promise<void> {
  await page.addInitScript((id) => {
    localStorage.setItem('gadak_locale', 'en')
    localStorage.setItem('gadak.issues.scope@local', JSON.stringify(id))
  }, scope)
  await page.goto('/', { waitUntil: 'domcontentloaded' })
  await page.locator(ROWS).first().waitFor()
}

async function toEnd(page: Page, rows: string): Promise<number> {
  await page.locator(rows).last().evaluate((el) => {
    const main = el.closest('main')!
    main.scrollTop = main.scrollHeight
  })
  return page.locator(rows).count()
}

test('the issue list draws its first rows, and all of them once scrolled to the end', async ({ page }) => {
  await open(page, 'builtin:all-open')
  const total = Number((await page.locator('.pane:not(.off) h1 .count').innerText()).replace(/\D/g, ''))
  expect(total).toBeGreaterThan(200)
  const first = await page.locator(ROWS).count()
  expect(first, 'more than one screen').toBeGreaterThan(20)
  expect(first, `not all ${total}`).toBeLessThan(total / 2)
  // The header counts the section, not what is drawn of it.
  const heads = await page.locator('.pane:not(.off) .section .n').allInnerTexts()
  expect(Number(heads[0])).toBeGreaterThan(first)

  await expect.poll(() => toEnd(page, ROWS)).toBe(total)
})

test('Cancel in the palette comes back to a place far down the list', async ({ page }) => {
  await open(page, 'builtin:all-open')
  await expect.poll(() => toEnd(page, ROWS)).toBeGreaterThan(200)
  const main = page.locator('.pane:not(.off) main')
  const at = await main.evaluate((el) => (el.scrollTop = el.scrollHeight - el.clientHeight - 700))
  await page.locator('button.search').click()
  await page.locator('.palette-field input').waitFor()
  await page.locator('button.palette-cancel').click()
  await expect.poll(() => main.evaluate((el) => el.scrollTop)).toBeGreaterThan(at - 50)
})

test('the lists are there after a relaunch without a serve (GDK-2264)', async ({ page }) => {
  await open(page, 'builtin:all-open')
  const total = await page.locator('.pane:not(.off) h1 .count').innerText()
  const kept = () =>
    page.evaluate(
      () =>
        new Promise<number>((resolve, reject) => {
          const req = indexedDB.open('gadak-phone')
          req.onerror = () => reject(req.error)
          req.onsuccess = () => {
            const all = req.result.transaction('lists').objectStore('lists').getAllKeys()
            all.onsuccess = () => {
              req.result.close()
              resolve(all.result.length)
            }
          }
        }),
    )
  await expect.poll(kept, 'issues and pages').toBe(2)
  await page.route('**/api/v1/issues/**', (route) => route.abort())
  await page.reload({ waitUntil: 'domcontentloaded' })
  await page.locator(ROWS).first().waitFor()
  await expect(page.locator('.pane:not(.off) h1 .count')).toHaveText(total)
})

test('search results grow the same way, and pages come after the last issue', async ({ page }) => {
  await open(page, 'builtin:all-open')
  await page.locator('button.search').click()
  await page.locator('.palette-field input').fill('er')
  const n = page.locator('.pane:not(.off) .section .n').first()
  await expect.poll(async () => Number(await n.innerText())).toBeGreaterThan(200)
  expect(await page.locator(ROWS).count()).toBeLessThan(150)
  await expect.poll(() => toEnd(page, ROWS)).toBeGreaterThan(200)
})
