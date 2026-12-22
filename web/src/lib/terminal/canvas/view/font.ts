// How big a cell is, and where the characters of fonts with other ideas go in it.

export interface Font {
  family: string
  /** In CSS pixels. */
  size: number
  lineHeight: number
}

/** Bit 0 is bold and bit 1 italic, as in the attributes. */
export type Style = 0 | 1 | 2 | 3

/** How a character that isn't as wide as its cells is drawn: first moved, then scaled around its baseline. */
export interface Fit {
  offset: number
  scale: number
}

/**
 * How much a narrow character of a CJK font is made wider at most to fill its two cells. More makes its strokes run into
 * the lines above and below. What is still missing is divided between both sides.
 */
const WIDEST = 1.15
const FITS = 8192

/** Sizes in device pixels. They are whole numbers, so that no cell starts between two pixels. */
export class Metrics {
  readonly cellWidth: number
  readonly cellHeight: number
  readonly baseline: number
  /** How thick a line is. */
  readonly line: number
  /** `ctx.font` for each style. */
  readonly fonts: readonly string[]
  /** For each style what to add after each character so that a run of ASCII fills its cells, or null if it can't. */
  readonly spacing: readonly (number | null)[]
  readonly #context: CanvasRenderingContext2D
  readonly #widest: number
  readonly #fits = new Map<string, Fit>()
  /** How often `fit` had to change the context's font. */
  measured = 0

  constructor(context: CanvasRenderingContext2D, font: Font, ratio: number) {
    this.#context = context
    const size = font.size * ratio
    this.fonts = ['', 'bold ', 'italic ', 'italic bold '].map((style) => `${style}${size}px ${font.family}`)
    const canSpace = 'letterSpacing' in context
    if (canSpace) context.letterSpacing = '0px'
    context.font = this.fonts[0]!
    const measured = context.measureText('W')
    this.cellWidth = Math.max(1, Math.round(measured.width))
    // A font without these numbers is one that a test made up.
    const ascent = measured.fontBoundingBoxAscent ?? size
    const descent = measured.fontBoundingBoxDescent ?? size / 4
    const natural = Math.ceil(ascent + descent)
    this.cellHeight = Math.max(1, Math.round(natural * font.lineHeight))
    this.baseline = Math.round(ascent + (this.cellHeight - natural) / 2)
    // Nor may the tall ones among them be cut off at the top or the bottom of the row.
    const tall = context.measureText('鷹畫한')
    this.#widest = Math.max(
      1,
      Math.min(
        WIDEST,
        this.baseline / (tall.actualBoundingBoxAscent || 1),
        (this.cellHeight - this.baseline) / Math.max(tall.actualBoundingBoxDescent, 1),
      ),
    )
    this.line = Math.max(1, Math.round(size / 14))
    this.spacing = this.fonts.map((name) => {
      context.font = name
      const wide = context.measureText('WWWWWWWWWW').width
      const narrow = context.measureText('iiiiiiiiii').width
      if (Math.abs(wide - narrow) > 0.05) return null
      const missing = this.cellWidth - wide / 10
      if (Math.abs(missing) < 0.002) return 0
      return canSpace ? missing : null
    })
  }

  /** Where `text` goes in its `columns`. */
  fit(text: string, style: Style, columns: number): Fit {
    const key = `${style}${columns}${text}`
    let fit = this.#fits.get(key)
    if (fit) return fit
    const context = this.#context
    this.measured++
    if ('letterSpacing' in context) context.letterSpacing = '0px'
    context.font = this.fonts[style]!
    const width = context.measureText(text).width
    const room = columns * this.cellWidth
    let scale = 1
    if (width > room) scale = room / width
    else if (columns === 2 && width > 0) scale = Math.min(room / width, this.#widest)
    fit = { offset: columns === 2 || scale < 1 ? (room - width * scale) / 2 : 0, scale }
    if (this.#fits.size >= FITS) this.#fits.clear()
    this.#fits.set(key, fit)
    return fit
  }
}

/** Whether an input method's character takes two columns. Only for text that isn't in the terminal yet. */
export function isWide(code: number): boolean {
  return (
    (code >= 0x1100 && code <= 0x115f) ||
    (code >= 0x2e80 && code <= 0x303e) ||
    (code >= 0x3041 && code <= 0xa4cf) ||
    (code >= 0xa960 && code <= 0xa97c) ||
    (code >= 0xac00 && code <= 0xd7a3) ||
    (code >= 0xf900 && code <= 0xfaff) ||
    (code >= 0xfe30 && code <= 0xfe6f) ||
    (code >= 0xff01 && code <= 0xff60) ||
    (code >= 0xffe0 && code <= 0xffe6) ||
    (code >= 0x1f300 && code <= 0x1faff) ||
    (code >= 0x20000 && code <= 0x3fffd)
  )
}
