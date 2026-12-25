import { spawn, execFileSync, type ChildProcess } from 'node:child_process'
import { mkdirSync, rmSync } from 'node:fs'
import { join } from 'node:path'
import { type Locator, type Page } from '@playwright/test'
import { appConsoleErrors, attachConsoleErrors, builtinServePort, e2eDir, expect, repoRoot, test } from './helpers'

/**
 * Somebody else changed the issue after this cache read it (GDK-2158,
 * GDK-2159). Against a real built-in tracker, not route stubs: "elsewhere" is
 * a write straight to the origin, which leaves the serve's cache as it was,
 * and what is asserted is what the origin holds afterwards. Port: see
 * built-in-transition.spec.ts.
 */

const BIN = join(e2eDir(), '.tmp', 'gadak')
let BASE = ''
let HOME = ''
let serve: ChildProcess | undefined
let serveLog = ''

function cli(...args: string[]): string {
  return execFileSync(BIN, args, {
    env: { ...process.env, GADAK_HOME: HOME, GADAK_WORKSPACE: '' },
    encoding: 'utf8',
  })
}

async function origin(method: string, path: string, body?: unknown): Promise<Response> {
  const res = await fetch(`${BASE}/api/v1/origin/rest/api/3/${path}`, {
    method,
    headers: {
      Authorization: `Basic ${Buffer.from('built-in:built-in').toString('base64')}`,
      'Content-Type': 'application/json',
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  expect(res.ok, `${method} ${path} → ${res.status}`).toBe(true)
  return res
}

const adf = (text: string) => ({
  type: 'doc',
  version: 1,
  content: [{ type: 'paragraph', content: [{ type: 'text', text }] }],
})

async function atOrigin(key: string): Promise<{ labels: string[]; text: string }> {
  const doc = (await (await origin('GET', `issue/${key}?fields=labels,description`)).json()) as {
    fields: { labels: string[]; description: unknown }
  }
  const text = [...JSON.stringify(doc.fields.description).matchAll(/"text":"([^"]*)"/g)].map((m) => m[1]).join('|')
  return { labels: [...doc.fields.labels].sort(), text }
}

test.beforeAll(async () => {
  const port = await builtinServePort()
  BASE = `http://127.0.0.1:${port}`
  HOME = join(e2eDir(), '.tmp', `changed-elsewhere-${port}`)
  rmSync(HOME, { recursive: true, force: true })
  mkdirSync(HOME, { recursive: true })
  cli('init', '--local', '--json')
  serve = spawn(
    BIN,
    ['serve', '--addr', `127.0.0.1:${port}`, '--static', 'dist/app', '--no-open', '--no-sync'],
    { cwd: repoRoot(), env: { ...process.env, GADAK_HOME: HOME, GADAK_WORKSPACE: '' } },
  )
  for (const out of [serve.stdout, serve.stderr]) {
    out?.on('data', (c: Buffer) => (serveLog = (serveLog + c.toString()).slice(-4096)))
  }
  await expect
    .poll(
      async () => {
        if (serve?.exitCode != null) throw new Error(`serve exited (${serve.exitCode}):\n${serveLog}`)
        try {
          return ((await (await fetch(`${BASE}/healthz`)).json()) as { home?: string }).home
        } catch {
          return null
        }
      },
      { timeout: 60_000 },
    )
    .toBe(HOME)
})

test.afterAll(() => {
  serve?.kill('SIGTERM')
  rmSync(HOME, { recursive: true, force: true })
})

/** A fresh issue, open in the app, whose cache row is current. */
async function openNew(page: Page, body: string): Promise<{ key: string; panel: Locator }> {
  const created = cli('create', 'changed elsewhere', '--label', 'old', '-m', body)
  const key = created.split('\t')[0].trim()
  expect(key, `create printed ${JSON.stringify(created)}`).toMatch(/^[A-Z]+-\d+$/)
  await page.goto(`${BASE}/#/?issue=${key}`)
  const panel = page.getByTestId('issue-detail-panel')
  await expect(panel.getByTestId('description-editor')).toContainText(body)
  return { key, panel }
}

/** Type `mine` over the opened body, save, and land on the conflict. */
async function intoConflict(page: Page, key: string, panel: Locator, mine: string, theirs: string) {
  const editor = panel.getByTestId('description-editor')
  const input = editor.getByTestId('description-editor-input')
  await editor.getByTestId('description-edit').click()
  await origin('PUT', `issue/${key}`, { fields: { description: adf(theirs) } })
  await input.fill(mine)
  await editor.getByTestId('description-save').click()
  await expect(editor.getByTestId('description-conflict')).toContainText('Somebody changed this description')
  await expect(input).toHaveValue(mine)
  expect((await atOrigin(key)).text).toBe(theirs)
  return { editor, input, save: editor.getByTestId('description-save') }
}

test('a label added elsewhere survives adding and removing one here (GDK-2158)', async ({ page }) => {
  const errors = attachConsoleErrors(page)
  const { key, panel } = await openNew(page, 'labels')
  const chips = panel.getByTestId('label-editor-chip')
  await expect(chips).toHaveText(['old'])

  await origin('PUT', `issue/${key}`, { update: { labels: [{ add: 'security' }] } })
  await panel.getByTestId('label-editor-add').click()
  await panel.getByTestId('label-editor-input').fill('ui')
  await panel.getByTestId('label-editor-input').press('Enter')
  // The answer's row paints the label this cache had not seen.
  await expect(chips).toHaveCount(3)
  expect((await atOrigin(key)).labels).toEqual(['old', 'security', 'ui'])

  await origin('PUT', `issue/${key}`, { update: { labels: [{ add: 'later' }] } })
  await chips.filter({ hasText: 'old' }).getByRole('button').last().click()
  await expect(chips.filter({ hasText: 'later' })).toBeVisible()
  expect((await atOrigin(key)).labels).toEqual(['later', 'security', 'ui'])
  expect(appConsoleErrors(errors)).toEqual([])
})

test('a bulk label change keeps what each issue gained elsewhere (GDK-2158)', async ({ page }) => {
  const keys = ['one', 'two'].map((n) => cli('create', `bulk ${n}`, '--label', 'old').split('\t')[0].trim())
  await page.goto(`${BASE}/#/`)
  const bar = page.getByTestId('bulk-bar')
  const menu = page.getByTestId('bulk-labels-menu')
  // A bulk edit that went through clears the selection, so each one selects.
  const pick = async (name: string) => {
    await expect(bar).toBeHidden()
    for (const key of keys) {
      await page.locator(`[data-testid="issue-list-scroller"] [data-issue-key="${key}"] button[aria-pressed]`).click()
    }
    await bar.getByRole('button', { name: 'Change labels' }).click()
    await menu.getByRole('textbox').fill(name)
  }
  for (const [i, key] of keys.entries()) {
    await origin('PUT', `issue/${key}`, { update: { labels: [{ add: `elsewhere-${i}` }] } })
  }
  await pick('bulk-new')
  await menu.getByRole('textbox').press('Enter')
  const labels = async () => Promise.all(keys.map(async (k) => (await atOrigin(k)).labels.join(' ')))
  await expect.poll(labels).toEqual(['bulk-new elsewhere-0 old', 'bulk-new elsewhere-1 old'])

  for (const [i, key] of keys.entries()) {
    await origin('PUT', `issue/${key}`, { update: { labels: [{ add: `later-${i}` }] } })
  }
  await pick('')
  await menu.getByTitle('Remove old').click()
  await expect
    .poll(labels)
    .toEqual(['bulk-new elsewhere-0 later-0', 'bulk-new elsewhere-1 later-1'])
})

test('two description saves in a row, then theirs looked at and saved over (GDK-2159)', async ({ page }) => {
  const { key, panel } = await openNew(page, 'first')
  const editor = panel.getByTestId('description-editor')
  const input = editor.getByTestId('description-editor-input')
  // `* a` comes back as `- a`: the base is the server's spelling, not the typed one.
  for (const text of ['first\n\n* a', 'first\n\n* a\n* b']) {
    await editor.getByTestId('description-edit').click()
    await input.fill(text)
    await editor.getByTestId('description-save').click()
    await expect(editor).toHaveAttribute('data-description-editing', 'false')
  }
  expect((await atOrigin(key)).text).toBe('first|a|b')

  await intoConflict(page, key, panel, 'mine', 'theirs')
  // The shortcut and Esc are habits: the first shows their text, the second
  // folds it away. Neither writes, neither drops the draft.
  await input.press('ControlOrMeta+Enter')
  await expect(editor.getByTestId('description-current')).toHaveText('theirs')
  await input.press('Escape')
  await expect(editor.getByTestId('description-current')).toHaveCount(0)
  await input.press('Escape')
  await expect(input).toHaveValue('mine')
  expect((await atOrigin(key)).text).toBe('theirs')

  // Seen once is not a pass for a third text.
  await origin('PUT', `issue/${key}`, { fields: { description: adf('theirs again') } })
  await editor.getByTestId('description-save').click()
  await editor.getByTestId('description-show-current').click()
  await expect(editor.getByTestId('description-current')).toHaveText('theirs again')
  await editor.getByTestId('description-save').click()
  await expect(editor).toHaveAttribute('data-description-editing', 'false')
  expect((await atOrigin(key)).text).toBe('mine')
})

test('their text taken into the editor: undo and one button bring mine back (GDK-2159)', async ({ page }) => {
  const { key, panel } = await openNew(page, 'first')
  const { editor, input, save } = await intoConflict(page, key, panel, 'mine', 'theirs')
  await editor.getByTestId('description-take-current').click()
  await expect(input).toHaveValue('theirs')
  await expect(editor.getByTestId('description-taken')).toBeVisible()
  await input.press('ControlOrMeta+z')
  await expect(input).toHaveValue('mine')
  await input.press('ControlOrMeta+Shift+z')
  await expect(input).toHaveValue('theirs')
  await editor.getByTestId('description-restore-mine').click()
  await expect(input).toHaveValue('mine')
  await input.fill('theirs and mine')
  await expect(save).toHaveText('Save')
  await save.click()
  await expect(editor).toHaveAttribute('data-description-editing', 'false')
  expect((await atOrigin(key)).text).toBe('theirs and mine')
})

test('save mine anyway writes over a text nobody looked at, once told (GDK-2159)', async ({ page }) => {
  const { key, panel } = await openNew(page, 'first')
  const { editor, save } = await intoConflict(page, key, panel, 'mine', 'theirs')
  await expect(save).toHaveText('Save mine anyway')
  await save.click()
  await expect(editor).toHaveAttribute('data-description-editing', 'false')
  expect((await atOrigin(key)).text).toBe('mine')
})
