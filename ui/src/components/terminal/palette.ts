/**
 * 终端配色（日志查看和网页终端共用）。
 * 底色是偏暖的近黑，和界面的暖灰一致；16 色按 xterm 顺序排列，在底色上普通色对比度都在 4.5:1 以上，
 * 256 色的 16–231 是标准 6×6×6 色立方，232–255 是灰阶，和 xterm-256color 一致。
 * 想换配色只改这里。
 */
export const terminalTheme = {
  background: '#1b1a19',
  foreground: '#e6e3dd',
  muted: '#9a968e',
  /** 行号 */
  gutter: '#928e88',
  cursor: '#e8865f',
  cursorAccent: '#1b1a19',
  selectionBackground: 'rgba(232, 134, 95, 0.32)',
  black: '#2d2b29',
  red: '#f2736b',
  green: '#93c47d',
  yellow: '#e9c46a',
  blue: '#7eaaeb',
  magenta: '#cd9be3',
  cyan: '#6ccac6',
  white: '#d9d5ce',
  brightBlack: '#8f8a82',
  brightRed: '#ff9089',
  brightGreen: '#acda97',
  brightYellow: '#f6d88d',
  brightBlue: '#a0c3f7',
  brightMagenta: '#e0b8f2',
  brightCyan: '#90e0dc',
  brightWhite: '#f8f6f1',
} as const

export const ansi16 = [
  terminalTheme.black,
  terminalTheme.red,
  terminalTheme.green,
  terminalTheme.yellow,
  terminalTheme.blue,
  terminalTheme.magenta,
  terminalTheme.cyan,
  terminalTheme.white,
  terminalTheme.brightBlack,
  terminalTheme.brightRed,
  terminalTheme.brightGreen,
  terminalTheme.brightYellow,
  terminalTheme.brightBlue,
  terminalTheme.brightMagenta,
  terminalTheme.brightCyan,
  terminalTheme.brightWhite,
]

/** xterm-256color 的第 n 号颜色 */
export function xterm256(n: number): string {
  if (n < 16) return ansi16[n]!
  if (n < 232) {
    const i = n - 16
    const steps = [0, 95, 135, 175, 215, 255]
    const r = steps[Math.floor(i / 36)]!
    const g = steps[Math.floor((i % 36) / 6)]!
    const b = steps[i % 6]!
    return `rgb(${r}, ${g}, ${b})`
  }
  const v = 8 + (n - 232) * 10
  return `rgb(${v}, ${v}, ${v})`
}

export const terminalFont =
  'ui-monospace, "SF Mono", "JetBrains Mono", Menlo, Consolas, "Liberation Mono", "Noto Sans Mono CJK SC", monospace'
