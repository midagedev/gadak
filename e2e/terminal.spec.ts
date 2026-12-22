/*
 * The terminal pane behaves like a terminal for a person typing in it
 * (GDK-1783 header): echo, resize and exit through a real PTY the paired
 * serve spawns, Esc meaning "leave the pane" or "reach the shell" depending
 * on where focus sits, the four app chords never swallowed by the PTY, and
 * the dock taking exactly the row it was given. The capture cases at the
 * end paint CJK fit and dark grounds because those are properties a person
 * sees, not ones a DOM assertion can name.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { execFileSync } from 'node:child_process'
import { type Page } from '@playwright/test'
import { test, expect } from './helpers'
import {
  TERMINAL_GROUND,
  apiURL,
  appConsoleErrors,
  attachConsoleErrors,
  drainTerminalSessions,
  DEMO_ISSUE_COUNT_EN,
  DEMO_ISSUE_COUNT_EN_RE,
  forceLocale,
  readTerm,
} from './helpers'

const SHOT_DIR =
  process.env.TERMINAL_SHOT_DIR ??
  join(dirname(fileURLToPath(import.meta.url)), '..', 'scratch', 'terminal-shots')

async function boot(page: Page): Promise<string[]> {
  const errors = attachConsoleErrors(page)
  await forceLocale(page, 'en')
  await page.goto('/')
  await expect(page.getByTestId('issue-layout')).toBeVisible({ timeout: 30_000 })
  await expect(page.getByText(DEMO_ISSUE_COUNT_EN_RE).first()).toBeVisible({ timeout: 30_000 })
  await expect(page).toHaveURL(/[#?&]sc=/, { timeout: 30_000 })
  await expect(page.getByTestId('list-count')).not.toHaveText(DEMO_ISSUE_COUNT_EN)
  return errors
}

async function openPane(page: Page): Promise<void> {
  await page.keyboard.press('Control+Backquote')
  await expect(page.getByTestId('terminal-pane')).toBeVisible()
  await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-attached', 'true', {
    timeout: 20_000,
  })
}

async function focusTerm(page: Page): Promise<void> {
  const pane = page.getByTestId('terminal-pane')
  // The renderer helper textarea is positioned off-canvas (xterm
  // `.xterm-helper-textarea`). Click the host, then focus the textarea.
  const host = pane.locator('[data-gadak-editable]')
  if (await host.count()) {
    await host.first().click({ position: { x: 24, y: 24 } })
  } else {
    await pane.click({ position: { x: 24, y: 24 } })
  }
  await page.evaluate(() => {
    const el = document.querySelector<HTMLTextAreaElement>('[data-testid="terminal-pane"] textarea')
    el?.focus()
  })
}

async function typeLine(page: Page, line: string): Promise<void> {
  await focusTerm(page)
  await page.keyboard.type(line, { delay: 15 })
  await page.keyboard.press('Enter')
}

function lastStty(text: string): string | null {
  const matches = [...text.matchAll(/(\d+)\s+(\d+)/g)]
  if (matches.length === 0) return null
  return matches[matches.length - 1][0]
}

/** Same dataset surface esc-negotiate.spec reads: what did the keystroke do? */
function lastKeyCmd(page: Page): Promise<string | null> {
  return page.locator('html').getAttribute('data-last-key-cmd')
}

/** Focus to nowhere: blur whatever holds it so Esc arrives at the shell. */
async function blurFocus(page: Page): Promise<void> {
  await page.evaluate(() => {
    const active = document.activeElement
    if (active instanceof HTMLElement) active.blur()
  })
}

test.describe('terminal pane', () => {
  test.afterEach(async ({ page }) => {
    await drainTerminalSessions(page)
    const res = await page.request.get(apiURL('/api/v1/terminal/sessions/'))
    const body = (await res.json()) as { sessions?: unknown[] }
    expect(body.sessions ?? []).toEqual([])
  })

  test('echo, resize, Esc, replay, exit', async ({ page }) => {
    test.setTimeout(90_000)
    const errors = await boot(page)
    await openPane(page)

    await typeLine(page, "printf 'spike-864-%s\\n' ok")
    await expect.poll(async () => readTerm(page)).toContain('spike-864-ok')

    await typeLine(page, 'stty size')
    let sizeBefore: string | null = null
    await expect
      .poll(async () => {
        sizeBefore = lastStty(await readTerm(page))
        return sizeBefore
      })
      .toMatch(/\d+\s+\d+/)

    const viewport = page.viewportSize() ?? { width: 1280, height: 720 }
    await page.setViewportSize({
      width: viewport.width + 280,
      height: viewport.height + 80,
    })
    await typeLine(page, 'stty size')
    await expect
      .poll(async () => {
        const after = lastStty(await readTerm(page))
        return after !== null && after !== sizeBefore
      })
      .toBe(true)

    await page.keyboard.press('Escape')
    await expect(page.getByTestId('terminal-pane')).toBeVisible()
    await expect(page.getByTestId('shortcuts-dialog')).toHaveCount(0)
    await expect(page.locator('[data-testid="issue-layout"]')).toHaveAttribute(
      'data-detail-open',
      'false',
    )

    await page.keyboard.press('Control+Backquote')
    await expect(page.getByTestId('terminal-pane')).toHaveCount(0)
    await page.keyboard.press('Control+Backquote')
    await expect(page.getByTestId('terminal-pane')).toBeVisible()
    await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-attached', 'true', {
      timeout: 20_000,
    })
    await expect.poll(async () => readTerm(page)).toContain('spike-864-ok')

    await focusTerm(page)
    await page.keyboard.press('Control+C')
    await typeLine(page, 'exit')
    await expect(page.getByTestId('terminal-status')).toContainText('Shell exited', {
      timeout: 20_000,
    })

    expect(appConsoleErrors(errors), `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  /*
   * GDK-1154 (2026-08-29). The size the PTY believes and the size the pane
   * draws were allowed to disagree for the life of a session, and nothing
   * on screen said so: xterm renders at its own width, so only a child
   * asking the kernel — which is every TUI — sees the difference. Measured
   * on the phone pane, which carried the same six lines: sessions created
   * at cols 10 / rows 5 under a pane rendering 48x34.
   *
   * The cause was a cache that ran ahead of the send. `renderer.onResize`
   * advanced lastCols/lastRows and *then* called `socket?.resize(...)`,
   * a no-op before the socket is live — so the pane recorded a size the
   * server had never been told, and every later check found "no change".
   *
   * The existing case above proves a *change* propagates. This one proves
   * the starting value is right, which is the half that was wrong: ask the
   * PTY through stty, ask the renderer through its own dims, and require
   * them to agree with no resize in between.
   */
  test('the PTY agrees with the pane about its size from the first prompt (GDK-1154)', async ({
    page,
  }) => {
    test.setTimeout(60_000)
    const errors = await boot(page)
    await openPane(page)

    await typeLine(page, 'stty size')
    await expect.poll(async () => lastStty(await readTerm(page))).toMatch(/\d+\s+\d+/)
    const stty = lastStty(await readTerm(page))
    const [ptyRows, ptyCols] = (stty ?? '').split(/\s+/).map(Number) // stty prints rows cols

    const drawn = await page.evaluate(() => {
      const t = (window as unknown as { __gadakTerm?: { cols: number; rows: number } }).__gadakTerm
      return t ? { cols: t.cols, rows: t.rows } : null
    })
    expect(drawn, 'the renderer hook is missing').not.toBeNull()

    // A laid-out pane, not a collapsed one: 10x5 was the measured failure.
    expect(ptyCols, `stty said "${stty}"`).toBeGreaterThan(20)
    expect(ptyRows, `stty said "${stty}"`).toBeGreaterThan(5)
    expect(
      { cols: ptyCols, rows: ptyRows },
      `the PTY and the pane disagree: stty "${stty}" vs renderer ${JSON.stringify(drawn)}`,
    ).toEqual(drawn)

    expect(appConsoleErrors(errors), `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  /*
   * 2026-08-28 — GDK-939. Svelte component identity is the template branch:
   * a MainColumn inside a terminal-keyed {#if} is destroyed and recreated on
   * every toggle, and the collateral is real (ListView teardown resets the
   * cursor, dashboard iframes reload, docs virtual scroll resets). An expando
   * stamped on the column's DOM node is the cheapest observable — a recreated
   * <main> loses it. FAIL-first, measured: against the split-branch template
   * the first read-back after opening the pane reported the stamp gone.
   */
  test('opening the terminal never remounts the main column (GDK-939)', async ({ page }) => {
    test.setTimeout(120_000)
    const errors = await boot(page)
    await page.setViewportSize({ width: 1440, height: 900 })

    const columnStamped = () =>
      page.evaluate(() => {
        const el = document.querySelector('[data-testid="main-column"]')
        return !!el && (el as HTMLElement & { __gdk939?: boolean }).__gdk939 === true
      })
    const stampColumn = () =>
      page.evaluate(() => {
        const el = document.querySelector('[data-testid="main-column"]')
        if (!el) throw new Error('main-column not found')
        ;(el as HTMLElement & { __gdk939?: boolean }).__gdk939 = true
      })

    await stampColumn()
    await openPane(page)
    expect(await columnStamped(), 'column identity across open').toBe(true)

    await page.keyboard.press('Control+Backquote')
    await expect(page.getByTestId('terminal-pane')).toHaveCount(0)
    expect(await columnStamped(), 'column identity across close').toBe(true)

    await openPane(page)
    expect(await columnStamped(), 'column identity across reopen').toBe(true)

    // The narrow threshold with the pane open used to swap in a second
    // TerminalPane template branch (WASM renderer + socket remount). The
    // pane now takes overlay as a prop, so its node survives the crossing.
    await page.evaluate(() => {
      const el = document.querySelector('[data-testid="terminal-pane"]')
      if (!el) throw new Error('terminal-pane not found')
      ;(el as HTMLElement & { __gdk939?: boolean }).__gdk939 = true
    })
    const paneStamped = () =>
      page.evaluate(() => {
        const el = document.querySelector('[data-testid="terminal-pane"]')
        return !!el && (el as HTMLElement & { __gdk939?: boolean }).__gdk939 === true
      })
    await page.setViewportSize({ width: 820, height: 900 })
    await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-overlay', 'true')
    expect(await columnStamped(), 'column identity across the narrow crossing').toBe(true)
    expect(await paneStamped(), 'pane identity across the narrow crossing').toBe(true)

    await page.setViewportSize({ width: 1440, height: 900 })
    await expect(page.getByTestId('terminal-pane')).not.toHaveAttribute('data-overlay', 'true')
    expect(await paneStamped(), 'pane identity across the wide crossing').toBe(true)

    await page.keyboard.press('Control+Backquote')
    await expect(page.getByTestId('terminal-pane')).toHaveCount(0)
    expect(appConsoleErrors(errors), `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  /*
   * GDK-945: the overlay terminal joins the Esc ladder — on axis B only. Esc
   * closes the pane when the VT does not hold focus; a focused terminal's Esc
   * is the PTY's (vim, less, fzf eat it), and chrome may not take it. A
   * docked split never joins the ladder: it is not covering anything.
   *
   * FAIL-first, measured 2026-08-29 against the pre-change tree: case 1
   * failed at toHaveCount(0) — "34 × locator resolved to 1 element", the
   * pane never closed. Cases 2 and 3 were already green there; they are the
   * axis-B pins (an always-phase Esc command — rejected axis A — turns case
   * 2 red, and treating a split as an overlay turns case 3 red).
   */
  test('overlay: Esc with focus outside the terminal closes the pane (GDK-945)', async ({
    page,
  }) => {
    test.setTimeout(90_000)
    await page.setViewportSize({ width: 820, height: 900 })
    const errors = await boot(page)
    await openPane(page)
    await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-overlay', 'true')

    // onOpen focuses the VT; walk focus off it so the Escape belongs to the
    // shell, not the terminal.
    await blurFocus(page)
    await page.keyboard.press('Escape')

    await expect(page.getByTestId('terminal-pane')).toHaveCount(0)
    expect(await lastKeyCmd(page)).toBe('close-terminal-overlay')

    expect(appConsoleErrors(errors), `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('overlay: Esc with focus in the terminal reaches the PTY, not the pane (GDK-945)', async ({
    page,
  }) => {
    test.setTimeout(120_000)
    await page.setViewportSize({ width: 820, height: 900 })
    const errors = await boot(page)
    await openPane(page)
    await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-overlay', 'true')

    // cat -v prints the ESC byte as ^[, so the buffer itself is the witness
    // that the keystroke crossed chrome and reached the PTY. The printf
    // marker is the readiness handshake: once it is rendered, cat is the
    // foreground reader the Escape must land in.
    await typeLine(page, "printf 'GDK945RDY\\n'; cat -v")
    await expect.poll(async () => readTerm(page)).toContain('GDK945RDY')

    await focusTerm(page)
    await page.keyboard.press('Escape')

    await expect
      .poll(async () => readTerm(page), 'ESC should reach the PTY')
      .toContain('^[', {
        timeout: 10_000,
      })
    await expect(page.getByTestId('terminal-pane')).toBeVisible()
    expect(await lastKeyCmd(page)).toBe('ignore')

    // Leave no reader behind the pane for the drain below.
    await page.keyboard.press('Control+c')

    expect(appConsoleErrors(errors), `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  /*
   * GDK-1250/GDK-1251: the four Ctrl+Shift chords are the app's while the VT
   * holds focus — renderer.ts isAppChord returns false for them, so xterm
   * never processes them and the PTY never sees a byte. Same technique as
   * the Esc test above: cat -v is the foreground reader and the tty's own
   * echo (ECHOCTL) prints a control byte as ^X the moment it lands, so the
   * buffer is the witness on both sides of the boundary — absence for the
   * chords, presence for the shiftless forms of the very same keys, which
   * the contract leaves to the PTY (Ctrl+[ is ESC, Ctrl+] is GS).
   */
  test('the four Ctrl+Shift chords reach the app, not the PTY (GDK-1250)', async ({ page }) => {
    test.setTimeout(120_000)
    const errors = await boot(page)
    await openPane(page)

    await typeLine(page, "printf 'GDK1250RDY\\n'; cat -v")
    await expect.poll(async () => readTerm(page)).toContain('GDK1250RDY')

    // Three of the four, pressed with the VT holding focus. Each is a
    // different command, so the dataset says which one the app resolved —
    // the proof the keystroke escaped chrome and was not merely swallowed.
    await focusTerm(page)
    await page.keyboard.press('Control+Shift+BracketLeft')
    expect(await lastKeyCmd(page)).toBe('terminal-prev-session')
    await page.keyboard.press('Control+Shift+BracketRight')
    expect(await lastKeyCmd(page)).toBe('terminal-next-session')
    await page.keyboard.press('Control+Shift+KeyO')
    expect(await lastKeyCmd(page)).toBe('terminal-open-issue')
    // None of the four is a close: the pane is attached and open throughout.
    await expect(page.getByTestId('terminal-pane')).toBeVisible()
    await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-attached', 'true')

    // The focus escape is pressed last of the four because it succeeds —
    // focus leaves the VT for the strip's selected tab (GDK-1250's other
    // test file holds the tab-side assertions; here it is the fourth chord
    // that must not leak).
    await focusTerm(page)
    await page.keyboard.press('Control+Shift+Backquote')
    expect(await lastKeyCmd(page)).toBe('terminal-focus-strip')

    // Liveness witness, then the boundary. 'qq' is typed into the VT and
    // must come back — the same path a leaked chord would have taken, so
    // once the echo is rendered, any chord byte would already be in the
    // buffer above it. The doubled letter is the sentinel: no banner or
    // prompt on any of this repo's CI shells prints 'qq'.
    await focusTerm(page)
    await page.keyboard.press('q')
    await page.keyboard.press('q')
    await expect.poll(async () => readTerm(page), 'q should still reach the PTY').toContain('qq')

    // ESC (^[), GS (^]), SI (^O), NUL (^@): the control bytes the four
    // chords would have produced had xterm processed them. None may be in
    // the buffer.
    expect(await readTerm(page), 'the app chords must not reach the PTY').not.toMatch(
      /\^\[|\^\]|\^O|\^@/,
    )

    // The shiftless forms of the same physical keys stay the PTY's — the
    // contract's other edge, and the reason the chord matching is
    // Shift-exact rather than prefix-fuzzy.
    await page.keyboard.press('Control+BracketLeft')
    await expect.poll(async () => readTerm(page), 'Ctrl+[ should still reach the PTY').toContain('^[')
    await page.keyboard.press('Control+BracketRight')
    await expect.poll(async () => readTerm(page), 'Ctrl+] should still reach the PTY').toContain('^]')
    await expect(page.getByTestId('terminal-pane')).toBeVisible()

    // Leave no reader behind the pane for the drain below.
    await page.keyboard.press('Control+c')

    expect(appConsoleErrors(errors), `console errors:\n${errors.join('\n')}`).toEqual([])
  })

  test('split: Esc does not close the pane (GDK-945)', async ({ page }) => {
    test.setTimeout(90_000)
    await page.setViewportSize({ width: 1280, height: 900 })
    const errors = await boot(page)
    await openPane(page)
    await expect(page.getByTestId('terminal-pane')).not.toHaveAttribute('data-overlay', 'true')

    // Even with focus off the VT: a split pane is not an overlay, so Esc
    // stays the column's and never becomes a close.
    await blurFocus(page)
    await page.keyboard.press('Escape')

    await expect(page.getByTestId('terminal-pane')).toBeVisible()
    expect(await lastKeyCmd(page)).toBe('ignore')

    expect(appConsoleErrors(errors), `console errors:\n${errors.join('\n')}`).toEqual([])
  })
})

test.describe('terminal shots', () => {
  test.use({
    viewport: { width: 1440, height: 900 },
    deviceScaleFactor: 2,
  })

  test.afterEach(async ({ page }) => {
    await drainTerminalSessions(page)
  })

  /*
   * 2026-08-30 — GDK-1194. Replaces "a wide display does not let the pane eat
   * the list", which pinned the old side pane's width cap: the dock spans the
   * whole content row, so there is no list width left for it to eat and that
   * assertion can no longer fail. The axis it competed on moved, so the cap
   * moved with it — the same claim, one quarter-turn over.
   *
   * Both halves, because a dock that is merely *not too tall* could also be a
   * dock that never opened: it takes a real share of the row (the seeded
   * wish, clamped) and still leaves the board more
   * than the 70% ceiling allows it to take (TERMINAL_MAX_HEIGHT_RATIO,
   * clamped in persistHeight — the single owner, since a grid item in an
   * `auto` row has no definite height for a CSS percentage to resolve
   * against).
   *
   * FAIL-first, measured 2026-08-30: with the `Math.min(want, maxHeight())`
   * in pane.svelte.ts `heightPx` reduced to `return want`, this failed here
   * at `dock took 444% of the window` — the seeded 4000px straight through.
   */
  test('the dock takes the row it is given and no more', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    // Beyond the ceiling on purpose: what is stored is a wish, and the clamp
    // is what answers it.
    await page.addInitScript(() => {
      try {
        localStorage.setItem('gadak.terminal.height', '4000')
      } catch {
        /* private mode */
      }
    })
    await boot(page)
    await openPane(page)
    const rowBox = await page.getByTestId('issue-layout').boundingBox()
    const dockBox = await page.getByTestId('terminal-pane').boundingBox()
    const sidebarBox = await page.locator('.issue-sidebar').boundingBox()
    expect(rowBox, 'layout box').not.toBeNull()
    expect(dockBox, 'dock box').not.toBeNull()
    expect(sidebarBox, 'sidebar box').not.toBeNull()
    // Against the window, which is what TERMINAL_MAX_HEIGHT_RATIO is a
    // fraction of — the layout row is the window minus the header, and
    // measuring against it would be asking the cap about a number it was
    // never written in terms of.
    const ratio = dockBox!.height / 900
    expect(ratio, `dock took ${Math.round(ratio * 100)}% of the window`).toBeLessThanOrEqual(0.72)
    expect(ratio, `dock took ${Math.round(ratio * 100)}% of the window`).toBeGreaterThan(0.3)
    // …and it really is a dock, not a column: it runs from the sidebar's edge
    // to the far side of the row, so the shell gets the whole content width.
    expect(dockBox!.x + dockBox!.width).toBeCloseTo(rowBox!.x + rowBox!.width, 0)
    expect(dockBox!.width).toBeGreaterThan(rowBox!.width * 0.7)
    // GDK-1352 (2026-09-02): the band runs the whole window, under the sidebar
    // too — one horizontal seam, not an L. The sidebar therefore ends where
    // the dock begins. FAIL-first on the content-row dock: `x` read 272 (the
    // sidebar track) against the layout's 0.
    expect(dockBox!.x, 'dock starts at the window edge').toBeCloseTo(rowBox!.x, 0)
    expect(sidebarBox!.y + sidebarBox!.height, 'sidebar ends at the dock').toBeCloseTo(
      dockBox!.y,
      0,
    )
  })

  /*
   * 2026-09-02 — GDK-1352. The first open is a band, not a half-screen. The
   * e2e that pinned the 22–28% band here proved one constant through a whole
   * browser; it lives as a unit test now (web/src/lib/terminal/layout.test.ts,
   * GDK-1376). The "not too tall" test above still measures the real dock.
   */
  /*
   * 2026-09-02 — GDK-1354. xterm 6 paints its theme background on the
   * scrollable element and leaves the compat `.xterm-viewport` on the library
   * default (#000, xterm.css). The screen is rows × cell height and the
   * viewport is the whole box, so a dock height that is not a row multiple
   * showed a black strip under the last line. FAIL-first, measured at
   * 1440×900 with the 225px default: elementFromPoint(700, 890) was the
   * viewport at rgb(0, 0, 0) against the pane's rgb(244, 239, 228).
   */
  test('the pane paints its own ground under the last row too', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await boot(page)
    await openPane(page)
    const pane = page.getByTestId('terminal-pane')
    await expect(pane.locator(TERMINAL_GROUND)).toBeAttached()
    const [paneBg, viewportBg] = await Promise.all([
      pane.evaluate((el) => getComputedStyle(el).backgroundColor),
      pane.locator(TERMINAL_GROUND).evaluate((el) => getComputedStyle(el).backgroundColor),
    ])
    expect(viewportBg, 'viewport ground is the pane ground').toBe(paneBg)
  })

  /*
   * 2026-08-25 — GDK-864 (lead, entry-point pass). ⌘K is this app's answer to
   * "how do I do anything", so a surface reachable only by a chord is
   * reachable only by someone who already knows the chord. The row carries
   * Ctrl+` so the palette is also where you learn it.
   */
  test('the command palette opens the terminal, and shows its chord', async ({ page }) => {
    await boot(page)
    await page.keyboard.press('ControlOrMeta+k')
    const palette = page.getByRole('dialog', { name: 'Command palette' })
    await expect(palette).toBeVisible()
    await palette.getByRole('combobox').fill('terminal')
    const row = palette.getByTestId('palette-action-terminal')
    await expect(row).toBeVisible()
    await expect(row).toContainText('Ctrl+`')
    await row.click()
    await expect(palette).toBeHidden()
    await expect(page.getByTestId('terminal-pane')).toBeVisible()
    await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-attached', 'true', {
      timeout: 20_000,
    })
    // And the pane can be closed from inside itself: the chord that opens it
    // is swallowed by the VT on purpose, so a visible way out has to exist.
    await page.getByTestId('terminal-close').click()
    await expect(page.getByTestId('terminal-pane')).toHaveCount(0)
  })

  /*
   * 2026-08-25 — GDK-864 (lead). Four surfaces wanted this row: sidebar,
   * list, terminal, detail panel, and below the sum of their minimums the
   * split stopped being a split. That was measured, and it was true of the
   * layout it was measured on: the pane was a column in that row, so at
   * 1100px its 320px min-width beat the percentage cap and the list was left
   * 70px of its own 390px floor.
   *
   * 2026-09-12 — GDK-1833 (lead, pre-0.22 audit). GDK-1352 had moved the pane
   * out of that row on 2026-09-02 (`grid-column: 1 / -1; grid-row: 2`, a band
   * under all three columns), so the four surfaces stopped competing and the
   * rule kept firing on a premise that was gone. This case now pins the
   * opposite, which is the shipped behaviour; the widths the old rule
   * protected are measured in `e2e/terminal-dock-detail.spec.ts`, and that
   * spec is red on the source with the old clause restored.
   */
  test('a docked detail panel leaves the terminal in the dock (GDK-1833)', async ({ page }) => {
    await page.setViewportSize({ width: 1100, height: 900 })
    await boot(page)
    await openPane(page)
    await expect(page.getByTestId('terminal-pane')).not.toHaveAttribute('data-overlay', 'true')
    // Open an issue: the detail panel docks at 1100px (VIEWPORT_DOCKED_MIN_PX).
    await page.locator('[data-testid="issue-list-scroller"] [role="button"]').first().click()
    await expect(page.getByTestId('issue-detail-panel')).toBeVisible({ timeout: 15_000 })
    await expect(page.getByTestId('terminal-pane')).not.toHaveAttribute('data-overlay', 'true')
  })

  /*
   * What these pixels actually are.
   *
   * A commit hash alone is a claim the captures cannot keep: a round shoots
   * from the working tree, and a working tree with edits in it is not that
   * commit. A judge reading a MANIFEST has no other way to know, and a
   * verdict on pixels that were never the named source is the expensive
   * failure here. Name the dirt.
   */
  function captureSource(): string {
    const hash = execFileSync('git', ['rev-parse', 'HEAD'], { encoding: 'utf8' }).trim()
    const dirty = execFileSync('git', ['status', '--porcelain'], { encoding: 'utf8' }).trim()
    return dirty ? `${hash} + uncommitted edits (${dirty.split('\n').length} files)` : hash
  }

  /*
   * The CJK cell fit, in the real pane (GDK-1743).
   *
   * Capture-only, like the shots above: it exists so a vision round can be
   * given the three line shapes a report has ever been filed against —
   * rather than a synthetic pane, which is all tools/cjk-cell-fit.mjs can
   * build. The shapes are the echoed prompt line (the shell repeats what
   * was typed, and the TUI draws that run over a painted background), the
   * continuation half of a line long enough to wrap, and a sentence that
   * breaks on fullwidth punctuation. GDK-1743 reported the first two as
   * spaced-out on docs/media/terminal-hero-poster.ko.png and GDK-1736 the
   * third; both were measured back to the grid on 2026-09-10, and the point
   * of shooting them here is that the next report can be answered from the
   * product rather than from a poster.
   */
  const CJK_SAMPLE = {
    ko: {
      echo: '이슈 라벨별 비율을 백분율로 보여주는 대시보드 만들어서 열어줘',
      wrap: '라벨별 이슈 건수와 백분율을 바 차트로 보여주며 이슈 하나가 라벨을 여러 개 가질 수 있어 비율 합은 100%를 넘을 수 있습니다',
      punct: '라벨 분포가 확인됐습니다、 백분율 바 차트를 만들었습니다。 「완료」됐습니다，',
    },
    ja: {
      echo: 'ラベル別の比率をパーセントで見せるダッシュボードを作って開いて',
      wrap: 'ラベル別のイシュー件数と百分率をバーチャートで表示し、イシュー一つが複数のラベルを持てるため比率の合計は100%を超えることがあります',
      punct: 'ラベル分布を確認しました、バーチャートを作成しました。「完了」しました，',
    },
  } as const

  for (const lang of ['ko', 'ja'] as const) {
    test(`capture CJK cell fit, ${lang}, light and dark`, async ({ page }) => {
      test.skip(!process.env.TERMINAL_SHOT_DIR, 'capture-only; set TERMINAL_SHOT_DIR to run')
      test.setTimeout(120_000)
      mkdirSync(SHOT_DIR, { recursive: true })
      const s = CJK_SAMPLE[lang]

      const write = async () => {
        // Typed, not printf-ed: the echo of the typed line is one of the
        // three shapes, and it only exists if the shell echoes real input.
        await typeLine(page, `echo "${s.echo}"`)
        await expect.poll(async () => readTerm(page)).toContain(s.echo.slice(0, 6))
        await typeLine(page, `echo "${s.wrap}"`)
        await typeLine(page, `echo "${s.punct}"`)
        await expect.poll(async () => readTerm(page)).toContain(s.punct.slice(0, 6))
      }

      for (const theme of ['light', 'dark'] as const) {
        const errors = attachConsoleErrors(page)
        await forceLocale(page, lang)
        await page.goto('/')
        await expect(page.getByTestId('issue-layout')).toBeVisible({ timeout: 30_000 })
        await page.evaluate((t) => {
          document.documentElement.setAttribute('data-theme', t)
        }, theme)
        await openPane(page)
        await write()
        await page.screenshot({
          path: join(SHOT_DIR, `cjk-${lang}-${theme}.png`),
          fullPage: false,
        })
        expect(appConsoleErrors(errors)).toEqual([])
        await drainTerminalSessions(page)
      }

      writeFileSync(
        join(SHOT_DIR, `MANIFEST-cjk-${lang}.md`),
        [
          `# terminal CJK cell fit, ${lang} (GDK-1743)`,
          '',
          `- source: \`${captureSource()}\``,
          '- viewport: 1440×900, deviceScaleFactor 2',
          '',
          'Each shot carries the three line shapes a report has been filed against:',
          '',
          '| shape | what to look at |',
          '| --- | --- |',
          '| echoed prompt | the shell repeating the typed line, drawn over a painted run |',
          '| wrapped continuation | the second half of the long line, re-sliced into fresh spans |',
          '| fullwidth punctuation | 、 。 「 」 ， and the air around them |',
          '',
          'Judge the pitch *within* a word. Korean and Japanese put many one-',
          'and two-syllable words on a line, and the word spaces between them',
          'read as glyph spacing at a glance — that misreading is what GDK-1743',
          'was filed as. `node tools/cjk-cell-fit.mjs` measures the same lines',
          'exactly, and the syllable pitch is the number to argue with.',
          '',
          `| file | theme |`,
          '| --- | --- |',
          `| \`cjk-${lang}-light.png\` | light |`,
          `| \`cjk-${lang}-dark.png\` | dark |`,
          '',
        ].join('\n'),
        'utf8',
      )
    })
  }

  test('capture split, exited, overlay, dark', async ({ page }) => {
    // Capture-only (v0.21 release audit, capture-hygiene finding): it writes
    // four PNGs + MANIFEST nobody in CI consumes. It runs when a vision round
    // asks for the shots by naming the directory, and is skipped otherwise.
    test.skip(!process.env.TERMINAL_SHOT_DIR, 'capture-only; set TERMINAL_SHOT_DIR to run')
    test.setTimeout(90_000)
    mkdirSync(SHOT_DIR, { recursive: true })
    const source = captureSource()

    const shoot = async (name: string) => {
      await page.screenshot({
        path: join(SHOT_DIR, name),
        fullPage: false,
      })
    }

    await boot(page)
    await openPane(page)
    await typeLine(page, 'ls -la')
    await expect.poll(async () => readTerm(page)).toMatch(/total\s+\d+/)
    await shoot('01-split.png')

    await focusTerm(page)
    await page.keyboard.press('Control+C')
    await typeLine(page, 'exit')
    await expect(page.getByTestId('terminal-status')).toContainText('Shell exited')
    await shoot('02-exited.png')

    await boot(page)
    await openPane(page)
    await typeLine(page, "printf 'overlay\\n'")
    await page.setViewportSize({ width: 820, height: 900 })
    await expect(page.getByTestId('terminal-pane')).toHaveAttribute('data-overlay', 'true')
    await shoot('03-overlay.png')
    await page.keyboard.press('Control+Backquote')
    await expect(page.getByTestId('terminal-pane')).toHaveCount(0)

    await page.setViewportSize({ width: 1440, height: 900 })
    await boot(page)
    await page.evaluate(() => {
      document.documentElement.setAttribute('data-theme', 'dark')
    })
    await openPane(page)
    await typeLine(page, 'ls -la')
    await expect.poll(async () => readTerm(page)).toMatch(/total\s+\d+/)
    await shoot('04-dark.png')

    writeFileSync(
      join(SHOT_DIR, 'MANIFEST.md'),
      [
        '# terminal pane captures (GDK-864; single renderer)',
        '',
        `- source: \`${source}\``,
        `- viewport: 1440×900, deviceScaleFactor 2 (03 is 820×900)`,
        '',
        '| file | notes |',
        '| --- | --- |',
        '| `01-split.png` | pane + list, `ls -la` |',
        '| `02-exited.png` | exited status line |',
        '| `03-overlay.png` | 820px overlay |',
        '| `04-dark.png` | `data-theme=dark` |',
        '',
      ].join('\n'),
      'utf8',
    )
  })
})
