// 终端输出（DESIGN.md「代码与日志」）：按 xterm-256color 解释一行里的控制码，得到显示的文字和每段的颜色、字形。
// 支持 SGR 的 16 色、256 色、真彩色和加粗、变暗、斜体、下划线、反色、删除线；回车、退格、行内光标移动和清行按终端的结果显示
// （进度条只留最后的样子）；其余控制码（标题、超链接、字符集等）只去掉，不解释。
// “隐藏文字”（SGR 8）照常显示：日志用来核对执行过什么，不能有看不见的内容。
import { logColors } from './colors'

export interface AnsiStyle {
  color?: string
  background?: string
  bold?: boolean
  italic?: boolean
  underline?: boolean
  strike?: boolean
}
export interface AnsiSpan {
  text: string
  style?: AnsiStyle
}
/** text 是去掉控制码后的文字，查找、复制、下载都用它；spans 只在这一行有样式时才有。 */
export interface AnsiLine {
  text: string
  spans?: AnsiSpan[]
}

type Rgb = readonly [number, number, number]
/** 颜色：0–255 的调色板编号，或真彩色 */
type Color = number | Rgb
interface Sgr {
  fg?: Color
  bg?: Color
  bold?: boolean
  dim?: boolean
  italic?: boolean
  underline?: boolean
  inverse?: boolean
  strike?: boolean
}

const rgb = (hex: string): Rgb =>
  [1, 3, 5].map((i) => Number.parseInt(hex.slice(i, i + 2), 16)) as unknown as Rgb
const css = (c: Rgb): string => `rgb(${c.join(', ')})`

/** 深色和浅色外观各一套底色、文字色和 16 色，都已调到不低于 4.5:1（colors.ts）。换外观后由日志组件重新解析。 */
interface Surface {
  text: Rgb
  light: Rgb
  paper: Rgb
  fill: Rgb
  card: Rgb
  base: Rgb[]
  dark: boolean
}
const surfaces = (['light', 'dark'] as const).map((k): Surface => {
  const c = logColors[k]
  return {
    text: rgb(c.text),
    light: rgb(c.light),
    paper: rgb(c.paper),
    fill: rgb(c.fill),
    card: rgb(c.card),
    base: c.base.map(rgb),
    dark: k === 'dark',
  }
})
let on = surfaces[0]

/** 调色板编号 → 颜色。16–231 是 6 × 6 × 6 的色块，232–255 是灰阶，取值与 xterm 相同。 */
function palette(n: number, onColor: boolean): Rgb {
  if (n < 16) {
    // 浅色底上“白字”换成了深色；写在自己带底色的文字上时，白就是白、黑就是黑
    if (onColor && (n === 7 || n === 15)) return on.light
    if (onColor && on.dark && n === 0) return on.paper
    return on.base[n]
  }
  if (n >= 232) {
    const v = 8 + (n - 232) * 10
    return [v, v, v]
  }
  const step = (i: number) => (i ? 55 + i * 40 : 0)
  const m = n - 16
  return [step(Math.floor(m / 36)), step(Math.floor(m / 6) % 6), step(m % 6)]
}
/** 底色里的“白”是浅灰、“黑”是深色，和文字用的取值相反 */
function backdrop(c: Color): Rgb {
  if (typeof c !== 'number') return c
  if (on.dark && c === 0) return BLACK
  if (c === 7) return on.fill
  if (c === 15) return on.card
  return palette(c, false)
}

function luminance(c: Rgb): number {
  const [r, g, b] = c.map((v) =>
    v / 255 <= 0.03928 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4,
  )
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}
export function contrast(a: Rgb, b: Rgb): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}
const mix = (a: Rgb, b: Rgb, t: number): Rgb =>
  [0, 1, 2].map((i) => Math.round(a[i] + (b[i] - a[i]) * t)) as unknown as Rgb

const BLACK: Rgb = [0, 0, 0]
const WHITE: Rgb = [255, 255, 255]
/** 程序按深色终端选的颜色在浅色底上常常看不清（如亮黄、亮青）：保持色相，往黑或往白调到 4.5:1（任何底色上两头至少有一头够得着）。 */
function readable(fg: Rgb, bg: Rgb): Rgb {
  if (contrast(fg, bg) >= 4.5) return fg
  const end = contrast(BLACK, bg) >= contrast(WHITE, bg) ? BLACK : WHITE
  for (let t = 0.1; t < 1; t += 0.1) {
    const c = mix(fg, end, t)
    if (contrast(c, bg) >= 4.5) return c
  }
  return end
}

const styles = new Map<string, AnsiStyle | undefined>()
function toStyle(s: Sgr): AnsiStyle | undefined {
  const key = (on.dark ? 'd' : 'l') + JSON.stringify(s)
  if (styles.has(key)) return styles.get(key)
  let bg = s.bg === undefined ? undefined : backdrop(s.bg)
  let fg = s.fg === undefined ? undefined : typeof s.fg === 'number' ? palette(s.fg, !!bg) : s.fg
  if (s.inverse) [fg, bg] = [bg ?? on.paper, s.fg === undefined ? on.text : backdrop(s.fg)]
  if (s.dim) fg = mix(fg ?? on.text, bg ?? on.paper, 0.35)
  // 只写了底色：字用正文色或象牙白里更清楚的一个
  if (!fg && bg) fg = contrast(on.text, bg) >= contrast(on.light, bg) ? on.text : on.light
  if (fg) fg = readable(fg, bg ?? on.paper)
  const out: AnsiStyle = {
    ...(fg && { color: css(fg) }),
    ...(bg && { background: css(bg) }),
    ...(s.bold && { bold: true }),
    ...(s.italic && { italic: true }),
    ...(s.underline && { underline: true }),
    ...(s.strike && { strike: true }),
  }
  const value = Object.keys(out).length ? out : undefined
  if (styles.size > 2000) styles.clear()
  styles.set(key, value)
  return value
}

/** 扩展颜色：38;5;n、38;2;r;g;b，以及用冒号分隔的写法（38:5:n、38:2::r:g:b）。返回颜色和用掉的参数个数。 */
function extended(params: string[], i: number): [Color | undefined, number] {
  const byte = (v: string | undefined) => {
    const n = Number(v || 0)
    return n >= 0 && n <= 255 ? n : undefined
  }
  const triple = (v: (string | undefined)[]): Rgb | undefined => {
    const c = v.map(byte)
    return c.some((x) => x === undefined) ? undefined : (c as unknown as Rgb)
  }
  if (params[i].includes(':')) {
    const sub = params[i].split(':')
    if (sub[1] === '5') return [byte(sub[2]), 0]
    return [
      sub[1] === '2'
        ? triple(sub.length > 5 ? sub.slice(3, 6) : [sub[2], sub[3], sub[4]])
        : undefined,
      0,
    ]
  }
  if (params[i + 1] === '5') return [byte(params[i + 2]), 2]
  if (params[i + 1] === '2') return [triple([params[i + 2], params[i + 3], params[i + 4]]), 4]
  return [undefined, 1]
}

function applySgr(prev: Sgr, raw: string): Sgr {
  let s: Sgr = { ...prev }
  const params = raw.split(';')
  for (let i = 0; i < params.length; i++) {
    const n = Number.parseInt(params[i] || '0', 10)
    if (n === 0) s = {}
    else if (n === 1) s.bold = true
    else if (n === 2) s.dim = true
    else if (n === 3) s.italic = true
    else if (n === 4) s.underline = params[i] !== '4:0'
    else if (n === 7) s.inverse = true
    else if (n === 9) s.strike = true
    else if (n === 21) s.underline = true
    else if (n === 22) {
      s.bold = false
      s.dim = false
    } else if (n === 23) s.italic = false
    else if (n === 24) s.underline = false
    else if (n === 27) s.inverse = false
    else if (n === 29) s.strike = false
    else if (n >= 30 && n <= 37) s.fg = n - 30
    else if (n >= 40 && n <= 47) s.bg = n - 40
    else if (n >= 90 && n <= 97) s.fg = n - 82
    else if (n >= 100 && n <= 107) s.bg = n - 92
    else if (n === 39) s.fg = undefined
    else if (n === 49) s.bg = undefined
    else if (n === 38 || n === 48 || n === 58) {
      const [color, used] = extended(params, i)
      i += used
      if (color !== undefined && n === 38) s.fg = color
      if (color !== undefined && n === 48) s.bg = color
    }
  }
  return s
}

const ESC = String.fromCharCode(27)
const CSI8 = String.fromCharCode(0x9b)
const BEL = String.fromCharCode(7)
/** 去掉 \t 以外的控制字符（C0、DEL、C1） */
const CONTROL = '[\\x00-\\x08\\x0a-\\x1f\\x7f-\\x9f]'
const HAS_CONTROL = new RegExp(CONTROL)
/** 1 参数、2 结尾字母（CSI）；其余是要去掉的控制串，没写完的也去掉 */
const TOKEN = new RegExp(
  `(?:${ESC}\\[|${CSI8})([0-?]*)[ -/]*([@-~]|$)` +
    `|${ESC}\\][^${BEL}${ESC}]*(?:${BEL}|${ESC}\\\\|$)` +
    `|${ESC}[PX^_][^${ESC}]*(?:${ESC}\\\\|$)` +
    `|${ESC}[ -/]*(?:[0-~]|$)` +
    `|${CONTROL}`,
  'g',
)
/** 占两列的字（中日韩文字和全角标点）：回车覆盖时按列对齐 */
const WIDE =
  /[\u1100-\u115f\u2e80-\ua4cf\uac00-\ud7a3\uf900-\ufaff\ufe30-\ufe4f\uff00-\uff60\uffe0-\uffe6]/

interface Cell {
  ch: string
  style?: AnsiStyle
}

/** 一行的内容：平时只往后追加整段；遇到回车、退格、光标移动、清行，才拆成一格一格来改。 */
class Row {
  private spans: AnsiSpan[] = []
  private cells?: Cell[]
  private col = 0

  write(text: string, style?: AnsiStyle) {
    if (!text) return
    if (!this.cells) {
      const last = this.spans[this.spans.length - 1]
      if (last && last.style === style) last.text += text
      else this.spans.push({ text, style })
      return
    }
    for (const ch of text) {
      while (this.cells.length < this.col) this.cells.push({ ch: ' ' })
      this.cells[this.col++] = { ch, style }
      if (WIDE.test(ch)) this.cells[this.col++] = { ch: '', style }
    }
  }
  private grid(): Cell[] {
    if (!this.cells) {
      const spans = this.spans
      this.cells = []
      this.spans = []
      for (const sp of spans) this.write(sp.text, sp.style)
    }
    return this.cells
  }
  /** 移到第几列（从 0 起）；上限防止异常输出撑出一行空格 */
  moveTo(col: (now: number) => number) {
    this.grid()
    this.col = Math.min(1000, Math.max(0, col(this.col)))
  }
  /** 清行：0 光标到行尾，1 行首到光标，2 整行 */
  erase(mode: string) {
    const cells = this.grid()
    if (mode === '' || mode === '0') cells.length = Math.min(cells.length, this.col)
    else if (mode === '2') cells.length = 0
    else if (mode === '1')
      for (let i = 0; i <= this.col && i < cells.length; i++) cells[i] = { ch: ' ' }
  }
  result(): AnsiLine {
    if (this.cells) {
      const cells = this.cells
      this.cells = undefined
      for (const c of cells) this.write(c.ch, c.style)
    }
    const text = this.spans.map((s) => s.text).join('')
    return this.spans.some((s) => s.style) ? { text, spans: this.spans } : { text }
  }
}

/** 逐行解析；颜色会延续到后面的行，直到程序重置，所以要从第一行起按顺序喂。 */
export function createAnsiParser(dark = false): (line: string) => AnsiLine {
  let sgr: Sgr = {}
  let style: AnsiStyle | undefined
  return (line) => {
    on = surfaces[dark ? 1 : 0]
    if (!HAS_CONTROL.test(line))
      return style && line ? { text: line, spans: [{ text: line, style }] } : { text: line }
    const row = new Row()
    let at = 0
    for (const m of line.matchAll(TOKEN)) {
      row.write(line.slice(at, m.index), style)
      at = m.index + m[0].length
      const count = Math.max(1, Number.parseInt(m[1] || '1', 10) || 1)
      if (m[2] === 'm') {
        // 带 ?、>、= 前缀的是私有控制码（如 ESC[>4;2m），不是颜色
        if (/^[\d;:]*$/.test(m[1])) {
          sgr = applySgr(sgr, m[1])
          style = toStyle(sgr)
        }
      } else if (m[2] === 'K') row.erase(m[1])
      else if (m[2] === 'G') row.moveTo(() => count - 1)
      else if (m[2] === 'C') row.moveTo((c) => c + count)
      else if (m[2] === 'D') row.moveTo((c) => c - count)
      else if (m[0] === '\r' && at < line.length) row.moveTo(() => 0)
      else if (m[0] === '\b') row.moveTo((c) => c - 1)
    }
    row.write(line.slice(at), style)
    return row.result()
  }
}

/** 去掉控制码后的文字：表格单元格、提示语等不显示颜色的地方用。多行文字逐行处理。 */
export function stripAnsi(text: string): string {
  if (!HAS_CONTROL.test(text.replace(/\n/g, ''))) return text
  const parse = createAnsiParser()
  return text
    .replace(/\r\n/g, '\n')
    .split('\n')
    .map((line) => parse(line).text)
    .join('\n')
}
