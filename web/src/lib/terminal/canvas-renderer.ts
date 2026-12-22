/*
 * The canvas renderer: the view and the engine in ./canvas behind the same
 * interface as xterm.js. Chosen by `terminal.renderer` (renderer.ts); only
 * then is any of this downloaded.
 *
 * What renderer.ts works around in xterm.js has no counterpart here, because
 * the view was written against those defects: a composition is sent once
 * (GDK-1095), a wide character fills two cells whatever the font's advance
 * (GDK-1597), box glyphs meet between rows (GDK-1043), and a link is looked up
 * again when the row under a resting pointer changes (GDK-1172).
 */

import { cellText, loadEngine, TerminalView, type EngineModule } from './canvas/view'
import wasmUrl from './canvas/rattle-vt.wasm?url'
import { findIssueKeyMatches } from './issue-links'
import { watchChromeVars } from './protocol'
import {
  chromeTheme,
  exposeTerm,
  fontFamily,
  isAppChord,
  terminalFontSize,
  type BehaviorTerminalRenderer,
  type TermHook,
} from './renderer'

let engine: Promise<EngineModule> | null = null

/** Downloaded and compiled once. A failure is not kept, so the next pane tries again. */
function engineModule(): Promise<EngineModule> {
  engine ??= loadEngine(wasmUrl).catch((err: unknown) => {
    engine = null
    throw err
  })
  return engine
}

export async function createCanvasRenderer(): Promise<BehaviorTerminalRenderer> {
  const module = await engineModule()
  const encoder = new TextEncoder()
  let dataCb: ((bytes: Uint8Array) => void) | null = null
  let resizeCb: ((cols: number, rows: number) => void) | null = null
  let chromeWatch: { stop(): void } | null = null

  const view = new TerminalView(
    module,
    { fontFamily: fontFamily(), fontSize: terminalFontSize(), theme: chromeTheme() },
    {
      data: (text) => dataCb?.(encoder.encode(text)),
      resize: (cols, rows) => resizeCb?.(cols, rows),
      key: (ev) => !isAppChord(ev),
      // A program names the target, and its text can say something else. So the
      // address is shown first, which is what xterm.js does as well.
      hyperlink: (uri, { hadFocus }) => {
        if (!hadFocus || !/^https?:\/\//i.test(uri)) return
        if (window.confirm(uri)) window.open(uri, '_blank', 'noopener')
      },
      failure: (err) => console.error('gadak: the terminal engine failed and started again', err),
    },
  )
  exposeTerm(hook(view))

  return {
    name: 'canvas',
    get cols() {
      return view.cols
    },
    get rows() {
      return view.rows
    },
    applyBehavior(b) {
      view.setScrollback(b.scrollback)
      view.setCursor({ cursorBlink: b.cursorBlink })
    },
    metrics: () => ({
      cols: view.cols,
      rows: view.rows,
      cellWidth: view.cell.width,
      screenWidth: view.screen.getBoundingClientRect().width,
    }),
    reset: () => view.reset(),
    registerIssueLinks: ({ projects, open }) =>
      view.addLinks((text) =>
        findIssueKeyMatches(text, projects()).map((m) => ({
          start: m.start,
          end: m.end,
          // The focus click is not a link click (GDK-1186).
          activate: ({ hadFocus }) => {
            if (hadFocus) open(m.key)
          },
        })),
      ),
    open(host) {
      host.setAttribute('data-gadak-editable', '')
      host.style.height = '100%'
      host.style.width = '100%'
      host.append(view.element)
      // The dock has a palette of its own (GDK-1357), so the tokens are the host's.
      view.setTheme(chromeTheme(host))
      chromeWatch?.stop()
      chromeWatch = watchChromeVars(
        () => JSON.stringify(chromeTheme(host)),
        () => view.setTheme(chromeTheme(host)),
      )
    },
    write: (data) => view.write(data),
    onData(cb) {
      dataCb = cb
    },
    onResize(cb) {
      resizeCb = cb
    },
    fit: () => view.fit(),
    focus: () => view.focus(),
    cursorKeyMode: () => (view.info.modes.applicationCursor ? 'application' : 'normal'),
    dispose() {
      chromeWatch?.stop()
      view.dispose()
      exposeTerm(undefined)
    },
  }
}

type CanvasHook = TermHook & {
  name: 'canvas'
  view: TerminalView
  write(data: string, done?: () => void): void
  /** What a cell of the frame that is on the screen has, '' behind a wide character. */
  textAt(row: number, col: number): string
}

/** The part of xterm's API that the specs read, from the view. */
function hook(view: TerminalView): CanvasHook {
  const rowAt = (y: number) => view.engine.read(y - view.info.history)
  return {
    name: 'canvas',
    view,
    textAt(row, col) {
      const cells = view.engine.row(row)
      return cells ? cellText(cells, col) : ''
    },
    write(data, done) {
      view.write(data)
      done?.()
    },
    get cols() {
      return view.cols
    },
    get rows() {
      return view.rows
    },
    get options() {
      const { scrollback, cursorBlink, theme } = view.settings
      return { scrollback, cursorBlink, theme }
    },
    buffer: {
      active: {
        get length() {
          return view.info.history + view.rows
        },
        get viewportY() {
          return view.info.history - view.info.offset
        },
        get baseY() {
          return view.info.history
        },
        get type() {
          return view.info.modes.alternateScreen ? 'alternate' : 'normal'
        },
        getLine(y) {
          const row = rowAt(y)
          if (!row) return undefined
          let text = ''
          for (let col = 0; col < row.cells.length; col++) text += cellText(row, col)
          return {
            // As xterm has it: the row that goes on, not the one before it.
            isWrapped: rowAt(y - 1)?.wrapped ?? false,
            translateToString: (trimRight) => (trimRight ? text.trimEnd() : text),
          }
        },
      },
    },
  }
}
