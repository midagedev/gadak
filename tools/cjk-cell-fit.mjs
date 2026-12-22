#!/usr/bin/env node
/*
 * cjk-cell-fit — does a CJK glyph fill its two cells? (GDK-1597)
 *
 * The defect this measures is perceptual, and the axis that missed it was
 * the absence of a perceptual axis: `web/src/lib/terminal/font-stack.test.ts`
 * pins the font stack as *text*, and every other gate was green while the
 * Korean in docs/media/terminal-hero-poster.ko.png read as
 * "라 벨 별  비 율 ... 만 들 겠 습 니 다" — a void after every syllable.
 * A gate that measures the name of a font can never see that.
 *
 * So this measures pixels. The numbers here are from xterm.js, which drew
 * the pane then: it laid a CJK codepoint across two cells, derived the cell
 * from the *Latin* advance, and padded the difference with per-span
 * letterSpacing rather than scaling the glyph. The visible
 * signature is therefore very specific: inside a run of CJK with no spaces,
 * voids appear at a fixed width that is a large fraction of a cell — wider
 * than the hairline breaks inside a syllable, narrower than a space.
 *
 * The metric is that band. For one text line:
 *
 *   midVoidRatio = (columns belonging to a void run whose width is in
 *                   [0.4 cell, 0.8 cell]) / (columns in the line's extent)
 *
 * Latin sits near zero because Menlo's inter-letter gaps are 1-3px (below
 * 0.4 cell) and its spaces are 9-14px (above 0.8 cell) — the band is empty
 * unless something is padding cells.
 *
 * Threshold derivation (2026-09-09, GDK-1597, every value from a run
 * recorded in this round; --png numbers off
 * docs/media/terminal-hero-poster.ko.png crop 40,670,900,230 at cell 8px,
 * --render numbers off both engines at deviceScaleFactor 2):
 *
 *   padded   13.13 15.34 18.45 19.75 19.93 22.70 23.96 27.95   min 13.13
 *   filled    1.26  1.26  1.26  6.31  6.33  7.33                max  7.33
 *   Latin     0.00  0.00  0.00  0.00  1.88                      max  1.88
 *
 * The filled set is not zero because a glyph's own side bearings live in
 * the band: a corrected Hangul row measures 1.26% and a corrected kana row
 * 6.3-7.3%, because Hiragino's kana genuinely do not fill their em box. A
 * first cut of this tool put the bar at 6.0% / +5.0 and failed that kana
 * row on WebKit — the bar was a target, not a contract. Re-derived to sit
 * inside the real gap:
 *
 *   FAIL when a CJK line's midVoidRatio exceeds MAX_ABS (9.0%)
 *        or exceeds the Latin reference by more than MAX_OVER_LATIN (8.0)
 *
 * 9.0 is 1.7 points above the highest correct measurement and 4.1 below the
 * lowest defective one. Widening it further would start admitting the
 * defect; narrowing it fails a font's own design. The narrow side of that
 * margin is kana side bearings, so a face change on the Japanese side is
 * the thing most likely to move this bar — re-derive from a fresh table
 * rather than nudging the constant.
 *
 * Every measurement is printed, not just the verdict — "what is the CJK
 * spacing in this capture" is meant to be one command.
 *
 * To measure the pane as it is, take a picture of it: TERMINAL_SHOT_DIR with
 * `capture CJK cell fit` in e2e/terminal.spec.ts.
 *
 * macOS note: the verdicts are about font
 * resolution on this platform. A Linux run can explore; it must not gate.
 *
 * Usage
 *   node tools/cjk-cell-fit.mjs --advances           candidate-face table
 *   ... --engine=webkit                              the desktop/phone engine
 *   node tools/cjk-cell-fit.mjs --png docs/media/terminal-hero-poster.ko.png \
 *        --crop 40,670,900,230 --cell 8
 *
 * Shots and JSON land in tools/cjk-cell-fit.out/ (untracked, delete freely)
 * unless --out says otherwise. Nothing outside that directory is written and
 * nothing is downloaded: the faces are the system's own.
 */
import fs from 'node:fs'
import path from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const ROOT = path.resolve(__dirname, '..')
const require_ = createRequire(import.meta.url)
const { chromium, webkit } = require_(path.join(ROOT, 'node_modules', 'playwright'))

// ── Thresholds ─────────────────────────────────────────────────────────────
// Derived 2026-09-09 (GDK-1597) from the three populations tabulated in the
// header: padded 13.13-27.95, correctly filled 1.26-7.33, Latin 0.00-1.88.
// 9.0 / +8.0 sits inside the 7.33-13.13 gap. The header records why the
// first cut at 6.0 / +5.0 was wrong.
const MAX_ABS = Number(process.env.CJK_MAX_ABS ?? 9.0)
const MAX_OVER_LATIN = Number(process.env.CJK_MAX_OVER_LATIN ?? 8.0)
// The void-run band, in cells. Below MID_LO are the hairline breaks inside a
// syllable and between Latin letters; above MID_HI is a space.
const MID_LO = 0.4
const MID_HI = 0.8
// Ink threshold: |luminance - background| in 0-255. Recorded per run, and
// the verdict is re-reported at 30 and 60 so a result that flips on the
// threshold is visible rather than silent.
const TH = Number(process.env.CJK_TH ?? 40)

// ── Candidate faces (--advances) ───────────────────────────────────────────
// The 1:2 question, answered by measurement rather than by reputation. A
// face is "present" when its advance differs from a deliberately absent
// family's: a canvas asked for a missing family answers in the default face
// without complaining, so equality with the absent baseline is the only
// available absence test.
const CANDIDATES = [
  'Menlo', 'Monaco', 'SF Mono', 'Andale Mono', 'Courier New', 'Consolas',
  'Liberation Mono', 'DejaVu Sans Mono', 'Cascadia Mono', 'JetBrains Mono',
  'Apple SD Gothic Neo', 'AppleGothic', 'Malgun Gothic', 'NanumGothic',
  'NanumGothicCoding', 'D2Coding', 'Sarasa Mono K', 'Sarasa Mono J',
  'Sarasa Term K', 'Noto Sans Mono CJK KR', 'Noto Sans Mono CJK JP',
  'Noto Sans CJK KR', 'Noto Sans KR', 'Source Han Mono K',
  'Hiragino Sans', 'Hiragino Kaku Gothic ProN', 'Yu Gothic', 'Meiryo',
  'MS Gothic', 'Osaka-Mono', 'Osaka', 'Arial Unicode MS', 'Iosevka Term',
]

// ── args ───────────────────────────────────────────────────────────────────
const argv = process.argv.slice(2)
const flag = (n) => argv.includes(n)
const val = (n, d = null) => {
  const eq = argv.find((a) => a.startsWith(n + '='))
  if (eq) return eq.slice(n.length + 1)
  const i = argv.indexOf(n)
  return i >= 0 && argv[i + 1] && !argv[i + 1].startsWith('--') ? argv[i + 1] : d
}
const engineName = val('--engine', 'chromium')
if (!['chromium', 'webkit'].includes(engineName)) {
  console.error(`cjk-cell-fit: unknown engine ${engineName} (chromium|webkit)`)
  process.exit(64)
}
const OUT = path.resolve(val('--out', path.join(__dirname, 'cjk-cell-fit.out')))
const asJson = flag('--json')

if (!flag('--advances') && !val('--png')) {
  console.error('cjk-cell-fit: --png <file> --crop x,y,w,h, or --advances')
  process.exit(64)
}

// ── The measurement, as a string the page evaluates ────────────────────────
// Given an ImageData-backed grid it finds
// text lines, then per line the void runs inside the line's ink extent.
const MEASURE_FN = `
function measureBand(data, w, h, th) {
  const lum = (i) => 0.2126 * data[i] + 0.7152 * data[i + 1] + 0.0722 * data[i + 2]
  const hist = new Map()
  for (let i = 0; i < data.length; i += 4) {
    const k = Math.round(lum(i) / 4) * 4
    hist.set(k, (hist.get(k) ?? 0) + 1)
  }
  const bg = [...hist.entries()].sort((a, b) => b[1] - a[1])[0][0]
  const ink = (x, y) => Math.abs(lum((y * w + x) * 4) - bg) > th
  const rowInk = []
  for (let y = 0; y < h; y++) { let n = 0; for (let x = 0; x < w; x++) if (ink(x, y)) n++; rowInk.push(n) }
  const bands = []
  let s = -1
  for (let y = 0; y <= h; y++) {
    const on = y < h && rowInk[y] > 0
    if (on && s < 0) s = y
    if (!on && s >= 0) { if (y - s >= 5) bands.push([s, y - 1]); s = -1 }
  }
  // Two blind spots this band mode had until GDK-1743, both of which
  // reported PASS on the exact lines a vision pass had called out.
  //
  // (1) A row the terminal painted a background on — an echoed prompt drawn
  //     inverse — is ink from end to end when "ink" means "unlike the
  //     frame's background". Its extent came back as the full crop width
  //     with zero voids, which scores 0% and looks perfect. So each band
  //     gets its own background: the most common luminance *inside that
  //     band*, which is the painted bar on an inverse row and the terminal
  //     background everywhere else.
  //
  // (2) Consecutive text lines merge into one band whenever no row between
  //     them is completely blank, and the merged column profile is the OR
  //     of both lines — a void in one is filled by the other. On the poster
  //     the two halves of a wrapped bullet merged exactly this way. A band
  //     taller than 1.6x the median is therefore cut into median-height
  //     slices rather than measured whole.
  const bandH = bands.map(([a, b]) => b - a + 1).sort((a, b) => a - b)
  const medH = bandH.length ? bandH[Math.floor(bandH.length / 2)] : 0
  const split = []
  for (const [y0, y1] of bands) {
    const hgt = y1 - y0 + 1
    const n = medH > 0 && hgt > medH * 1.6 ? Math.round(hgt / medH) : 1
    if (n <= 1) { split.push([y0, y1, false]); continue }
    // Cut at the thinnest row near each nominal boundary rather than at the
    // boundary itself: two lines that merged did so because their ink
    // touches, and the seam is where it touches least. An arithmetic cut
    // lands mid-glyph and moves ink from one line onto the other.
    const step = hgt / n
    const cuts = [y0]
    for (let i = 1; i < n; i++) {
      const at = y0 + Math.round(i * step)
      const span = Math.max(1, Math.round(step * 0.25))
      let best = at
      for (let y = Math.max(y0 + 1, at - span); y <= Math.min(y1, at + span); y++) {
        if (rowInk[y] < rowInk[best]) best = y
      }
      cuts.push(best)
    }
    cuts.push(y1 + 1)
    for (let i = 0; i < n; i++) split.push([cuts[i], cuts[i + 1] - 1, true])
  }
  const lines = []
  for (const [y0, y1, wasSplit] of split) {
    // This band's own background, so a painted row is measured against its
    // paint rather than against the frame.
    const bh = new Map()
    for (let y = y0; y <= y1; y++) {
      for (let x = 0; x < w; x++) {
        const k = Math.round(lum((y * w + x) * 4) / 4) * 4
        bh.set(k, (bh.get(k) ?? 0) + 1)
      }
    }
    const bandBg = [...bh.entries()].sort((a, b) => b[1] - a[1])[0][0]
    const bink = (x, y) => Math.abs(lum((y * w + x) * 4) - bandBg) > th
    const prof = []
    for (let x = 0; x < w; x++) { let n = 0; for (let y = y0; y <= y1; y++) if (bink(x, y)) n++; prof.push(n) }
    const first = prof.findIndex((v) => v > 0)
    const last = prof.length - 1 - [...prof].reverse().findIndex((v) => v > 0)
    if (first < 0 || last <= first) continue
    const voids = []
    let vs = -1
    for (let x = first; x <= last + 1; x++) {
      const on = x <= last && prof[x] > 0
      if (!on && vs < 0) vs = x
      if (on && vs >= 0) { voids.push(x - vs); vs = -1 }
    }
    // period: autocorrelation of the ink profile over the extent. Reported
    // for orientation and for --png auto-classification; never a verdict.
    const seg = prof.slice(first, last + 1)
    const mean = seg.reduce((a, b) => a + b, 0) / seg.length
    const z = seg.map((v) => v - mean)
    const den = z.reduce((a, b) => a + b * b, 0) || 1
    let peak = { k: 0, r: -1 }
    for (let k = 4; k <= 24; k++) {
      let acc = 0
      for (let i = 0; i + k < z.length; i++) acc += z[i] * z[i + k]
      const r = acc / den
      if (r > peak.r) peak = { k, r }
    }
    lines.push({ y0, y1, bandBg, wasSplit, first, last, extent: last - first + 1, voids, period: peak.k, periodR: peak.r })
  }
  return { bg, lines }
}
`

/** Per-line ratios for a given cell width. Pure, so both modes share it. */
function scoreLine(line, cell, th) {
  const lo = MID_LO * cell
  const hi = MID_HI * cell
  const mid = line.voids.filter((v) => v >= lo && v <= hi)
  const midCols = mid.reduce((a, b) => a + b, 0)
  return {
    ...line,
    th,
    cell,
    midBand: [Number(lo.toFixed(2)), Number(hi.toFixed(2))],
    midRuns: mid.length,
    midCols,
    midVoidRatio: Number(((midCols / line.extent) * 100).toFixed(2)),
    voidHist: [...line.voids.reduce((m, v) => m.set(v, (m.get(v) ?? 0) + 1), new Map())]
      .sort((a, b) => a[0] - b[0])
      .map(([k, n]) => `${k}px x${n}`)
      .join(' '),
  }
}

function verdict(cjk, latin) {
  const ref = latin.length ? Math.max(...latin.map((l) => l.midVoidRatio)) : 0
  const findings = []
  for (const c of cjk) {
    if (c.midVoidRatio > MAX_ABS) {
      findings.push(`line y=${c.y0}-${c.y1}: midVoidRatio ${c.midVoidRatio}% > MAX_ABS ${MAX_ABS}%`)
    } else if (c.midVoidRatio - ref > MAX_OVER_LATIN) {
      findings.push(
        `line y=${c.y0}-${c.y1}: midVoidRatio ${c.midVoidRatio}% exceeds the Latin reference ` +
          `${ref}% by ${(c.midVoidRatio - ref).toFixed(2)} > ${MAX_OVER_LATIN}`,
      )
    }
  }
  return { latinRef: ref, findings, pass: findings.length === 0 }
}

function report(title, cjk, latin, extra = {}) {
  const v = verdict(cjk, latin)
  console.log(`\n── ${title} ───────────────────────────────────`)
  for (const [k, x] of Object.entries(extra)) console.log(`   ${k}: ${x}`)
  console.log(
    `   ink threshold ${TH}   mid-void band [${MID_LO}, ${MID_HI}] cell = ` +
      `${(cjk[0] ?? latin[0])?.midBand?.join('..')}px   cell ${(cjk[0] ?? latin[0])?.cell}px`,
  )
  console.log('   role   y-range   extent  period  midRuns  midCols  midVoidRatio')
  const row = (r, role) =>
    console.log(
      `   ${role.padEnd(6)} ${(r.y0 + '-' + r.y1).padStart(8)} ${String(r.extent).padStart(7)} ` +
        `${String(r.period).padStart(7)} ${String(r.midRuns).padStart(8)} ${String(r.midCols).padStart(8)} ` +
        `${String(r.midVoidRatio).padStart(12)}%`,
    )
  for (const r of cjk) row(r, 'CJK')
  for (const r of latin) row(r, 'Latin')
  console.log('   void-run histograms (inside the line extent):')
  for (const r of [...cjk, ...latin]) console.log(`     y=${r.y0}-${r.y1}: ${r.voidHist}`)
  console.log(`   Latin reference ${v.latinRef}%   MAX_ABS ${MAX_ABS}%   MAX_OVER_LATIN ${MAX_OVER_LATIN}`)
  if (v.pass) {
    console.log('   PASS — every CJK line fills its cells.')
  } else {
    console.log('   FAIL — a CJK line is padded, not filled:')
    for (const f of v.findings) console.log(`     ${f}`)
  }
  return v
}

// ── Mode: --advances ───────────────────────────────────────────────────────
async function modeAdvances(browser) {
  const page = await browser.newPage()
  await page.setContent('<body>x</body>')
  const rows = await page.evaluate((cands) => {
    const c = document.createElement('canvas').getContext('2d')
    const adv = (fam, ch) => { c.font = `100px ${fam}`; return c.measureText(ch).width / 100 }
    const ABSENT = "'__gadak_absent_family__'"
    return cands.map((f) => {
      const q = `'${f}'`
      const M = adv(q, 'M')
      const ko = adv(q, '가')
      const ja = adv(q, 'あ')
      const present = !(M === adv(ABSENT, 'M') && ko === adv(ABSENT, '가'))
      return { f, present, M, ko, ja }
    })
  }, CANDIDATES)
  console.log('\n── candidate faces on this machine (advance in em, 100px canvas) ──')
  console.log('   Note: a Latin-only face answers the CJK columns in whatever the')
  console.log('   engine fell back to, so those columns describe the *pair*, which')
  console.log('   is exactly what the cell sees.\n')
  console.log('   present  family                       M       가      あ     가:M   あ:M')
  for (const r of rows) {
    console.log(
      `   ${(r.present ? 'yes' : ' - ').padEnd(8)} ${r.f.padEnd(27)} ` +
        `${r.M.toFixed(4)} ${r.ko.toFixed(4)} ${r.ja.toFixed(4)} ` +
        `${(r.ko / r.M).toFixed(3)} ${(r.ja / r.M).toFixed(3)}`,
    )
  }
  console.log('\n   The cell wants 2.000. A face is a selection-only fix only if it')
  console.log('   both leads the stack for Latin and reaches 2.000 for its script.')
  await page.close()
  return rows
}

// ── Mode: --png ────────────────────────────────────────────────────────────
async function modePng(browser) {
  const file = val('--png')
  const crop = (val('--crop') ?? '').split(',').map(Number)
  if (!file || crop.length !== 4 || crop.some((n) => !Number.isFinite(n))) {
    console.error('cjk-cell-fit: --png <file> needs --crop x,y,w,h')
    process.exit(64)
  }
  const b64 = fs.readFileSync(path.resolve(file)).toString('base64')
  const page = await browser.newPage()
  await page.setContent('<body></body>')
  const raw = await page.evaluate(
    async ([b64, x, y, w, h, th, fn]) => {
      // eslint-disable-next-line no-eval
      eval(fn)
      const img = new Image()
      img.src = 'data:image/png;base64,' + b64
      await img.decode()
      const c = document.createElement('canvas')
      c.width = w
      c.height = h
      const g = c.getContext('2d')
      g.drawImage(img, x, y, w, h, 0, 0, w, h)
      // eslint-disable-next-line no-undef
      return measureBand(g.getImageData(0, 0, w, h).data, w, h, th)
    },
    [b64, crop[0], crop[1], crop[2], crop[3], TH, MEASURE_FN],
  )
  await page.close()

  const cellArg = val('--cell')
  // The Latin period is the cell. Auto-derivation is the *smallest* strong
  // period across the band's lines; it is a guess and is labelled as one, so
  // a capture whose cell matters gets --cell.
  const periods = raw.lines.map((l) => l.period).filter((k) => k >= 4)
  const cell = cellArg ? Number(cellArg) : Math.min(...periods)
  const pick = (n) => (val(n) ?? '').split(',').filter((s) => s !== '').map(Number)
  let cjkIdx = pick('--cjk')
  let latinIdx = pick('--latin')
  if (!cjkIdx.length && !latinIdx.length) {
    raw.lines.forEach((l, i) => {
      if (Math.abs(l.period - 2 * cell) <= 2) cjkIdx.push(i)
      else if (Math.abs(l.period - cell) <= 2 || Math.abs(l.period - cell / 2) <= 1) latinIdx.push(i)
    })
  }
  const scored = raw.lines.map((l) => scoreLine(l, cell, TH))
  console.log(`\n   all ${scored.length} text lines in the band (index: y-range  period  midVoidRatio):`)
  scored.forEach((l, i) =>
    console.log(
      `     [${i}] y=${l.y0}-${l.y1}  period ${l.period}  ${l.midVoidRatio}%` +
        `${l.wasSplit ? '  (cut out of a merged band)' : ''}` +
        `${l.bandBg !== raw.bg ? `  (own background ${l.bandBg})` : ''}`,
    ),
  )
  // A line the period rule recognised as neither is judged by nothing. That
  // silence is what a report about one specific line runs into, so name
  // them: the wrapped continuation on the poster classifies as neither
  // (period 23 against a 15.66px cell pair), and before GDK-1743 it was
  // simply absent from the verdict rather than reported as unjudged.
  const unclassified = scored
    .map((_, i) => i)
    .filter((i) => !cjkIdx.includes(i) && !latinIdx.includes(i))
  if (unclassified.length) {
    console.log(
      `   not judged: ${unclassified.map((i) => `[${i}] y=${scored[i].y0}-${scored[i].y1} ` +
        `period ${scored[i].period} ${scored[i].midVoidRatio}%`).join(', ')}` +
        `\n     — the period rule matched neither role. Give --cjk/--latin to judge them.`,
    )
  }
  const v = report(
    `${path.relative(ROOT, path.resolve(file))} crop ${crop.join(',')}`,
    cjkIdx.map((i) => scored[i]).filter(Boolean),
    latinIdx.map((i) => scored[i]).filter(Boolean),
    {
      cell: `${cell}px ${cellArg ? '(given)' : '(auto: smallest strong period — a guess)'}`,
      'line roles': `CJK [${cjkIdx}] Latin [${latinIdx}]${
        pick('--cjk').length || pick('--latin').length ? ' (given)' : ' (auto by period)'
      }`,
      background: `luminance ${raw.bg}`,
    },
  )
  return { mode: 'png', file, crop, cell, lines: scored, verdict: v }
}

// ── main ───────────────────────────────────────────────────────────────────
const browser = await (engineName === 'webkit' ? webkit : chromium).launch()
let result
try {
  if (flag('--advances')) result = { mode: 'advances', rows: await modeAdvances(browser) }
  else result = await modePng(browser)
} finally {
  await browser.close()
}
if (asJson) {
  fs.mkdirSync(OUT, { recursive: true })
  const f = path.join(OUT, `${result.mode}-${engineName}.json`)
  fs.writeFileSync(f, JSON.stringify(result, null, 2))
  console.log(`\n   json: ${path.relative(ROOT, f)}`)
}
console.log('')
process.exit(result.verdict && !result.verdict.pass ? 1 : 0)
