// A terminal in an element of a page.

import { Engine, cellText, type EngineModule, type Info, type RowData } from './engine'
import { Metrics } from './font'
import { TextInput } from './input'
import { encodeKey, encodeMouse, encodePaste } from './keys'
import { readLine, wordAt, type Line } from './lines'
import { Painter, type CursorShape, type Overlay } from './paint'
import { css, readTheme, type Theme } from './theme'

export interface Settings {
  cols: number
  rows: number
  scrollback: number
  /**
   * Keep the canvas in memory and not with the graphics processor. Nothing is read back; it is that WebKit takes longer to
   * show a canvas of the graphics processor than to draw it (`bench/present.mjs`). So this is on in WebKit and off
   * elsewhere, where it made no difference. Only when the view is made.
   */
  canvasInMemory: boolean
  /** A CSS font family, and its size in CSS pixels. */
  fontFamily: string
  fontSize: number
  lineHeight: number
  theme: Theme
  /** For as long as the program doesn't choose. */
  cursorShape: 'block' | 'underline' | 'bar'
  cursorBlink: boolean
  /** Bold text in one of the first eight colours has the bright one. */
  boldIsBright: boolean
  /** On a Mac: Option is Alt and types no special characters. */
  optionIsMeta: boolean
  /** Rows for each notch of a wheel. */
  wheelRows: number
  /**
   * False for a page that brings a field, gestures and a scroll bar of its own, as an app for a phone may: the view draws,
   * and takes no key, pointer or focus. Only when the view is made.
   */
  interactive: boolean
  /** Offers the text to screen readers, as they can't read a canvas. */
  screenReader: boolean
  /** What a program is told that asks for the terminal's name (XTVERSION). */
  hostName: string
  /** The field's name for screen readers. */
  label: string
}

const DEFAULTS: Settings = {
  cols: 80,
  rows: 24,
  scrollback: 5000,
  canvasInMemory: typeof navigator !== 'undefined' && /^Apple/.test(navigator.vendor),
  fontFamily: 'monospace',
  fontSize: 13,
  lineHeight: 1,
  theme: {},
  cursorShape: 'block',
  cursorBlink: false,
  boldIsBright: true,
  optionIsMeta: false,
  wheelRows: 3,
  interactive: true,
  screenReader: false,
  hostName: 'yeoul',
  label: 'Terminal',
}

export interface LinkEvent {
  event: MouseEvent
  /** Whether the terminal had the focus before this click. */
  hadFocus: boolean
}

/** A part of a line that can be clicked. `start` and `end` are indexes into its text. */
export interface Link {
  start: number
  end: number
  activate(event: LinkEvent): void
}

/** Finds links in a line of output. The line is whole even if it takes several rows. */
export type LinkProvider = (text: string) => Link[]

export interface Handlers {
  /** What the program gets: keys, pastes, mouse reports and answers. */
  data?(text: string): void
  resize?(cols: number, rows: number): void
  title?(title: string): void
  bell?(): void
  /**
   * Text for the clipboard. `program`: by OSC 52, which anything that is printed can have, so look at who has the focus.
   * `key`: the selection, by Ctrl+Shift+C. Without this handler the first goes nowhere and the second to the browser.
   */
  copy?(text: string, by: 'program' | 'key'): void
  selection?(): void
  /** A hyperlink of the program was clicked. Nothing about its target was checked. */
  hyperlink?(uri: string, event: LinkEvent): void
  /** Runs before a key is looked at. False leaves the key to the page. */
  key?(event: KeyboardEvent): boolean
  /** After each time something was drawn. */
  paint?(): void
  /** The engine failed. The terminal goes on with an empty screen. */
  failure?(error: unknown): void
}

interface Point {
  /** The row's number, which stays the same while others come and go. */
  row: number
  col: number
}

interface Selection {
  from: Point
  to: Point
  block: boolean
}

/** A link that the pointer is on: its cells, and what it does. */
interface Hover {
  row: number
  rows: number
  /** Cells from the start of `row`, the end not included. */
  start: number
  end: number
  activate(event: LinkEvent): void
}

/** Programs that start to draw (mode 2026) and don't finish are waited for this long. */
const LONGEST_UPDATE = 1000
/** How long a composition stays at the cursor after it was sent, if no output comes. */
const ECHO = 120
const BLINK = 530

type Listen = (
  target: EventTarget,
  name: string,
  listener: (event: never) => void,
  options?: AddEventListenerOptions,
) => void

const encoder = new TextEncoder()

export class TerminalView {
  readonly element: HTMLDivElement
  readonly settings: Settings
  readonly #on: Handlers
  readonly #module: EngineModule
  readonly #canvas: HTMLCanvasElement
  readonly #context: CanvasRenderingContext2D
  readonly #field: HTMLTextAreaElement
  readonly #thumb: HTMLDivElement
  readonly #input: TextInput
  readonly #painter: Painter
  readonly #mac: boolean
  readonly #cleanups: (() => void)[] = []
  #engine: Engine
  #info: Info
  #providers: LinkProvider[] = []
  #disposed = false

  #frame = 0
  #ratio = 0
  /** Rows to draw again although their cells are the same. */
  #stale = new Set<number>()
  #allStale = true
  /** The number of the first row of the frame. */
  #top = 0
  #updateStarted = 0
  #updateTimer: ReturnType<typeof setTimeout> | undefined
  #insist = false

  #focused = false
  #cursorRow = -1
  #cursorKey = ''
  #blinkOn = true
  #blinkTimer: ReturnType<typeof setInterval> | undefined

  #draft = ''
  #echo = ''
  #echoTimer: ReturnType<typeof setTimeout> | undefined

  #selection: Selection | null = null
  #drag: { mode: 'cell' | 'word' | 'line'; anchor: [Point, Point]; block: boolean; moved: boolean } | null = null
  #dragPointer: MouseEvent | null = null
  #dragTimer: ReturnType<typeof setInterval> | undefined
  /** WebKit on Linux: a click pasted the selected text, but its `paste` event tells of the clipboard. */
  #pastesSelection = false
  /** The button that the program was told is down, and the cell of the last report. */
  #button = -1
  #reported = ''
  #pointer: { x: number; y: number } | null = null
  #hover: Hover | null = null
  #hadFocus = false
  #press: { x: number; y: number } | null = null
  /** Part of a row that the wheel or a finger has moved. */
  #scrolled = 0
  #touch: { id: number; y: number; at: number; speed: number; moved: boolean } | null = null
  #glide = 0

  #reader: { rows: HTMLDivElement; live: HTMLDivElement; told: number; timer: ReturnType<typeof setTimeout> | undefined } | null =
    null

  constructor(module: EngineModule, settings: Partial<Settings> = {}, handlers: Handlers = {}) {
    this.settings = { ...DEFAULTS, ...settings }
    this.#on = handlers
    this.#module = module
    this.#mac = /Mac|iP(hone|ad|od)/.test(navigator.platform)

    const root = (this.element = document.createElement('div'))
    root.className = 'yeoul'
    root.style.cssText = 'position:relative;overflow:hidden;width:100%;height:100%;box-sizing:border-box;cursor:text;user-select:none;-webkit-user-select:none;touch-action:pinch-zoom'
    const canvas = (this.#canvas = document.createElement('canvas'))
    canvas.className = 'yeoul-screen'
    canvas.setAttribute('aria-hidden', 'true')
    canvas.style.cssText = 'display:block'
    this.#context = canvas.getContext('2d', {
      alpha: false,
      willReadFrequently: this.settings.canvasInMemory,
    })!
    const field = (this.#field = document.createElement('textarea'))
    field.className = 'yeoul-input'
    for (const [name, value] of Object.entries({
      'aria-label': this.settings.label,
      'aria-multiline': 'false',
      autocapitalize: 'off',
      autocomplete: 'off',
      autocorrect: 'off',
      spellcheck: 'false',
      tabindex: '0',
      wrap: 'off',
      'data-gramm': 'false',
    })) field.setAttribute(name, value)
    // It lies at the cursor, because that is where input methods show their candidates. It is as high as a row, as iOS
    // doesn't compose in a field of one pixel. It isn't seen, and the pointer goes through it.
    field.style.cssText = 'position:absolute;margin:0;padding:0;border:0;outline:0;resize:none;overflow:hidden;opacity:0;pointer-events:none;white-space:pre;background:transparent;z-index:1'
    const thumb = (this.#thumb = document.createElement('div'))
    thumb.className = 'yeoul-thumb'
    thumb.style.cssText = 'position:absolute;top:0;right:2px;width:6px;border-radius:3px;opacity:0;transition:opacity .2s;z-index:2;cursor:default'
    root.append(canvas)
    if (this.settings.interactive) root.append(field, thumb)
    else root.style.cursor = root.style.touchAction = ''

    this.#ratio = devicePixelRatio || 1
    this.#painter = new Painter(this.#context, this.#measure(), readTheme(this.settings.theme))
    this.#painter.boldIsBright = this.settings.boldIsBright
    this.#engine = this.#makeEngine(this.settings.cols, this.settings.rows)
    this.#info = this.#engine.info()
    this.#input = new TextInput(field, {
      send: (data) => this.#type(data),
      draft: (text, sent) => this.#compose(text, sent),
      key: (event) => this.#key(event),
    })
    this.#listen()
    this.setScreenReader(this.settings.screenReader)
    this.#resizeCanvas()
    this.#schedule()
  }

  // The engine.

  #makeEngine(cols: number, rows: number): Engine {
    const engine = new Engine(this.#module, cols, rows, this.settings.scrollback)
    engine.setName(this.settings.hostName)
    engine.setColors(this.#painter.colors.host)
    return engine
  }

  /** Runs what needs the engine. If the engine fails, there is a new one: its memory can't be trusted after a panic. */
  #guard<T>(run: () => T): T | undefined {
    try {
      return run()
    } catch (error) {
      if (!(error instanceof WebAssembly.RuntimeError)) throw error
      this.#engine = this.#makeEngine(this.#info.cols, this.#info.rows)
      this.#info = this.#engine.info()
      this.#selection = null
      this.#hover = null
      this.#allStale = true
      this.#schedule()
      this.#on.failure?.(error)
      return undefined
    }
  }

  get cols(): number {
    return this.#info.cols
  }

  get rows(): number {
    return this.#info.rows
  }

  get info(): Info {
    return this.#info
  }

  get focused(): boolean {
    return this.#focused
  }

  /** The compiled engine, for another view. */
  get module(): EngineModule {
    return this.#module
  }

  /** For reading rows. */
  get engine(): Engine {
    return this.#engine
  }

  /** The size of a cell in CSS pixels. */
  get cell(): { width: number; height: number } {
    const { cellWidth, cellHeight } = this.#painter.metrics
    return { width: cellWidth / this.#ratio, height: cellHeight / this.#ratio }
  }

  get screen(): HTMLCanvasElement {
    return this.#canvas
  }

  /** Output of the program. It is in the terminal when this returns, and on the page with the next frame. */
  write(data: Uint8Array | string): void {
    if (this.#disposed) return
    const bytes = typeof data === 'string' ? encoder.encode(data) : data
    const before = this.#info.modes.alternateScreen
    this.#guard(() => {
      this.#engine.feed(bytes, (reply) => this.#on.data?.(reply))
      this.#info = this.#engine.info()
      for (let bell = 0; bell < Math.min(this.#info.bells, 1); bell++) this.#on.bell?.()
      const title = this.#engine.takeTitle()
      if (title !== null) this.#on.title?.(title)
      const copied = this.#engine.takeCopy()
      if (copied) this.#on.copy?.(copied, 'program')
    })
    if (this.#info.modes.alternateScreen !== before) this.clearSelection()
    if (this.#echo) this.#endEcho()
    this.#schedule()
  }

  reset(): void {
    this.#engine.reset()
    this.#info = this.#engine.info()
    this.clearSelection()
    this.#hover = null
    this.#allStale = true
    this.#schedule()
  }

  resize(cols: number, rows: number): void {
    cols = Math.max(2, Math.floor(cols))
    rows = Math.max(1, Math.floor(rows))
    const old = this.#info
    if (cols === old.cols && rows === old.rows) return
    this.#guard(() => {
      this.#engine.resize(cols, rows)
      this.#info = this.#engine.info()
    })
    // Rows have other numbers after a change of the width.
    if (cols !== old.cols) this.clearSelection()
    this.#hover = null
    this.#resizeCanvas()
    // Now and not with the next frame, or the page would show an empty canvas for a moment.
    this.#insist = true
    this.#paint()
    this.#on.resize?.(this.#info.cols, this.#info.rows)
  }

  /** The size that fits into the element, or null if the element isn't laid out. */
  proposal(): { cols: number; rows: number } | null {
    const { clientWidth, clientHeight } = this.element
    if (!this.element.isConnected || clientWidth === 0 || clientHeight === 0) return null
    const style = getComputedStyle(this.element)
    const px = (value: string) => Number.parseFloat(value) || 0
    const width = clientWidth - px(style.paddingLeft) - px(style.paddingRight)
    const height = clientHeight - px(style.paddingTop) - px(style.paddingBottom)
    const cell = this.cell
    return {
      cols: Math.max(2, Math.floor(width / cell.width + 0.001)),
      rows: Math.max(1, Math.floor(height / cell.height + 0.001)),
    }
  }

  fit(): void {
    this.#place = null
    this.#checkRatio()
    const size = this.proposal()
    if (size) this.resize(size.cols, size.rows)
    // The element can have changed without another number of cells.
    this.#schedule()
  }

  focus(): void {
    this.#field.focus({ preventScroll: true })
  }

  blur(): void {
    this.#field.blur()
  }

  dispose(): void {
    if (this.#disposed) return
    this.#disposed = true
    cancelAnimationFrame(this.#frame)
    cancelAnimationFrame(this.#glide)
    for (const timer of [this.#updateTimer, this.#echoTimer, this.#reader?.timer]) clearTimeout(timer)
    clearInterval(this.#blinkTimer)
    clearInterval(this.#dragTimer)
    this.#input.dispose()
    for (const cleanup of this.#cleanups) cleanup()
    this.element.remove()
  }

  // Settings.

  setTheme(theme: Theme): void {
    this.settings.theme = theme
    this.#painter.colors = readTheme(theme)
    this.#engine.setColors(this.#painter.colors.host)
    this.#allStale = true
    this.#schedule()
  }

  setFont(font: Partial<Pick<Settings, 'fontFamily' | 'fontSize' | 'lineHeight'>>): void {
    Object.assign(this.settings, font)
    this.#remeasure()
  }

  setScrollback(rows: number): void {
    this.settings.scrollback = rows
    this.#engine.setScrollback(rows)
    this.#info = this.#engine.info()
    this.#schedule()
  }

  setCursor(cursor: Partial<Pick<Settings, 'cursorShape' | 'cursorBlink'>>): void {
    Object.assign(this.settings, cursor)
    this.#schedule()
  }

  setScreenReader(on: boolean): void {
    this.settings.screenReader = on
    if (on === (this.#reader !== null)) return
    if (!on) {
      clearTimeout(this.#reader?.timer)
      this.#reader?.rows.remove()
      this.#reader?.live.remove()
      this.#reader = null
      return
    }
    const hidden = 'position:absolute;left:0;top:0;width:100%;height:100%;overflow:hidden;opacity:0;pointer-events:none;white-space:pre;z-index:-1'
    const rows = document.createElement('div')
    rows.setAttribute('role', 'list')
    rows.className = 'yeoul-rows'
    rows.style.cssText = hidden
    const live = document.createElement('div')
    live.setAttribute('role', 'log')
    live.setAttribute('aria-live', 'polite')
    live.className = 'yeoul-live'
    live.style.cssText = hidden
    this.element.append(rows, live)
    this.#reader = { rows, live, told: this.#numberOf(this.#info.cursor.row), timer: undefined }
    this.#allStale = true
    this.#schedule()
  }

  #measure(): Metrics {
    const { fontFamily: family, fontSize: size, lineHeight } = this.settings
    return new Metrics(this.#context, { family, size, lineHeight }, this.#ratio)
  }

  #remeasure(): void {
    this.#painter.metrics = this.#measure()
    this.#resizeCanvas()
    // The same frame in another size. It isn't a reason to show what a program has only half drawn.
    this.#paint()
  }

  #checkRatio(): void {
    const ratio = devicePixelRatio || 1
    if (ratio === this.#ratio) return
    this.#ratio = ratio
    this.#remeasure()
  }

  #resizeCanvas(): void {
    const { cellWidth, cellHeight } = this.#painter.metrics
    const [width, height] = [this.#info.cols * cellWidth, this.#info.rows * cellHeight]
    if (this.#canvas.width !== width || this.#canvas.height !== height) {
      this.#canvas.width = width
      this.#canvas.height = height
    }
    this.#canvas.style.width = `${width / this.#ratio}px`
    this.#canvas.style.height = `${height / this.#ratio}px`
    this.#painter.forget()
    this.#place = null
    this.#allStale = true
  }

  // Drawing.

  #schedule(): void {
    if (this.#frame || this.#disposed) return
    this.#frame = requestAnimationFrame(() => {
      this.#frame = 0
      this.#paint()
    })
  }

  /** The number of a row that is `row` rows below the top of the screen. */
  #numberOf(row: number): number {
    return this.#engine.firstRow() + this.#info.history + row
  }

  #paint(): void {
    this.#guard(() => this.#draw())
  }

  #draw(): void {
    if (this.#disposed) return
    this.#checkRatio()
    const engine = this.#engine
    if (engine.look(this.#insist)) {
      this.#insist = false
      this.#updateStarted = 0
      clearTimeout(this.#updateTimer)
      this.#info = engine.info()
      const top = engine.firstRow() + this.#info.history - this.#info.frame.offset
      // What was drawn over the cells moves with its rows.
      if (top !== this.#top && (this.#selection || this.#hover)) this.#allStale = true
      this.#top = top
    } else if (!this.#updateStarted) {
      this.#updateStarted = performance.now()
      clearTimeout(this.#updateTimer)
      this.#updateTimer = setTimeout(() => {
        this.#insist = true
        this.#schedule()
      }, LONGEST_UPDATE)
    }
    const { frame, rows } = this.#info
    if (frame.paletteChanged) {
      frame.paletteChanged = false
      this.#painter.palette = engine.palette()
      this.element.style.backgroundColor = css(this.#painter.palette[257]!)
      this.#allStale = true
    }

    const { cursor } = frame
    const text = this.#echo + this.#draft
    const shape = this.#cursorShape()
    const key = `${cursor.row} ${cursor.col} ${shape} ${text}`
    if (key !== this.#cursorKey) {
      this.#stale.add(this.#cursorRow).add(cursor.row)
      this.#cursorKey = key
      this.#cursorRow = cursor.row
    }

    const drawn: number[] = []
    for (let at = 0; at < rows; at++) {
      const row = engine.row(at)
      if (!row) break
      if (!row.changed && !this.#allStale && !this.#stale.has(at)) continue
      drawn.push(at)
      const here = at === cursor.row
      const over: Overlay = {
        selection: this.#selected(at, row.cells.length),
        link: this.#linked(at, row.cells.length),
        cursor: here && shape ? { col: cursor.col, shape } : null,
        draft: here && text ? { col: cursor.col, text } : null,
      }
      this.#painter.row(at, row, over)
      if (this.#reader) this.#read(at, row)
    }
    engine.drawn()
    this.#stale.clear()
    this.#allStale = false

    this.#placeField()
    this.#placeThumb()
    this.#blink()
    if (drawn.length && this.#pointer && !this.#drag) this.#point()
    if (drawn.length) this.#tell()
    this.#on.paint?.()
  }

  #cursorShape(): CursorShape | null {
    const { cursor } = this.#info.frame
    if (!cursor.visible) return null
    if (!this.#focused) return 'outline'
    if (!this.#blinkOn && this.#blinks()) return null
    return cursor.shape === 'host' ? this.settings.cursorShape : cursor.shape
  }

  #blinks(): boolean {
    const { cursor } = this.#info.frame
    const wanted = cursor.shape === 'host' ? this.settings.cursorBlink : cursor.blinks
    return wanted && !matchMedia('(prefers-reduced-motion: reduce)').matches
  }

  #blink(): void {
    const needed = this.#focused && this.#info.frame.cursor.visible && this.#blinks()
    if (needed && this.#blinkTimer === undefined) {
      this.#blinkTimer = setInterval(() => {
        this.#blinkOn = !this.#blinkOn
        this.#schedule()
      }, BLINK)
    } else if (!needed) this.#stopBlinking()
  }

  #stopBlinking(): void {
    clearInterval(this.#blinkTimer)
    this.#blinkTimer = undefined
    this.#blinkOn = true
  }

  /**
   * Where the text starts in the element, and the element's height. Reading them makes the browser lay the page out, so
   * they are kept until `fit` or a new cell size: a frame that reads them after it moved something pays for a layout.
   */
  #place: { x: number; y: number; height: number } | null = null

  #placed(): { x: number; y: number; height: number } {
    if (this.#place) return this.#place
    const place = { x: this.#canvas.offsetLeft, y: this.#canvas.offsetTop, height: this.element.clientHeight }
    // Not before the element is laid out.
    if (place.height > 0) this.#place = place
    return place
  }

  /** What the field's style was made from, as it is only written if it changes. */
  #fieldKey = ''

  #placeField(): void {
    const { cursor } = this.#info.frame
    const { width, height } = this.cell
    const { x, y } = this.#placed()
    const row = Math.min(Math.max(cursor.row, 0), this.#info.rows - 1)
    const left = Math.min(cursor.col, this.#info.cols - 2) * width
    const { fontSize, fontFamily } = this.settings
    const key = [x, y, row, left, width, height, this.#info.cols, fontSize, fontFamily].join(' ')
    if (key === this.#fieldKey) return
    this.#fieldKey = key
    Object.assign(this.#field.style, {
      left: `${x + left}px`,
      top: `${y + row * height}px`,
      width: `${Math.max(2 * width, this.#info.cols * width - left)}px`,
      height: `${height}px`,
      font: `${fontSize}px ${fontFamily}`,
      lineHeight: `${height}px`,
    })
  }

  // Input.

  #type(data: string): void {
    this.clearSelection()
    this.scrollToBottom()
    this.#blinkOn = true
    if (this.#blinkTimer !== undefined) {
      clearInterval(this.#blinkTimer)
      this.#blinkTimer = undefined
    }
    this.#schedule()
    this.#on.data?.(data)
  }

  /** Text as if it was pasted. */
  paste(text: string): void {
    this.#input.settle()
    if (text) this.#type(encodePaste(text, this.#info.modes.bracketedPaste))
  }

  #compose(text: string, sent: string): void {
    if (sent) {
      this.#echo += sent
      clearTimeout(this.#echoTimer)
      this.#echoTimer = setTimeout(() => this.#endEcho(), ECHO)
    }
    if (text) this.scrollToBottom()
    if (text !== this.#draft || sent) this.#schedule()
    this.#draft = text
  }

  #endEcho(): void {
    clearTimeout(this.#echoTimer)
    this.#echo = ''
    this.#schedule()
  }

  #key(event: KeyboardEvent): { send: string } | 'text' | 'none' {
    if (this.#on.key && !this.#on.key(event)) return 'none'
    if (event.type === 'keydown' && this.#ownKey(event)) {
      event.preventDefault()
      return 'none'
    }
    const { shiftKey, ctrlKey, metaKey, altKey, code } = event
    // The browser's own way to paste, which ends in a paste event.
    if (!this.#mac && ctrlKey && shiftKey && !metaKey && !altKey && code === 'KeyV') return 'none'
    if (!this.#mac && shiftKey && !ctrlKey && event.key === 'Insert') return 'none'
    return encodeKey(event, this.#info.modes, { mac: this.#mac, optionIsMeta: this.settings.optionIsMeta })
  }

  /** Keys for the terminal itself. */
  #ownKey(event: KeyboardEvent): boolean {
    const { shiftKey, ctrlKey, metaKey, altKey, key, code } = event
    const page = key === 'PageUp' ? -1 : key === 'PageDown' ? 1 : 0
    if (page && shiftKey && !ctrlKey && !metaKey && !altKey && !this.#info.modes.alternateScreen) {
      this.scrollBy(page * Math.max(1, this.#info.rows - 1))
      return true
    }
    if (this.#mac && metaKey && !ctrlKey && !altKey) {
      if (code === 'KeyA' && !shiftKey) {
        this.selectAll()
        return true
      }
      if (code === 'KeyC' && !shiftKey && this.#selection) {
        // Without a selection in the field Safari doesn't tell that something is to be copied.
        this.#offer()
        return false
      }
    }
    if (!this.#mac && ctrlKey && shiftKey && !metaKey && !altKey && code === 'KeyC' && this.#selection) {
      if (this.#on.copy) this.#on.copy(this.selectedText(), 'key')
      else void navigator.clipboard?.writeText(this.selectedText()).catch(() => {})
      return true
    }
    return false
  }

  /** Puts the selected text into the field, and selects it there, for as long as the browser needs to take it. */
  #offer(): void {
    if (this.#input.composing) return
    this.#input.clear()
    this.#field.value = this.selectedText()
    this.#field.select()
    setTimeout(() => {
      this.#field.value = ''
      this.#input.clear()
    })
  }

  // Scrolling.

  scrollToBottom(): void {
    this.#scrollTo(0)
  }

  /** Negative numbers go up into the scrollback. */
  scrollBy(rows: number): void {
    this.#scrollTo(this.#info.offset - rows)
  }

  #scrollTo(offset: number): void {
    offset = Math.max(0, Math.min(offset, this.#info.history))
    if (offset === this.#info.offset) return
    this.#engine.scrollTo(offset)
    this.#info = this.#engine.info()
    // Or a program that is just drawing would hold the view.
    this.#insist = true
    this.#schedule()
    this.#showThumb()
  }

  #thumbTimer: ReturnType<typeof setTimeout> | undefined

  #showThumb(): void {
    this.#thumb.style.opacity = '.5'
    clearTimeout(this.#thumbTimer)
    this.#thumbTimer = setTimeout(() => {
      if (!this.#disposed) this.#thumb.style.opacity = '0'
    }, 900)
  }

  #thumbKey = ''
  #thumbTop = 0

  #placeThumb(): void {
    const { history, rows, frame } = this.#info
    const key = `${history} ${rows} ${frame.offset} ${frame.alternate} ${this.#placed().height} ${this.#painter.palette[256]}`
    if (key === this.#thumbKey) return
    this.#thumbKey = key
    const style = this.#thumb.style
    if (history === 0 || frame.alternate) {
      style.display = 'none'
      return
    }
    const room = this.#placed().height - 4
    const height = Math.max(24, (room * rows) / (history + rows))
    style.display = ''
    style.height = `${height}px`
    this.#thumbTop = 2 + ((room - height) * (history - frame.offset)) / history
    // Not `top`, which would need a layout for each frame of scrolling.
    style.transform = `translateY(${this.#thumbTop}px)`
    style.backgroundColor = css(this.#painter.palette[256]!)
  }

  /** `rows` of a wheel or a finger, down if positive. True if someone took them. */
  #wheel(rows: number, event: { clientX: number; clientY: number; shiftKey: boolean; altKey: boolean; ctrlKey: boolean }): boolean {
    const { modes, history } = this.#info
    if (modes.mouse !== 'none' && !event.shiftKey) {
      const cell = this.#cellAt(event.clientX, event.clientY)
      const report = encodeMouse('down', rows < 0 ? 64 : 65, cell.col, cell.row, event, modes.mouseEncoding)
      // A program can't draw more than that before the next event.
      this.#send(report.repeat(Math.min(Math.abs(rows), 32)))
      return true
    }
    if (modes.alternateScreen) {
      if (!modes.alternateScroll) return false
      const key = `\x1b${modes.applicationCursor ? 'O' : '['}${rows < 0 ? 'A' : 'B'}`
      this.#send(key.repeat(Math.min(Math.abs(rows), this.#info.rows)))
      return true
    }
    if (history === 0) return false
    const before = this.#info.offset
    this.scrollBy(rows)
    return this.#info.offset !== before
  }

  /** For the program, but nothing that a person typed. */
  #send(data: string): void {
    if (data) this.#on.data?.(data)
  }

  // Places.

  /** The cell under a point of the page, or the nearest one. `half` says whether the point is in its right half. */
  #cellAt(x: number, y: number): { row: number; col: number; half: boolean; inside: boolean } {
    const box = this.#canvas.getBoundingClientRect()
    const { cols, rows } = this.#info
    const across = ((x - box.left) / box.width) * cols
    const down = ((y - box.top) / box.height) * rows
    const col = Math.min(Math.max(Math.floor(across), 0), cols - 1)
    const row = Math.min(Math.max(Math.floor(down), 0), rows - 1)
    const inside = across >= 0 && across < cols && down >= 0 && down < rows
    return { row, col, half: across - col >= 0.5, inside }
  }

  /** A row of the view as `Engine.read` counts them. */
  #lineOf(number: number): number {
    return number - this.#numberOf(0)
  }

  // Selecting.

  get hasSelection(): boolean {
    return this.#selection !== null
  }

  selectedText(): string {
    const selection = this.#selection
    if (!selection) return ''
    const { from, to, block } = selection
    return this.#engine.copy([this.#lineOf(from.row), from.col], [this.#lineOf(to.row), to.col], block)
  }

  clearSelection(): void {
    this.#select(null)
  }

  selectAll(): void {
    const first = this.#engine.firstRow()
    const last = this.#numberOf(this.#info.rows - 1)
    this.#select({ from: { row: first, col: 0 }, to: { row: last, col: this.#info.cols - 1 }, block: false })
  }

  #select(selection: Selection | null): void {
    if (!selection && !this.#selection) return
    this.#selection = selection
    this.#allStale = true
    this.#schedule()
    this.#on.selection?.()
  }

  /** The selected columns of a row of the frame. */
  #selected(at: number, cols: number): [number, number] | null {
    if (!this.#selection) return null
    const { from, to, block } = this.#selection
    const number = this.#top + at
    if (number < from.row || number > to.row) return null
    const start = block || number === from.row ? from.col : 0
    const end = block || number === to.row ? to.col + 1 : cols
    return start < end ? [start, end] : null
  }

  /** The word or line around a cell, or the cell itself. */
  #around(point: Point, mode: 'cell' | 'word' | 'line'): [Point, Point] {
    if (mode === 'cell') return [point, point]
    const { cols } = this.#info
    const line = readLine(this.#engine, this.#lineOf(point.row), cols)
    if (!line) return [point, point]
    const first = this.#numberOf(line.row)
    if (mode === 'line') return [{ row: first, col: 0 }, { row: first + line.rows - 1, col: cols - 1 }]
    const cell = (point.row - first) * cols + point.col
    let at = line.cells.indexOf(cell)
    // The second half of a wide character has no text.
    if (at < 0) at = line.cells.indexOf(cell - 1)
    if (at < 0) return [point, point]
    const [start, end] = wordAt(line.text, at)
    const place = (index: number) => {
      const cell = line.cells[index]!
      return { row: first + Math.floor(cell / cols), col: cell % cols }
    }
    return [place(start), place(end - 1)]
  }

  #extend(event: MouseEvent): void {
    const drag = this.#drag
    if (!drag) return
    const cell = this.#cellAt(event.clientX, event.clientY)
    const point = { row: this.#top + cell.row, col: cell.col }
    const [first, last] = drag.anchor
    const [start, end] = this.#around(point, drag.mode)
    if (drag.mode === 'cell' && !drag.moved) {
      if (point.row === first.row && point.col === first.col) return
      drag.moved = true
    }
    const before = (a: Point, b: Point) => a.row < b.row || (a.row === b.row && a.col < b.col)
    let [from, to] = [before(start, first) ? start : first, before(last, end) ? end : last]
    if (drag.block) {
      const [left, right] = [Math.min(first.col, point.col), Math.max(first.col, point.col)]
      ;[from, to] = [{ row: from.row, col: left }, { row: to.row, col: right }]
    }
    this.#select({ from, to, block: drag.block })
  }

  // Links.

  /** Adds a way to find links. The newest one is asked first. Returns what removes it. */
  addLinks(provider: LinkProvider): () => void {
    this.#providers.unshift(provider)
    return () => {
      this.#providers = this.#providers.filter((other) => other !== provider)
      this.#setHover(null)
    }
  }

  #linkAt(x: number, y: number): Hover | null {
    const cell = this.#cellAt(x, y)
    if (!cell.inside) return null
    const { cols } = this.#info
    const row = this.#lineOf(this.#top + cell.row)
    const uri = this.#engine.link(row, cell.col)
    if (uri && this.#on.hyperlink) {
      // All cells next to this one with the same target.
      let [start, end] = [cell.col, cell.col + 1]
      while (start > 0 && this.#engine.link(row, start - 1) === uri) start--
      while (end < cols && this.#engine.link(row, end) === uri) end++
      return {
        row: this.#top + cell.row,
        rows: 1,
        start,
        end,
        activate: (event) => this.#on.hyperlink?.(uri, event),
      }
    }
    if (!this.#providers.length) return null
    const line = readLine(this.#engine, row, cols)
    if (!line) return null
    const at = (row - line.row) * cols + cell.col
    for (const provider of this.#providers) {
      for (const link of provider(line.text)) {
        const range = this.#cellsOf(line, link)
        if (range && at >= range[0] && at < range[1]) {
          return {
            row: this.#numberOf(line.row),
            rows: line.rows,
            start: range[0],
            end: range[1],
            activate: (event) => link.activate(event),
          }
        }
      }
    }
    return null
  }

  #cellsOf(line: Line, link: Link): [number, number] | null {
    const [first, last] = [line.cells[link.start], line.cells[link.end - 1]]
    return first === undefined || last === undefined ? null : [first, last + 1]
  }

  #setHover(hover: Hover | null): void {
    const old = this.#hover
    if (old?.row === hover?.row && old?.start === hover?.start && old?.end === hover?.end) {
      // The same place, but perhaps another target.
      this.#hover = hover
      return
    }
    this.#hover = hover
    this.element.style.cursor = hover ? 'pointer' : this.#info.modes.mouse === 'none' ? 'text' : 'default'
    for (const each of [old, hover]) {
      if (!each) continue
      for (let at = 0; at < each.rows; at++) this.#stale.add(each.row - this.#top + at)
    }
    this.#schedule()
  }

  /** Looks again at what the pointer is on, which can change without the pointer. */
  #point(): void {
    this.#setHover(this.#pointer && this.#linkAt(this.#pointer.x, this.#pointer.y))
  }

  #linked(at: number, cols: number): [number, number] | null {
    if (!this.#hover) return null
    const row = this.#top + at - this.#hover.row
    const start = Math.max(0, this.#hover.start - row * cols)
    const end = Math.min(cols, this.#hover.end - row * cols)
    return row >= 0 && start < end ? [start, end] : null
  }

  // Events.

  #listen(): void {
    const { element: root } = this
    const add: Listen = (target, name, listener, options) => {
      target.addEventListener(name, listener as EventListener, options)
      this.#cleanups.push(() => target.removeEventListener(name, listener as EventListener, options))
    }

    this.#watchScreen(add)
    if (!this.settings.interactive) return
    add(this.#field, 'focus', () => this.#setFocus(true))
    add(this.#field, 'blur', () => this.#setFocus(false))
    add(root, 'paste', (event: ClipboardEvent) => {
      event.stopPropagation()
      // What is really pasted comes with `beforeinput`. That holds for the clipboard too, if the click had nothing.
      if (this.#pastesSelection) return
      event.preventDefault()
      this.paste(event.clipboardData?.getData('text/plain') ?? '')
    })
    add(root, 'beforeinput', (event: InputEvent) => {
      if (!this.#pastesSelection || event.inputType !== 'insertFromPaste') return
      this.#pastesSelection = false
      event.preventDefault()
      event.stopPropagation()
      this.paste(event.data ?? '')
    })
    add(root, 'copy', (event: ClipboardEvent) => {
      if (!this.#selection) return
      event.preventDefault()
      event.clipboardData?.setData('text/plain', this.selectedText())
    })
    // Before anything else gives the terminal the focus.
    add(root, 'mousedown', () => (this.#hadFocus = root.contains(document.activeElement)), { capture: true })
    add(root, 'mousedown', (event: MouseEvent) => this.#down(event))
    add(window, 'mousemove', (event: MouseEvent) => this.#move(event))
    add(window, 'mouseup', (event: MouseEvent) => this.#up(event))
    // Firefox pastes with the middle button after this, the others after `mouseup`.
    add(root, 'auxclick', (event: MouseEvent) => {
      if (event.button === 1 && this.#reports(event)) event.preventDefault()
    })
    add(root, 'mouseleave', () => {
      this.#pointer = null
      this.#setHover(null)
    })
    add(root, 'contextmenu', (event: MouseEvent) => this.#menu(event))
    add(
      root,
      'wheel',
      (event: WheelEvent) => {
        // Zooming.
        if (event.ctrlKey) return
        const unit = event.deltaMode === 0 ? 1 / this.cell.height : event.deltaMode === 1 ? 1 : this.#info.rows
        // A notch of a wheel is 100 or 120 pixels in browsers, and 3 lines in Firefox.
        const notch = event.deltaMode === 0 && Math.abs(event.deltaY) >= 100 && event.deltaY % 1 === 0
        this.#scrolled += notch ? Math.sign(event.deltaY) * this.settings.wheelRows : event.deltaY * unit
        const rows = Math.trunc(this.#scrolled)
        this.#scrolled -= rows
        if (rows === 0 || this.#wheel(rows, event)) event.preventDefault()
      },
      { passive: false },
    )
    add(root, 'touchstart', (event: TouchEvent) => this.#touchStart(event), { passive: true })
    add(root, 'touchmove', (event: TouchEvent) => this.#touchMove(event), { passive: false })
    add(root, 'touchend', (event: TouchEvent) => this.#touchEnd(event), { passive: false })
    add(root, 'touchcancel', () => (this.#touch = null))

    let grip = 0
    add(this.#thumb, 'pointerdown', (event: PointerEvent) => {
      event.preventDefault()
      event.stopPropagation()
      grip = event.clientY - this.#thumbTop
      this.#thumb.setPointerCapture(event.pointerId)
    })
    add(this.#thumb, 'mousedown', (event: MouseEvent) => {
      event.preventDefault()
      event.stopPropagation()
    })
    add(this.#thumb, 'pointermove', (event: PointerEvent) => {
      this.#showThumb()
      if (!this.#thumb.hasPointerCapture(event.pointerId)) return
      const room = root.clientHeight - 4 - this.#thumb.offsetHeight
      const part = Math.min(Math.max((event.clientY - grip - 2) / Math.max(room, 1), 0), 1)
      this.#scrollTo(Math.round((1 - part) * this.#info.history))
    })
  }

  /** What changes the picture and isn't input. */
  #watchScreen(add: Listen): void {
    // A font that arrives late has other cells.
    const fonts = document.fonts as FontFaceSet | undefined
    if (fonts) {
      const measure = () => {
        if (!this.#disposed) this.#remeasure()
      }
      add(fonts, 'loadingdone', measure)
      const { fontFamily, fontSize } = this.settings
      // A canvas alone doesn't make the browser load a web font.
      void fonts.load(`${fontSize}px ${fontFamily}`, 'W가').then((faces) => faces.length && measure(), () => {})
    }
    // A canvas can lose its picture, for one when the graphics process starts again.
    add(this.#canvas, 'contextrestored', () => {
      this.#painter.forget()
      this.#allStale = true
      this.#schedule()
    })
    add(document, 'visibilitychange', () => {
      this.#allStale = true
      this.#schedule()
    })
    // Moving to a screen with another ratio changes no size of the element.
    let query: MediaQueryList
    const watch = () => {
      query = matchMedia(`(resolution: ${devicePixelRatio}dppx)`)
      query.addEventListener('change', changed, { once: true })
    }
    const changed = () => {
      this.fit()
      watch()
    }
    watch()
    this.#cleanups.push(() => query.removeEventListener('change', changed))
  }

  #setFocus(on: boolean): void {
    if (this.#focused === on) return
    this.#focused = on
    if (!on) this.#stopBlinking()
    this.element.toggleAttribute('data-focused', on)
    if (this.#info.modes.focusReporting) this.#send(on ? '\x1b[I' : '\x1b[O')
    this.#schedule()
  }

  /** Whether the program gets the mouse. Shift takes it back for selecting, and Option on a Mac. */
  #reports(event: MouseEvent): boolean {
    return this.#info.modes.mouse !== 'none' && !event.shiftKey && !(this.#mac && event.altKey)
  }

  #down(event: MouseEvent): void {
    // The field keeps the focus, and with it what is composed.
    event.preventDefault()
    this.focus()
    this.#input.settle()
    if (this.#field.style.pointerEvents !== 'none') this.#hideMenuField()
    if (this.#reports(event)) {
      if (event.button > 2) return
      const cell = this.#cellAt(event.clientX, event.clientY)
      this.#button = event.button
      this.#reported = `${cell.col} ${cell.row}`
      this.#send(encodeMouse('down', event.button, cell.col, cell.row, event, this.#info.modes.mouseEncoding))
      if (event.button === 0) this.#press = { x: event.clientX, y: event.clientY }
      return
    }
    if (event.button !== 0) return
    this.#press = { x: event.clientX, y: event.clientY }
    const cell = this.#cellAt(event.clientX, event.clientY)
    const point = { row: this.#top + cell.row, col: cell.col }
    if (event.shiftKey && this.#selection) {
      const { from, to } = this.#selection
      const up = point.row < from.row || (point.row === from.row && point.col < from.col)
      const anchor = up ? to : from
      this.#drag = { mode: 'cell', anchor: [anchor, anchor], block: false, moved: true }
      this.#extend(event)
    } else {
      const mode = event.detail >= 3 ? 'line' : event.detail === 2 ? 'word' : 'cell'
      const anchor = this.#around(point, mode)
      this.#drag = { mode, anchor, block: mode === 'cell' && event.altKey, moved: mode !== 'cell' }
      this.clearSelection()
      if (mode !== 'cell') this.#select({ from: anchor[0], to: anchor[1], block: false })
    }
    this.#setHover(null)
    clearInterval(this.#dragTimer)
    this.#dragTimer = setInterval(() => this.#scrollDrag(), 50)
  }

  /** While something is selected, the view follows a pointer above or below it. */
  #scrollDrag(): void {
    const pointer = this.#dragPointer
    if (!pointer) return
    const box = this.#canvas.getBoundingClientRect()
    const beyond = pointer.clientY < box.top ? pointer.clientY - box.top : Math.max(0, pointer.clientY - box.bottom)
    if (!beyond) return
    this.scrollBy(Math.sign(beyond) * Math.min(10, 1 + Math.floor(Math.abs(beyond) / 20)))
    this.#paint()
    this.#extend(pointer)
  }

  #move(event: MouseEvent): void {
    if (this.#drag) {
      this.#dragPointer = event
      this.#extend(event)
      return
    }
    const over = event.target instanceof Node && this.element.contains(event.target)
    const { mouse, mouseEncoding } = this.#info.modes
    const wanted = mouse === 'motion' ? over || this.#button >= 0 : mouse === 'drag' && this.#button >= 0
    if (wanted && this.#reports(event)) {
      const cell = this.#cellAt(event.clientX, event.clientY)
      const place = `${cell.col} ${cell.row}`
      if (place !== this.#reported) {
        this.#reported = place
        const button = this.#button < 0 ? 3 : this.#button
        this.#send(encodeMouse('move', button, cell.col, cell.row, event, mouseEncoding))
      }
    }
    if (!over) return
    this.#pointer = { x: event.clientX, y: event.clientY }
    this.#point()
  }

  #up(event: MouseEvent): void {
    if (event.button === 1) {
      // On Linux the browser pastes the selected text now. A program that has the mouse does what it wants with the click.
      if (this.#button === 1) event.preventDefault()
      else if (!this.#mac && /^Apple/.test(navigator.vendor)) this.#pastesSelection = true
    }
    if (this.#button >= 0 && event.button === this.#button) {
      const cell = this.#cellAt(event.clientX, event.clientY)
      if (this.#info.modes.mouse !== 'none') {
        this.#send(encodeMouse('up', this.#button, cell.col, cell.row, event, this.#info.modes.mouseEncoding))
      }
      this.#button = -1
    }
    if (event.button !== 0) return
    const drag = this.#drag
    this.#drag = null
    this.#dragPointer = null
    clearInterval(this.#dragTimer)
    const press = this.#press
    this.#press = null
    if (!press || (drag && drag.moved)) return
    // A click, if the pointer stayed about where it was.
    if (Math.abs(press.x - event.clientX) > 4 || Math.abs(press.y - event.clientY) > 4) return
    if (event.detail > 1) return
    this.#linkAt(event.clientX, event.clientY)?.activate({ event, hadFocus: this.#hadFocus })
  }

  /** The browser's menu offers to copy and paste only for a field, so for a moment the field is under the pointer. */
  #menu(event: MouseEvent): void {
    if (this.#reports(event)) {
      event.preventDefault()
      return
    }
    if (this.#input.composing) return
    const box = this.element.getBoundingClientRect()
    this.#input.clear()
    this.#field.value = this.selectedText()
    this.#field.select()
    Object.assign(this.#field.style, {
      left: `${event.clientX - box.left - 10}px`,
      top: `${event.clientY - box.top - 10}px`,
      width: '20px',
      height: '20px',
      pointerEvents: 'auto',
    })
    const done = () => {
      this.#field.removeEventListener('blur', done)
      window.removeEventListener('pointermove', done)
      window.removeEventListener('keydown', done, true)
      this.#hideMenuField()
    }
    this.#field.addEventListener('blur', done)
    // The page gets none of these for as long as the menu is there.
    setTimeout(() => {
      window.addEventListener('pointermove', done)
      window.addEventListener('keydown', done, true)
    }, 50)
  }

  #hideMenuField(): void {
    if (this.#field.style.pointerEvents === 'none') return
    this.#field.style.pointerEvents = 'none'
    this.#field.value = ''
    this.#input.clear()
    // The menu had it elsewhere.
    this.#fieldKey = ''
    this.#placeField()
  }

  #touchStart(event: TouchEvent): void {
    cancelAnimationFrame(this.#glide)
    const touch = event.changedTouches[0]
    if (event.touches.length > 1 || !touch) {
      this.#touch = null
      return
    }
    this.#touch = { id: touch.identifier, y: touch.clientY, at: event.timeStamp, speed: 0, moved: false }
    this.#scrolled = 0
  }

  #touchMove(event: TouchEvent): void {
    const state = this.#touch
    const touch = Array.from(event.changedTouches).find((each) => each.identifier === state?.id)
    if (!state || !touch) return
    const distance = state.y - touch.clientY
    // A tap isn't quite still.
    if (!state.moved && Math.abs(distance) < 8) return
    state.moved = true
    if (event.cancelable) event.preventDefault()
    const time = Math.max(1, event.timeStamp - state.at)
    state.speed = 0.6 * (distance / time) + 0.4 * state.speed
    state.y = touch.clientY
    state.at = event.timeStamp
    this.#drift(distance, touch)
  }

  #drift(distance: number, at: { clientX: number; clientY: number }): boolean {
    this.#scrolled += distance / this.cell.height
    const rows = Math.trunc(this.#scrolled)
    this.#scrolled -= rows
    return rows === 0 || this.#wheel(rows, { ...{ clientX: at.clientX, clientY: at.clientY }, shiftKey: false, altKey: false, ctrlKey: false })
  }

  #touchEnd(event: TouchEvent): void {
    const state = this.#touch
    this.#touch = null
    if (!state?.moved) return
    // No click after a movement: it would take the focus and bring up a keyboard.
    if (event.cancelable) event.preventDefault()
    const touch = event.changedTouches[0]
    if (!touch || event.timeStamp - state.at > 60 || Math.abs(state.speed) < 0.2) return
    if (matchMedia('(prefers-reduced-motion: reduce)').matches) return
    const at = { clientX: touch.clientX, clientY: touch.clientY }
    let { speed } = state
    let last = performance.now()
    const step = (now: number) => {
      const time = Math.min(now - last, 50)
      last = now
      speed *= Math.exp(-time / 325)
      if (Math.abs(speed) > 0.03 && this.#drift(speed * time, at)) this.#glide = requestAnimationFrame(step)
    }
    this.#glide = requestAnimationFrame(step)
  }

  // Screen readers.

  #rowText(row: RowData): string {
    let text = ''
    for (let col = 0; col < row.cells.length; col++) text += cellText(row, col)
    return text.trimEnd()
  }

  #read(at: number, row: RowData): void {
    const list = this.#reader!.rows
    while (list.children.length < this.#info.rows) {
      const item = document.createElement('div')
      item.setAttribute('role', 'listitem')
      list.append(item)
    }
    while (list.children.length > this.#info.rows) list.lastElementChild!.remove()
    list.children[at]!.textContent = this.#rowText(row)
  }

  /** Reads new lines out, once the output pauses. */
  #tell(): void {
    const reader = this.#reader
    if (!reader || this.#info.modes.alternateScreen) return
    clearTimeout(reader.timer)
    reader.timer = setTimeout(() => {
      const now = this.#numberOf(this.#info.cursor.row)
      const lines: string[] = []
      // Nobody listens to more than that.
      for (let number = Math.max(reader.told, now - 20); number < now; number++) {
        const row = this.#engine.read(this.#lineOf(number))
        if (row) lines.push(this.#rowText(row))
      }
      reader.told = now
      if (lines.length) reader.live.textContent = lines.join('\n')
    }, 200)
  }
}
