#!/usr/bin/env node
/**
 * 配色体检：读 src/styles/globals.css 里浅色、深色两套变量，算出
 *   - 各层（侧栏、画布、卡片、表头、悬停、选中、边框）的色号和明度，相邻两层的明度差
 *   - 文字和状态色在各自底色上的对比度（WCAG，正文要 4.5 以上）
 *   - 图表和分类色的色差，以及红色弱、绿色弱、蓝色弱模拟后的色差（OKLab 距离乘 100）
 * 输出 Markdown；加 --check 只列不合格的，有就退出 1（npm run lint 会跑）：
 *   node scripts/audit-colors.mjs > /tmp/colors.md
 *   node scripts/audit-colors.mjs --check
 */
import fs from 'node:fs'
import path from 'node:path'

const root = path.resolve(path.dirname(new URL(import.meta.url).pathname), '..')
// 去掉注释再读：注释里写着的备选颜色不是现值
const css = fs
  .readFileSync(path.join(root, 'src/styles/globals.css'), 'utf8')
  .replace(/\/\*[\s\S]*?\*\//g, '')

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
/** 色差用 OKLab：彩度高低不同的颜色之间也和眼睛看到的一致 */
function oklab(rgb) {
  const [r, g, b] = rgb.map(lin)
  const l = Math.cbrt(0.4122214708 * r + 0.5363325363 * g + 0.0514459929 * b)
  const m = Math.cbrt(0.2119034982 * r + 0.6806995451 * g + 0.1073969566 * b)
  const s = Math.cbrt(0.0883024619 * r + 0.2817188376 * g + 0.6299787005 * b)
  return [
    0.2104542553 * l + 0.793617785 * m - 0.0040720468 * s,
    1.9779984951 * l - 2.428592205 * m + 0.4505937099 * s,
    0.0259040371 * l + 0.7827717662 * m - 0.808675766 * s,
  ]
}
const dE = (a, b) => 100 * Math.hypot(...oklab(a).map((v, i) => v - oklab(b)[i]))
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
/** 一组颜色里最接近的两种。adjacent 只比相邻的（柱、堆叠、多条线按顺序取色），否则两两都比 */
const closest = (cols, m, adjacent) => {
  let best = [Infinity, '']
  for (let i = 0; i < cols.length; i++)
    for (let j = i + 1; j < (adjacent ? Math.min(i + 2, cols.length) : cols.length); j++) {
      const d = m ? dE(sim(cols[i][1], m), sim(cols[j][1], m)) : dE(cols[i][1], cols[j][1])
      if (d < best[0]) best = [d, `${cols[i][0]} / ${cols[j][0]}`]
    }
  return best
}
const HUES = ['blue', 'ochre', 'plum', 'teal', 'violet', 'olive', 'indigo', 'rose']
const bad = []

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
    ...HUES.map((h) => [`hue-${h}`, `hue-${h}-soft`]),
    ...HUES.map((h) => [`hue-${h}`, 'card']),
  ]) {
    const c = contrast(C(a), C(b))
    if (c < 4.5) bad.push(`${theme} --${a} 压在 --${b} 上对比度只有 ${c.toFixed(2)}，要 4.5 以上`)
    out.push(`| \`--${a}\` | \`--${b}\` | ${c.toFixed(2)}${c >= 4.5 ? '' : ' ⚠'} |`)
  }
  const ch = [1, 2, 3, 4, 5, 6, 7, 8].map((i) => [`chart-${i}`, C(`chart-${i}`)])
  out.push('', '图表系列色：', '', '| 系列 | 色号 | 和卡片的对比度（3 以上） |', '|---|---|---|')
  for (const [n, rgb] of ch) {
    const c = contrast(rgb, C('card'))
    if (c < 3) bad.push(`${theme} --${n} 和卡片的对比度只有 ${c.toFixed(2)}，要 3 以上`)
    out.push(`| \`--${n}\` | ${hex(rgb)} | ${c.toFixed(2)} |`)
  }
  out.push(
    '',
    '图表系列色的色差：正常视力 15 以上、红绿色弱 8 以上分得开；蓝色弱很少见，只列出来。',
    '',
    '| 看的人 | 前三种两两 | 八种相邻 | 相邻里最接近的 |',
    '|---|---|---|---|',
  )
  for (const [k, m, floor] of [
    ['正常', null, 15],
    ['红色弱', CVD.红色弱, 8],
    ['绿色弱', CVD.绿色弱, 8],
    ['蓝色弱', CVD.蓝色弱, 0],
  ]) {
    const [d3, p3] = closest(ch.slice(0, 3), m, false)
    const [d8, p8] = closest(ch, m, true)
    if (d3 < floor) bad.push(`${theme} ${k}：前三种里 ${p3} 色差只有 ${d3.toFixed(1)}，要 ${floor}`)
    if (d8 < floor) bad.push(`${theme} ${k}：相邻的 ${p8} 色差只有 ${d8.toFixed(1)}，要 ${floor}`)
    out.push(`| ${k} | ${d3.toFixed(1)} | ${d8.toFixed(1)} | ${p8} |`)
  }
}
if (process.argv.includes('--check')) {
  if (bad.length) {
    console.error(`配色检查发现 ${bad.length} 处：\n${bad.map((b) => `  ${b}`).join('\n')}`)
    process.exit(1)
  }
  console.log('配色检查通过（浅色、深色）')
} else console.log(out.join('\n'))
