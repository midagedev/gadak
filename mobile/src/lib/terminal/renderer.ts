// Phone terminal renderer (GDK-865): yeoul, the same engine and view as the
// web pane, told to draw and nothing else. Keystrokes come from the screen's
// own .ime field and the key bar, scrolling from the touch gesture in
// Shell.svelte, so the view gets no field, no thumb and no focus.
//
// The contract (TerminalRenderer, TERMINAL_CHROME_VARS) lives in
// web/src/lib/terminal/protocol.ts so this file never imports
// web/src/lib/terminal/renderer.ts, which is the web app's. Colour *names*
// come from that shared list (GDK-1109).

import {
  TERMINAL_ANSI_VARS,
  TERMINAL_CHROME_VARS,
  terminalFontFamily,
  type TerminalRenderer,
  watchChromeVars,
} from '../../../../web/src/lib/terminal/protocol'
import { installCjkMetricFaces } from '../../../../web/src/lib/terminal/cjk-metric'
import { TerminalView } from '../../../../web/src/lib/terminal/yeoul/view'
import { engineModule, exposeTerm } from '../../../../web/src/lib/terminal/yeoul-shared'
import type { CursorKeyMode } from '../../../../web/src/lib/terminal/keys'
import type { BufferType, MouseTrackingMode } from './scroll-gesture'

function cssVar(name: string, fallback: string): string {
  if (typeof document === 'undefined') return fallback
  const v = getComputedStyle(document.documentElement).getPropertyValue(name).trim()
  return v || fallback
}

/**
 * The terminal's font stack, resolved by protocol.ts's terminalFontFamily
 * (GDK-1528) — the one owner, shared with the web renderer. Kept as a
 * wrapper for the readCssVar default and the name this module's callers
 * already use; the reader reads the document root, the web pane reads its
 * dock scope (GDK-1357), which is why the reader stays injectable rather
 * than the whole function moving without one.
 *
 * The stack comes from a token of its own (GDK-1043 / GDK-1131): --font-mono
 * leads with ui-monospace on purpose (app-wide face, code chips and tables
 * where a box grid never occurs), --font-mono-terminal is the one that leads
 * with Menlo, because WebKit resolves ui-monospace to SF Mono, whose
 * box-glyph ink undershoots the cell — a 1px seam at every
 * row boundary. The phone read --font-mono until GDK-1131, so the one
 * surface where box drawing actually matters — a full-screen TUI on a
 * 48-column phone grid — was the one still riding the seam the web had
 * already stepped off.
 */
export function fontFamily(read: (name: string) => string = readCssVar): string {
  return terminalFontFamily(read)
}

/** The chrome and the sixteen ANSI colours, by the names the web pane reads
 *  (GDK-1109). A token that is missing is '', and the view has its own colour
 *  for that until the stylesheet is there. */
function chromeTheme(): Record<string, string> {
  const vars = { ...TERMINAL_CHROME_VARS, ...TERMINAL_ANSI_VARS }
  return Object.fromEntries(Object.entries(vars).map(([slot, name]) => [slot, cssVar(name, '')]))
}

/** Only reached when the stylesheet has not loaded; the token owns the value. */
const TERMINAL_FONT_SIZE_FALLBACK = 16

export function terminalFontSize(read: (name: string) => string = readCssVar): number {
  const px = Number.parseFloat(read('--text-terminal'))
  return Number.isFinite(px) && px > 0 ? px : TERMINAL_FONT_SIZE_FALLBACK
}

function readCssVar(name: string): string {
  return cssVar(name, '')
}

/** The engine's names for what a program wants of the mouse, in the scroll router's (GDK-899). */
export const MOUSE_TRACKING: Record<TerminalView['info']['modes']['mouse'], MouseTrackingMode> = {
  none: 'none',
  click: 'vt200',
  drag: 'drag',
  motion: 'any',
}

/**
 * Terminal behavior the create response carries (GDK-896 R3). The values
 * live in the Go config (`terminal.scrollback`, `terminal.cursorBlink`);
 * the pane hands them to the renderer the moment it has them — there is
 * no second opinion on this side (fallbacks sit next to the response, in
 * ./api).
 */
export interface TerminalBehavior {
  scrollback: number
  cursorBlink: boolean
}

export interface PhoneTerminalRenderer extends TerminalRenderer {
  /**
   * Applies create-session behavior to the live terminal (GDK-896 R3).
   * This lands between the create response and the first replay byte —
   * nothing is frozen at open. Web sibling:
   * BehaviorTerminalRenderer.applyBehavior.
   */
  applyBehavior(b: TerminalBehavior): void
  /** Clear the local buffer so a ring replay is the scrollback, not a duplicate. */
  reset(): void
  /**
   * DECCKM as the application currently has it (GDK-899). The key bar
   * writes to the socket directly instead of going through a
   * keyboard path of the view, so it has to ask for this.
   */
  cursorKeyMode(): CursorKeyMode
  /** Live mouse-tracking mode for the scroll router (GDK-899). */
  mouseTrackingMode(): MouseTrackingMode
  /** Which buffer owns the screen — alternate-screen TUIs own their scroll. */
  bufferType(): BufferType
  /** Scroll the local viewport by n rows (negative = toward history). */
  scrollLines(n: number): void
  /**
   * Changes the grid's font size on a live terminal (GDK-901): the font
   * first, then a fit, because a new size means new cell metrics — without
   * the fit the pane keeps its old cols/rows against bigger glyphs and the
   * server is never told. Boot already applied the preference to
   * --text-terminal before this renderer was created; this is the road a
   * pane that already exists takes when the setting changes under it.
   */
  setFontSize(px: number): void
  /** Viewport position for the scroll indicator thumb. */
  viewport(): { viewportY: number; baseY: number }
}

/** Rejects when the engine does not load; the screen says so and offers another try. */
export async function createRenderer(): Promise<PhoneTerminalRenderer> {
  const module = await engineModule()
  const encoder = new TextEncoder()
  let dataCb: ((bytes: Uint8Array) => void) | null = null
  let resizeCb: ((cols: number, rows: number) => void) | null = null
  const view = new TerminalView(
    module,
    {
      // Display only. Phone keystrokes go through the IME field and the key
      // bar (DESIGN.md §10.3); PTY echo is what paints.
      interactive: false,
      fontSize: terminalFontSize(),
      // GDK-1597, same call as the web sibling: which CJK face fits its two
      // cells is measured per platform in the shared owner, because it is a
      // ratio to whatever Latin face the lead resolved to.
      fontFamily: installCjkMetricFaces({ stack: fontFamily() }),
      theme: chromeTheme(),
      // No scrollback/cursorBlink here (GDK-896 R3): behavior comes from the
      // create response, applied via applyBehavior once the pane knows it.
    },
    {
      data: (text) => dataCb?.(encoder.encode(text)),
      resize: (cols, rows) => resizeCb?.(cols, rows),
      failure: (err) => console.error('gadak: the terminal engine failed and started again', err),
    },
  )
  // GDK-1156: the phone has exactly one live theme path — the OS, which
  // flips on its own at sunset — and it used to leave the pane in the
  // previous scheme's ink. The watcher is shared with the web renderer so
  // the two surfaces cannot drift on when the chrome is re-read.
  const chromeWatch = watchChromeVars(
    () => JSON.stringify(chromeTheme()),
    () => view.setTheme(chromeTheme()),
  )
  // GDK-1986: iOS sends a mouse event of its own after a tap. Where it lands
  // on something that takes no text, the browser would take the focus from the
  // .ime field, and the keyboard that the tap just raised would go down again.
  view.element.addEventListener('mousedown', (ev) => ev.preventDefault())

  return {
    name: 'yeoul',
    get cols() {
      return view.cols
    },
    get rows() {
      return view.rows
    },
    applyBehavior(b: TerminalBehavior) {
      view.setScrollback(b.scrollback)
      view.setCursor({ cursorBlink: b.cursorBlink })
    },
    open(host: HTMLElement) {
      host.setAttribute('data-gadak-editable', '')
      host.style.height = '100%'
      host.style.width = '100%'
      host.append(view.element)
      exposeTerm(view)
    },
    write: (data) => view.write(data),
    onData(cb) {
      dataCb = cb
    },
    onResize(cb) {
      resizeCb = cb
    },
    // Without a box — the shell stays mounted, hidden, while another owner
    // draws (App.svelte) — a fit leaves the grid as it is, and the
    // ResizeObserver fits again when the pane comes back.
    fit: () => view.fit(),
    // The .ime field has the focus on this screen, never the terminal.
    focus() {},
    reset: () => view.reset(),
    cursorKeyMode: () => (view.info.modes.applicationCursor ? 'application' : 'normal'),
    mouseTrackingMode: () => MOUSE_TRACKING[view.info.modes.mouse],
    bufferType: () => (view.info.modes.alternateScreen ? 'alternate' : 'normal'),
    scrollLines: (n) => view.scrollBy(n),
    setFontSize(px: number) {
      view.setFont({ fontSize: px })
      view.fit()
    },
    viewport: () => ({ viewportY: view.info.history - view.info.offset, baseY: view.info.history }),
    dispose() {
      chromeWatch.stop()
      view.dispose()
      exposeTerm(undefined)
    },
  }
}
