// The terminal inside WebAssembly. `web/binding/ABI.md` has the whole interface, and any module that keeps to it will do.
// It needs no shared memory, no threads and no cross-origin isolation.

/** Most bytes that the module takes at once. */
const INPUT = 65536

/** In a cell: the character, or where its cluster is. */
export const CHAR = 0x1fffff
export const WIDE = 1 << 21
export const CONTINUATION = 2 << 21
export const CLUSTER = 1 << 23
/** Numbers for each run: end, foreground, background, underline, attributes and link. */
export const RUN = 5

export const Attr = {
  bold: 1,
  dim: 2,
  italic: 4,
  underline: 8,
  inverse: 16,
  strike: 32,
  hidden: 64,
  double: 128,
  curly: 256,
  dotted: 512,
  dashed: 1024,
  blink: 2048,
  overline: 4096,
} as const
export const ANY_UNDERLINE = 8 | 128 | 256 | 512 | 1024

type Exports = {
  memory: WebAssembly.Memory
} & Record<
  | 'yeoul_new'
  | 'yeoul_input'
  | 'yeoul_feed'
  | 'yeoul_set_name'
  | 'yeoul_set_colors'
  | 'yeoul_set_scrollback'
  | 'yeoul_resize'
  | 'yeoul_reset'
  | 'yeoul_scroll_to'
  | 'yeoul_look'
  | 'yeoul_drawn'
  | 'yeoul_info'
  | 'yeoul_first_row'
  | 'yeoul_palette'
  | 'yeoul_row'
  | 'yeoul_read'
  | 'yeoul_copy'
  | 'yeoul_link'
  | 'yeoul_take_title'
  | 'yeoul_take_copy'
  | 'yeoul_take_replies'
  | 'yeoul_text',
  (...args: number[]) => number
>

/** A row. The lists are windows into the module's memory: any other call can make them invalid. */
export interface RowData {
  cells: Uint32Array
  runs: Uint32Array
  clusters: Uint8Array
  /** The text goes on in the next row. */
  wrapped: boolean
  /** The last cell is only empty because a wide character didn't fit in it. */
  pushed: boolean
  changed: boolean
}

export interface Modes {
  bracketedPaste: boolean
  synchronizedOutput: boolean
  alternateScreen: boolean
  focusReporting: boolean
  mouse: 'none' | 'click' | 'drag' | 'motion'
  mouseEncoding: 'default' | 'utf8' | 'sgr'
  alternateScroll: boolean
  applicationCursor: boolean
  applicationKeypad: boolean
  linefeedNewline: boolean
  modifyOtherKeys: number
  kitty: number
}

/** How the terminal is now, and from `frame` on how it was when `look` last took a frame. */
export interface Info {
  cols: number
  rows: number
  /** Rows in the scrollback of the screen that is shown. */
  history: number
  /** How many of them are below the top of the view. */
  offset: number
  modes: Modes
  cursor: { row: number; col: number }
  bells: number
  frame: {
    cursor: {
      row: number
      col: number
      visible: boolean
      shape: 'host' | 'block' | 'underline' | 'bar'
      blinks: boolean
    }
    offset: number
    alternate: boolean
    paletteChanged: boolean
  }
}

/** What a page downloads once, for any number of terminals. */
export type EngineModule = WebAssembly.Module

export async function loadEngine(source: string | URL | BufferSource): Promise<EngineModule> {
  if (typeof source === 'string' || source instanceof URL) {
    const response = await fetch(source)
    if (!response.ok) throw new Error(`the terminal's module: HTTP ${response.status}`)
    // Not compileStreaming, which insists on a content type that not every server sends.
    source = await response.arrayBuffer()
  }
  return WebAssembly.compile(source)
}

function readModes(bits: number): Modes {
  const on = (at: number) => (bits & (1 << at)) !== 0
  return {
    bracketedPaste: on(0),
    synchronizedOutput: on(1),
    alternateScreen: on(2),
    focusReporting: on(3),
    mouse: on(4) ? 'click' : on(5) ? 'drag' : on(6) ? 'motion' : 'none',
    mouseEncoding: on(7) ? 'sgr' : on(8) ? 'utf8' : 'default',
    alternateScroll: on(9),
    applicationCursor: on(10),
    applicationKeypad: on(11),
    linefeedNewline: on(12),
    modifyOtherKeys: (bits >>> 16) & 3,
    kitty: (bits >>> 24) & 31,
  }
}

const decoder = new TextDecoder()
const encoder = new TextEncoder()

/** One terminal. Each has an instance of its own, so that one can neither run into another nor keep its memory. */
export class Engine {
  readonly #wasm: Exports
  readonly #handle: number
  readonly #input: number
  #bytes: Uint8Array
  #words: Uint32Array

  constructor(module: EngineModule, cols: number, rows: number, scrollback: number) {
    // A module may report a panic before it stops; one that doesn't import this just stops. Either way the caller gets a
    // `RuntimeError`.
    let memory: WebAssembly.Memory | undefined
    const panic = (at: number, length: number) => {
      const text = memory ? decoder.decode(new Uint8Array(memory.buffer, at >>> 0, length >>> 0)) : ''
      throw new WebAssembly.RuntimeError(`the terminal engine: ${text}`)
    }
    this.#wasm = new WebAssembly.Instance(module, { yeoul: { panic } }).exports as Exports
    memory = this.#wasm.memory
    this.#handle = this.#wasm.yeoul_new(cols, rows, scrollback)
    this.#input = this.#wasm.yeoul_input(this.#handle) >>> 0
    this.#bytes = new Uint8Array(this.#wasm.memory.buffer)
    this.#words = new Uint32Array(this.#wasm.memory.buffer)
  }

  /** The memory in use, in bytes. */
  get memory(): number {
    return this.#wasm.memory.buffer.byteLength
  }

  /** Memory that has grown is a new buffer. */
  #refresh(): void {
    if (this.#bytes.buffer !== this.#wasm.memory.buffer) {
      this.#bytes = new Uint8Array(this.#wasm.memory.buffer)
      this.#words = new Uint32Array(this.#wasm.memory.buffer)
    }
  }

  #fill(bytes: Uint8Array): void {
    this.#refresh()
    this.#bytes.set(bytes, this.#input)
  }

  #text(length: number): string {
    if (length <= 0) return ''
    const at = this.#wasm.yeoul_text(this.#handle) >>> 0
    this.#refresh()
    return decoder.decode(this.#bytes.subarray(at, at + length))
  }

  /** Gives output of a program to the terminal. Answers go to `reply` before the rest is read. */
  feed(bytes: Uint8Array, reply: (text: string) => void): void {
    for (let at = 0; at < bytes.length; at += INPUT) {
      const part = bytes.subarray(at, at + INPUT)
      this.#fill(part)
      this.#wasm.yeoul_feed(this.#handle, part.length)
      const answers = this.#text(this.#wasm.yeoul_take_replies(this.#handle))
      if (answers) reply(answers)
    }
  }

  setName(name: string): void {
    const bytes = encoder.encode(name).subarray(0, 256)
    this.#fill(bytes)
    this.#wasm.yeoul_set_name(this.#handle, bytes.length)
  }

  /** 16 colours of the palette, then foreground, background and cursor, as 0xRRGGBB. */
  setColors(colors: number[]): void {
    this.#fill(Uint8Array.from(colors.flatMap((rgb) => [rgb >> 16, (rgb >> 8) & 255, rgb & 255])))
    this.#wasm.yeoul_set_colors(this.#handle)
  }

  setScrollback(rows: number): void {
    this.#wasm.yeoul_set_scrollback(this.#handle, rows)
  }

  resize(cols: number, rows: number): void {
    this.#wasm.yeoul_resize(this.#handle, cols, rows)
  }

  reset(): void {
    this.#wasm.yeoul_reset(this.#handle)
  }

  scrollTo(offset: number): void {
    this.#wasm.yeoul_scroll_to(this.#handle, Math.max(0, offset))
  }

  /** Takes a new frame. False if a program is in the middle of drawing one, unless the caller insists. */
  look(insist: boolean): boolean {
    return this.#wasm.yeoul_look(this.#handle, insist ? 1 : 0) !== 0
  }

  drawn(): void {
    this.#wasm.yeoul_drawn(this.#handle)
  }

  info(): Info {
    const at = this.#wasm.yeoul_info(this.#handle) >>> 2
    this.#refresh()
    const n = this.#words.subarray(at, at + 16)
    return {
      cols: n[0]!,
      rows: n[1]!,
      history: n[2]!,
      offset: n[3]!,
      modes: readModes(n[4]!),
      cursor: { row: n[5]!, col: n[6]! },
      bells: n[7]!,
      frame: {
        cursor: {
          row: n[8]!,
          col: n[9]!,
          visible: n[10] !== 0,
          shape: (['host', 'block', 'underline', 'bar'] as const)[n[11]!] ?? 'host',
          blinks: n[12] !== 0,
        },
        offset: n[13]!,
        alternate: n[14] !== 0,
        paletteChanged: n[15] !== 0,
      },
    }
  }

  /** The number of the oldest row that is kept. A row keeps its number until the width changes. */
  firstRow(): number {
    const part = (high: number) => this.#wasm.yeoul_first_row(this.#handle, high) >>> 0
    return part(1) * 2 ** 32 + part(0)
  }

  /** 256 colours, then foreground, background and cursor. */
  palette(): Uint32Array {
    const at = this.#wasm.yeoul_palette(this.#handle) >>> 2
    this.#refresh()
    return this.#words.slice(at, at + 259)
  }

  #row(at: number): RowData | null {
    if (at === 0) return null
    this.#refresh()
    const words = this.#words
    const n = words.subarray(at >>> 2, (at >>> 2) + 8)
    const list = (address: number, length: number) =>
      words.subarray(address >>> 2, (address >>> 2) + length)
    return {
      cells: list(n[0]!, n[1]!),
      runs: list(n[2]!, n[3]!),
      clusters: this.#bytes.subarray(n[4]!, n[4]! + n[5]!),
      wrapped: (n[6]! & 1) !== 0,
      pushed: (n[6]! & 2) !== 0,
      changed: n[7] !== 0,
    }
  }

  /** A row of the frame. */
  row(at: number): RowData | null {
    return this.#row(this.#wasm.yeoul_row(this.#handle, at))
  }

  /** A row as it is now: `0..rows` are the screen, -1 is the newest one in the scrollback. */
  read(line: number): RowData | null {
    return this.#row(this.#wasm.yeoul_read(this.#handle, line))
  }

  copy(from: [number, number], to: [number, number], block: boolean): string {
    return this.#text(this.#wasm.yeoul_copy(this.#handle, ...from, ...to, block ? 1 : 0))
  }

  /** The target of the hyperlink at a cell, or ''. */
  link(line: number, col: number): string {
    return this.#text(this.#wasm.yeoul_link(this.#handle, line, col))
  }

  /** The title, if there is a new one since the last call. */
  takeTitle(): string | null {
    const length = this.#wasm.yeoul_take_title(this.#handle)
    return length < 0 ? null : this.#text(length)
  }

  /** What the program wants on the clipboard, or '' if nothing since the last call. */
  takeCopy(): string {
    return this.#text(this.#wasm.yeoul_take_copy(this.#handle))
  }
}

/** The text of a cluster. */
export function clusterText(row: RowData, cell: number): string {
  const at = cell & CHAR
  return decoder.decode(row.clusters.subarray(at + 1, at + 1 + row.clusters[at]!))
}

/** The text of a cell, '' for the second half of a wide one. */
export function cellText(row: RowData, col: number): string {
  const cell = row.cells[col]!
  if (cell & CONTINUATION) return ''
  return cell & CLUSTER ? clusterText(row, cell) : String.fromCodePoint(cell & CHAR)
}
