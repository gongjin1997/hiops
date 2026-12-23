// 四个人物：基础架构中心的工程师、客户、两位用户。共用同一副骨架。
// 都按“面朝右、右手按键”来画，站在右边的整个左右翻转。
import { colors as C, css } from './palette'
import { ease, press } from './timeline'
import { n, project, tint, type Pen, type Update } from './pen'

export type Role = 'engineer' | 'client' | 'staff' | 'analyst'
/** 用户手里拿着平板：请求从这里发出，结果回到这里。 */
const holds = (role: Role) => role === 'staff' || role === 'analyst'
export const LOOKS = {
  engineer: {
    coat: C.teal,
    skin: 0xd98f62,
    hair: 0x262535,
    legs: C.night,
    shoes: C.dark,
    x: -4.9,
    z: 0.1,
  },
  client: {
    coat: 0x365891,
    skin: 0xe39c72,
    hair: 0x303346,
    legs: 0x314358,
    shoes: C.dark,
    x: 4.9,
    z: 0.1,
  },
  staff: {
    coat: C.coral,
    skin: 0xf7b48a,
    hair: 0x452932,
    legs: 0x314358,
    shoes: C.ivory,
    x: -6.75,
    z: 2.3,
  },
  analyst: {
    coat: 0xe3a03a,
    skin: 0xefb186,
    hair: 0x5a3527,
    legs: C.dark,
    shoes: C.ivory,
    x: 6.75,
    z: 2.3,
  },
}

/** 人物的位置。右边的人翻转朝左；scale 是进出场时的大小。 */
export function place(role: Role, scale = 1, slide = 0) {
  const { x, z } = LOOKS[role]
  const [cx, cy] = project(x + slide, 0, z)
  return `translate(${n(cx)} ${n(cy)}) scale(${n(x > 0 ? -scale : scale)} ${n(scale)})`
}

/** 身体、头和后侧的手臂。按键的手臂要盖在按钮台前面，由 frontArm 另画。 */
export function person(p: Pen, role: Role) {
  const { coat, skin, hair, legs, shoes } = LOOKS[role]
  const flat = (c: number, by = 0) => css(tint(c, by))
  const shoe = (x: number) =>
    p.rect(x - 20, -10, 56, 11, 5, css(C.sole)) +
    `<path d="M${x - 19} -7V-24Q${x - 19} -34 ${x - 8} -34H${x + 8}Q${x + 14} -25 ${x + 26} -22Q${x + 36} -18 ${x + 35} -7Z" fill="${p.face(shoes)}"/>` +
    p.rect(x - 4, -28, 20, 4, 2, flat(C.paper))
  const leg = (x: number) =>
    p.rect(x - 17, -108, 34, 80, 6, p.round(legs)) +
    p.rect(x - 18, -40, 36, 9, 3, flat(0x435766, 0.08))
  const collar = `<path d="M-14 -193L6 -178L-8 -161L-28 -179Z M26 -193L6 -178L20 -161L38 -179Z" fill="${css(C.ivory)}"/>`
  const trim =
    role === 'engineer'
      ? p.line('M-31 -168V-103', 0x58a49d, 5) + p.line('M41 -168V-103', 0x58a49d, 5)
      : ''
  const badge =
    p.rect(-29, -161, 27, 28, 3, css(C.night)) +
    p.rect(-26, -154, 21, 18, 2, css(C.ivory)) +
    p.rect(-20, -166, 9, 7, 2, css(C.gold)) +
    p.oval(-20, -145, 4, 4, css(coat)) +
    p.line('M-13 -145H-8', C.silver, 2.5)
  const body =
    p.shadow(0.1, 0, 2.6, 1.7, 0.42) +
    leg(-21) +
    leg(21) +
    shoe(-23) +
    shoe(19) +
    p.rect(-43, -118, 86, 32, 14, css(C.dark)) +
    p.rect(-19, -212, 46, 40, 12, p.round(skin)) +
    `<path d="M-32 -192Q4 -204 40 -192Q56 -186 56 -164L54 -112Q53 -96 36 -96H-32Q-50 -96 -50 -112L-52 -164Q-51 -186 -32 -192Z" fill="${p.face(coat)}"/>` +
    trim +
    collar +
    p.line('M6 -172V-100', C.ivory, 3) +
    badge +
    (role === 'client'
      ? `<path d="M1 -175H11L13 -134L6 -126L-1 -134Z" fill="${p.face(C.coral)}"/>`
      : '')

  const strand = (x: number, y: number, rx: number, ry: number, turn: number, by = 0) =>
    `<ellipse cx="${x}" cy="${y}" rx="${rx}" ry="${ry}" transform="rotate(${turn} ${x} ${y})" fill="${p.orb(tint(hair, by))}"/>`
  const eye = (i: number) =>
    p.part(
      role + '-eye' + i,
      p.oval(0, 0, 6.2, 9.4, css(C.night)) + p.oval(2, -3.4, 1.8, 1.8, css(C.white)),
    )
  const back =
    strand(-6, -18, 72, 69, 0) +
    (role === 'staff'
      ? strand(-46, 10, 33, 62, 6) +
        strand(-20, -92, 39, 36, -8, 0.04) +
        p.line('M-49 -68Q-20 -53 10 -72', C.gold, 7)
      : '') +
    (role === 'analyst' ? strand(-42, 14, 35, 54, 4) + strand(40, 12, 34, 50, -6) : '')
  const face =
    p.oval(6, 7, 63, 59, p.orb(skin)) +
    p.oval(-54, 15, 13, 15, css(tint(skin, -0.04))) +
    p.oval(-56, 15, 5.5, 8, css(C.blush)) +
    p.oval(-14, 28, 11, 6, css(C.blush), ' opacity="0.6"') +
    p.oval(55, 27, 9, 6, css(C.blush), ' opacity="0.6"') +
    p.oval(24, 20, 7, 5.6, css(tint(skin, 0.22))) +
    p.line('M12 36Q22 43 33 35', hair, 2.8) +
    p.line('M-9 -6Q0 -11 9 -8', hair, 5) +
    p.line('M35 -8Q44 -11 52 -6', hair, 5) +
    eye(0) +
    eye(1)
  const fringe =
    strand(-54, -8, 14, 33, 8) +
    strand(45, -39, 36, 23, 33) +
    strand(-14, -41, 58, 27, -17, 0.05) +
    `<path d="M-46 -52Q-22 -74 14 -70" fill="none" stroke="${css(C.white)}" stroke-opacity="0.14" stroke-width="9" stroke-linecap="round"/>`
  const gear =
    role === 'engineer'
      ? p.line('M-66 6C-78 -108 82 -112 72 0', C.dark, 9) +
        p.oval(70, 8, 10, 24, css(C.night)) +
        p.oval(76, 8, 6, 18, p.orb(C.coral)) +
        p.oval(-64, 10, 15, 28, css(C.night)) +
        p.oval(-72, 10, 11, 22, p.orb(C.coral)) +
        p.oval(-79, 10, 3, 9, css(C.ivory)) +
        p.line('M-62 32Q-46 52 -20 50', C.dark, 4) +
        p.oval(-15, 49, 12, 6.5, css(C.dark))
      : role === 'client'
        ? p.line('M-19 7L-52 3', C.night, 3.6) +
          `<circle cx="1" cy="9" r="19" fill="${css(C.white)}" fill-opacity="0.12" stroke="${css(C.night)}" stroke-width="4"/>` +
          `<circle cx="43" cy="9" r="18" fill="${css(C.white)}" fill-opacity="0.12" stroke="${css(C.night)}" stroke-width="4"/>` +
          p.line('M20 7Q22 4 25 7', C.night, 4)
        : p.oval(-55, 34, 4.6, 4.6, css(role === 'staff' ? C.gold : C.aqua))
  return p.part(
    role,
    limb(p, role, 'rear') + body + p.part(role + '-head', back + face + fringe + gear),
    ` transform="${place(role)}"`,
  )
}

const tablet = (p: Pen, role: Role) =>
  `<g transform="rotate(-9)">${
    p.rect(-3, -52, 48, 62, 7, css(C.night)) +
    `<rect data-part="${role}-screen" x="2" y="-47" width="38" height="50" rx="3"/>` +
    p.line('M9 -37H33M9 -28H26', C.white, 3.4) +
    `<g data-part="${role}-tick">${p.line('M12 -12L18 -6L30 -18', C.white, 4.6)}</g>`
  }</g>`
const limb = (p: Pen, role: Role, side: 'front' | 'rear') => {
  const { coat, skin } = LOOKS[role]
  return (
    `<path data-part="${role}-${side}-sleeve" fill="none" stroke="${p.define('hs-s' + coat.toString(16), `<linearGradient # gradientUnits="userSpaceOnUse" x1="-90" y1="-190" x2="100" y2="-80"><stop offset="0" stop-color="${css(tint(coat, 0.12))}"/><stop offset="1" stop-color="${css(tint(coat, -0.1))}"/></linearGradient>`)}" stroke-width="29" stroke-linecap="round" stroke-linejoin="round"/>` +
    `<g data-part="${role}-${side}-hand">${side === 'front' && holds(role) ? tablet(p, role) : ''}${p.oval(0, 0, 15, 13.5, p.orb(skin)) + p.oval(9, -4, 7.5, 7, css(tint(skin, 0.06)))}</g>`
  )
}

export const frontArm = (p: Pen, role: Role) =>
  p.part(role + '-front', limb(p, role, 'front'), ` transform="${place(role)}"`)

/** 让人物动起来：点头、眨眼、到点伸手按键、在 cheer 这段时间里举手。返回这一刻按下的程度，按钮跟着下沉。 */
export function actor(
  role: Role,
  presses: readonly number[],
  [cheer, rest]: readonly [number, number],
  set: Update,
) {
  const arm = (side: 'front' | 'rear', ...joints: (readonly [number, number])[]) => {
    const [x, y] = joints[2]
    set(`${role}-${side}-sleeve`, 'd', 'M' + joints.map((q) => q.map(n).join(' ')).join('L'))
    set(`${role}-${side}-hand`, 'transform', `translate(${n(x)} ${n(y + 7)})`)
  }
  const beat = LOOKS[role].x
  const lift = holds(role) ? 1 : 0
  return (t: number) => {
    const push = presses.reduce((sum, at) => sum + press(t, at), 0)
    const reach = presses.reduce(
      (sum, at) => sum + ease(t, at - 1.3, at - 0.5) - ease(t, at + 0.5, at + 1.2),
      0,
    )
    const wave =
      (ease(t, cheer, cheer + 0.6) - ease(t, rest, rest + 0.6)) *
      (1 - 0.13 * (1 + Math.sin(Math.max(0, t - cheer) * 6)))
    const sway = 1.6 * Math.sin(3 * t + beat)
    arm(
      'front',
      [47, -166],
      [66 + 13 * reach + 5 * lift, -126 + 2 * reach + 8 * lift],
      [60 + 35 * reach + 17 * lift, -94 - 18 * reach - 34 * lift + 17 * push + sway * (1 - reach)],
    )
    arm(
      'rear',
      [-43, -166],
      [-64 - 19 * wave, -126 - 46 * wave],
      [-60 - 46 * wave, -94 - 124 * wave - sway],
    )
    const x = 4 + 3 * Math.sin(t * 1.67 + beat) + 3 * push
    const y = -252 - 2.4 * Math.sin(t * 2.344 + beat) + 5 * push
    set(
      role + '-head',
      'transform',
      `translate(${n(x)} ${n(y)}) rotate(${n(2.1 * Math.sin(1.77 * t + beat) + 6 * push)})`,
    )
    const blink = Math.max(0.08, 1 - Math.pow(Math.max(0, Math.cos(t * 2.19 + beat)), 180))
    for (const i of [0, 1])
      set(role + '-eye' + i, 'transform', `translate(${1 + 42 * i} 8) scale(1 ${n(blink)})`)
    return push
  }
}
