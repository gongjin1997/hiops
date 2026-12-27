// 场景里的东西：台面、按钮台、资源清单、底层环境、汉得产品、对话气泡。只画样子，什么时候出现由 scene.ts 决定。
import { msg } from '@/i18n'
import { colors as C, css } from './palette'
import { curve, move, n, project, U, type Pen, type Update } from './pen'
import { progress } from './timeline'
import feida from './products/feida.svg?raw'
import hai from './products/hai.svg?raw'
import hippius from './products/hippius.svg?raw'
import hmdp from './products/hmdp.svg?raw'
import hone from './products/hone.svg?raw'
import huilianyi from './products/huilianyi.svg?raw'
import hzero from './products/hzero.svg?raw'
import jeestar from './products/jeestar.svg?raw'
import kingpaas from './products/kingpaas.svg?raw'
import kuncang from './products/kuncang.svg?raw'
import onekeeper from './products/onekeeper.svg?raw'

const T = msg.auth.stage
const sides = [-1, 1] as const

// ---- 台面 ----
export function platform(p: Pen) {
  // 台面四角是同一个圆角，俯视后变扁；各层从下往上叠，露出来的就是侧边
  const slab = (c: string, w: number, d: number, top: number, bottom: number) => {
    const [x, y] = project(-w / 2, top, -d / 2)
    const [, low] = project(0, bottom, d / 2)
    return p.rect(x, y, w * U, low - y, 0.96 * U, c, 0.96 * U * 0.36)
  }
  const studs = sides
    .map((s) =>
      Array.from({ length: 12 }, (_, i) =>
        p.box(C.silver, s * (6.1 - i * 0.21), -0.384, 3.42, 0.09, 0.068, 0.022, 0.01),
      ).join(''),
    )
    .join('')
  const dashes = Array.from({ length: 11 }, (_, i) =>
    p.box(C.gold, (i - 5) * 0.383, -0.38, 3.48, 0.25, 0.064, 0.027, 0.011),
  ).join('')
  return (
    p.shadow(0, 0.9, 20, 12.6, 0.2, -0.91) +
    p.shadow(0, 0.4, 17.2, 9.8, 0.34, -0.9) +
    slab(css(C.dark), 14.7, 6.3, -0.63, -0.88) +
    slab(css(C.coral), 14.9, 6.5, -0.545, -0.619) +
    slab(p.face(C.night), 15.2, 6.76, -0.279, -0.513) +
    slab(css(C.teal), 15.28, 6.82, -0.154, -0.228) +
    slab(css(0xe3d9c9), 15.36, 6.9, -0.03, -0.119) +
    slab(css(0xfffdf8), 15.36, 6.9, -0.03, -0.06) +
    studs +
    p.box(C.teal, 0, -0.383, 3.42, 4.5, 0.27, 0.06, 0.03) +
    dashes
  )
}

/** 以 (x, 0, z) 为原点的一组：缩放时贴着台面长出来或收回去。 */
export const grow = (x: number, z: number, scale: number) =>
  `translate(${move(x, 0, z)}) scale(${n(scale)})`

// ---- 按钮台 ----
export const station = (p: Pen, id: string) =>
  p.part(
    id,
    p.shadow(0, 0, 1.9, 1.75, 0.4) +
      p.drum(C.dark, 0, 0.136, 0, 0.579, 0.248, 0.513) +
      p.drum(C.silver, 0, 0.708, 0, 0.312, 1.09, 0.246) +
      p.drum(C.dark, 0, 1.25, 0, 0.475, 0.135, 0.51) +
      p.box(C.ivory, 0, 1.394, 0, 1.31, 0.209, 1.056, 0.1) +
      p.drum(C.dark, 0, 1.519, 0, 0.385, 0.078) +
      p.part(id + '-off', p.drum(C.coral, 0, 1.608, 0, 0.317, 0.124)) +
      p.part(id + '-ok', p.drum(C.green, 0, 1.608, 0, 0.317, 0.124)),
  )

// ---- 线缆：底色一条，通电后从起点亮到终点，光点沿线走 ----
type Wire = { id: string; line: ReturnType<typeof curve>; start: number; finish: number }
export const wire = (
  id: string,
  start: number,
  finish: number,
  ...points: [number, number, number][]
): Wire => ({ id, start, finish, line: curve(points) })
export const drawWire = (p: Pen, w: Wire) =>
  p.part(
    w.id,
    p.line(w.line.path, C.silver, 8) +
      p.line(
        w.line.path,
        C.teal,
        9,
        ` data-part="${w.id}-on" pathLength="1" stroke-dasharray="1 2"`,
      ) +
      `<circle data-part="${w.id}-spark" r="8" fill="${css(C.gold)}"/>`,
  )
export function runWire(w: Wire, t: number, set: Update) {
  const v = progress(t, w.start, w.finish)
  // 圆头线段在长度为 0 时仍会画出一个点，没通电时整条不显示
  set(w.id + '-on', 'display', v > 0 ? 'inline' : 'none')
  set(w.id + '-on', 'stroke-dashoffset', n(1 - v))
  set(w.id + '-spark', 'display', t > w.start ? 'inline' : 'none')
  const [x, y] = w.line.point(t < w.finish ? v : ((t - w.finish) * 0.625) % 1)
  set(w.id + '-spark', 'transform', `translate(${n(x)} ${n(y)})`)
}

// ---- 气泡：不写字，三个点是在沟通，勾是谈妥或收到结果。原点在尾巴尖，shift 把气泡往旁边挪，尾巴不动 ----
export function bubble(p: Pen, id: string, shift: number, tick: boolean) {
  const mark = tick
    ? p.check(shift, -44, 19)
    : [-1, 0, 1]
        .map(
          (i) =>
            `<circle data-part="${id}-dot${i + 1}" cx="${shift + i * 21}" cy="-44" r="6.5" fill="${css(C.ivory)}"/>`,
        )
        .join('')
  const half = tick ? 36 : 50
  return p.part(
    id,
    p.rect(shift - half, -76, half * 2, 64, 20, css(C.night)) +
      `<path d="M-12 -16L0 4L14 -16Z" fill="${css(C.night)}"/>` +
      mark,
  )
}

// ---- 资源清单：每行一个图标、名称和勾 ----
const GLYPHS = [
  'M-13 -12H13V-2H-13ZM-13 3H13V13H-13ZM-7 -7H-6M-7 8H-6',
  'M0 -12V-1M-12 11V5H12V11M0 -1V5M-4 -13H4V-6H-4ZM-16 10H-8V16H-16ZM8 10H16V16H8Z',
  'M-12 -8A12 5 0 0 1 12 -8V9A12 5 0 0 1 -12 9ZM-12 -8A12 5 0 0 0 12 -8M-12 0.500A12 5 0 0 0 12 0.500',
  'M0 -14L12 -9V0C12 8 6 12 0 15C-6 12 -12 8 -12 0V-9ZM-5 0L-1 4L6 -4',
]
export function checklist(p: Pen) {
  const row = (name: string, i: number) => {
    const y = -334 + i * 58
    return (
      `<g transform="translate(-142 ${y})">${p.line(GLYPHS[i], C.teal, 3)}</g>` +
      p.text(name, -106, y, 26, C.ink, 600, 'start') +
      p.oval(146, y, 14, 14, css(C.paper), ` stroke="${css(C.silver)}" stroke-width="3"`) +
      p.part('item' + i, p.check(0, 0, 16)) +
      (i ? p.line(`M-160 ${y - 29}H160`, 0xe6e2d8, 2) : '')
    )
  }
  return p.part(
    'board',
    p.shadow(0, 0, 4.2, 2.2, 0.36) +
      sides
        .map(
          (s) =>
            p.box(C.silver, s * 1.4, 0.85, 0, 0.2, 1.7, 0.2, 0.04) +
            p.box(C.dark, s * 1.4, 0.06, 0, 0.9, 0.12, 0.8, 0.05),
        )
        .join('') +
      p.rect(-192, -432, 384, 348, 24, css(C.night)) +
      p.rect(-192, -438, 384, 348, 24, css(C.dark)) +
      p.rect(-180, -426, 360, 324, 16, css(C.white)) +
      `<path data-part="board-head" d="M-180 -368V-410Q-180 -426 -164 -426H164Q180 -426 180 -410V-368Z"/>` +
      p.text(T.list, -158, -396, 28, C.white, 700, 'start') +
      p.part('board-ok', p.check(146, -397, 16)) +
      T.resources.map(row).join(''),
  )
}
/** 清单第 i 项的勾在哪儿。 */
export const checkAt = (i: number) => `translate(146 ${-334 + i * 58})`

// ---- 底层环境：下面是基础资源，中间是容器平台，上面五个组件，最上面一层托着产品 ----
const FRONT = 0.62
const MID = -0.4
export const LAYER = { cluster: 1.1, services: 2.15, deck: 3.5, products: 3.94 }
const front = (x: number, y: number) => project(x, y, FRONT)

export function base(p: Pen) {
  const drives = [0, 1, 2, 3]
    .map((i) => {
      const x = 0.8 + i * 0.74
      const [lx, ly] = front(x + 0.19, 0.4)
      return (
        p.box(0x385669, x, 0.55, FRONT, 0.68, 0.76, 0.06, 0.05) +
        [0, 1, 2]
          .map((v) =>
            p.box(C.night, x - 0.2 + v * 0.13, 0.62, FRONT + 0.03, 0.055, 0.42, 0.01, 0.012),
          )
          .join('') +
        `<circle data-part="lamp${i}" cx="${n(lx)}" cy="${n(ly)}" r="6"/>`
      )
    })
    .join('')
  const [x, y] = front(-2.7, 0.55)
  return p.part(
    'base',
    p.shadow(0, 0, 9.4, 4.4, 0.5) +
      p.box(C.night, 0, 0.55, MID, 6.9, 1.1, 2, 0.1) +
      p.text(T.base, x, y, 24, C.ivory, 600, 'start') +
      drives,
  )
}

export function cluster(p: Pen) {
  const [wx, wy] = front(-2.75, 0.52)
  const spokes = Array.from({ length: 7 }, (_, i) => {
    const a = (i / 7) * Math.PI * 2 - Math.PI / 2
    return `M${n(wx + 6 * Math.cos(a))} ${n(wy + 6 * Math.sin(a))}L${n(wx + 20 * Math.cos(a))} ${n(wy + 20 * Math.sin(a))}`
  }).join('')
  const wheel =
    `<circle cx="${n(wx)}" cy="${n(wy)}" r="14" fill="none" stroke="${css(C.ivory)}" stroke-width="4"/>` +
    p.line(spokes, C.ivory, 3.4) +
    p.oval(wx, wy, 4, 4, css(C.ivory))
  const pods = [C.aqua, C.gold, C.ivory, C.peach]
    .map((c, i) =>
      p.part(
        'pod' + i,
        p.box(c, 0, 0, 0, 0.66, 0.6, 0.36, 0.05) +
          [-1, 0, 1]
            .map((v) => {
              const [x, y] = project(v * 0.16, 0, 0.18)
              return `<path d="M${n(x)} ${n(y - 13)}V${n(y + 13)}" stroke="${css(C.dark)}" stroke-opacity="0.35" stroke-width="3" stroke-linecap="round"/>`
            })
            .join(''),
      ),
    )
    .join('')
  return p.part(
    'cluster',
    p.box(C.teal, 0, 0.525, MID, 6.7, 1.05, 2, 0.1) +
      wheel +
      p.text(T.cluster, wx + 30, wy, 24, C.white, 600, 'start') +
      pods,
  )
}

export const serviceAt = (i: number) => (i - 2) * 1.34
export function services(p: Pen) {
  const [gx, gy] = project(0, 0.9, 0.75)
  const at = (d: string) => `<g transform="translate(${n(gx)} ${n(gy)})">${d}</g>`
  const block = (c: number, glyph: string) => p.box(c, 0, 0.9, 0, 1.18, 0.84, 1.5, 0.13) + at(glyph)
  const props = [
    [0.64, 1.0]
      .map(
        (y) => p.drum(C.teal, 0, y, 0, 0.56, 0.3) + p.drum(C.silver, 0, y + 0.17, 0, 0.565, 0.05),
      )
      .join('') +
      p.drum(C.aqua, 0, 1.24, 0, 0.565, 0.06) +
      [0.64, 1.0]
        .map(
          (y) =>
            p.oval(...project(0.24, y, 0.5), 4, 4, css(C.mint)) +
            p.oval(...project(0.06, y, 0.54), 4, 4, css(C.gold)),
        )
        .join(''),
    block(C.coral, `<path d="M5 -23L-15 4H-2L-6 23L15 -5H2Z" fill="${css(C.white)}"/>`),
    block(
      C.blue,
      p.rect(-27, -13, 54, 26, 8, css(C.white)) +
        p.part(
          'messages',
          [-1, 0, 1].map((i) => p.oval(i * 15, 0, 5, 5, css(i ? C.blue : C.coral))).join(''),
        ),
    ),
    block(C.gold, p.line('M0 0C-9 -13 -27 -13 -27 0S-9 13 0 0S27 -13 27 0S9 13 0 0', C.night, 6.5)),
    block(C.green, p.line('M-28 3H-14L-7 -14L4 15L11 -3H28', C.white, 5.5)),
  ]
  return props
    .map((prop, i) =>
      p.part(
        'service' + i,
        prop +
          p.box(C.night, 0, 0.24, 0.88, 1.28, 0.48, 0.1, 0.07) +
          p.text(T.services[i], 0, project(0, 0.24, 0.93)[1] + 1, 21, C.ivory, 600),
      ),
    )
    .join('')
}

/** 部署层的进度条：起点和长度按像素。 */
export const TRACK = { x: -3.15 * U, wide: 6.3 * U }
export function deck(p: Pen) {
  const [, y] = front(0, 0.22)
  return p.part(
    'deck',
    p.box(C.dark, 0, 0.22, MID, 6.86, 0.44, 2.04, 0.08) +
      p.rect(TRACK.x, y - 5, TRACK.wide, 10, 5, css(0x44606d)) +
      `<rect data-part="bar" x="${n(TRACK.x)}" y="${n(y - 5)}" height="10" rx="5" fill="${css(C.mint)}"/>`,
  )
}

// ---- 汉得产品：标识是汉得官网的原图，按图片引用，不改颜色和形状 ----
const picture = (svg: string, x: number, y: number, w: number, h: number) =>
  `<image href="data:image/svg+xml,${encodeURIComponent(svg)}" x="${n(x - w / 2)}" y="${n(y - h / 2)}" width="${n(w)}" height="${n(h)}"/>`
const MARKS = [hzero, feida, hai, hone, jeestar, kingpaas, hmdp, hippius, kuncang, onekeeper]
/** 第 i 个产品的位置：前十个排成两行，最后一个（汇联易）在最上面。 */
export const productAt = (i: number): readonly [number, number, number] =>
  i < 10
    ? [serviceAt(i % 5), LAYER.products + 1.2 * Math.floor(i / 5), -0.15]
    : [0, LAYER.products + 2.4, -0.15]

export function products(p: Pen) {
  const card = 0xfaf8f2
  const tiles = MARKS.map((mark, i) => {
    const [x, y] = project(0, 0.76, 0.42)
    return p.part(
      'product' + i,
      p.box(card, 0, 0.58, 0, 1.28, 1.16, 0.84, 0.13) +
        picture(mark, x, y, 40, 40) +
        p.text(T.products[i], 0, project(0, 0.24, 0.42)[1], 20, C.ink, 700) +
        p.part('online' + i, p.check(35, y - 14, 8.5)),
    )
  }).join('')
  const [x, y] = project(0, 0.47, 0.45)
  return (
    tiles +
    p.part(
      'product10',
      p.box(card, 0, 0.47, 0, 4.3, 0.94, 0.9, 0.15) +
        picture(huilianyi, x, y, 3.2 * U, 0.396 * U) +
        p.part('online10', p.check(1.95 * U, y - 16, 8.5)),
    )
  )
}

// ---- 摆件 ----
export function plant(p: Pen) {
  const [, top] = project(0, 0.66, 0)
  // 外侧的叶子先画，中间的压在前面
  const leaves = (
    [
      [-62, 74, 0],
      [60, 78, 1],
      [-40, 92, 1],
      [40, 96, 0],
      [-19, 104, 0],
      [20, 100, 1],
      [0, 80, 0],
    ] as const
  )
    .map(([turn, size, light]) => {
      const c = light ? 0x5aab8c : 0x378274
      return `<g transform="translate(0 ${n(top)}) rotate(${turn})"><path d="M0 4C-20 ${n(-size * 0.4)} -13 ${n(-size * 0.8)} 0 ${-size}C13 ${n(-size * 0.8)} 20 ${n(-size * 0.4)} 0 4Z" fill="${p.face(c)}"/>${p.line(`M0 -6V${n(-size * 0.78)}`, C.teal, 1.6, ' stroke-opacity="0.45"')}</g>`
    })
    .join('')
  return p.part(
    'plant',
    p.shadow(0, 0, 1.63, 1.44, 0.42) +
      p.drum(C.rust, 0, 0.308, 0, 0.322, 0.6, 0.445) +
      p.drum(C.peach, 0, 0.625, 0, 0.47, 0.105) +
      p.oval(0, top + 1, 28, 9, css(C.sole)) +
      leaves,
  )
}
