import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createRenderer, fontFamily, terminalFontSize } from './renderer'
import { TERMINAL_ANSI_VARS, TERMINAL_CHROME_VARS } from '../../../../web/src/lib/terminal/protocol'

const here = dirname(fileURLToPath(import.meta.url))
const rendererSrc = readFileSync(join(here, 'renderer.ts'), 'utf8')

/*
 * vitest runs this tree in the node environment (vite.config.ts), where there
 * is no canvas, so a double stands in for the view. The real one is
 * mobile/e2e/shell.spec.ts and termfont.spec.ts.
 */
const view = vi.hoisted(() => ({
  calls: [] as unknown[][],
  settings: {} as Record<string, unknown>,
  info: {
    history: 100,
    offset: 30,
    modes: { mouse: 'none', alternateScreen: false, applicationCursor: false },
  },
  listeners: {} as Record<string, (ev: { preventDefault(): void }) => void>,
}))
vi.mock('../../../../web/src/lib/terminal/yeoul-shared', () => ({
  engineModule: async () => ({}),
  exposeTerm: () => {},
}))
// It measures glyphs on a canvas.
vi.mock('../../../../web/src/lib/terminal/cjk-metric', () => ({
  installCjkMetricFaces: ({ stack }: { stack: string }) => stack,
}))
vi.mock('../../../../web/src/lib/terminal/yeoul/view', () => ({
  TerminalView: class {
    info = view.info
    element = {
      addEventListener: (name: string, fn: (ev: { preventDefault(): void }) => void) => {
        view.listeners[name] = fn
      },
    }
    constructor(_module: unknown, settings: Record<string, unknown>) {
      view.settings = settings
      for (const name of ['setScrollback', 'setCursor', 'setFont', 'fit', 'scrollBy', 'focus']) {
        Object.assign(this, { [name]: (...args: unknown[]) => view.calls.push([name, ...args]) })
      }
    }
    dispose() {}
  },
}))
afterEach(() => {
  view.calls.length = 0
  Object.assign(view.info.modes, { mouse: 'none', alternateScreen: false, applicationCursor: false })
})

describe('GDK-899 — what the scroll router and the key bar read', () => {
  it('has the router\'s name for each mode of the engine', async () => {
    const renderer = await createRenderer()
    const seen = ['none', 'click', 'drag', 'motion'].map((mouse) => {
      view.info.modes.mouse = mouse
      return renderer.mouseTrackingMode()
    })
    expect(seen).toEqual(['none', 'vt200', 'drag', 'any'])
  })

  it('has the buffer and the cursor keys', async () => {
    const renderer = await createRenderer()
    expect([renderer.bufferType(), renderer.cursorKeyMode()]).toEqual(['normal', 'normal'])
    Object.assign(view.info.modes, { alternateScreen: true, applicationCursor: true })
    expect([renderer.bufferType(), renderer.cursorKeyMode()]).toEqual(['alternate', 'application'])
  })

  it('counts the viewport from the top, and scrolls to the history with a negative number', async () => {
    const renderer = await createRenderer()
    expect(renderer.viewport()).toEqual({ viewportY: 70, baseY: 100 })
    renderer.scrollLines(-3)
    expect(view.calls).toEqual([['scrollBy', -3]])
  })
})

describe('GDK-896 — behavior lands on the live terminal', () => {
  it('applies each response, and has no opinion of its own', async () => {
    const renderer = await createRenderer()
    expect(view.settings).not.toHaveProperty('scrollback')
    expect(view.settings).not.toHaveProperty('cursorBlink')
    renderer.applyBehavior({ scrollback: 9000, cursorBlink: true })
    expect(view.calls).toEqual([['setScrollback', 9000], ['setCursor', { cursorBlink: true }]])
  })
})

describe('GDK-1986 — the terminal never takes the focus from the .ime field', () => {
  it('only draws, and stops the mouse event that iOS sends after a tap', async () => {
    const renderer = await createRenderer()
    expect(view.settings.interactive).toBe(false)
    renderer.focus()
    expect(view.calls).toEqual([])
    const preventDefault = vi.fn()
    view.listeners.mousedown({ preventDefault })
    expect(preventDefault).toHaveBeenCalled()
  })
})

/*
 * GDK-1109 — the chrome variable names have one owner,
 * web/src/lib/terminal/protocol.ts TERMINAL_CHROME_VARS. The phone used to
 * spell its own copy of the list, so a web rename dropped the phone's chrome
 * to fallbacks with nothing red. The list is pinned against app.css on the
 * web side (protocol.test.ts); this pin is the phone's half — this renderer
 * reads the names through the shared list and never re-spells one.
 */
describe('GDK-1109 — chrome variable names come from the shared protocol list', () => {
  it('every slot is read by the name in the shared lists', async () => {
    vi.stubGlobal('document', { documentElement: {} })
    vi.stubGlobal('getComputedStyle', () => ({ getPropertyValue: (name: string) => ` ${name}` }))
    try {
      await createRenderer()
    } finally {
      vi.unstubAllGlobals()
    }
    expect(view.settings.theme).toEqual({ ...TERMINAL_CHROME_VARS, ...TERMINAL_ANSI_VARS })
  })

  it('no chrome name is re-spelled as a literal in this renderer', () => {
    // A '--color-*' literal here is the copy drift this gate exists to
    // catch. Font and size tokens (--font-mono, --text-terminal) are not
    // chrome and stay as literals.
    expect(rendererSrc.includes("'--color-")).toBe(false)
  })
})

/*
 * GDK-900 — the real iOS zoom contract, and why the terminal grid is free of
 * it.
 *
 * Safari zooms the page when a focused form control's font-size is under
 * 16px. The token comment used to read that as a tax on the grid: shrink the
 * glyphs for more columns, and iOS zooms on the terminal's own field. It
 * does not, because the view has none here — it is made with
 * `interactive: false` (display only; the PTY echo paints). Every focus in the shell goes to the
 * app's own IME field, which is 16px by token.
 *
 * So the invariant worth pinning is not the grid size — it is those two
 * facts. While they hold, `--text-terminal` is a reading decision (measured
 * on an iPhone 17 Pro simulator: 16px → 39 columns, 13px → 48). Break either
 * and the sub-16px sink joins the focus path, which is when the zoom the old
 * comment feared becomes real.
 */
describe('GDK-900 — nothing focusable in the shell is under the iOS zoom floor', () => {
  const IOS_ZOOM_FLOOR_PX = 16

  it('the terminal is display-only, so it has no field that could be focused', async () => {
    await createRenderer()
    expect(view.settings.interactive).toBe(false)
  })

  it('the field that does take focus is at or above the floor', () => {
    const css = readFileSync(join(here, '..', '..', 'app.css'), 'utf8')
    const body = Number.parseFloat(/--text-body:\s*([\d.]+)px/.exec(css)?.[1] ?? 'NaN')
    expect(body, '--text-body backs the IME field (.ime in Shell.svelte)').toBeGreaterThanOrEqual(
      IOS_ZOOM_FLOOR_PX,
    )
  })
})

/*
 * GDK-1131 — the phone terminal reads the terminal font token.
 *
 * GDK-1043 split --font-mono-terminal off from --font-mono on the web for a
 * measured reason: WebKit resolves ui-monospace to SF Mono, whose box-glyph
 * ink (15.31css at 13px) undershoots the 16css cell, leaving a
 * 1px seam at every row boundary; Menlo joins by overshoot on both engines.
 * --font-mono still leads with ui-monospace, on purpose — it is the app-wide
 * face, where box grids never occur.
 *
 * The phone's renderer kept reading --font-mono, so the surface where box
 * drawing actually matters — a full-screen TUI on a 48-column phone grid —
 * was the one surface still riding the seam, and nothing was red about it.
 * The token is imported into this bundle already (mobile/src/app.css line 13
 * imports web/src/app.css through the same Tailwind pipeline), so this was
 * only ever a missing read.
 *
 * Pinned as an injectable reader, the same shape as terminalFontSize: the
 * unit project runs in node with no stylesheet, so the token cannot be
 * measured here — but which token is asked for, in which order, can.
 */
describe('GDK-1131 — the terminal font stack comes from --font-mono-terminal', () => {
  it('prefers the terminal token over the app-wide mono face', () => {
    const read = (name: string): string =>
      name === '--font-mono-terminal'
        ? 'Menlo, ui-monospace, monospace'
        : 'ui-monospace, SFMono-Regular, monospace'
    expect(fontFamily(read)).toBe('Menlo, ui-monospace, monospace')
  })

  it('falls back to --font-mono when the terminal token is unset', () => {
    // An older stylesheet, or a build that has not picked up app.css yet.
    const read = (name: string): string =>
      name === '--font-mono-terminal' ? '' : 'ui-monospace, SFMono-Regular, monospace'
    expect(fontFamily(read)).toBe('ui-monospace, SFMono-Regular, monospace')
  })

  it('falls back to a literal stack when neither token resolves', () => {
    const stack = fontFamily(() => '')
    expect(stack).not.toBe('')
    expect(stack).toContain('monospace')
  })

  it('the live renderer asks for the font through this reader, not a private literal', () => {
    // The construction site is what shipped the defect: `fontFamily()` used
    // to read --font-mono directly and hand the terminal a hardcoded SF Mono stack
    // beneath it.
    //
    // GDK-1597 wrapped the call rather than replaced it — the stack still
    // comes from this reader, and installCjkMetricFaces only prepends the
    // advance-corrected CJK families to whatever it returned. The assertion
    // keeps its subject (the reader supplies the stack) and follows the
    // shape.
    //
    // GDK-1528 moved the token spelling itself into protocol.ts's
    // terminalFontFamily (the one owner, web and phone — asserted from the
    // web side in web/src/lib/terminal/protocol.test.ts), so the pin here
    // follows the wrapper: the reader is still asked, the literal is still
    // nowhere in this file. FAIL-first: this assertion was red against the
    // moved source before the pin was rewritten.
    expect(rendererSrc).toContain('installCjkMetricFaces({ stack: fontFamily() })')
    expect(rendererSrc).toContain('return terminalFontFamily(read)')
    expect(rendererSrc).not.toContain("read('--font-mono-terminal')")
  })

  it('shares the CJK cell fit with the web renderer instead of copying it', () => {
    // GDK-1597: the correction is a ratio to whichever Latin
    // face the platform resolved. One owner for it, in the module the phone
    // already imports — a phone-local copy is how the chrome-variable
    // defect (GDK-1109) happened one directory over.
    expect(rendererSrc).toContain("from '../../../../web/src/lib/terminal/cjk-metric'")
    expect(rendererSrc).toContain('installCjkMetricFaces')
    expect(rendererSrc).not.toMatch(/@font-face|size-adjust/)
  })

  it('the token this file asks for is the one app.css actually declares', () => {
    // Guards the rename class: a web-side token rename would otherwise drop
    // the phone silently back to the fallback, which is the whole shape of
    // GDK-1109 one directory over.
    const appCss = readFileSync(join(here, '..', '..', '..', '..', 'web', 'src', 'app.css'), 'utf8')
    expect(appCss).toMatch(/--font-mono-terminal:/)
  })
})

/*
 * GDK-901 — the size side of the same contract. terminalFontSize keeps
 * reading --text-terminal (the inline override termprefs.ts writes is
 * indistinguishable from the token to this reader, which is the point), and
 * a pane that already exists must be able to take a new size live — the
 * font plus a fit, because new metrics mean a new grid. The e2e (mobile/e2e/termfont.spec.ts) measures the real pane.
 */
describe('GDK-901 — the grid size follows --text-terminal and can change live', () => {
  it('terminalFontSize reads the variable through the injectable reader', () => {
    expect(terminalFontSize(() => '17px')).toBe(17)
    expect(terminalFontSize(() => '13px')).toBe(13)
  })

  it('terminalFontSize falls back when the variable is unset or junk', () => {
    expect(terminalFontSize(() => '')).toBe(16)
    expect(terminalFontSize(() => 'not-a-size')).toBe(16)
  })

  it('sets the font first and then fits, as the fit has to measure the new size', async () => {
    const renderer = await createRenderer()
    renderer.setFontSize(17)
    expect(view.calls).toEqual([['setFont', { fontSize: 17 }], ['fit']])
  })
})
