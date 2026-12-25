/*
 * One host refusing its token does not take the others along (GDK-2210): the
 * gate offers the hosts this phone is still paired with, beside the form for
 * a new offer.
 */
import { type Route } from '@playwright/test'
import { expect, test } from './helpers'
import { waitPaired } from './nav'
import { SERVE_ORIGIN } from './serve'

/** The first request of a sync: everything, or what changed. */
const ISSUES = /\/issues\/(bootstrap|delta)\//

test('the gate offers the other paired hosts, and one tap opens one', async ({ page }) => {
  await page.goto('/', { waitUntil: 'domcontentloaded' })
  await waitPaired(page)
  await expect(page.locator('[data-testid="gate-hosts"]')).toHaveCount(0)
  await page.evaluate((endpoint) => {
    const now = new Date().toISOString()
    const id = 'paired:00000001'
    const doc = JSON.parse(localStorage.getItem('gadak.hosts.v1')!)
    doc.hosts.push({
      id,
      label: 'studio',
      endpoint,
      createdAt: now,
      lastUsedAt: now,
      pairingRevision: 1,
    })
    localStorage.setItem('gadak.hosts.v1', JSON.stringify(doc))
    localStorage.setItem(`gadak.dev.token@${id}`, 'tok')
    localStorage.setItem(
      `gadak.pairing.meta@${id}`,
      JSON.stringify({ endpoint, label: 'studio', expires_at: '' }),
    )
  }, SERVE_ORIGIN)
  const refuse = (r: Route) =>
    r.fulfill({
      status: 401,
      contentType: 'application/json',
      body: '{"error":"pairing_rejected"}',
    })
  await page.route(ISSUES, refuse)
  await page.reload()
  await expect(page.locator('#offer')).toBeVisible()

  const other = page.locator('[data-testid="gate-hosts"] button')
  await expect(other).toHaveCount(1)
  await expect(other).toContainText('studio')
  expect((await other.boundingBox())!.height).toBeGreaterThanOrEqual(44)

  await page.unroute(ISSUES, refuse)
  await other.click()
  await waitPaired(page)
  await expect(page.locator('#offer')).toHaveCount(0)
})
