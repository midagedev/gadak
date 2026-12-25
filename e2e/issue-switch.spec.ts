/**
 * What a person typed belongs to the issue or page it was typed for: moving
 * to another one neither carries it along nor drops it (GDK-2216, GDK-2217,
 * GDK-2218, GDK-2224, GDK-2228). Writes are answered here, so the fixture
 * serve is never changed.
 */
import { type APIRequestContext, type Page, type Route } from '@playwright/test'
import { expect, test } from './helpers'
import { apiURL, gotoApp } from './helpers'
import { en } from '../web/src/lib/i18n/en'

const A = 'NMB-110'
const B = 'NMB-112'

type Row = Record<string, unknown> & { issue_key: string; summary: string }

async function rowOf(request: APIRequestContext, key: string): Promise<Row> {
  const doc = (await (await request.get(apiURL('/api/v1/issues/bootstrap/'))).json()) as {
    issues: Row[]
  }
  return doc.issues.find((r) => r.issue_key === key)!
}

/** Move inside the app the way a link does: one history entry, no reload. */
async function open(page: Page, param: 'issue' | 'doc', key: string): Promise<void> {
  await page.evaluate(
    ([p, k]) => {
      const q = new URLSearchParams(location.hash.replace(/^#\/\??/, ''))
      q.delete('issue')
      q.delete('doc')
      q.set(p, k)
      location.hash = `#/?${q}`
    },
    [param, key],
  )
  const panel = page.getByTestId(param === 'issue' ? 'comment-composer' : 'doc-comment-composer')
  await expect(panel).toBeVisible()
}

/** A gate a mocked answer waits on, so the test decides when it lands. */
function gate(): { wait: Promise<void>; open: () => void } {
  let release = () => {}
  const wait = new Promise<void>((r) => (release = r))
  return { wait, open: release }
}

const keyIn = (route: Route) => /issues\/([A-Z]+-\d+)\//.exec(route.request().url())![1]

test.describe('title edit across an issue switch', () => {
  test('Back while editing saves the title to the issue it was typed for', async ({
    page,
    request,
  }) => {
    const rows = { [A]: await rowOf(request, A), [B]: await rowOf(request, B) }
    const saved: string[] = []
    await page.route('**/summary/', async (route) => {
      const key = keyIn(route)
      const { summary } = route.request().postDataJSON() as { summary: string }
      saved.push(`${key}: ${summary}`)
      await route.fulfill({ json: { issue: { ...rows[key], summary } } })
    })
    await gotoApp(page)
    await open(page, 'issue', A)
    await open(page, 'issue', B)

    await page.getByTestId('title-editor').click()
    await page.getByTestId('title-editor-input').fill('typed on the second')
    await page.goBack()

    // The first issue shows its own title, not the edit that was open.
    await expect(page.getByTestId('title-editor')).toHaveText(rows[A].summary)
    await page.getByTestId('comment-composer').click()
    await expect.poll(() => saved).toEqual([`${B}: typed on the second`])
  })

  test('a title that could not be saved is waiting on its own issue', async ({ page }) => {
    const answer = gate()
    const asked: string[] = []
    await page.route('**/summary/', async (route) => {
      asked.push(keyIn(route))
      await answer.wait
      await route.fulfill({ status: 502, json: { error: 'jira_unreachable' } })
    })
    await gotoApp(page)
    await open(page, 'issue', A)
    await page.getByTestId('title-editor').click()
    await page.getByTestId('title-editor-input').fill('a better title')
    await page.getByTestId('title-editor-input').press('Enter')
    await expect.poll(() => asked).toEqual([A])

    await open(page, 'issue', B)
    await expect(page.getByTestId('title-editor-input')).toHaveCount(0)
    answer.open()
    await expect(page.getByTestId('toast')).toContainText(en['write.summaryFailed'])

    await open(page, 'issue', A)
    await expect(page.getByTestId('title-editor-input')).toHaveValue('a better title')
    expect(asked).toEqual([A])
  })
})

test.describe('comment drafts across an issue switch', () => {
  /** Answer every comment POST through `answer`, recording the bodies. */
  async function onComment(
    page: Page,
    answer: (route: Route, body: { text: string; mentions: unknown[] }) => Promise<void>,
  ): Promise<void> {
    await page.route('**/issues/*/comment/', async (route) => {
      if (route.request().method() !== 'POST') return route.continue()
      await answer(route, route.request().postDataJSON() as { text: string; mentions: unknown[] })
    })
  }
  const posted = (text: string) => ({
    comment: { comment_id: `c-${text}`, author: 'Dana', body: text, created_at: '2026-08-15T12:00:00.000Z' },
  })

  test('a failed comment is back on its issue, and nowhere else', async ({ page }) => {
    const answer = gate()
    await onComment(page, async (route) => {
      await answer.wait
      await route.fulfill({ status: 502, json: { error: 'jira_unreachable' } })
    })
    await gotoApp(page)
    await open(page, 'issue', A)
    const box = page.getByTestId('comment-composer')
    await box.fill('the root cause, at length')
    await box.press('ControlOrMeta+Enter')
    await expect(box).toHaveValue('')

    await open(page, 'issue', B)
    answer.open()
    await expect(page.getByTestId('toast')).toContainText(en['write.commentFailed'])
    await expect(box).toHaveValue('')

    await open(page, 'issue', A)
    await expect(box).toHaveValue('the root cause, at length')
    // And it is stored: a reload has it too.
    await page.reload()
    await expect(box).toHaveValue('the root cause, at length')
  })

  test('a comment that lands does not take the next one with it', async ({ page, request }) => {
    const answer = gate()
    const issue = await rowOf(request, A)
    await onComment(page, async (route, body) => {
      await answer.wait
      await route.fulfill({ json: { ...posted(body.text), issue } })
    })
    await gotoApp(page)
    await open(page, 'issue', A)
    const box = page.getByTestId('comment-composer')
    await box.fill('first')
    await box.press('ControlOrMeta+Enter')
    await box.fill('second, typed while the first was sending')
    await open(page, 'issue', B)
    await box.fill('unsent on the other issue')
    answer.open()
    await expect(page.getByTestId('toast')).toContainText(A)

    await open(page, 'issue', A)
    await expect(box).toHaveValue('second, typed while the first was sending')
    await open(page, 'issue', B)
    await expect(box).toHaveValue('unsent on the other issue')
  })

  test('a mention survives leaving the issue', async ({ page, request }) => {
    const issue = await rowOf(request, A)
    let mentions: unknown[] | null = null
    await page.route('**/issues/users/**', (route) =>
      route.fulfill({
        json: { users: [{ account_id: 'acc-1', display_name: 'Robin Vale', email: '', active: true }] },
      }),
    )
    await onComment(page, async (route, body) => {
      mentions = body.mentions
      await route.fulfill({ json: { ...posted(body.text), issue } })
    })
    await gotoApp(page)
    await open(page, 'issue', A)
    const box = page.getByTestId('comment-composer')
    await box.pressSequentially('@Rob')
    await page.getByRole('button', { name: 'Robin Vale' }).click()
    await expect(box).toHaveValue('@Robin Vale ')
    await box.pressSequentially('please look')

    await open(page, 'issue', B)
    await open(page, 'issue', A)
    await expect(box).toHaveValue('@Robin Vale please look')
    await box.press('ControlOrMeta+Enter')
    await expect.poll(() => mentions).toEqual([{ account_id: 'acc-1', display_name: 'Robin Vale' }])
  })
})

test('a page comment stays on the page it was typed for', async ({ page, request }) => {
  const index = (await (await request.get(apiURL('/api/v1/issues/pages/'))).json()) as {
    pages: { key: string }[]
  }
  const [first, second] = index.pages.map((p) => p.key)
  const posts: string[] = []
  await page.route('**/issues/pages/*/comment/', async (route) => {
    posts.push(route.request().url())
    await route.fulfill({ status: 502, json: { error: 'jira_unreachable' } })
  })
  await gotoApp(page)
  await open(page, 'doc', first)
  const box = page.getByTestId('doc-comment-composer')
  await box.fill('about the first page only')
  await open(page, 'doc', second)
  await expect(box).toHaveValue('')
  await expect(page.getByTestId('doc-comment-submit')).toBeDisabled()
  await box.press('ControlOrMeta+Enter')
  await open(page, 'doc', first)
  await expect(box).toHaveValue('about the first page only')
  expect(posts).toEqual([])
})

test('a slow status menu does not offer the previous issue its statuses', async ({ page }) => {
  const answer = gate()
  let answered = false
  await page.route('**/transitions/', async (route) => {
    if (route.request().method() !== 'GET') return route.continue()
    const key = keyIn(route)
    if (key === A) await answer.wait
    await route.fulfill({
      json: { transitions: [{ id: '9', name: `Only ${key}`, to_status: `Only ${key}`, to_category: 'done' }] },
    })
    if (key === A) answered = true
  })
  await gotoApp(page)
  await open(page, 'issue', A)
  await page.getByTestId('status-transition').click()
  await open(page, 'issue', B)
  await page.getByTestId('status-transition').click()
  await expect(page.getByRole('option', { name: `Only ${B}` })).toBeVisible()
  answer.open()
  await expect.poll(() => answered).toBe(true)
  await expect(page.getByRole('option', { name: `Only ${A}` })).toHaveCount(0)
  await expect(page.getByRole('option', { name: `Only ${B}` })).toBeVisible()
})

test('a person looked up for one issue is not assigned to the next', async ({ page, request }) => {
  // A member with no account id is looked up on the pick, before the assign.
  const doc = await (await request.get(apiURL('/api/v1/issues/bootstrap/'))).json()
  doc.members = [{ email: 'robin@example.net', name: 'Robin Vale', display_name: 'Robin Vale' }]
  await page.route('**/issues/bootstrap/**', (route) => route.fulfill({ json: doc }))
  await page.route('**/issues/*/users/**', (route) => route.fulfill({ json: { users: [] } }))
  const answer = gate()
  let asked = false
  await page.route('**/issues/users/**', async (route) => {
    asked = true
    await answer.wait
    await route.fulfill({
      json: { users: [{ account_id: 'acc-1', display_name: 'Robin Vale', email: '', active: true }] },
    })
  })
  const assigned: string[] = []
  await page.route('**/assignee/', async (route) => {
    assigned.push(keyIn(route))
    await route.fulfill({ status: 502, json: { error: 'jira_unreachable' } })
  })
  await gotoApp(page)
  await open(page, 'issue', A)
  const row = page.getByTestId('field-row-assignee')
  await row.getByTestId('assignee-picker').click()
  await row.getByRole('textbox').fill('Robin')
  await row.getByRole('button', { name: 'Robin Vale' }).click()
  await expect.poll(() => asked).toBe(true)
  await open(page, 'issue', B)
  answer.open()
  await expect.poll(() => assigned).toEqual([A])
})
