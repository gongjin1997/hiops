// SVG 动画的画笔：按 x 向右、y 向上、z 朝前的坐标摆放，正面俯视投影成平面图形，拼成 SVG 文本。
// 只用几何图形和渐变属性：不用滤镜和蒙版（没有显卡的机器上很慢），不用 style 属性、脚本和外部资源。
import { colors as C, css } from './palette'

/** 一个场景单位的像素数：镜头宽 15 个单位时正好占满 1080。 */
export const U = 72
const RISE = 0.94
const DEPTH = 0.36
type Point = readonly [number, number]
type Spot = readonly [number, number, number]

export const n = (v: number) => String(Math.round(v * 100) / 100)
export const project = (x: number, y: number, z: number): Point => [
  x * U,
  (z * DEPTH - y * RISE) * U,
]
export const move = (x: number, y: number, z: number) => project(x, y, z).map(n).join(' ')

/** 向白（正）或向黑（负）调色。 */
export function tint(c: number, by: number) {
  const to = by > 0 ? 255 : 0
  const part = (shift: number) => {
    const v = (c >> shift) & 255
    return Math.round(v + (to - v) * Math.abs(by)) << shift
  }
  return part(16) | part(8) | part(0)
}

export function createPen() {
  const defs = new Map<string, string>()
  const define = (id: string, body: string) => {
    if (!defs.has(id)) defs.set(id, body.replace('#', `id="${id}"`))
    return `url(#${id})`
  }
  const stops = (...list: [number, number][]) =>
    list.map(([at, c]) => `<stop offset="${at}" stop-color="${css(c)}"/>`).join('')
  /** 朝前的面：上亮下暗。 */
  const face = (c: number) =>
    define(
      'hs-f' + c.toString(16),
      `<linearGradient # x1="0" y1="0" x2="0.25" y2="1">${stops([0, tint(c, 0.1)], [0.45, c], [1, tint(c, -0.14)])}</linearGradient>`,
    )
  /** 圆柱侧面：左前方受光。 */
  const round = (c: number) =>
    define(
      'hs-r' + c.toString(16),
      `<linearGradient #>${stops([0, tint(c, -0.16)], [0.32, tint(c, 0.16)], [1, tint(c, -0.26)])}</linearGradient>`,
    )
  /** 球面：左上受光。 */
  const orb = (c: number) =>
    define(
      'hs-o' + c.toString(16),
      `<radialGradient # cx="0.36" cy="0.26" r="0.85">${stops([0, tint(c, 0.2)], [0.5, c], [1, tint(c, -0.26)])}</radialGradient>`,
    )

  const rect = (x: number, y: number, w: number, h: number, r: number, fill: string, ry = r) =>
    `<rect x="${n(x)}" y="${n(y)}" width="${n(w)}" height="${n(h)}" rx="${n(r)}" ry="${n(ry)}" fill="${fill}"/>`
  const oval = (x: number, y: number, rx: number, ry: number, fill: string, extra = '') =>
    `<ellipse cx="${n(x)}" cy="${n(y)}" rx="${n(rx)}" ry="${n(ry)}" fill="${fill}"${extra}/>`
  const line = (d: string, c: number, width: number, extra = '') =>
    `<path d="${d}" fill="none" stroke="${css(c)}" stroke-width="${n(width)}" stroke-linecap="round" stroke-linejoin="round"${extra}/>`

  /** 方块：中心点和三边长。先画顶面到底边的整块，再盖上朝前的面。 */
  function box(
    c: number,
    x: number,
    y: number,
    z: number,
    w: number,
    h: number,
    d: number,
    r = 0.05,
  ) {
    const [left, front] = project(x - w / 2, y + h / 2, z + d / 2)
    const back = front - d * DEPTH * U
    const tall = h * RISE * U
    const corner = Math.min(r * U, tall / 2)
    return (
      rect(left, back, w * U, front - back + tall, corner, css(tint(c, 0.24))) +
      rect(left, front, w * U, tall, corner, face(c))
    )
  }
  /** 竖放的圆柱：半径可以上下不同。 */
  function drum(
    c: number,
    x: number,
    y: number,
    z: number,
    bottom: number,
    h: number,
    top = bottom,
  ) {
    const [cx, cy] = project(x, y + h / 2, z)
    const [, low] = project(x, y - h / 2, z)
    const a = top * U,
      b = bottom * U
    return (
      `<path d="M${n(cx - a)} ${n(cy)}L${n(cx - b)} ${n(low)}A${n(b)} ${n(b * DEPTH)} 0 0 0 ${n(cx + b)} ${n(low)}L${n(cx + a)} ${n(cy)}Z" fill="${round(c)}"/>` +
      oval(cx, cy, a, a * DEPTH, css(tint(c, 0.2)))
    )
  }
  /** 地面投影：中间深、边缘淡出。 */
  const shadow = (x: number, z: number, w: number, d: number, strength = 0.3, y = 0) => {
    const [cx, cy] = project(x, y, z)
    const fill = define(
      'hs-shade',
      `<radialGradient #><stop offset="0" stop-color="${css(C.night)}"/><stop offset="0.45" stop-color="${css(C.night)}" stop-opacity="0.55"/><stop offset="1" stop-color="${css(C.night)}" stop-opacity="0"/></radialGradient>`,
    )
    return oval(cx, cy, (w / 2) * U, (d / 2) * DEPTH * U, fill, ` opacity="${strength}"`)
  }
  const text = (
    value: string,
    x: number,
    y: number,
    size: number,
    c: number,
    weight = 600,
    anchor = 'middle',
    id = '',
  ) =>
    `<text${id && ` data-part="${id}"`} x="${n(x)}" y="${n(y)}" font-size="${n(size)}" font-weight="${weight}" fill="${css(c)}" text-anchor="${anchor}" dominant-baseline="central">${value}</text>`
  /** 绿底勾。 */
  const check = (x: number, y: number, r: number) =>
    oval(x, y, r, r, css(C.green)) +
    line(
      `M${n(x - 0.46 * r)} ${n(y)}L${n(x - 0.1 * r)} ${n(y + 0.33 * r)}L${n(x + 0.49 * r)} ${n(y - 0.36 * r)}`,
      C.white,
      0.2 * r,
    )
  /** 会动的一组：画面按 data-part 找到它，改位置、大小和是否显示。 */
  const part = (id: string, body: string, attrs = '') => `<g data-part="${id}"${attrs}>${body}</g>`

  return {
    box,
    drum,
    shadow,
    rect,
    oval,
    line,
    text,
    check,
    part,
    face,
    round,
    orb,
    define,
    defs: () => `<defs>${[...defs.values()].join('')}</defs>`,
  }
}
export type Pen = ReturnType<typeof createPen>
/** 改一个部件的属性；值没变时不碰页面。 */
export type Update = (part: string, attr: string, value: string | number) => void

/** 过各点的平滑曲线，按长度取点。画线缆和沿线缆走的光点用同一条。 */
export function curve(points: Spot[]) {
  const at = points.map((p) => project(...p))
  const samples: Point[] = []
  for (let i = 0; i < at.length - 1; i++) {
    const [p0, p1, p2, p3] = [
      at[Math.max(0, i - 1)],
      at[i],
      at[i + 1],
      at[Math.min(at.length - 1, i + 2)],
    ]
    // 按弦长的平方根取节点：线段长短差很多时曲线不打结
    const knot = (a: Point, b: Point) =>
      Math.max(0.001, Math.sqrt(Math.hypot(b[0] - a[0], b[1] - a[1])))
    const a = knot(p0, p1),
      b = knot(p1, p2),
      c = knot(p2, p3)
    const slope = (k: 0 | 1, first: boolean) =>
      first
        ? ((p1[k] - p0[k]) / a - (p2[k] - p0[k]) / (a + b) + (p2[k] - p1[k]) / b) * b
        : ((p2[k] - p1[k]) / b - (p3[k] - p1[k]) / (b + c) + (p3[k] - p2[k]) / c) * b
    for (let step = i ? 1 : 0; step <= 12; step++) {
      const u = step / 12
      const value = (k: 0 | 1) => {
        const m1 = slope(k, true),
          m2 = slope(k, false)
        return (
          (2 * u ** 3 - 3 * u ** 2 + 1) * p1[k] +
          (u ** 3 - 2 * u ** 2 + u) * m1 +
          (3 * u ** 2 - 2 * u ** 3) * p2[k] +
          (u ** 3 - u ** 2) * m2
        )
      }
      samples.push([value(0), value(1)])
    }
  }
  const lengths = [0]
  for (let i = 1; i < samples.length; i++)
    lengths.push(
      lengths[i - 1] +
        Math.hypot(samples[i][0] - samples[i - 1][0], samples[i][1] - samples[i - 1][1]),
    )
  const total = lengths[lengths.length - 1]
  return {
    path: 'M' + samples.map((p) => p.map(n).join(' ')).join('L'),
    point(f: number): Point {
      const want = Math.min(1, Math.max(0, f)) * total
      const i = Math.max(
        1,
        lengths.findIndex((l) => l >= want),
      )
      const u = (want - lengths[i - 1]) / (lengths[i] - lengths[i - 1] || 1)
      return [
        samples[i - 1][0] + (samples[i][0] - samples[i - 1][0]) * u,
        samples[i - 1][1] + (samples[i][1] - samples[i - 1][1]) * u,
      ]
    },
  }
}
