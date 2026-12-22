/*
 * The web pane's renderer: yeoul, our own terminal engine, with its canvas
 * view (./yeoul). Downloaded when the first pane opens.
 *
 * The view centres a narrow character in its two cells and widens it a little,
 * but which CJK face fits best is the stack's business (GDK-1597).
 */

import { TerminalView } from './yeoul/view'
import { copyText } from '../copy-text'
import { installCjkMetricFaces } from './cjk-metric'
import { findIssueKeyMatches } from './issue-links'
import { watchChromeVars } from './protocol'
import { engineModule, exposeTerm } from './yeoul-shared'
import {
  chromeTheme,
  fontFamily,
  isAppChord,
  terminalFontSize,
  type BehaviorTerminalRenderer,
} from './renderer'

export async function createYeoulRenderer(): Promise<BehaviorTerminalRenderer> {
  const module = await engineModule()
  const encoder = new TextEncoder()
  let dataCb: ((bytes: Uint8Array) => void) | null = null
  let resizeCb: ((cols: number, rows: number) => void) | null = null
  let chromeWatch: { stop(): void } | null = null

  const view = new TerminalView(
    module,
    { fontFamily: installCjkMetricFaces({ stack: fontFamily() }), fontSize: terminalFontSize(), theme: chromeTheme() },
    {
      data: (text) => dataCb?.(encoder.encode(text)),
      resize: (cols, rows) => resizeCb?.(cols, rows),
      key: (ev) => !isAppChord(ev),
      // Anything that is printed can ask for the clipboard, so a program gets it
      // only in the pane that is being used (GDK-2126).
      copy: (text, by) => {
        if (by === 'key' || (document.hasFocus() && view.element.contains(document.activeElement))) void copyText(text)
      },
      // A program names the target, and its text can say something else. So the
      // address is shown first.
      hyperlink: (uri, { hadFocus }) => {
        if (!hadFocus || !/^https?:\/\//i.test(uri)) return
        if (window.confirm(uri)) window.open(uri, '_blank', 'noopener')
      },
      failure: (err) => console.error('gadak: the terminal engine failed and started again', err),
    },
  )
  exposeTerm(view)

  return {
    name: 'yeoul',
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
