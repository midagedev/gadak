/*
 * What the web pane and the phone share of yeoul, our terminal engine: the
 * module, downloaded once, and what the specs read of a live terminal. The
 * phone imports this file, so it stays clear of config, the API and the stores.
 */

import { cellText, loadEngine, type EngineModule, type TerminalView } from './yeoul/view'
import wasmUrl from './yeoul/yeoul.wasm?url'
import type { TerminalAnsiSlot } from './protocol'

let engine: Promise<EngineModule> | null = null

/** Downloaded and compiled once. A failure is not kept, so the next pane tries again. */
export function engineModule(): Promise<EngineModule> {
  engine ??= loadEngine(wasmUrl).catch((err: unknown) => {
    engine = null
    throw err
  })
  return engine
}

/** A live terminal, for the specs. Rows count from the top of the scrollback. */
export type TermHook = {
  view: TerminalView
  write(data: string, done?: () => void): void
  /** What a cell of the frame that is on the screen has, '' behind a wide character. */
  textAt(row: number, col: number): string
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
  /** The live settings (GDK-896 R2). */
  options: {
    scrollback: number
    cursorBlink: boolean
    fontSize: number
    /** What the pane is painted in, so a test can ask rather than screenshot it (GDK-1156). */
    theme: {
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
    /** The live terminal, tests only (GDK-864). */
    __gadakTerm?: TermHook
  }
}

export function exposeTerm(view: TerminalView | undefined): void {
  if (typeof window === 'undefined') return
  if (view) window.__gadakTerm = hook(view)
  else delete window.__gadakTerm
}

function hook(view: TerminalView): TermHook {
  const rowAt = (y: number) => view.engine.read(y - view.info.history)
  return {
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
      const { scrollback, cursorBlink, fontSize, theme } = view.settings
      return { scrollback, cursorBlink, fontSize, theme }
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
            // The row that goes on, not the one before it.
            isWrapped: rowAt(y - 1)?.wrapped ?? false,
            translateToString: (trimRight) => (trimRight ? text.trimEnd() : text),
          }
        },
      },
    },
  }
}
