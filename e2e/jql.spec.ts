import { spawnSync } from 'node:child_process'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { test, expect } from './helpers'
import { attachConsoleErrors, e2eHomeDir, gotoApp, DEMO_ISSUE_COUNT_RE } from './helpers'

const here = path.dirname(fileURLToPath(import.meta.url))
const gadakBin = path.join(here, '.tmp/gadak')
const gadakHome = e2eHomeDir()

test.describe('JQL paste', () => {
  test('Enter on navigator JQL applies chips and Copy link carries them back as a navigator URL', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    await page.context().grantPermissions(['clipboard-read', 'clipboard-write'])
    await gotoApp(page)

    const box = page.getByTestId('search-input')
    await box.click()
    await box.fill('project = NMA AND statusCategory = "In Progress"')
    await box.press('Enter')

    await expect(page.getByTestId('view-copy-link')).toBeVisible({ timeout: 10_000 })
    await expect(page).toHaveURL(/pj=NMA/)
    await expect(page).toHaveURL(/sc=inprogress/)

    const emit = page.waitForResponse(
      (r) => r.url().includes('/jql/emit/') && r.request().method() === 'POST',
    )
    await page.getByTestId('view-copy-link').click()
    const res = await emit
    expect(res.ok()).toBeTruthy()
    const body = (await res.json()) as { jql: string }
    expect(body.jql).toContain('project = NMA')
    expect(body.jql).toMatch(/statusCategory = "In Progress"/)

    // GDK-1343, GDK-1858: this view's clauses all became JQL, so the origin's
    // own address for it — the navigator with that JQL — is the whole
    // clipboard, the way an issue's page is. The app lines appear here only
    // when a clause could not travel, which is the `omitted` branch.
    const want = `https://nimbus.example.com/issues/?jql=${encodeURIComponent(body.jql)}`
    await expect.poll(async () => page.evaluate(() => navigator.clipboard.readText())).toBe(want)

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('JQL that cannot be applied leaves the list alone; text ~ finds body matches', async ({ page }) => {
    await gotoApp(page)
    const box = page.getByTestId('search-input')
    await box.click()
    await box.fill('assignee = "Zed Nobody"')
    await box.press('Enter')
    await expect(page.getByText(/No part of this JQL can be applied.*Zed Nobody/)).toBeVisible()
    await expect(page.getByTestId('filter-chip')).toHaveCount(0)

    // The word is in the description of NMA-148 and not in its title.
    await box.fill('text ~ "kickoff"')
    await box.press('Enter')
    await expect(page.locator('[data-issue-key="NMA-148"]').first()).toBeVisible()
  })

  test('a mirrored Jira filter applies from the sidebar', async ({ page }) => {
    const errors = attachConsoleErrors(page)
    await gotoApp(page)

    const section = page.getByTestId('sidebar-jira-filters')
    await expect(section).toBeVisible()
    await expect(section.getByTestId('sidebar-jira-filter')).toContainText('Open in NMA')
    await section.getByTestId('sidebar-jira-filter').click()
    await expect(page).toHaveURL(/pj=NMA/)
    await expect(page).toHaveURL(/sc=inprogress/)

    const open = section.getByTestId('sidebar-jira-filter-open')
    await expect(open).toHaveAttribute('href', /\/issues\/\?filter=e2e-open-nma/)
    await expect(open).toHaveAttribute('target', '_blank')

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('gadak views open focuses the running window', async ({ page }) => {
    const errors = attachConsoleErrors(page)
    await gotoApp(page)
    await expect(page).not.toHaveURL(/pj=NMA/)

    const ran = spawnSync(
      gadakBin,
      [
        'views',
        'open',
        '--jql',
        'project = NMA AND statusCategory = "In Progress"',
        '--no-open',
        '--json',
      ],
      { env: { ...process.env, GADAK_HOME: gadakHome }, encoding: 'utf8' },
    )
    expect(ran.status, ran.stderr || ran.stdout).toBe(0)
    expect(ran.stdout).toContain('pj=NMA')

    await expect(page).toHaveURL(/pj=NMA/, { timeout: 5_000 })
    await expect(page).toHaveURL(/sc=inprogress/)
    await expect(page.getByTestId('filter-chip').filter({ hasText: 'NMA' })).toBeVisible()
    await expect(page.getByTestId('filter-chip').filter({ hasText: 'In Progress' })).toBeVisible()
    await expect(page.getByTestId('list-count')).not.toHaveText(DEMO_ISSUE_COUNT_RE)

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })
})
