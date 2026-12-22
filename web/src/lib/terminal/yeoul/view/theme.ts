// Colours as a page writes them, and as numbers 0xRRGGBB.

const NAMES = [
  'black', 'red', 'green', 'yellow', 'blue', 'magenta', 'cyan', 'white',
  'brightBlack', 'brightRed', 'brightGreen', 'brightYellow', 'brightBlue', 'brightMagenta', 'brightCyan', 'brightWhite',
] as const // prettier-ignore

/** Any CSS colours. What is missing or can't be read is as in the default theme. */
export type Theme = Partial<
  Record<
    (typeof NAMES)[number] | 'background' | 'foreground' | 'cursor' | 'cursorAccent' | 'selectionBackground',
    string
  >
>

const DEFAULT: Required<Theme> = {
  black: '#1d1f21', red: '#cc6666', green: '#8fa860', yellow: '#d5a75c',
  blue: '#7196c4', magenta: '#a985b5', cyan: '#73b0a8', white: '#c5c8c6',
  brightBlack: '#70757c', brightRed: '#e88080', brightGreen: '#b3cc78', brightYellow: '#f0c674',
  brightBlue: '#92b6e2', brightMagenta: '#c8a5d4', brightCyan: '#94d0c8', brightWhite: '#f4f6f5',
  background: '#101214', foreground: '#d4d7d6',
  cursor: '#d4d7d6', cursorAccent: '#101214', selectionBackground: '#3b4450',
} // prettier-ignore

export interface Colors {
  /** 16 of the palette, foreground, background and cursor. */
  host: number[]
  cursorAccent: number
  selection: number
  /** How much of the selection's colour covers what is behind it. */
  selectionAlpha: number
}

let probe: CanvasRenderingContext2D | null | undefined

/** Red, green, blue and alpha, or null if it isn't a colour. */
export function parseColor(text: string): [number, number, number, number] | null {
  const hex = /^#([0-9a-f]{3,8})$/i.exec(text.trim())?.[1]
  if (hex && hex.length !== 5 && hex.length !== 7) {
    const long = hex.length < 6 ? Array.from(hex, (digit) => digit + digit).join('') : hex
    const part = (at: number) => parseInt(long.slice(at, at + 2), 16)
    return [part(0), part(2), part(4), long.length === 8 ? part(6) / 255 : 1]
  }
  if (typeof document === 'undefined') return null
  // Only the browser knows all the other ways to write one.
  if (probe === undefined) {
    const canvas = document.createElement('canvas')
    canvas.width = canvas.height = 1
    probe = canvas.getContext('2d', { willReadFrequently: true })
  }
  if (!probe || !CSS.supports('color', text)) return null
  probe.clearRect(0, 0, 1, 1)
  probe.fillStyle = text
  probe.fillRect(0, 0, 1, 1)
  const [red, green, blue, alpha] = probe.getImageData(0, 0, 1, 1).data
  return [red!, green!, blue!, alpha! / 255]
}

export function readTheme(theme: Theme): Colors {
  const read = (name: keyof Theme) => parseColor(theme[name] || DEFAULT[name]) ?? parseColor(DEFAULT[name])!
  const number = (name: keyof Theme) => {
    const [red, green, blue] = read(name)
    return (red << 16) | (green << 8) | blue
  }
  return {
    host: [...NAMES, 'foreground' as const, 'background' as const, 'cursor' as const].map(number),
    cursorAccent: number('cursorAccent'),
    selection: number('selectionBackground'),
    selectionAlpha: read('selectionBackground')[3],
  }
}

/** `part` of `top` over `bottom`. */
export function mix(top: number, bottom: number, part: number): number {
  const one = (shift: number) => {
    const under = (bottom >> shift) & 255
    return Math.round(under + (((top >> shift) & 255) - under) * part) << shift
  }
  return one(16) | one(8) | one(0)
}

const written = new Map<number, string>()

export function css(rgb: number): string {
  let text = written.get(rgb)
  if (text === undefined) {
    text = `#${rgb.toString(16).padStart(6, '0')}`
    // Programs that draw rainbows can use all of them.
    if (written.size >= 4096) written.clear()
    written.set(rgb, text)
  }
  return text
}
