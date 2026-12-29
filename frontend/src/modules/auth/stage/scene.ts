// 登录舞台的 SVG 动画（页面设计「登录」）：基础架构中心和客户确认资源，搭好底层环境，部署汉得产品，用户用上产品。
// 时刻在 timeline.ts，画法在 props.ts、people.ts，这里只管镜头和动作。
import { colors as C, css } from './palette'
import { actor, frontArm, LOOKS, person, place, type Role } from './people'
import { createPen, move, n, project, U, type Update } from './pen'
import {
  base,
  bubble,
  checkAt,
  checklist,
  cluster,
  deck,
  drawWire,
  grow,
  LAYER,
  plant,
  platform,
  productAt,
  products,
  runWire,
  serviceAt,
  services,
  station,
  TRACK,
  wire,
} from './props'
import {
  ANSWER,
  BASE,
  BUILD,
  CHECKS,
  CLUSTER,
  CONFIRM,
  CUES,
  DEPLOY,
  DURATION,
  ease,
  fall,
  LAND,
  LIVE,
  mix,
  press,
  PRODUCTS,
  progress,
  READY,
  REQUESTS,
  SERVICES,
} from './timeline'
import { dotText } from './wordmark'

const WIDTH = 1080,
  HEIGHT = 960
const USERS = ['staff', 'analyst'] as const
/** 用户的请求沿地面的线缆进到底层环境。 */
const TRACES = REQUESTS.map((at, i) => {
  const s = i ? 1 : -1
  return wire(
    'trace' + i,
    at,
    at + ANSWER * 0.6,
    [s * 6.2, 0.05, 2.85],
    [s * 4.2, 0.05, 2.85],
    [s * 3.45, 0.05, 2.5],
    [s * 3.1, 0.05, 0.9],
  )
})

/** 左上角只有点阵字标。讲到哪一步由画面自己说，不写标题和步骤。 */
function brand() {
  const dots = dotText('HAND INFRA').dots
  const grid = (on: boolean) =>
    dots
      .filter((d) => d.on === on)
      .map((d) => `M${58 + d.col * 5} ${44 + d.row * 5}h4v4h-4Z`)
      .join('')
  return `<path d="${grid(false)}" fill="#e6e4dc"/><path d="${grid(true)}" fill="#a03d1c"/>`
}

function markup() {
  const p = createPen()
  const glow = p.define(
    'hs-glow',
    `<radialGradient # gradientUnits="userSpaceOnUse" cx="540" cy="480" r="475"><stop offset="0" stop-color="#fffaf2"/><stop offset="0.64" stop-color="#f9edd5" stop-opacity="0.56"/><stop offset="1" stop-color="#f5f4ef" stop-opacity="0"/></radialGradient>`,
  )
  // 由远到近。伸出去的手臂画在按钮台之后，才能压在按钮上面
  const world =
    platform(p) +
    TRACES.map((w) => drawWire(p, w)).join('') +
    person(p, 'engineer') +
    person(p, 'client') +
    base(p) +
    cluster(p) +
    services(p) +
    deck(p) +
    products(p) +
    checklist(p) +
    station(p, 'console') +
    frontArm(p, 'engineer') +
    station(p, 'confirm') +
    frontArm(p, 'client') +
    USERS.map((role) => person(p, role) + frontArm(p, role)).join('') +
    plant(p) +
    bubble(p, 'ask', 10, false) +
    bubble(p, 'answer', -10, true) +
    bubble(p, 'result0', -8, true) +
    bubble(p, 'result1', 8, true)
  const body = p.rect(0, 0, WIDTH, HEIGHT, 0, glow) + p.part('world', world) + brand()
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="${-WIDTH / 2} 0 ${WIDTH * 2} ${HEIGHT}" focusable="false">${p.defs()}${body}</svg>`
}

function choreography(set: Update) {
  const people = {
    engineer: actor('engineer', [BUILD, DEPLOY], [LIVE + 0.3, LIVE + 2.4], set),
    client: actor('client', [CONFIRM], [LIVE + 0.5, LIVE + 2.6], set),
    staff: actor('staff', [], [REQUESTS[0] + ANSWER, DURATION], set),
    analyst: actor('analyst', [], [REQUESTS[1] + ANSWER, DURATION], set),
  }
  const show = (part: string, on: boolean) => set(part, 'display', on ? 'inline' : 'none')
  const paint = (part: string, c: number) => set(part, 'fill', css(c))
  /** 从上方落到 (x, y, z)；还没轮到时不显示。 */
  const drop = (
    part: string,
    t: number,
    at: number,
    [x, y, z]: readonly [number, number, number],
    from: number,
  ) => {
    show(part, t >= at)
    if (t >= at)
      set(
        part,
        'transform',
        `translate(${move(x, y + from * fall(t, at), z)}) scale(${n(0.6 + 0.4 * ease(t, at, at + 0.25))})`,
      )
  }
  /** 气泡从尾巴尖弹出来；人在动，气泡跟着头部的位置。 */
  const say = (part: string, role: Role, t: number, from: number, to: number) => {
    const size = ease(t, from, from + 0.3) - ease(t, to, to + 0.25)
    show(part, size > 0.001)
    const { x, z } = LOOKS[role]
    const [px, py] = project(x, 0, z)
    set(
      part,
      'transform',
      `translate(${n(px)} ${n(py - (role === 'staff' ? 392 : 336))}) scale(${n(size)})`,
    )
  }
  const push = (
    id: string,
    [x, z]: readonly [number, number],
    size: number,
    down: number,
    ok: boolean,
  ) => {
    show(id, size > 0.001)
    set(id, 'transform', grow(x, z, size))
    for (const [name, on] of [
      ['-off', !ok],
      ['-ok', ok],
    ] as const) {
      show(id + name, on)
      set(id + name, 'transform', `translate(0 ${n(0.078 * down * U)})`)
    }
  }

  function camera(t: number) {
    const build = ease(t, 5.6, 7),
      deploy = ease(t, DEPLOY + 0.3, 16.4),
      serve = ease(t, LIVE - 0.1, 22)
    const width = mix(mix(mix(13, 12.4, build), 10.9, deploy), 17.2, serve)
    const y = mix(mix(mix(2.05, 1.9, build), 4, deploy), 2.85, serve)
    const scale = WIDTH / width / U
    set(
      'world',
      'transform',
      `translate(${WIDTH / 2} ${n(0.545 * HEIGHT - scale * project(0, y, 0)[1])}) scale(${scale.toFixed(4)})`,
    )
  }

  function agree(t: number) {
    const fold = 1 - ease(t, 5.6, 6.3)
    show('board', fold > 0.001)
    if (fold > 0.001) {
      const [x, y] = project(0, 0, 0.9)
      set(
        'board',
        'transform',
        `translate(${n(x)} ${n(y)}) scale(${n(mix(0.7, 1, fold))} ${n(fold)})`,
      )
      CHECKS.forEach((at, i) => {
        show('item' + i, t >= at)
        // 勾弹出来时先大一点再收回
        set(
          'item' + i,
          'transform',
          `${checkAt(i)} scale(${n(ease(t, at, at + 0.2) * (1 + 0.25 * Math.sin(Math.PI * progress(t, at, at + 0.4))))})`,
        )
      })
      paint('board-head', t >= CONFIRM ? C.green : C.coral)
      show('board-ok', t >= CONFIRM)
    }
    say('ask', 'engineer', t, 0.5, CHECKS[3] + 0.4)
    for (const i of [0, 1, 2])
      set('ask-dot' + i, 'cy', n(-44 - 7 * Math.max(0, Math.sin(t * 6 - i * 0.9))))
    say('answer', 'client', t, 3.9, 5.4)
    push('confirm', [3.61, 1.195], 1 - ease(t, 5.8, 6.4), press(t, CONFIRM), t >= CONFIRM)
  }

  function build(t: number) {
    // 搭建和部署用同一个按钮：按下后变绿，部署前复位
    push(
      'console',
      [-3.61, 1.195],
      ease(t, 5.7, 6.4) - ease(t, LIVE, LIVE + 0.6),
      press(t, BUILD) + press(t, DEPLOY),
      (t >= BUILD && t < CUES[2] - 0.3) || t >= DEPLOY,
    )
    const rise = ease(t, BASE, BASE + 0.9)
    show('base', rise > 0)
    set('base', 'transform', `scale(1 ${n(rise)})`)
    for (let i = 0; i < 4; i++) {
      paint('lamp' + i, t > BASE + 0.8 + i * 0.12 ? C.mint : C.dark)
      const at = CLUSTER + 0.55 + i * 0.12
      const [x, y] = project(0.78 + i * 0.74, 0.5, 0.72)
      set('pod' + i, 'transform', `translate(${n(x)} ${n(y)}) scale(${n(ease(t, at, at + 0.35))})`)
    }
    drop('cluster', t, CLUSTER, [0, LAYER.cluster, 0], 3)
    SERVICES.forEach((at, i) => drop('service' + i, t, at, [serviceAt(i), LAYER.services, -0.4], 3))
    set('messages', 'transform', `translate(${n(3 * Math.sin(t * 4))} 0)`)
    drop('deck', t, READY - LAND * 0.7, [0, LAYER.deck, 0], 3)
  }

  function deploy(t: number) {
    set('bar', 'width', n(TRACK.wide * progress(t, PRODUCTS[0], LIVE)))
    PRODUCTS.forEach((at, i) => {
      drop('product' + i, t, at, productAt(i), 1.3)
      show('online' + i, t >= at + LAND)
    })
  }

  function serve(t: number) {
    USERS.forEach((role, i) => {
      const come = ease(t, 21 + i * 0.25, 22.2 + i * 0.25)
      for (const part of [role, role + '-front']) {
        show(part, come > 0)
        set(part, 'transform', place(role, mix(0.8, 1, come), (i ? 1 : -1) * 3.2 * (1 - come)))
      }
      const at = REQUESTS[i]
      show('trace' + i, t >= 22)
      runWire(TRACES[i], t, set)
      say('result' + i, role, t, at + ANSWER, DURATION + 1)
      paint(role + '-screen', t >= at + ANSWER ? C.green : C.blue)
      show(role + '-tick', t >= at + ANSWER)
      // 对应的产品收到请求时跳一下：左边用汇联易，右边用 H-ONE
      const hop = Math.sin(Math.PI * progress(t, at + ANSWER * 0.6, at + ANSWER)),
        part = 'product' + (i ? 3 : 10)
      const [x, y, z] = productAt(i ? 3 : 10)
      if (hop > 0)
        set(
          part,
          'transform',
          `translate(${move(x, y + 0.12 * hop, z)}) scale(${n(1 + 0.05 * hop)})`,
        )
    })
    const props = ease(t, 21.6, 22.4)
    show('plant', props > 0)
    set('plant', 'transform', grow(5.35, 3.05, props))
  }

  return (t: number) => {
    for (const act of Object.values(people)) act(t)
    camera(t)
    agree(t)
    build(t)
    deploy(t)
    serve(t)
  }
}

interface Options {
  host: HTMLElement
  /** 播到结尾时调用一次。 */
  ended?: () => void
  progress?: (seconds: number) => void
}

/** 把动画放进 host。seek 只画那一刻，不影响是否在播。 */
export function createScene({ host, ended, progress: report }: Options) {
  host.innerHTML = markup()
  const root = host.firstElementChild as SVGSVGElement
  const parts = new Map(
    [...root.querySelectorAll('[data-part]')].map((el) => [el.getAttribute('data-part')!, el]),
  )
  const known = new Map<string, string>()
  const changed = (key: string, value: string) =>
    known.get(key) !== value && !!known.set(key, value)
  const draw = choreography((part, attr, value) => {
    if (changed(part + ' ' + attr, String(value)))
      parts.get(part)!.setAttribute(attr, String(value))
  })
  let time = 0,
    last = 0,
    frame = 0,
    playing = false
  const seek = (t: number) => {
    time = Math.min(DURATION, Math.max(0, t))
    draw(time)
    report?.(time)
  }
  const pause = () => {
    playing = false
    cancelAnimationFrame(frame)
  }
  const tick = (now: number) => {
    if (!playing) return
    frame = requestAnimationFrame(tick)
    // 每秒最多 30 帧；卡顿后不追赶，免得动作跳过去
    if (last && now - last < 1000 / 30 - 1) return
    const dt = last ? Math.min(now - last, 133) : 0
    last = now
    seek(time + dt / 1000)
    if (time < DURATION) return
    pause()
    ended?.()
  }
  seek(0)
  return {
    seek,
    pause,
    time: () => time,
    play() {
      if (playing) return
      if (time >= DURATION) time = 0
      playing = true
      last = 0
      frame = requestAnimationFrame(tick)
    },
    dispose() {
      pause()
      root.remove()
    },
  }
}
