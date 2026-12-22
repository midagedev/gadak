/*
 * The terminal pane's renderer (GDK-864).
 *
 * yeoul, our own engine (./yeoul-renderer), draws the pane. The xterm.js +
 * fit addon renderer below is what `terminal.renderer` can name instead, and
 * what a pane gets when yeoul does not load. Both come through dynamic
 * import(), so neither is in the main bundle.
 */

/*
 * The renderer contract and the stream decoder moved to ./protocol (GDK-865):
 * the phone imports that module directly, and this one is web-only renderer
 * code (DOM hosts, cssVar, the xterm dynamic import). Re-exported here
 * because this is where the web app already looks.
 */
import {
  createUtf8StreamDecoder,
  TERMINAL_ANSI_VARS,
  TERMINAL_CHROME_VARS,
  terminalFontFamily,
  watchChromeVars,
  type TerminalAnsiSlot,
} from './protocol'
import { getSettings } from '../api'
import { isHostedDemo } from '../config'
import { installCjkMetricFaces } from './cjk-metric'
import type { CursorKeyMode } from './keys'
import type { TerminalRenderer } from './protocol'
import {
  findIssueKeyMatches,
  linkAnswerIsStale,
  nudgeRowOffset,
  paneHeldFocus,
  rowFromPointer,
  type LinkRowAnswer,
} from './issue-links'

export { createUtf8StreamDecoder }
export type { TerminalRenderer }

/** A token as it computes on `scope` — the pane's host once there is one.
 *  The dock re-declares the palette under itself (GDK-1357), so a read off
 *  <html> would hand xterm the page's ground, not the dock's. */
function cssVar(name: string, fallback: string, scope?: Element | null): string {
  if (typeof document === 'undefined') return fallback
  const v = getComputedStyle(scope ?? document.documentElement)
    .getPropertyValue(name)
    .trim()
  return v || fallback
}

/**
 * The terminal's font stack, resolved by protocol.ts's terminalFontFamily
 * (GDK-1528) — the one owner, shared with the phone renderer. The stack
 * comes from a token of its own (GDK-1043): WebKit resolves ui-monospace to
 * SF Mono, whose box-glyph ink (15.31css at 13px) undershoots the 16css
 * cell xterm derives — a 1px seam at every row boundary — while Menlo joins
 * by overshoot on both engines. --font-mono stays the app-wide face (code
 * chips, tables) where box grids never occur. Kept as a wrapper for the
 * readCssVar default and the name this module's callers already use.
 */
export function fontFamily(read: (name: string) => string = readCssVar): string {
  return terminalFontFamily(read)
}

/** xterm's own sixteen — the fallback when a token is missing (jsdom, an
 *  older stylesheet), and what the dark palettes declare (GDK-1358). */
const XTERM_DEFAULT_ANSI: Record<TerminalAnsiSlot, string> = {
  black: '#2e3436',
  red: '#cc0000',
  green: '#4e9a06',
  yellow: '#c4a000',
  blue: '#3465a4',
  magenta: '#75507b',
  cyan: '#06989a',
  white: '#d3d7cf',
  brightBlack: '#555753',
  brightRed: '#ef2929',
  brightGreen: '#8ae234',
  brightYellow: '#fce94f',
  brightBlue: '#729fcf',
  brightMagenta: '#ad7fa8',
  brightCyan: '#34e2e2',
  brightWhite: '#eeeeec',
}

type ChromeTheme = {
  background: string
  foreground: string
  cursor: string
  cursorAccent: string
  selectionBackground: string
} & Record<TerminalAnsiSlot, string>

/** The five chrome slots plus the sixteen ANSI slots, every one read from a
 *  token so the palette that owns the ground also owns the ink on it
 *  (GDK-1358 — xterm's defaults are unreadable on paper). Variable names
 *  come from the shared lists in ./protocol (GDK-1109); the fallbacks are
 *  web-owned hexes. */
export function chromeTheme(scope?: Element | null): ChromeTheme {
  const ansi = {} as Record<TerminalAnsiSlot, string>
  for (const slot of Object.keys(TERMINAL_ANSI_VARS) as TerminalAnsiSlot[]) {
    ansi[slot] = cssVar(TERMINAL_ANSI_VARS[slot], XTERM_DEFAULT_ANSI[slot], scope)
  }
  return {
    background: cssVar(TERMINAL_CHROME_VARS.background, '#f4efe4', scope),
    foreground: cssVar(TERMINAL_CHROME_VARS.foreground, '#1c1812', scope),
    cursor: cssVar(TERMINAL_CHROME_VARS.cursor, '#2a4159', scope),
    cursorAccent: cssVar(TERMINAL_CHROME_VARS.cursorAccent, '#f4efe4', scope),
    selectionBackground: cssVar(TERMINAL_CHROME_VARS.selectionBackground, '#cfc0a4', scope),
    ...ansi,
  }
}

/*
 * The keys that must escape the VT and reach the app (GDK-864 Ctrl+`, then
 * GDK-1250's four Ctrl+Shift chords). One function, both halves read it:
 * this is the door, lib/commands.ts's registry is where those chords go.
 *
 * The Shift chords match on ev.code — the physical key — because with Shift
 * held ev.key is whatever the layout prints on it ('[' becomes '{' on a US
 * layout and something else on every other one), and the binding is to the
 * key, not the glyph. Their shiftless forms are not app keys: Ctrl+[ is the
 * PTY's ESC, Ctrl+] its GS, Ctrl+O its ^O, so they stay xterm's to process.
 */
export function isAppChord(ev: KeyboardEvent): boolean {
  if (!ev.ctrlKey || ev.metaKey || ev.altKey) return false
  if (ev.shiftKey) {
    return (
      ev.code === 'BracketLeft' ||
      ev.code === 'BracketRight' ||
      ev.code === 'Backquote' ||
      ev.code === 'KeyO'
    )
  }
  return ev.key === '`' || ev.code === 'Backquote'
}

/*
 * GDK-1095: a key that arrives with a real keyCode while an IME composition
 * is open — Backspace, a Ctrl+letter chord, an arrow — makes xterm 6.0.0's
 * CompositionHelper send the composed text twice: the keydown path
 * finalizes and sends without recording what it sent, and compositionend
 * then resends the whole buffer (measured: Ctrl+A during 한글 composition
 * writes the syllable to the PTY twice). Enter is the one upstream-guarded
 * key (its CR branch clears the textarea), and ordinary IME keystrokes
 * arrive as keyCode 229, which xterm already ignores. Everything else is
 * blocked before xterm processes it — the custom key handler runs ahead of
 * CompositionHelper.keydown — so the IME keeps owning those keys and the
 * composition is sent exactly once, by compositionend.
 */
export function stealsFromComposition(ev: KeyboardEvent): boolean {
  return ev.type === 'keydown' && ev.isComposing && ev.keyCode !== 229 && ev.keyCode !== 13
}

export type TermHook = {
  buffer: {
    active: {
      length: number
      viewportY: number
      baseY: number
      type: 'normal' | 'alternate'
      getLine(
        y: number,
      ): { translateToString(trimRight?: boolean): string; isWrapped: boolean } | undefined
    }
  }
  cols: number
  rows: number
  /** Live xterm options — the behavior seam's readback (GDK-896 R2).
   *  Optional like xterm's own ITerminalOptions; a set option is always
   *  materialized by the time a test reads it back. */
  options: {
    scrollback?: number
    cursorBlink?: boolean
    /** Live chrome, so a test can ask what the pane is actually painted in
     *  rather than screenshot it (GDK-1156). Spelled out slot by slot
     *  rather than as an index signature: xterm's own ITheme has none, and
     *  a Record here would stop the real Terminal from satisfying the hook. */
    theme?: {
      background?: string
      foreground?: string
      cursor?: string
      cursorAccent?: string
      selectionBackground?: string
    } & Partial<Record<TerminalAnsiSlot, string>>
  }
}

declare global {
  interface Window {
    /** Underlying xterm Terminal, tests only (GDK-864). */
    __gadakTerm?: TermHook
  }
}

export function exposeTerm(term: TermHook | undefined): void {
  if (typeof window === 'undefined') return
  if (term) window.__gadakTerm = term
  else delete window.__gadakTerm
}

/**
 * The terminal's text size, from the token so a person or an agent can set
 * it the way they set every other dimension in this app
 * (`gadak config set ui.tokens.type.terminal 15px` — GDK-853; it merges that
 * one key, so the rest of the ladder survives). It defaults to the body
 * baseline, so an untouched install has one text size.
 *
 * Read at renderer creation: a token change lands on the next open, not
 * mid-session. Live re-fit is a follow-up, not a promise made here.
 */
export function terminalFontSize(read: (name: string) => string = readCssVar): number {
  const px = Number.parseFloat(read('--text-terminal'))
  return Number.isFinite(px) && px > 0 ? px : TERMINAL_FONT_SIZE_FALLBACK
}

/** The injectable half, so a node test can ask without a document. */
function readCssVar(name: string): string {
  return cssVar(name, '')
}

/** Only reached when the stylesheet has not loaded; the token owns the value. */
const TERMINAL_FONT_SIZE_FALLBACK = 13

/**
 * Terminal behavior the create response carries (GDK-896 R2). The values
 * live in the Go config (`terminal.scrollback`, `terminal.cursorBlink`);
 * the pane hands them to the renderer the moment it has them — there is no
 * second opinion on this side (fallbacks sit next to the response, in
 * ./session).
 */
export interface TerminalBehavior {
  scrollback: number
  cursorBlink: boolean
}

/** The renderer the pane drives: the shared contract plus the behavior
 *  seam. Mobile's own renderer does not carry it — behavior follows the
 *  create response, which is the web pane's path. */
export type BehaviorTerminalRenderer = TerminalRenderer & {
  /** Applies create-session behavior to the live terminal. xterm takes
   *  options after construction (scrollback reallocates the visible
   *  buffer), so this lands between the create response and the first
   *  replay byte — nothing is frozen at open. */
  applyBehavior(b: TerminalBehavior): void
  /**
   * The pane's width said three ways, for the debug attribute (GDK-1844).
   *
   * `cols` is what the PTY is told (the pane relays exactly this), and
   * `screenWidth / cellWidth` is what the DOM renderer actually paints. A
   * report of "the character at the fold vanished" is first of all a
   * question of which of the three disagrees, and before this there was no
   * way to ask it without a debugger: the 2026-09-15 round had to measure
   * the painted width off a video frame to rule our side out.
   */
  metrics(): { cols: number; rows: number; cellWidth: number; screenWidth: number }
  /** Empties the screen and the scrollback. The pane calls this when it
   *  switches sessions (GDK-1153): the next session's ring replay is a
   *  complete scrollback of its own, so leaving the previous one above it
   *  would splice two shells into one history. */
  reset(): void
  /**
   * DECCKM as the application currently has it (GDK-1995, GDK-899). The key
   * bar writes to the socket directly instead of going through xterm's
   * keyboard path, so it has to ask — xterm cannot tell it. Optional so a
   * test double that only implements what it renders keeps compiling; the
   * pane reads 'normal' when there is no answer, exactly as the phone does
   * with no renderer.
   */
  cursorKeyMode?(): CursorKeyMode
  /**
   * Underlines the issue keys in this terminal's output and opens them
   * (GDK-1160). `projects` is asked per line rather than captured, because
   * the mirror's project list arrives after the pane does; `open` is the
   * app's existing verb for showing an issue, not a second router.
   * Returns the disposer.
   */
  registerIssueLinks(opts: {
    projects: () => Iterable<string>
    open: (key: string) => void
  }): () => void
}

function termOptions() {
  return {
    fontSize: terminalFontSize(),
    allowTransparency: false,
    // No scrollback/cursorBlink here: behavior comes from the create
    // response (GDK-896 R2), applied via applyBehavior once the pane knows
    // it — the server is the single owner of those values, not this file.
  }
}

async function createXtermRenderer(): Promise<BehaviorTerminalRenderer> {
  const [{ Terminal }, { FitAddon }] = await Promise.all([
    import('@xterm/xterm'),
    import('@xterm/addon-fit'),
    import('@xterm/xterm/css/xterm.css'),
  ])
  // Constructed before a host exists, so the first theme is the document's;
  // open() replaces it with the host's own computed tokens (GDK-1357).
  let scope: HTMLElement | null = null
  const theme = chromeTheme()
  const term = new Terminal({
    ...termOptions(),
    // GDK-1597: the stack goes through installCjkMetricFaces, which declares
    // the advance-corrected CJK faces for whatever Latin lead this platform
    // resolved and hands back the stack that uses them. Not folded into
    // fontFamily(): that one is pure and jsdom-testable, this one measures
    // and writes to <head>.
    fontFamily: installCjkMetricFaces({ stack: fontFamily() }),
    theme,
    cols: 80,
    rows: 24,
  })
  const fitAddon = new FitAddon()
  term.loadAddon(fitAddon)
  // No WebGL addon. It was tried (2026-08-25) and painted a blank pane in
  // Chromium even with preserveDrawingBuffer:true, so it is not installed
  // either — a dependency nothing imports is dead weight, not a "one-line
  // fallback". To try again: npm i @xterm/addon-webgl, then
  // `term.loadAddon(new WebglAddon(true))`. The DOM renderer paints, and
  // its glyphs match the app's own text at 2×.
  const decoder = createUtf8StreamDecoder()
  const encoder = new TextEncoder()
  let dataCb: ((bytes: Uint8Array) => void) | null = null
  let resizeCb: ((cols: number, rows: number) => void) | null = null
  const unData = term.onData((s) => {
    dataCb?.(encoder.encode(s))
  })
  const unResize = term.onResize(({ cols, rows }) => {
    resizeCb?.(cols, rows)
  })
  // false means "do not process" — an app chord must escape the VT and reach
  // the app's own handler, and a composition-stealing key (GDK-1095) must
  // stay with the IME.
  term.attachCustomKeyEventHandler((ev) => !isAppChord(ev) && !stealsFromComposition(ev))
  // GDK-1156: the chrome follows the theme for the life of the pane, not
  // just at construction. xterm takes a whole theme object at runtime, so
  // this is a replace, not a patch — chrome and ANSI slots alike, since
  // GDK-1358 made the sixteen tokens too.
  // Created in open(), once the pane's host exists: the tokens are read
  // off that host (GDK-1357), so a watcher built here would seed its
  // baseline from <html> and drop the first real change as "no change" —
  // the v0.19 shape needed a sync() re-seed to paper over exactly that.
  let chromeWatch: { stop(): void } | null = null
  // Exposed from creation, not open(): the hook mirrors the live terminal,
  // which exists before a host does (unit tests applyBehavior with no DOM).
  exposeTerm(term)

  return {
    name: 'xterm',
    get cols() {
      return term.cols
    },
    get rows() {
      return term.rows
    },
    applyBehavior(b: TerminalBehavior) {
      term.options.scrollback = b.scrollback
      term.options.cursorBlink = b.cursorBlink
    },
    metrics() {
      // The cell size lives on the render service, which is internal API —
      // read defensively so a version bump degrades to zeros rather than
      // throwing inside a resize. The screen element is the painted grid
      // (cols x cellWidth); term.element is the whole pane, which open()
      // stretches to 100% and is therefore wider on purpose.
      const core = (term as unknown as { _core?: { _renderService?: { dimensions?: unknown } } })
        ._core
      const dims = core?._renderService?.dimensions as
        | { css?: { cell?: { width?: number } } }
        | undefined
      const cellWidth = dims?.css?.cell?.width ?? 0
      const screen = term.element?.querySelector('.xterm-screen') as HTMLElement | null
      return {
        cols: term.cols,
        rows: term.rows,
        cellWidth,
        screenWidth: screen?.getBoundingClientRect().width ?? 0,
      }
    },
    reset() {
      term.reset()
      term.clear()
    },
    /*
     * One provider, asked per line. xterm hands the provider a 1-based
     * buffer line number and expects 1-based inclusive x coordinates back
     * — the same convention @xterm/addon-web-links works in, which is why
     * this needs no addon of its own: registerLinkProvider is core API.
     *
     * Single line, no wrap stitching: a key broken across a wrap is not
     * offered rather than guessed at. `activate` runs the app's own open
     * verb; there is no second route to an issue in this app and this does
     * not add one.
     */
    registerIssueLinks({ projects, open }) {
      // Every answer is remembered against its buffer line so the render
      // hook below can tell when xterm is holding a stale one (GDK-1172).
      let answered: LinkRowAnswer | null = null
      /*
       * GDK-1186 — did the pane already hold the keyboard when this gesture
       * started? Recorded at mousedown and read back in `activate`, because
       * by the time xterm fires that (mouseup) this very click has moved the
       * focus the answer depends on. The listener is registered in the
       * capture phase on the terminal's own root, which is the one place
       * that sees the press before any of xterm's handlers — including the
       * one that focuses its helper textarea. `false` until the first press
       * of the pane's life, which is exactly right: nothing has focused it
       * yet. The rule itself is issue-links.paneHeldFocus.
       */
      let focusHeldAtPress = false
      const onPress = () => {
        focusHeldAtPress = paneHeldFocus(
          term.element ?? null,
          typeof document === 'undefined' ? null : document.activeElement,
        )
      }
      term.element?.addEventListener('mousedown', onPress, true)
      const disposable = term.registerLinkProvider({
        provideLinks(bufferLineNumber, callback) {
          const line = term.buffer.active.getLine(bufferLineNumber - 1)
          const text = line?.translateToString(true) ?? ''
          answered = { y: bufferLineNumber, text }
          if (!text) {
            callback(undefined)
            return
          }
          const matches = findIssueKeyMatches(text, projects())
          if (matches.length === 0) {
            callback(undefined)
            return
          }
          callback(
            matches.map((m) => ({
              text: m.key,
              range: {
                start: { x: m.start + 1, y: bufferLineNumber },
                end: { x: m.end, y: bufferLineNumber },
              },
              // The focus click is not a link click (GDK-1186). Refusing
              // here rather than withholding the link keeps the underline
              // and the pointer cursor honest: the key IS a link, and the
              // next click — the pane now holds the keyboard — opens it.
              activate: () => {
                if (!focusHeldAtPress) return
                open(m.key)
              },
            })),
          )
        },
      })
      /*
       * GDK-1172 — a key printed on the row the pointer is resting on is
       * not clickable until the pointer leaves the row. xterm 6.0.0's
       * Linkifier keeps a provider's answer for as long as the pointer stays
       * on the line (_handleHover takes the cached branch when position.y
       * equals _activeLine), and only a link that was *found* subscribes to
       * viewport changes — a cached "no links" outlives the line it was
       * true of. Measured 2026-08-30 under the CI runner's shell: the focus
       * click parks the pointer on an empty row, the key lands on it, the
       * click opens nothing for 20s (e2e/terminal-strip.spec.ts).
       *
       * There is no public invalidation, but the cache keys on the
       * pointer's cell: a mousemove through a neighbouring row and back at
       * the pointer makes the next hover a fresh ask. Done only when the
       * line under the pointer changed since it was answered, so idle
       * output and a moving pointer cost nothing. Real pointer positions
       * only — the two synthetic moves must not become the pointer.
       */
      const el = term.element
      const screen = () => el?.querySelector<HTMLElement>('.xterm-screen') ?? null
      let pointer: { x: number; y: number } | null = null
      const onMove = (ev: MouseEvent) => {
        if (ev.isTrusted) pointer = { x: ev.clientX, y: ev.clientY }
      }
      const onLeave = () => {
        pointer = null
      }
      el?.addEventListener('mousemove', onMove)
      el?.addEventListener('mouseleave', onLeave)
      const unRender = term.onRender(({ start, end }) => {
        if (!pointer || !answered) return
        const s = screen()
        if (!s) return
        const rect = s.getBoundingClientRect()
        const row = rowFromPointer(pointer.y, rect.top, rect.height, term.rows)
        if (row === null || row < start || row > end) return
        const y = term.buffer.active.viewportY + row + 1
        const text = term.buffer.active.getLine(y - 1)?.translateToString(true) ?? ''
        if (!linkAnswerIsStale(answered, y, text)) return
        const step = nudgeRowOffset(row, term.rows)
        if (step === 0) return
        const cell = rect.height / term.rows
        for (const clientY of [pointer.y + step * cell, pointer.y]) {
          s.dispatchEvent(
            new MouseEvent('mousemove', { clientX: pointer.x, clientY, bubbles: true }),
          )
        }
      })
      return () => {
        unRender.dispose()
        el?.removeEventListener('mousemove', onMove)
        el?.removeEventListener('mouseleave', onLeave)
        term.element?.removeEventListener('mousedown', onPress, true)
        disposable.dispose()
      }
    },
    open(host: HTMLElement) {
      host.setAttribute('data-gadak-editable', '')
      host.style.height = '100%'
      host.style.width = '100%'
      term.open(host)
      scope = host
      term.options.theme = chromeTheme(scope)
      chromeWatch?.stop()
      chromeWatch = watchChromeVars(
        () => JSON.stringify(chromeTheme(scope)),
        () => {
          term.options.theme = chromeTheme(scope)
        },
      )
      if (term.element) {
        term.element.style.height = '100%'
        term.element.style.width = '100%'
      }
    },
    write(data: Uint8Array | string) {
      term.write(decoder.push(data))
    },
    onData(cb) {
      dataCb = cb
    },
    onResize(cb) {
      resizeCb = cb
    },
    fit() {
      fitAddon.fit()
    },
    focus() {
      term.focus()
    },
    cursorKeyMode() {
      // Optional-chained on purpose, the phone renderer's own wording: a
      // test double that only implements what it renders reads 'normal'.
      return term.modes?.applicationCursorKeysMode ? 'application' : 'normal'
    },
    dispose() {
      chromeWatch?.stop()
      unData.dispose()
      unResize.dispose()
      fitAddon.dispose()
      term.dispose()
      exposeTerm(undefined)
    },
  }
}

/** Settings leave the default out (DefaultTerminalRenderer, internal/config). */
const DEFAULT_RENDERER = 'yeoul'

/** How long an unanswered settings request may hold a pane back. */
const RENDERER_ANSWER_MS = 2000

/**
 * What `terminal.renderer` says, asked each time a pane opens, so that a
 * change applies to the next one. No answer means the default: which renderer
 * draws is never a reason for a pane not to open.
 */
async function configuredRenderer(): Promise<string> {
  if (typeof document === 'undefined' || isHostedDemo()) return DEFAULT_RENDERER
  const late = new Promise<null>((done) => setTimeout(() => done(null), RENDERER_ANSWER_MS))
  const settings = await Promise.race([getSettings().catch(() => null), late])
  return settings?.terminal?.renderer ?? DEFAULT_RENDERER
}

export async function createRenderer(): Promise<BehaviorTerminalRenderer> {
  if ((await configuredRenderer()) !== 'xterm') {
    const { createYeoulRenderer } = await import('./yeoul-renderer')
    try {
      return await createYeoulRenderer()
    } catch (err) {
      console.error('gadak: the yeoul terminal did not load, using xterm.js', err)
    }
  }
  return createXtermRenderer()
}
