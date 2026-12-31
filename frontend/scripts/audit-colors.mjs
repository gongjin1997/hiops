#!/usr/bin/env node
/**
 * 配色体检：读 src/styles/globals.css 里浅色、深色两套变量，算出
 *   - 各层（侧栏、画布、卡片、悬停、选中、边框）的色号和明度，相邻两层的明度差
 *   - 文字和状态色在各自底色上的对比度（WCAG，正文要 4.5 以上）
 *   - 组件的各个状态：按钮默认、悬停、按下，焦点环，控件边框，表格的行，四种状态浅底，相邻两个分不分得开
 *   - 图表和分类色的色差，以及红色弱、绿色弱、蓝色弱模拟后的色差（OKLab 距离乘 100，2 以内几乎看不出）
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
const HUES = ['blue', 'ochre', 'plum', 'teal', 'violet', 'olive', 'slate', 'moss']

/**
 * 组件的状态，按组件真正画出来的颜色查。一行是：比较什么、两个变量、用色差还是对比度、下限。
 * 改了组件用的变量，在这里加一行。
 */
const STATES = [
  ['主按钮 默认 / 悬停', 'primary', 'primary-hover', 'd', 3],
  ['主按钮 悬停 / 按下', 'primary-hover', 'primary-active', 'd', 3],
  ['描边、无框按钮 卡片 / 悬停', 'card', 'fill', 'd', 3],
  ['描边、无框按钮 悬停 / 按下', 'fill', 'fill-hover', 'd', 3],
  ['危险按钮 默认 / 悬停', 'destructive-strong', 'destructive-strong-hover', 'd', 3],
  ['危险按钮 悬停 / 按下', 'destructive-strong-hover', 'destructive-strong-active', 'd', 3],
  ['主按钮 / 危险按钮', 'primary', 'destructive-strong', 'd', 9],
  ['不可用的字 / 卡片', 'disabled-foreground', 'card', 'c', 2.8],
  ['不可用的字 / 普通的字', 'disabled-foreground', 'muted-foreground', 'd', 10],
  ['焦点环 / 卡片', 'ring', 'card', 'c', 3],
  ['焦点环 / 画布', 'ring', 'background', 'c', 3],
  ['焦点环 / 侧栏', 'ring', 'shell', 'c', 3],
  ['焦点环 / 选中的行', 'ring', 'selected', 'c', 3],
  ['勾选框、开关的边 / 卡片', 'control', 'card', 'c', 3],
  ['勾上的底 / 卡片', 'check', 'card', 'c', 4.5],
  ['输入框的边 / 卡片', 'input', 'card', 'c', 1.8],
  ['输入框的边 / 悬停', 'input', 'input-hover', 'd', 3],
  ['行线 / 卡片', 'table-border', 'card', 'd', 3],
  ['悬停的行 / 卡片', 'table-hover', 'card', 'd', 2.5],
  ['选中的行 / 悬停的行', 'selected', 'table-hover', 'd', 4],
  ['选中的行 / 失败的底', 'selected', 'destructive-soft', 'd', 3],
  ['选中的行 / 警告的底', 'selected', 'warning-soft', 'd', 3],
  ['灰标签 / 悬停的行', 'tag', 'table-hover', 'd', 4],
  ['灰标签 / 选中的行', 'tag', 'selected', 'd', 2.5],
  ['当前菜单 / 侧栏', 'shell-selected', 'shell', 'd', 5],
  ['当前菜单 / 悬停的菜单', 'shell-selected', 'shell-accent', 'd', 2.5],
  // 浅底只铺一层淡色，四种主要靠图标和标题认，底两两差 3 就够
  ['成功 / 警告的底', 'success-soft', 'warning-soft', 'd', 3],
  ['成功 / 失败的底', 'success-soft', 'destructive-soft', 'd', 3],
  ['成功 / 进行中的底', 'success-soft', 'info-soft', 'd', 3],
  ['警告 / 失败的底', 'warning-soft', 'destructive-soft', 'd', 3],
  ['警告 / 进行中的底', 'warning-soft', 'info-soft', 'd', 3],
  ['失败 / 进行中的底', 'destructive-soft', 'info-soft', 'd', 3],
  ['失败的底 / 卡片', 'destructive-soft', 'card', 'd', 3],
  ['失败的一段 / 正常的一段', 'destructive', 'success-quiet', 'd', 25],
  ['正常的一段 / 卡片', 'success-quiet', 'card', 'd', 10],
]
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
    'popover',
    'well',
    'area',
    'fill',
    'table-hover',
    'selected',
    'tag',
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
    ['card', 'well'],
    ['card', 'table-hover'],
    ['card', 'fill'],
    ['shell', 'shell-accent'],
    ['card', 'selected'],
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
    ['muted-foreground', 'table-hover'],
    ['muted-foreground', 'fill'],
    ['muted-foreground', 'selected'],
    ['foreground', 'area'],
    ['shell-muted', 'shell'],
    ['shell-muted', 'shell-accent'],
    ['primary-foreground', 'primary'],
    ['primary-foreground', 'primary-hover'],
    ['destructive-strong-foreground', 'destructive-strong'],
    ['check-foreground', 'check'],
    ['success', 'card'],
    ['warning', 'card'],
    ['destructive', 'card'],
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
  out.push('', '组件的状态：', '', '| 比较 | 数值 | 下限 |', '|---|---|---|')
  for (const [name, a, b, how, floor] of STATES) {
    const v = how === 'c' ? contrast(C(a), C(b)) : dE(C(a), C(b))
    const unit = how === 'c' ? '对比度' : '色差'
    if (v < floor) bad.push(`${theme} ${name}：${unit}只有 ${v.toFixed(1)}，要 ${floor}`)
    out.push(`| ${name} | ${unit} ${v.toFixed(1)}${v >= floor ? '' : ' ⚠'} | ${floor} |`)
  }
  const soft = HUES.map((h) => [`hue-${h}-soft`, C(`hue-${h}-soft`)])
  const [dSoft, pSoft] = closest(soft, null, false)
  // 八种浅底一样浅、一样淡，没有哪种更抢眼；认颜色主要靠上面的字，浅底两两差 2.1 就够
  const softFloor = 2.1
  if (dSoft < softFloor)
    bad.push(`${theme} 分类标签的浅底 ${pSoft} 色差只有 ${dSoft.toFixed(1)}，要 ${softFloor}`)
  out.push('', `分类标签的浅底里最接近的两种：${pSoft}，色差 ${dSoft.toFixed(1)}。`)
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
