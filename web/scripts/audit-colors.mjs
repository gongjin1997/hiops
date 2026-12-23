#!/usr/bin/env node
/**
 * 配色体检：读 src/styles/globals.css 里浅色、深色两套变量，算出
 *   - 各层（侧栏、画布、卡片、表头、悬停、选中、边框）的色号和明度，相邻两层的明度差
 *   - 文字和状态色在各自底色上的对比度（WCAG，正文要 4.5 以上）
 *   - 图表系列色两两之间的色差，以及红色弱、绿色弱、蓝色弱模拟后的色差
 * 输出 Markdown，docs/AUDIT.md 里的颜色表就是它生成的：
 *   node scripts/audit-colors.mjs > /tmp/colors.md
 */
import fs from 'node:fs'
import path from 'node:path'

const root = path.resolve(path.dirname(new URL(import.meta.url).pathname), '..')
const css = fs.readFileSync(path.join(root, 'src/styles/globals.css'), 'utf8')

function block(sel) {
  const i = css.indexOf(sel)
  const j = css.indexOf('{', i)
  let depth = 0
  for (let k = j; k < css.length; k++) {
    if (css[k] === '{') depth++
    else if (css[k] === '}' && --depth === 0) return css.slice(j + 1, k)
  }
  return ''
}
const varsOf = (b) =>
  Object.fromEntries(
    [...b.matchAll(/--([\w-]+):\s*([\d.]+)\s+([\d.]+)%\s+([\d.]+)%\s*(?:\/\s*[\d.]+)?;/g)].map(
      (m) => [m[1], [+m[2], +m[3], +m[4]]],
    ),
  )
const light = varsOf(block(':root {'))
const dark = { ...light, ...varsOf(block('.dark {')) }

function hsl2rgb([h, s, l]) {
  s /= 100
  l /= 100
  const k = (n) => (n + h / 30) % 12
  const a = s * Math.min(l, 1 - l)
  const f = (n) => l - a * Math.max(-1, Math.min(k(n) - 3, Math.min(9 - k(n), 1)))
  return [f(0), f(8), f(4)]
}
const lin = (c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
const unlin = (c) => (c <= 0.0031308 ? 12.92 * c : 1.055 * c ** (1 / 2.4) - 0.055)
const lum = (rgb) => {
  const [r, g, b] = rgb.map(lin)
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}
const contrast = (a, b) => {
  const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}
function lab(rgb) {
  const [r, g, b] = rgb.map(lin)
  const x = (0.4124 * r + 0.3576 * g + 0.1805 * b) / 0.95047
  const y = 0.2126 * r + 0.7152 * g + 0.0722 * b
  const z = (0.0193 * r + 0.1192 * g + 0.9505 * b) / 1.08883
  const f = (t) => (t > 0.008856 ? Math.cbrt(t) : 7.787 * t + 16 / 116)
  return [116 * f(y) - 16, 500 * (f(x) - f(y)), 200 * (f(y) - f(z))]
}
const dE = (a, b) => Math.hypot(...lab(a).map((v, i) => v - lab(b)[i]))
const hex = (rgb) =>
  '#' +
  rgb
    .map((c) =>
      Math.round(c * 255)
        .toString(16)
        .padStart(2, '0'),
    )
    .join('')
// Machado 2009，严重程度 1.0
const CVD = {
  红色弱: [
    [0.152286, 1.052583, -0.204868],
    [0.114503, 0.786281, 0.099216],
    [-0.003882, -0.048116, 1.051998],
  ],
  绿色弱: [
    [0.367322, 0.860646, -0.227968],
    [0.280085, 0.672501, 0.047413],
    [-0.01182, 0.04294, 0.968881],
  ],
  蓝色弱: [
    [1.255528, -0.076749, -0.178779],
    [-0.078411, 0.930809, 0.147602],
    [0.004733, 0.691367, 0.3039],
  ],
}
const sim = (rgb, m) => {
  const l = rgb.map(lin)
  return m.map((row) =>
    unlin(Math.max(0, Math.min(1, row[0] * l[0] + row[1] * l[1] + row[2] * l[2]))),
  )
}
const minPair = (cols, m, n = cols.length) => {
  let best = [Infinity, '']
  for (let i = 0; i < n; i++)
    for (let j = i + 1; j < n; j++) {
      const d = m ? dE(sim(cols[i][1], m), sim(cols[j][1], m)) : dE(cols[i][1], cols[j][1])
      if (d < best[0]) best = [d, `${cols[i][0]} / ${cols[j][0]}`]
    }
  return best
}

const out = []
for (const [theme, V] of [
  ['浅色', light],
  ['深色', dark],
]) {
  const C = (n) => hsl2rgb(V[n])
  out.push(`\n### ${theme}\n`, '| 变量 | 色号 | 明度 L* |', '|---|---|---|')
  for (const n of [
    'shell',
    'background',
    'card',
    'table-head',
    'table-hover',
    'accent',
    'muted',
    'primary-soft',
    'border',
    'border-strong',
  ])
    if (V[n]) out.push(`| \`--${n}\` | ${hex(C(n))} | ${lab(C(n))[0].toFixed(1)} |`)
  out.push(
    '',
    '相邻两层的明度差（2 以下几乎分不出，8 以上开始显得硬）：',
    '',
    '| 两层 | 明度差 | 对比度 |',
    '|---|---|---|',
  )
  for (const [a, b] of [
    ['shell', 'background'],
    ['background', 'card'],
    ['card', 'table-head'],
    ['card', 'table-hover'],
    ['card', 'accent'],
    ['shell', 'shell-accent'],
    ['card', 'primary-soft'],
    ['card', 'border'],
  ])
    out.push(
      `| ${a} / ${b} | ${Math.abs(lab(C(a))[0] - lab(C(b))[0]).toFixed(1)} | ${contrast(C(a), C(b)).toFixed(2)} |`,
    )
  out.push('', '文字对比度（正文 4.5 以上）：', '', '| 文字 | 底 | 对比度 |', '|---|---|---|')
  for (const [a, b] of [
    ['foreground', 'card'],
    ['foreground', 'background'],
    ['muted-foreground', 'card'],
    ['muted-foreground', 'background'],
    ['muted-foreground', 'table-head'],
    ['shell-muted', 'shell'],
    ['primary-foreground', 'primary'],
    ['primary', 'card'],
    ['success', 'success-soft'],
    ['warning', 'warning-soft'],
    ['destructive', 'destructive-soft'],
    ['info', 'info-soft'],
    ['avatar-1-fg', 'avatar-1'],
  ]) {
    const c = contrast(C(a), C(b))
    out.push(`| \`--${a}\` | \`--${b}\` | ${c.toFixed(2)}${c >= 4.5 ? '' : ' ⚠'} |`)
  }
  const ch = [1, 2, 3, 4, 5].map((i) => [`chart-${i}`, C(`chart-${i}`)])
  out.push(
    '',
    '图表系列色（色差 20 以上分得开）：',
    '',
    '| 系列 | 色号 | 和卡片的对比度 |',
    '|---|---|---|',
  )
  for (const [n, rgb] of ch)
    out.push(`| \`--${n}\` | ${hex(rgb)} | ${contrast(rgb, C('card')).toFixed(2)} |`)
  out.push(
    '',
    '| 看的人 | 前三种最小色差 | 五种最小色差 | 五种里最接近的两种 |',
    '|---|---|---|---|',
  )
  for (const [k, m] of [['正常', null], ...Object.entries(CVD)]) {
    const [d3] = minPair(ch, m, 3)
    const [d5, p] = minPair(ch, m)
    out.push(
      `| ${k} | ${d3.toFixed(1)}${d3 >= 20 ? '' : ' ⚠'} | ${d5.toFixed(1)}${d5 >= 20 ? '' : '（要配图例或直接标注）'} | ${p} |`,
    )
  }
}
console.log(out.join('\n'))
