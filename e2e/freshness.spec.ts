import { type Page } from '@playwright/test'
import { test, expect } from './helpers'
import { attachConsoleErrors, forceLocale, gotoApp } from './helpers'
import { en } from '../web/src/lib/i18n/en'

/*
 * Freshness chip: the mirror↔Jira leg made visible in the list header.
 * The tone cases stub sync_health so the state under test is the one asserted
 * — the committed fixture only ever ages into "stale".
 */

const API = '**/api/v1/issues/'

type Source = {
  key: string
  label: string
  status: string
  synced_at: string | null
  message: string
}

function isoAgo(ms: number): string {
  return new Date(Date.now() - ms).toISOString()
}

/** Sidebar's Sync log row → the history popover (moved with the GDK-486
 *  tests from ux-f13.spec.ts). */
async function openSyncHistory(page: Page) {
  const row = page.getByTestId('sidebar-sync-now')
  await expect(row).toBeVisible()
  await row.click()
  const popover = page.getByTestId('sync-history-popover')
  await expect(popover).toBeVisible()
  return popover
}

function bootstrapWith(sources: Source[]) {
  const overall =
    sources.some((s) => s.status === 'failed')
      ? 'failed'
      : sources.some((s) => s.status === 'stale' || s.status === 'missing')
        ? 'warning'
        : 'healthy'
  return {
    server_time: new Date().toISOString(),
    sync_version: 0,
    members: [],
    members_version: '',
    issues: [],
    sync_health: { overall, checked_at: new Date().toISOString(), sources },
  }
}

/** Identified session over an empty mirror whose sync_health we control. */
async function mockMirror(page: Page, sources: Source[]): Promise<void> {
  await page.route('**/config.json', (route) =>
    route.fulfill({
      json: {
        apiBase: '/api/v1/issues/',
        authBase: '/api/v1/auth/',
        jiraBaseUrl: 'https://example.atlassian.net',
        projects: ['NMB'],
        features: {},
      },
    }),
  )
  await page.route('**/api/v1/auth/me/', (route) =>
    route.fulfill({ json: { email: 'dana@example.com', name: 'Dana Scully', group: null } }),
  )
  await page.route(`${API}bootstrap/**`, (route) =>
    route.fulfill({ json: bootstrapWith(sources) }),
  )
  await page.route(`${API}delta/**`, (route) =>
    route.fulfill({ json: { ...bootstrapWith(sources), upserted: [], deleted_keys: [] } }),
  )
  await page.route(`${API}credential/`, (route) =>
    route.fulfill({
      json: {
        configured: true,
        jira_email: 'dana@example.com',
        display_name: 'Dana Scully',
        verified_at: '2026-08-04T00:00:00.000Z',
        token_hint: '…9876',
      },
    }),
  )
  await page.route(`${API}meta/write/`, (route) =>
    route.fulfill({ json: { transitions: {}, projects: [], updated_at: null } }),
  )
  await forceLocale(page, 'en')
  await page.goto('/')
}

test.describe('freshness chip', () => {
  test('renders the mirror age as relative time', async ({ page }) => {
    const errors = attachConsoleErrors(page)
    await mockMirror(page, [
      { key: 'jira', label: 'Jira', status: 'healthy', synced_at: isoAgo(30_000), message: 'ok' },
    ])

    const chip = page.getByTestId('freshness-chip')
    await expect(chip).toBeVisible({ timeout: 30_000 })
    await expect(chip).toHaveAttribute('data-state', 'fresh')
    // relativeTime is minute-granular below the hour: 30s reads as "just now".
    // fixture-age: stubbed — mockMirror serves synced_at = isoAgo(30s), so
    // this reads the mock's clock, not the committed fixture's (GDK-1670).
    await expect(chip).toHaveText(/^\s*Synced (just now|\d+m ago)\s*$/)
    await expect(chip).toHaveAttribute('title', /Mirror pulled from Jira/)

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('a behind mirror gets the stale tone, a failed one the error tone', async ({ page }) => {
    const errors = attachConsoleErrors(page)
    await mockMirror(page, [
      {
        key: 'jira',
        label: 'Jira',
        status: 'stale',
        synced_at: isoAgo(4 * 60 * 60_000),
        message: 'last sync is behind',
      },
    ])

    const chip = page.getByTestId('freshness-chip')
    await expect(chip).toBeVisible({ timeout: 30_000 })
    await expect(chip).toHaveAttribute('data-state', 'stale')
    // The verdict now travels with the age. "Synced 4h ago" was true and
    // useless on its own: it never said that four hours behind is a problem
    // here, which is the whole reason this chip has a stale tone at all.
    // fixture-age: stubbed — synced_at is isoAgo(4h) from mockMirror.
    await expect(chip).toHaveText('Sync delayed · 4h ago')
    await expect(chip).toHaveClass(/text-status-stale/)
    await expect(chip).toHaveAttribute('title', /Mirror is behind/)

    // Same page, failed source: the error tone and the server's message in the tooltip.
    await page.unrouteAll({ behavior: 'ignoreErrors' })
    await mockMirror(page, [
      {
        key: 'jira',
        label: 'Jira',
        status: 'failed',
        synced_at: isoAgo(2 * 60 * 60_000),
        message: 'jira: 401 unauthorized',
      },
    ])
    const failed = page.getByTestId('freshness-chip')
    await expect(failed).toBeVisible({ timeout: 30_000 })
    await expect(failed).toHaveAttribute('data-state', 'failed')
    // Same rule as the stale case: the age rides along, so "failed" is anchored
    // to how old the last good mirror is rather than left as a bare alarm.
    // fixture-age: stubbed — synced_at is isoAgo(2h) from mockMirror.
    await expect(failed).toHaveText('Sync failed · 2h ago')
    await expect(failed).toHaveClass(/text-status-reopen/)
    await expect(failed).toHaveAttribute('title', /jira: 401 unauthorized/)

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('with two trackers, the chip speaks of the one that is worse off', async ({ page }) => {
    await mockMirror(page, [
      { key: 'jira', label: 'Jira', status: 'healthy', synced_at: isoAgo(30_000), message: 'ok' },
      { key: 'linear', label: 'Linear', status: 'failed', synced_at: isoAgo(2 * 60 * 60_000), message: 'linear: 401' },
    ])
    const chip = page.getByTestId('freshness-chip')
    await expect(chip).toHaveAttribute('data-state', 'failed', { timeout: 30_000 })
    // fixture-age: stubbed — synced_at is isoAgo(2h) from mockMirror.
    await expect(chip).toHaveText('Sync failed · 2h ago')
    await expect(chip).toHaveAttribute('title', /^Linear\n[^]*linear: 401/)
  })

  test('clicking the chip POSTs an incremental sync', async ({ page }) => {
    const errors = attachConsoleErrors(page)
    await gotoApp(page)

    let syncBody: unknown = null
    await page.route(`${API}sync/`, async (route) => {
      if (route.request().method() === 'POST') {
        try {
          syncBody = route.request().postDataJSON()
        } catch {
          syncBody = null
        }
        await route.fulfill({
          status: 202,
          json: {
            running: true,
            phase: 'syncing',
            fetched: 0,
            changed: 0,
            deleted: 0,
            done: false,
            error: '',
            started_at: 'now',
            finished_at: '',
          },
        })
        return
      }
      await route.continue()
    })
    let polls = 0
    await page.route(`${API}sync/progress/`, (route) => {
      polls += 1
      const running = polls < 2
      route.fulfill({
        json: {
          running,
          phase: running ? 'syncing' : 'done',
          fetched: running ? 10 : 20,
          changed: running ? 1 : 2,
          deleted: 0,
          done: !running,
          error: '',
          started_at: 'now',
          finished_at: running ? '' : 'now',
        },
      })
    })

    const chip = page.getByTestId('freshness-chip')
    await expect(chip).toBeVisible()
    await chip.click()

    await expect.poll(() => syncBody).toEqual({ mode: 'incremental' })
    await expect(
      page.getByTestId('toast').filter({ hasText: /Sync finished|Starting sync/i }).first(),
    ).toBeVisible({ timeout: 10_000 })

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  /*
   * GDK-68: a dead token must be recoverable from the read path. The job's
   * failure reaches the poller as a code (error_code), and the chip click —
   * the only affordance a user who never writes has — must open the same
   * replace-token dialog the write path opens (write.tokenRejected copy).
   */
  test('a rejected credential turns the chip click into the replace-token dialog', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    await gotoApp(page)

    await page.route(`${API}sync/`, (route) =>
      route.fulfill({
        status: 202,
        json: {
          running: true,
          phase: 'syncing',
          fetched: 0,
          changed: 0,
          deleted: 0,
          done: false,
          error: '',
          started_at: 'now',
          finished_at: '',
        },
      }),
    )
    // The started job fails on a dead credential: error phase plus the
    // machine-readable code. error stays prose — the app must key on the code.
    await page.route(`${API}sync/progress/`, (route) =>
      route.fulfill({
        json: {
          running: false,
          phase: 'error',
          fetched: 0,
          changed: 0,
          deleted: 0,
          done: false,
          error: 'GET /rest/api/3/status: jira: credential rejected (401 Unauthorized)',
          error_code: 'credential_rejected',
          started_at: 'now',
          finished_at: 'now',
        },
      }),
    )

    const chip = page.getByTestId('freshness-chip')
    await expect(chip).toBeVisible()
    await chip.click()

    await expect(
      page.getByTestId('toast').filter({ hasText: 'Your Jira API token was rejected' }),
    ).toBeVisible({ timeout: 10_000 })
    // The write path's replace-token dialog, opened without ever writing.
    await expect(page.getByRole('dialog', { name: 'Jira credentials' })).toBeVisible()

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  /*
   * Moved from ux-f7.spec.ts / ux-f13.spec.ts (v0.21 audit ladder round): the
   * chip-versus-sidebar copy split and the popover's Last checked line are the
   * same surface as the tone cases above. The /tmp/fNN-shots captures they
   * carried were deleted with the move.
   */
  test('GDK-460: freshness copy lives on the chip; the sidebar is Sync log', async ({
    page,
  }) => {
    const errors = attachConsoleErrors(page)
    await gotoApp(page)
    const chip = page.getByTestId('freshness-chip')
    const row = page.getByTestId('sidebar-sync-now')
    await expect(chip).not.toHaveAttribute('data-state', 'syncing', { timeout: 30_000 })

    await expect(row).toContainText(en['sync.history'])
    await expect(row).not.toContainText(/Sync delayed|Synced |ago/)
    const chipText = ((await chip.textContent()) ?? '').trim()
    expect(chipText.length, 'the chip still names the mirror age').toBeGreaterThan(0)
    expect(chipText).not.toBe(en['sync.history'])
    // Chip click is sync (now, or retry after a failed pass). Either sentence
    // is the chip's job; the sidebar's is the history popover.
    await expect(chip).toHaveAttribute('title', /Click to (sync now|retry)/)

    await row.click()
    const popover = page.getByTestId('sync-history-popover')
    await expect(popover).toBeVisible()
    await expect(popover).toContainText(en['sync.history'])

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('GDK-486: popover Last checked reads the same origin as the chip', async ({ page }) => {
    const errors = attachConsoleErrors(page)
    await page.setViewportSize({ width: 1280, height: 800 })
    await gotoApp(page)

    const chip = page.getByTestId('freshness-chip')
    const row = page.getByTestId('sidebar-sync-now')
    await expect(chip).not.toHaveAttribute('data-state', 'syncing', { timeout: 30_000 })
    // The row stays the history entry; Last checked lives in the popover.
    await expect(row).toContainText(en['sync.history'])
    await expect(row).not.toContainText(/Last checked/)

    const popover = await openSyncHistory(page)
    const line = popover.getByTestId('sync-history-last-checked')
    await expect(line).toBeVisible()
    const prefix = en['sync.lastChecked'].split('{when}')[0]
    await expect(line).toContainText(prefix)
    await expect(line).toHaveText(/Last checked .+/)

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('GDK-486: a server without last_checked_at hides the line', async ({ page }) => {
    const errors = attachConsoleErrors(page)
    await page.setViewportSize({ width: 1280, height: 800 })
    await gotoApp(page)

    await page.route('**/api/v1/issues/sync/runs/**', async (route) => {
      if (route.request().url().includes('source=confluence')) return route.continue()
      const res = await route.fetch()
      const doc = (await res.json()) as { last_checked_at?: unknown; runs?: unknown }
      delete doc.last_checked_at
      return route.fulfill({ json: doc })
    })

    const popover = await openSyncHistory(page)
    await expect(popover.getByTestId('sync-history-last-checked')).toHaveCount(0)
    await expect(popover).toContainText(en['sync.history'])

    expect(errors, `console errors:\n${errors.join('\n')}`).toEqual([])
  })
})
