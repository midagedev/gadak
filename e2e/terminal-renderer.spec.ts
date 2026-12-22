import { test, expect, drainTerminalSessions, paintedText, readTerm, termGeometry, TERMINAL_ROOT, TERMINAL_SCREEN } from './helpers'

/*
 * `terminal.renderer` decides what draws the pane, and GADAK_E2E_TERMINAL sets
 * it for the whole suite (e2e/serve.sh). The other terminal specs hold for each
 * renderer and don't say which one they had, so this one does: a yeoul run
 * that fell back to xterm.js would be green and prove nothing.
 */
const wanted = process.env.GADAK_E2E_TERMINAL || 'yeoul'

test.afterEach(async ({ page }) => {
  await drainTerminalSessions(page)
})

test(`the pane is drawn by ${wanted}`, async ({ page }) => {
  await page.goto('/')
  await expect(page.getByTestId('issue-layout')).toBeVisible({ timeout: 30_000 })
  await page.keyboard.press('Control+Backquote')
  await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-attached', 'true', { timeout: 20_000 })
  const element = await page.locator(TERMINAL_SCREEN).evaluate((el) => el.className)
  expect(element).toBe(wanted === 'yeoul' ? 'yeoul-screen' : 'xterm-screen')
})

// The pane hides its terminal behind "connecting" when that takes long, and a
// hidden field silently refuses the focus. The keys then go to the page.
test('a pane that was slow to connect has the keyboard', async ({ page }) => {
  await page.route('**/api/v1/terminal/sessions/', async (route) => {
    if (route.request().method() === 'POST') await new Promise((done) => setTimeout(done, 1500))
    await route.continue()
  })
  await page.goto('/')
  await expect(page.getByTestId('issue-layout')).toBeVisible({ timeout: 30_000 })
  await page.keyboard.press('Control+Backquote')
  await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-attached', 'true', { timeout: 20_000 })
  await expect(page.locator(`${TERMINAL_ROOT} textarea`)).toBeFocused()
})

test('Korean is composed at the cursor and sent once', async ({ page }) => {
  await page.goto('/')
  await expect(page.getByTestId('issue-layout')).toBeVisible({ timeout: 30_000 })
  await page.keyboard.press('Control+Backquote')
  await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-attached', 'true', { timeout: 20_000 })
  await expect.poll(async () => (await readTerm(page)).trim()).not.toBe('')
  const cdp = await page.context().newCDPSession(page)
  const compose = async (text: string) => {
    await cdp.send('Input.dispatchKeyEvent', { type: 'rawKeyDown', windowsVirtualKeyCode: 229, key: 'Process' })
    await cdp.send('Input.imeSetComposition', { text, selectionStart: text.length, selectionEnd: text.length })
  }
  await page.keyboard.type("printf '<%s>\\n' ")
  for (const text of ['ㅎ', '하', '한']) await compose(text)
  await cdp.send('Input.insertText', { text: '한' })
  // Nobody types the next syllable within the same millisecond, and xterm.js
  // now and then loses it if the driver does.
  await expect.poll(() => readTerm(page)).toContain(`' 한`)
  for (const text of ['ㄱ', '그', '글']) await compose(text)
  await cdp.send('Input.insertText', { text: '글' })
  await expect.poll(() => readTerm(page)).toContain(`' 한글`)
  await page.keyboard.press('Enter')
  await expect.poll(() => readTerm(page)).toContain('<한글>')
  await expect.poll(() => paintedText(page)).toContain('<한글>')
  const { cellWidth } = await termGeometry(page)
  expect(cellWidth).toBeGreaterThan(0)
})
