// Draws rows on a canvas.
//
// A canvas and not elements, because then a cell is where the grid says it is, whatever the advance of the font that has
// the character. Runs of ASCII are drawn by one call each, with the spacing that makes them fill their cells, and all
// other characters one by one. `web/bench/surfaces.html` compares that with elements, with a call for each cell and with
// copies from a sheet of glyphs. Without a GPU and with every row changed it is the fastest at one device pixel per CSS
// pixel, but at two elements take less of Chromium's main thread (5 ms and not 11 for a frame) and of Firefox's (5 and 6).
// So it is the exact cells that decide, not the speed.

import { ANY_UNDERLINE, Attr, CHAR, CLUSTER, CONTINUATION, RUN, WIDE, clusterText, type RowData } from './engine'
import { drawBox, isBox } from './boxes'
import { isWide, type Fit, type Metrics, type Style } from './font'
import { css, mix, type Colors } from './theme'

export type CursorShape = 'block' | 'underline' | 'bar' | 'outline'

/** What is on a row apart from its cells. Columns are from the first one to the one after the last one. */
export interface Overlay {
  selection: [number, number] | null
  link: [number, number] | null
  cursor: { col: number; shape: CursorShape } | null
  /** Text of an input method that isn't in the terminal yet. */
  draft: { col: number; text: string } | null
}

export class Painter {
  metrics: Metrics
  colors: Colors
  palette: Uint32Array
  boldIsBright = true
  readonly #c: CanvasRenderingContext2D
  /** What the context is set to, as setting a font is slow even if it is the same. */
  #font = ''
  #spacing = ''

  constructor(context: CanvasRenderingContext2D, metrics: Metrics, colors: Colors) {
    this.#c = context
    this.metrics = metrics
    this.colors = colors
    this.palette = new Uint32Array(259)
  }

  /** A canvas forgets everything when it gets another size, and measuring changes it too. */
  forget(): void {
    this.#font = ''
    this.#spacing = ''
    this.#c.textBaseline = 'alphabetic'
    // No ligatures, which would draw characters in the cells of others.
    if ('textRendering' in this.#c) this.#c.textRendering = 'optimizeSpeed'
    if ('fontKerning' in this.#c) this.#c.fontKerning = 'none'
  }

  #use(style: Style, spacing: number): void {
    const font = this.metrics.fonts[style]!
    if (font !== this.#font) {
      this.#c.font = this.#font = font
      // Some browsers take the spacing into account only when the font is set.
      this.#spacing = ''
    }
    const text = `${spacing}px`
    if (text !== this.#spacing && 'letterSpacing' in this.#c) this.#c.letterSpacing = this.#spacing = text
  }

  /** The colour behind a number of the engine. */
  #color(value: number, otherwise: number): number {
    if (value === 0) return this.palette[otherwise]!
    return value >>> 24 === 1 ? this.palette[value & 255]! : value & 0xffffff
  }

  row(at: number, row: RowData, over: Overlay): void {
    const { cellWidth: w, cellHeight: h } = this.metrics
    const c = this.#c
    const y = at * h
    const width = row.cells.length * w
    const ground = this.palette[257]!
    c.save()
    c.beginPath()
    c.rect(0, y, width, h)
    c.clip()
    // `save` keeps what the context was set to, and `restore` brings it back.
    const [font, spacing] = [this.#font, this.#spacing]
    c.fillStyle = css(ground)
    c.fillRect(0, y, width, h)

    let start = 0
    const { runs } = row
    // First everything behind the text, as a slanted character can reach into the next run.
    for (let i = 0; i < runs.length; i += RUN) {
      const end = runs[i]!
      const back = this.#back(runs, i)
      if (back !== ground) {
        c.fillStyle = css(back)
        c.fillRect(start * w, y, (end - start) * w, h)
      }
      start = end
    }
    if (over.selection) {
      const [from, to] = over.selection
      c.fillStyle = css(this.colors.selection)
      c.globalAlpha = this.colors.selectionAlpha
      c.fillRect(from * w, y, (to - from) * w, h)
      c.globalAlpha = 1
    }
    start = 0
    for (let i = 0; i < runs.length; i += RUN) {
      const end = runs[i]!
      this.#run(row, i, start, end, y, null)
      start = end
    }
    if (over.link) this.#underline(over.link[0], over.link[1], y, 0, this.palette[256]!)
    if (over.draft) this.#draft(over.draft.col, over.draft.text, y, row.cells.length)
    else if (over.cursor) this.#cursor(row, over.cursor.col, over.cursor.shape, y)
    c.restore()
    ;[this.#font, this.#spacing] = [font, spacing]
  }

  #back(runs: Uint32Array, i: number): number {
    const inverse = (runs[i + 4]! & Attr.inverse) !== 0
    return inverse ? this.#front(runs, i, true) : this.#color(runs[i + 2]!, 257)
  }

  /** The colour of the text, or what it is before the attributes that swap or weaken it. */
  #front(runs: Uint32Array, i: number, plain = false): number {
    const attrs = runs[i + 4]!
    let value = runs[i + 1]!
    if (this.boldIsBright && attrs & Attr.bold && value >>> 24 === 1 && (value & 255) < 8) value += 8
    const front = this.#color(value, 256)
    if (plain) return front
    const back = this.#color(runs[i + 2]!, 257)
    const [ink, under] = attrs & Attr.inverse ? [back, front] : [front, back]
    return attrs & Attr.dim ? mix(ink, under, 0.5) : ink
  }

  /** The text of a run and its lines, or only what is in `[start, end)` in the colour `ink`. */
  #run(row: RowData, i: number, start: number, end: number, y: number, ink: number | null): void {
    const { runs, cells } = row
    const { cellWidth: w, cellHeight: h, baseline, spacing, line } = this.metrics
    const c = this.#c
    const attrs = runs[i + 4]!
    if (attrs & Attr.hidden) return
    const style = ((attrs & 1) | ((attrs >> 1) & 2)) as Style
    const front = ink ?? this.#front(runs, i)
    const color = css(front)
    const between = spacing[style]!
    c.fillStyle = color
    let text = ''
    let from = start
    const flush = () => {
      if (text) {
        this.#use(style, between ?? 0)
        c.fillText(text, from * w, y + baseline)
        text = ''
      }
    }
    for (let col = start; col < end; col++) {
      const cell = cells[col]!
      if (cell === 32) {
        // Spaces are only worth drawing between words.
        if (text && cells[col + 1] !== 32) text += ' '
        else flush()
        continue
      }
      if (cell < 127 && between !== null) {
        if (!text) from = col
        text += String.fromCharCode(cell)
        continue
      }
      flush()
      if (cell & CONTINUATION) continue
      const code = cell & CHAR
      if (!(cell & CLUSTER) && isBox(code)) {
        const back = ink === null ? this.#back(runs, i) : this.palette[258]!
        drawBox(c, code, col * w, y, w, h, line, color, css(back))
        continue
      }
      const glyph = cell & CLUSTER ? clusterText(row, cell) : String.fromCodePoint(code)
      this.#glyph(glyph, style, col, cell & WIDE ? 2 : 1, y)
    }
    flush()
    if (attrs & ANY_UNDERLINE || runs[i + 4]! >>> 16) {
      const own = ink === null ? this.#color(runs[i + 3]!, 256) : front
      this.#underline(start, end, y, attrs & ANY_UNDERLINE || Attr.dotted, runs[i + 3] ? own : front)
    }
    c.fillStyle = color
    if (attrs & Attr.strike) c.fillRect(start * w, y + Math.round(baseline * 0.68), (end - start) * w, line)
    if (attrs & Attr.overline) c.fillRect(start * w, y, (end - start) * w, line)
  }

  #glyph(text: string, style: Style, col: number, columns: number, y: number): void {
    const { cellWidth: w, baseline } = this.metrics
    const c = this.#c
    const before = this.metrics.measured
    const fit: Fit = this.metrics.fit(text, style, columns)
    // It measures with the same context.
    if (this.metrics.measured !== before) this.#font = this.#spacing = ''
    this.#use(style, 0)
    const x = col * w + fit.offset
    if (fit.scale === 1) c.fillText(text, x, y + baseline)
    else {
      c.setTransform(fit.scale, 0, 0, fit.scale, x, y + baseline)
      c.fillText(text, 0, 0)
      c.setTransform(1, 0, 0, 1, 0, 0)
    }
  }

  #underline(start: number, end: number, y: number, kind: number, color: number): void {
    const { cellWidth: w, cellHeight: h, baseline, line } = this.metrics
    const c = this.#c
    const [left, right] = [start * w, end * w]
    const top = y + Math.min(baseline + line + (line >> 1), h - line)
    c.fillStyle = css(color)
    if (kind & Attr.double) {
      const upper = Math.min(top, y + h - 3 * line)
      c.fillRect(left, upper, right - left, line)
      c.fillRect(left, upper + 2 * line, right - left, line)
    } else if (kind & Attr.curly) {
      // Each cell has one wave, so that the runs of a word join.
      const middle = Math.min(top + line / 2, y + h - 1.5 * line)
      c.strokeStyle = css(color)
      c.lineWidth = line
      c.beginPath()
      c.moveTo(left, middle)
      for (let x = left; x < right; x += w) {
        c.quadraticCurveTo(x + w / 4, middle - 1.5 * line, x + w / 2, middle)
        c.quadraticCurveTo(x + (3 * w) / 4, middle + 1.5 * line, x + w, middle)
      }
      c.stroke()
    } else if (kind & (Attr.dotted | Attr.dashed)) {
      const long = kind & Attr.dotted ? line : Math.max(2 * line, Math.round(w / 2))
      const step = kind & Attr.dotted ? 2 * line : w
      for (let x = left; x < right; x += step) c.fillRect(x, top, Math.min(long, right - x), line)
    } else c.fillRect(left, top, right - left, line)
  }

  #cursor(row: RowData, col: number, shape: CursorShape, y: number): void {
    const { cellWidth: w, cellHeight: h, line } = this.metrics
    const c = this.#c
    if (row.cells[col]! & CONTINUATION && col > 0) col--
    const columns = row.cells[col]! & WIDE ? 2 : 1
    const [x, width] = [col * w, columns * w]
    c.fillStyle = css(this.palette[258]!)
    if (shape === 'bar') c.fillRect(x, y, Math.max(line, Math.round(w / 6)), h)
    else if (shape === 'underline') c.fillRect(x, y + h - 2 * line, width, 2 * line)
    else if (shape === 'outline') {
      c.fillRect(x, y, width, line)
      c.fillRect(x, y + h - line, width, line)
      c.fillRect(x, y, line, h)
      c.fillRect(x + width - line, y, line, h)
    } else {
      c.beginPath()
      c.rect(x, y, width, h)
      c.clip()
      c.fillRect(x, y, width, h)
      let i = 0
      while (i < row.runs.length && row.runs[i]! <= col) i += RUN
      if (i < row.runs.length) this.#run(row, i, col, col + columns, y, this.colors.cursorAccent)
    }
  }

  /** Drawn over the cells, with a line below it and the cursor after it. If there is no room, more to the left. */
  #draft(col: number, text: string, y: number, cols: number): void {
    const { cellWidth: w, cellHeight: h, line } = this.metrics
    const c = this.#c
    const parts = Array.from(text, (char) => ({ char, columns: isWide(char.codePointAt(0)!) ? 2 : 1 }))
    const count = parts.reduce((sum, part) => sum + part.columns, 0)
    const start = Math.max(0, Math.min(col, cols - count))
    c.fillStyle = css(this.palette[257]!)
    c.fillRect(start * w, y, count * w, h)
    let at = start
    for (const { char, columns } of parts) {
      c.fillStyle = css(this.palette[256]!)
      this.#glyph(char, 0, at, columns, y)
      at += columns
    }
    this.#underline(start, at, y, 0, this.palette[256]!)
    c.fillStyle = css(this.palette[258]!)
    const bar = Math.max(line, Math.round(w / 6))
    c.fillRect(Math.min(at * w, cols * w - bar), y, bar, h)
  }
}
