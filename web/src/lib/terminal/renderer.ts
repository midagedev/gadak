/*
 * The terminal pane's renderer (GDK-864): what it promises, and what it reads
 * of the page. yeoul, our own engine, draws it (./yeoul-renderer), and comes
 * through a dynamic import(), so it is not in the main bundle.
 */

/*
 * The renderer contract and the stream decoder live in ./protocol (GDK-865),
 * which the phone imports too. Re-exported here because this is where the web
 * app already looks.
 */
import {
  createUtf8StreamDecoder,
  TERMINAL_ANSI_VARS,
  TERMINAL_CHROME_VARS,
  terminalFontFamily,
  type TerminalAnsiSlot,
} from './protocol'
import type { CursorKeyMode } from './keys'
import type { TerminalRenderer } from './protocol'
export { createUtf8StreamDecoder }
export type { TerminalRenderer }

/** A token as it computes on `scope` — the pane's host once there is one.
 *  The dock re-declares the palette under itself (GDK-1357), so a read off
 *  <html> would give the page's ground, not the dock's. */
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
 * cell measures — a 1px seam at every row boundary — while Menlo joins
 * by overshoot on both engines. --font-mono stays the app-wide face (code
 * chips, tables) where box grids never occur. Kept as a wrapper for the
 * readCssVar default and the name this module's callers already use.
 */
export function fontFamily(read: (name: string) => string = readCssVar): string {
  return terminalFontFamily(read)
}

/** The usual sixteen — the fallback when a token is missing (jsdom, an
 *  older stylesheet), and what the dark palettes declare (GDK-1358). */
const DEFAULT_ANSI: Record<TerminalAnsiSlot, string> = {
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
 *  (GDK-1358 — the usual sixteen are unreadable on paper). Variable names
 *  come from the shared lists in ./protocol (GDK-1109); the fallbacks are
 *  web-owned hexes. */
export function chromeTheme(scope?: Element | null): ChromeTheme {
  const ansi = {} as Record<TerminalAnsiSlot, string>
  for (const slot of Object.keys(TERMINAL_ANSI_VARS) as TerminalAnsiSlot[]) {
    ansi[slot] = cssVar(TERMINAL_ANSI_VARS[slot], DEFAULT_ANSI[slot], scope)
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
 * PTY's ESC, Ctrl+] its GS, Ctrl+O its ^O, so they stay the terminal's.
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
  /** Applies create-session behavior to the live terminal. This lands between the create response and the first
   *  replay byte — nothing is frozen at open. */
  applyBehavior(b: TerminalBehavior): void
  /**
   * The pane's width said three ways, for the debug attribute (GDK-1844).
   *
   * `cols` is what the PTY is told (the pane relays exactly this), and
   * `screenWidth / cellWidth` is what is actually painted. A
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
   * bar writes to the socket directly instead of going through the
   * terminal's keyboard path, so it has to ask. Optional so a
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

/** Rejects when the engine does not load; the pane says so and offers another try. */
export async function createRenderer(): Promise<BehaviorTerminalRenderer> {
  const { createYeoulRenderer } = await import('./yeoul-renderer')
  return createYeoulRenderer()
}
