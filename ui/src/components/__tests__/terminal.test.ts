import { describe, expect, it } from 'vitest'
import { diffLines } from '@/components/common/diff'
import { detectLevel, parseAnsi, stripAnsi, xterm256 } from '@/components/terminal'
import { contrast, readable } from '@/components/terminal/ansi'
import { terminalTheme } from '@/components/terminal/palette'

const E = '\x1b'
const parse = (line: string) => parseAnsi(line).segments
const text = (line: string) => stripAnsi(line)
const style = (code: string) => parse(`${E}[${code}mx${E}[0m`)[0]!.style

describe('颜色和字形', () => {
  it('没有控制码的行原样返回', () => {
    expect(parse('plain 日志\t1')).toEqual([{ text: 'plain 日志\t1', style: {} }])
  })
  it('16 色取配色表；亮色 90–97 与 8–15 号相同', () => {
    expect(style('31').fg).toBe(terminalTheme.red)
    expect(style('92')).toEqual(style('38;5;10'))
  })
  it('256 色：色块和灰阶；真彩色；分号和冒号两种写法结果相同', () => {
    expect(xterm256(16)).toBe('rgb(0, 0, 0)')
    expect(xterm256(231)).toBe('rgb(255, 255, 255)')
    expect(xterm256(232)).toBe('rgb(8, 8, 8)')
    expect(xterm256(255)).toBe('rgb(238, 238, 238)')
    expect(style('38;5;19').fg).toBe('rgb(0, 0, 175)')
    expect(style('38;2;120;20;60').fg).toBe('rgb(120, 20, 60)')
    expect(style('48;2;10;20;30').bg).toBe('rgb(10, 20, 30)')
    expect(style('38:2::120:20:60')).toEqual(style('38;2;120;20;60'))
    expect(style('38:5:19')).toEqual(style('38;5;19'))
  })
  it('256 色作文字、作底色都看得清，不低于 4.5:1', () => {
    for (let n = 0; n < 256; n++) {
      const c = xterm256(n)
      expect(contrast(readable(c), terminalTheme.background), `文字 ${n}`).toBeGreaterThanOrEqual(
        4.5,
      )
      for (const fg of [terminalTheme.foreground, terminalTheme.background, c])
        expect(contrast(readable(fg, c), c), `${fg} 在 ${n} 上`).toBeGreaterThanOrEqual(4.5)
    }
  })
  it('粗体、变暗、斜体、下划线、删除线、反色，以及各自的关闭', () => {
    expect(style('1;3;4;9')).toEqual({ bold: true, italic: true, underline: true, strike: true })
    expect(style('7')).toEqual({ inverse: true })
    expect(parse(`${E}[1;4mA${E}[22;24mB`).map((s) => s.style)).toEqual([
      { bold: true, underline: true },
      {},
    ])
    expect(parse(`${E}[31mA${E}[39mB`)[1]!.style).toEqual({})
  })
  it('颜色延续到后面的行，直到重置', () => {
    const first = parseAnsi(`${E}[32mstart`)
    const second = parseAnsi('next', first.state)
    expect(second.segments[0]!.style.fg).toBe(terminalTheme.green)
    expect(parseAnsi(`${E}[mthird`, second.state).segments[0]!.style).toEqual({})
  })
  it('隐藏文字照常显示：日志里不能有看不见的内容', () => {
    expect(parse(`${E}[8mrm -rf /data`)).toEqual([{ text: 'rm -rf /data', style: {} }])
  })
})

describe('光标移动', () => {
  it('回车覆盖：进度条只留最后的样子，短的盖不满时留下原来的尾巴', () => {
    expect(text('10%\r55%\r100%')).toBe('100%')
    expect(text('abcdef\rXY')).toBe('XYcdef')
    expect(text('done\r')).toBe('done')
  })
  it('清行和移动光标', () => {
    expect(text(`downloading 45%\r${E}[Kdone`)).toBe('done')
    expect(text(`abc${E}[2Dx`)).toBe('axc')
    expect(text(`abc${E}[5Gx`)).toBe('abc x')
    expect(text('abd\bc')).toBe('abc')
  })
  it('中文占两列，覆盖后不错位', () => {
    expect(text('下载中 10%\r下载中 90%')).toBe('下载中 90%')
  })
  it('异常大的光标位置不会撑出一长行空格', () => {
    expect(text(`${E}[99999999Cx`).length).toBeLessThanOrEqual(1001)
  })
})

it('其余控制码只去掉：标题、超链接、字符集、私有模式、没写完的序列', () => {
  expect(text(`${E}]0;title\x07ok`)).toBe('ok')
  expect(text(`${E}]8;;https://a.example${E}\\link${E}]8;;${E}\\`)).toBe('link')
  expect(parse(`${E}(Bok${E}[?25l${E}[>4;2m!`).map((s) => s.style)).toEqual([{}])
  expect(text(`ok${E}[31`)).toBe('ok')
  expect(text('a\x00b')).toBe('ab')
})

it('没有颜色的日志按等级提示', () => {
  expect(detectLevel('2026-12-21 11:26:02 ERROR boom')).toBe('error')
  expect(detectLevel('[warning] disk')).toBe('warn')
  expect(detectLevel('just text')).toBeUndefined()
})

describe('diffLines', () => {
  it('标出新增和删除', () => {
    const ops = diffLines('a\nb\nc', 'a\nB\nc\nd')
    expect(ops.map((o) => o.type)).toEqual(['same', 'del', 'add', 'same', 'add'])
    expect(ops.filter((o) => o.type === 'add').map((o) => o.text)).toEqual(['B', 'd'])
  })
})

describe('highlightCode', () => {
  it('json 区分键、字符串、数字和关键字', async () => {
    const { highlightCode } = await import('@/components/common/code-highlight')
    const [line] = highlightCode('{"a": "x", "n": 3, "ok": true}', 'json')
    const kinds = line!.filter((t) => t.kind !== 'plain').map((t) => `${t.kind}:${t.text}`)
    expect(kinds).toEqual([
      'key:"a"',
      'string:"x"',
      'key:"n"',
      'number:3',
      'key:"ok"',
      'keyword:true',
    ])
  })
  it('bash 识别提示符、注释和参数', async () => {
    const { highlightCode } = await import('@/components/common/code-highlight')
    const lines = highlightCode('# 注释\n$ pnpm dev --host 0.0.0.0', 'bash')
    expect(lines[0]![0]!.kind).toBe('comment')
    expect(lines[1]![0]).toEqual({ text: '$ ', kind: 'prompt' })
    expect(lines[1]!.some((t) => t.kind === 'flag' && t.text === '--host')).toBe(true)
  })
})
