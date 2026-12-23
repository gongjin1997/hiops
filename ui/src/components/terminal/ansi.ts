import { terminalTheme as t, xterm256 } from './palette'

export interface AnsiStyle {
  fg?: string
  bg?: string
  bold?: boolean
  dim?: boolean
  italic?: boolean
  underline?: boolean
  inverse?: boolean
  strike?: boolean
}

export interface AnsiSegment {
  text: string
  style: AnsiStyle
}

const ESC = String.fromCharCode(27)
const CSI8 = String.fromCharCode(0x9b)
const BEL = String.fromCharCode(7)
/** \t 以外的控制字符（C0、DEL、C1） */
const CONTROL = '[\\x00-\\x08\\x0a-\\x1f\\x7f-\\x9f]'
const HAS_CONTROL = new RegExp(CONTROL)
/** 1 参数、2 结尾字母（CSI）；其余是要去掉的控制串（标题、超链接、字符集等），没写完的也去掉 */
const TOKEN = new RegExp(
  `(?:${ESC}\\[|${CSI8})([0-?]*)[ -/]*([@-~]|$)` +
    `|${ESC}\\][^${BEL}${ESC}]*(?:${BEL}|${ESC}\\\\|$)` +
    `|${ESC}[PX^_][^${ESC}]*(?:${ESC}\\\\|$)` +
    `|${ESC}[ -/]*(?:[0-~]|$)` +
    `|${CONTROL}`,
  'g',
)

/** 扩展颜色：38;5;n、38;2;r;g;b，以及冒号写法（38:5:n、38:2::r:g:b）。返回颜色和多用掉的参数个数 */
function extended(params: string[], i: number): [string | undefined, number] {
  const byte = (v?: string) => {
    const n = Number(v || 0)
    return n >= 0 && n <= 255 ? n : undefined
  }
  const indexed = (v?: string) => {
    const n = byte(v)
    return n === undefined ? undefined : xterm256(n)
  }
  const direct = (v: (string | undefined)[]) => {
    const c = v.map(byte)
    return c.includes(undefined) ? undefined : `rgb(${c.join(', ')})`
  }
  if (params[i]!.includes(':')) {
    const sub = params[i]!.split(':')
    if (sub[1] === '5') return [indexed(sub[2]), 0]
    if (sub[1] !== '2') return [undefined, 0]
    return [direct(sub.length > 5 ? sub.slice(3, 6) : [sub[2], sub[3], sub[4]]), 0]
  }
  if (params[i + 1] === '5') return [indexed(params[i + 2]), 2]
  if (params[i + 1] === '2') return [direct([params[i + 2], params[i + 3], params[i + 4]]), 4]
  return [undefined, 1]
}

function applyCodes(style: AnsiStyle, raw: string): AnsiStyle {
  let s: AnsiStyle = { ...style }
  const params = raw.split(';')
  for (let i = 0; i < params.length; i++) {
    const c = Number.parseInt(params[i] || '0', 10)
    if (c === 0) s = {}
    else if (c === 1) s.bold = true
    else if (c === 2) s.dim = true
    else if (c === 3) s.italic = true
    else if (c === 4) s.underline = params[i] !== '4:0'
    else if (c === 7) s.inverse = true
    else if (c === 9) s.strike = true
    else if (c === 21) s.underline = true
    else if (c === 22) {
      delete s.bold
      delete s.dim
    } else if (c === 23) delete s.italic
    else if (c === 24) delete s.underline
    else if (c === 27) delete s.inverse
    else if (c === 29) delete s.strike
    else if (c >= 30 && c <= 37) s.fg = xterm256(c - 30)
    else if (c >= 90 && c <= 97) s.fg = xterm256(c - 90 + 8)
    else if (c >= 40 && c <= 47) s.bg = xterm256(c - 40)
    else if (c >= 100 && c <= 107) s.bg = xterm256(c - 100 + 8)
    else if (c === 39) delete s.fg
    else if (c === 49) delete s.bg
    else if (c === 38 || c === 48 || c === 58) {
      const [color, used] = extended(params, i)
      i += used
      if (color && c === 38) s.fg = color
      if (color && c === 48) s.bg = color
    }
  }
  return s
}

/** 占两列的字（中日韩文字和全角标点）：回车覆盖时按列对齐 */
const WIDE =
  /[\u1100-\u115f\u2e80-\ua4cf\uac00-\ud7a3\uf900-\ufaff\ufe30-\ufe4f\uff00-\uff60\uffe0-\uffe6]/

interface Cell {
  ch: string
  style: AnsiStyle
}

/** 一行的内容：平时只往后追加整段；遇到回车、退格、光标移动、清行，才拆成一格一格来改 */
class Row {
  private segments: AnsiSegment[] = []
  private cells?: Cell[]
  private col = 0

  write(text: string, style: AnsiStyle) {
    if (!text) return
    if (!this.cells) {
      const last = this.segments[this.segments.length - 1]
      if (last && last.style === style) last.text += text
      else this.segments.push({ text, style })
      return
    }
    for (const ch of text) {
      while (this.cells.length < this.col) this.cells.push({ ch: ' ', style: {} })
      this.cells[this.col++] = { ch, style }
      if (WIDE.test(ch)) this.cells[this.col++] = { ch: '', style }
    }
  }
  private grid(): Cell[] {
    if (!this.cells) {
      const before = this.segments
      this.cells = []
      this.segments = []
      for (const s of before) this.write(s.text, s.style)
    }
    return this.cells
  }
  /** 移到第几列（从 0 起）；上限防止异常输出撑出一长行空格 */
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
      for (let i = 0; i <= this.col && i < cells.length; i++) cells[i] = { ch: ' ', style: {} }
  }
  result(): AnsiSegment[] {
    if (this.cells) {
      const cells = this.cells
      this.cells = undefined
      for (const c of cells) this.write(c.ch, c.style)
    }
    return this.segments
  }
}

/**
 * 把终端输出的一行按 xterm-256color 解释成带样式的片段。
 * 支持 16 色、256 色、真彩色和粗体、变暗、斜体、下划线、反色、删除线；回车、退格、行内光标移动和清行
 * 按终端的结果显示（进度条只留最后的样子）；其余控制码只去掉。
 * “隐藏文字”（SGR 8）照常显示：日志用来核对执行过什么，不能有看不见的内容。
 * state 传入上一行结束时的样式，返回本行结束时的样式（颜色可以跨行延续）。
 */
export function parseAnsi(
  line: string,
  state: AnsiStyle = {},
): { segments: AnsiSegment[]; state: AnsiStyle } {
  if (!HAS_CONTROL.test(line))
    return { segments: line ? [{ text: line, style: state }] : [], state }
  const row = new Row()
  let style = state
  let at = 0
  for (const m of line.matchAll(TOKEN)) {
    row.write(line.slice(at, m.index), style)
    at = m.index + m[0].length
    const count = Math.max(1, Number.parseInt(m[1] || '1', 10) || 1)
    if (m[2] === 'm') {
      // 带 ?、>、= 前缀的是私有控制码（如 ESC[>4;2m），不是颜色
      if (/^[\d;:]*$/.test(m[1]!)) style = applyCodes(style, m[1]!)
    } else if (m[2] === 'K') row.erase(m[1]!)
    else if (m[2] === 'G') row.moveTo(() => count - 1)
    else if (m[2] === 'C') row.moveTo((c) => c + count)
    else if (m[2] === 'D') row.moveTo((c) => c - count)
    else if (m[0] === '\r' && at < line.length) row.moveTo(() => 0)
    else if (m[0] === '\b') row.moveTo((c) => c - 1)
  }
  row.write(line.slice(at), style)
  return { segments: row.result(), state: style }
}

/** 去掉所有控制码以后的文字，用于搜索、复制 */
export const stripAnsi = (s: string) =>
  parseAnsi(s)
    .segments.map((x) => x.text)
    .join('')

/* ---------- 看得清 ---------- */
type Rgb = [number, number, number]
const toRgb = (c: string): Rgb =>
  c.startsWith('#')
    ? ([1, 3, 5].map((i) => Number.parseInt(c.slice(i, i + 2), 16)) as Rgb)
    : ((c.match(/\d+/g) ?? []).map(Number) as Rgb)

function luminance(c: Rgb) {
  const [r, g, b] = c.map((v) =>
    v / 255 <= 0.03928 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4,
  ) as Rgb
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}
export function contrast(a: string, b: string) {
  const [hi, lo] = [luminance(toRgb(a)), luminance(toRgb(b))].sort((x, y) => y - x) as [
    number,
    number,
  ]
  return (hi + 0.05) / (lo + 0.05)
}

const fixed = new Map<string, string>()
/** 程序选的颜色在底色上看不清时（如深蓝字）：保持色相，往黑或往白调到 4.5:1 */
export function readable(fg: string, bg: string = t.background): string {
  const key = `${fg} ${bg}`
  const known = fixed.get(key)
  if (known) return known
  let out = fg
  if (contrast(fg, bg) < 4.5) {
    const end: Rgb =
      contrast('#000000', bg) >= contrast('#ffffff', bg) ? [0, 0, 0] : [255, 255, 255]
    const from = toRgb(fg)
    for (let k = 1; k <= 10 && contrast(out, bg) < 4.5; k++)
      out = `rgb(${from.map((v, i) => Math.round(v + ((end[i]! - v) * k) / 10)).join(', ')})`
  }
  if (fixed.size > 2000) fixed.clear()
  fixed.set(key, out)
  return out
}

/** 没有颜色的普通日志：按常见格式识别等级 */
export type LogLevel = 'trace' | 'debug' | 'info' | 'warn' | 'error' | 'fatal'
const LEVEL_RE = /\b(TRACE|DEBUG|INFO|NOTICE|WARN(?:ING)?|ERROR|ERR|FATAL|CRIT(?:ICAL)?|PANIC)\b/i
export function detectLevel(plain: string): LogLevel | undefined {
  const m = LEVEL_RE.exec(plain.slice(0, 120))
  if (!m) return undefined
  const v = m[1]!.toUpperCase()
  if (v === 'TRACE') return 'trace'
  if (v === 'DEBUG') return 'debug'
  if (v === 'INFO' || v === 'NOTICE') return 'info'
  if (v.startsWith('WARN')) return 'warn'
  if (v === 'FATAL' || v.startsWith('CRIT') || v === 'PANIC') return 'fatal'
  return 'error'
}
