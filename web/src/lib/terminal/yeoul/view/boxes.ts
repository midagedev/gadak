// Characters that have to meet the ones in the next cells: lines, blocks, braille and the arrows of prompts. A font's
// own glyphs leave seams, because no font knows how high a cell is. All numbers are whole device pixels.

/**
 * U+2500 to U+257F: the arms up, right, down and left. 0 is none, 1 light, 2 heavy, 3 double. What has no arms is drawn
 * in another way.
 */
const ARMS = (
  // 2500: lines, then dashes
  '0101 0202 1010 2020 - - - - - - - - 0110 0210 0120 0220 ' +
  // 2510
  '0011 0012 0021 0022 1100 1200 2100 2200 1001 1002 2001 2002 1110 1210 2110 1120 ' +
  // 2520
  '2120 2210 1220 2220 1011 1012 2011 1021 2021 2012 1022 2022 0111 0112 0211 0212 ' +
  // 2530
  '0121 0122 0221 0222 1101 1102 1201 1202 2101 2102 2201 2202 1111 1112 1211 1212 ' +
  // 2540
  '2111 1121 2121 2112 2211 1122 1221 2212 1222 2122 2221 2222 - - - - ' +
  // 2550
  '0303 3030 0310 0130 0330 0013 0031 0033 1300 3100 3300 1003 3001 3003 1310 3130 ' +
  // 2560
  '3330 1013 3031 3033 0313 0131 0333 1303 3101 3303 1313 3131 3333 - - - ' +
  // 2570
  '- - - - 0001 1000 0100 0010 0002 2000 0200 0020 0201 1020 0102 2010'
).split(' ')

/** U+2596 to U+259F: which quarters are filled. 1 and 2 are the upper ones, 4 and 8 the lower ones. */
const QUARTERS = [4, 8, 1, 13, 9, 7, 11, 2, 6, 14]

export function isBox(code: number): boolean {
  return (
    (code >= 0x2500 && code <= 0x259f) ||
    (code >= 0x2800 && code <= 0x28ff) ||
    (code >= 0xe0b0 && code <= 0xe0b3) ||
    (code >= 0x1fb00 && code <= 0x1fb3b)
  )
}

type Context = CanvasRenderingContext2D | OffscreenCanvasRenderingContext2D

/** Draws `code` in the cell at `x` and `y`. `light` is how thick a light line is, `back` what is behind the cell. */
export function drawBox(
  c: Context,
  code: number,
  x: number,
  y: number,
  w: number,
  h: number,
  light: number,
  color: string,
  back: string,
): void {
  c.fillStyle = color
  const fill = (left: number, top: number, right: number, bottom: number) =>
    c.fillRect(x + left, y + top, right - left, bottom - top)
  if (code < 0x2580) drawLines(c, code, x, y, w, h, light, color, back)
  else if (code < 0x25a0) {
    const [halfW, halfH] = [Math.round(w / 2), Math.round(h / 2)]
    const n = code - 0x2580
    if (n === 0) fill(0, 0, w, halfH)
    else if (n <= 8) fill(0, h - Math.round((h * n) / 8), w, h)
    else if (n <= 15) fill(0, 0, Math.max(1, Math.round((w * (16 - n)) / 8)), h)
    else if (n === 16) fill(halfW, 0, w, h)
    else if (n <= 19) {
      c.globalAlpha = (n - 16) / 4
      fill(0, 0, w, h)
      c.globalAlpha = 1
    } else if (n === 20) fill(0, 0, w, Math.max(1, Math.round(h / 8)))
    else if (n === 21) fill(w - Math.max(1, Math.round(w / 8)), 0, w, h)
    else {
      const quarters = QUARTERS[n - 22]!
      if (quarters & 1) fill(0, 0, halfW, halfH)
      if (quarters & 2) fill(halfW, 0, w, halfH)
      if (quarters & 4) fill(0, halfH, halfW, h)
      if (quarters & 8) fill(halfW, halfH, w, h)
    }
  } else if (code < 0x2900) {
    // The dots are numbered down the left column, down the right one, and then the two at the bottom.
    const size = Math.max(1, Math.round(Math.min(w / 4, h / 8)))
    for (let dot = 0; dot < 8; dot++) {
      if (!(code & (1 << dot))) continue
      const col = dot < 6 ? (dot / 3) | 0 : dot - 6
      const row = dot < 6 ? dot % 3 : 3
      const left = Math.round((w * (1 + 2 * col)) / 4 - size / 2)
      const top = Math.round((h * (1 + 2 * row)) / 8 - size / 2)
      fill(left, top, left + size, top + size)
    }
  } else if (code < 0xe0b4) {
    const right = code < 0xe0b2
    const [flat, tip] = right ? [0, w] : [w, 0]
    c.beginPath()
    c.moveTo(x + flat, y)
    c.lineTo(x + tip, y + h / 2)
    c.lineTo(x + flat, y + h)
    if (code & 1) {
      c.strokeStyle = color
      c.lineWidth = light
      c.stroke()
    } else c.fill()
  } else {
    // Two by three parts. The empty one, the left half, the right half and the full one are other characters.
    let bits = code - 0x1fb00 + 1
    if (bits >= 21) bits++
    if (bits >= 42) bits++
    const cols = [0, Math.round(w / 2), w]
    const rows = [0, Math.round(h / 3), Math.round((2 * h) / 3), h]
    for (let part = 0; part < 6; part++) {
      const [col, row] = [part % 2, (part / 2) | 0]
      if (bits & (1 << part)) fill(cols[col]!, rows[row]!, cols[col + 1]!, rows[row + 1]!)
    }
  }
}

function drawLines(
  c: Context,
  code: number,
  x: number,
  y: number,
  w: number,
  h: number,
  light: number,
  color: string,
  back: string,
): void {
  // Where a light line lies. Every line has its middle there, so all of them meet.
  const [mx, my] = [(w - light) >> 1, (h - light) >> 1]
  // Odd or even like the light one, so that both have the same middle.
  const heavy = light * 3
  const fill = (left: number, top: number, right: number, bottom: number) =>
    c.fillRect(x + left, y + top, right - left, bottom - top)
  const thickness = (arm: number) => (arm === 0 ? 0 : arm === 2 ? heavy : light)
  const arms = ARMS[code - 0x2500]!
  if (arms !== '-') {
    const [up, right, down, left] = Array.from(arms, Number) as [number, number, number, number]
    // A double line is one of three times the width with a line of the background in it. It starts where a single line
    // across it is, or as far as the other rail of a double one across it.
    const alone = (across: number, other: number) => across !== 3 && other !== 3 && (across > 0 || other > 0)
    const railX = alone(up, down) ? 0 : light
    const railY = alone(left, right) ? 0 : light
    if (left === 3) fill(0, my - light, mx + light + railX, my + 2 * light)
    if (right === 3) fill(mx - railX, my - light, w, my + 2 * light)
    if (up === 3) fill(mx - light, 0, mx + 2 * light, my + light + railY)
    if (down === 3) fill(mx - light, my - railY, mx + 2 * light, h)
    c.fillStyle = back
    const gapX = alone(up, down) ? light : 0
    const gapY = alone(left, right) ? light : 0
    if (left === 3) fill(0, my, mx + light - gapX, my + light)
    if (right === 3) fill(mx + gapX, my, w, my + light)
    if (up === 3) fill(mx, 0, mx + light, my + light - gapY)
    if (down === 3) fill(mx, my + gapY, mx + light, h)
    c.fillStyle = color
    // A single line starts in the middle and covers the lines across it. Among double ones it goes on through the gap if
    // there is one on the other side, and starts at the near rail if they pass, or at the far one if they end here.
    const across = [Math.max(thickness(up), thickness(down), light), Math.max(thickness(left), thickness(right), light)]
    const start = (middle: number, size: number, a: number, b: number, opposite: number) => {
      if (a !== 3 && b !== 3) return middle - ((size - light) >> 1)
      return opposite ? middle : a === b ? middle + light : middle - light
    }
    // The same from the other side.
    const end = (middle: number, size: number, a: number, b: number, opposite: number) =>
      2 * middle + light - start(middle, size, a, b, opposite)
    const single = (arm: number) => arm === 1 || arm === 2
    const edge = (middle: number, arm: number) => middle - ((thickness(arm) - light) >> 1)
    if (single(up)) {
      const at = edge(mx, up)
      fill(at, 0, at + thickness(up), end(my, across[1]!, left, right, down))
    }
    if (single(down)) {
      const at = edge(mx, down)
      fill(at, start(my, across[1]!, left, right, up), at + thickness(down), h)
    }
    if (single(left)) {
      const at = edge(my, left)
      fill(0, at, end(mx, across[0]!, up, down, right), at + thickness(left))
    }
    if (single(right)) {
      const at = edge(my, right)
      fill(start(mx, across[0]!, up, down, left), at, w, at + thickness(right))
    }
    return
  }
  c.strokeStyle = color
  c.lineWidth = light
  if (code >= 0x256d && code <= 0x2570) {
    // A quarter of a circle between the middles of two sides.
    const [cx, cy] = [x + mx + light / 2, y + my + light / 2]
    const toRight = code === 0x256d || code === 0x2570
    const toBottom = code <= 0x256e
    const [sideX, sideY] = [toRight ? x + w : x, toBottom ? y + h : y]
    const radius = Math.min(Math.abs(sideX - cx), Math.abs(sideY - cy))
    c.beginPath()
    c.moveTo(cx, sideY)
    c.arcTo(cx, cy, sideX, cy, radius)
    c.lineTo(sideX, cy)
    c.stroke()
  } else if (code >= 0x2571 && code <= 0x2573) {
    c.beginPath()
    if (code !== 0x2572) {
      c.moveTo(x, y + h)
      c.lineTo(x + w, y)
    }
    if (code !== 0x2571) {
      c.moveTo(x, y)
      c.lineTo(x + w, y + h)
    }
    c.stroke()
  } else {
    // Dashes: 2504 to 250B have 3 and 4 of them, 254C to 254F have 2.
    const n = code - 0x2500
    const count = n >= 0x4c ? 2 : n < 8 ? 3 : 4
    const size = n & 1 ? heavy : light
    const upright = (n & 2) !== 0
    const long = upright ? h : w
    const gap = Math.max(1, Math.round(long / count / 3))
    for (let at = 0; at < count; at++) {
      const from = Math.round((long * at) / count) + (gap >> 1)
      const to = Math.round((long * (at + 1)) / count) - (gap - (gap >> 1))
      const middle = (upright ? mx : my) - ((size - light) >> 1)
      if (upright) fill(middle, from, middle + size, to)
      else fill(from, middle, to, middle + size)
    }
  }
}
