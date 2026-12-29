// 登录动画的内容：每个关键时刻画面上有什么。
import { afterEach, expect, it, vi } from 'vitest'
import { createScene } from '../stage/scene'
import {
  ANSWER,
  BASE,
  CHECKS,
  CLUSTER,
  CONFIRM,
  CUES,
  DEPLOY,
  DURATION,
  LIVE,
  PRODUCTS,
  READY,
  REQUESTS,
  SERVICES,
  STILL,
} from '../stage/timeline'
import { msg } from '@/i18n'

const T = msg.auth.stage
const mount = () => {
  const host = document.createElement('div')
  document.body.append(host)
  const scene = createScene({ host })
  const part = (id: string) => host.querySelector(`[data-part="${id}"]`)!
  return {
    host,
    scene,
    part,
    shown: (ids: string[]) => ids.filter((id) => part(id).getAttribute('display') !== 'none'),
  }
}
const ids = (name: string, count: number) => Array.from({ length: count }, (_, i) => name + i)
afterEach(() => {
  document.body.replaceChildren()
  vi.unstubAllGlobals()
})

it('画面左右各延展半幅，双倍宽的 SVG 自然高度与 9 比 8 的取景框一致', () => {
  const { host } = mount()
  const [left, top, width, height] = host
    .querySelector('svg')!
    .getAttribute('viewBox')!
    .split(' ')
    .map(Number)
  expect(width / 2 / height).toBe(9 / 8)
  expect(left).toBe(-width / 4)
  expect(top).toBe(0)
})

it('只有物件自己的名字，不写标题、步骤和对话', () => {
  const { host } = mount()
  const named = [T.list, ...T.resources, T.base, T.cluster, ...T.services, ...T.products]
  expect([...host.querySelectorAll('text')].map((el) => el.textContent).sort()).toEqual(
    [...named].sort(),
  )
})

it('沟通资源：四项逐项确认，客户按下确认后清单变绿', () => {
  const { scene, part, shown } = mount()
  scene.seek(1)
  expect(shown(['board', 'ask', 'answer', ...ids('item', 4)])).toEqual(['board', 'ask'])
  const before = part('board-head').getAttribute('fill')
  scene.seek(CHECKS[1] + 0.1)
  expect(shown(ids('item', 4))).toEqual(['item0', 'item1'])
  scene.seek(CONFIRM + 0.05)
  expect(shown(['board-ok', 'answer', 'confirm-ok', 'confirm-off'])).toEqual([
    'board-ok',
    'answer',
    'confirm-ok',
  ])
  expect(part('board-head').getAttribute('fill')).not.toBe(before)
})

it('搭建底层环境：先基础资源，再容器平台，再逐个放上数据库、缓存等组件', () => {
  const { scene, shown } = mount()
  const layers = ['board', 'base', 'cluster', ...ids('service', 5), 'deck', 'product0']
  scene.seek(BASE + 0.5)
  expect(shown(layers)).toEqual(['base'])
  scene.seek(CLUSTER + 0.5)
  expect(shown(layers)).toEqual(['base', 'cluster'])
  scene.seek(SERVICES[2] + 0.1)
  expect(shown(layers)).toEqual(['base', 'cluster', 'service0', 'service1', 'service2'])
  scene.seek(READY + 0.1)
  expect(shown(layers)).toEqual(['base', 'cluster', ...ids('service', 5), 'deck'])
})

it('部署汉得产品：11 个产品逐个落位，进度条跟着走', () => {
  const { scene, part, shown } = mount()
  const tiles = ids('product', 11)
  scene.seek(DEPLOY + 0.1)
  expect(shown(tiles)).toEqual([])
  const bar = () => Number(part('bar').getAttribute('width'))
  expect(bar()).toBe(0)
  scene.seek(PRODUCTS[3] - 0.01)
  expect(shown(tiles)).toEqual(tiles.slice(0, 3))
  const early = bar()
  expect(early).toBeGreaterThan(0)
  scene.seek(LIVE)
  expect(shown(tiles)).toEqual(tiles)
  expect(shown(ids('online', 11))).toHaveLength(11)
  expect(bar()).toBeGreaterThan(early * 3)
  // 每块牌子有自己的标识和名称，名称和标识的顺序一致
  const names = tiles.slice(0, 10).map((id) => part(id).querySelector('text')?.textContent)
  expect(names).toEqual(T.products)
  const marks = tiles.map((id) =>
    decodeURIComponent(part(id).querySelector('image')!.getAttribute('href')!),
  )
  expect(new Set(marks).size).toBe(11)
  ;['hzero', 'feida', 'hai', '', 'jeestar', 'kingpaas', 'hmdp', 'hippius', 'kuncang'].forEach(
    (name, i) => name && expect(marks[i]).toContain(`p-${name}-`),
  )
})

it('服务用户：用户发起请求，收到结果后平板打勾；静帧里两位用户都收到了', () => {
  const { scene, shown } = mount()
  const watched = [
    'staff',
    'analyst',
    'console',
    'result0',
    'result1',
    'staff-tick',
    'analyst-tick',
  ]
  scene.seek(CUES[3])
  expect(shown(['staff', 'analyst'])).toEqual([])
  scene.seek(REQUESTS[0] + 0.2)
  expect(shown(watched)).toEqual(['staff', 'analyst'])
  scene.seek(REQUESTS[0] + ANSWER + 0.1)
  expect(shown(watched)).toEqual(['staff', 'analyst', 'result0', 'staff-tick'])
  scene.seek(STILL)
  expect(shown(watched)).toEqual([
    'staff',
    'analyst',
    'result0',
    'result1',
    'staff-tick',
    'analyst-tick',
  ])
})

it('画面不带脚本、外部资源、滤镜和行内样式；引用的渐变都有定义；停在任意时刻都没有坏数值', () => {
  const { host, scene } = mount()
  for (let t = 0; t <= DURATION; t += 0.25) {
    scene.seek(t)
    expect(host.innerHTML).not.toMatch(/NaN|undefined|Infinity/)
  }
  const html = host.innerHTML
  expect(html).not.toMatch(
    /<(script|foreignObject|filter|mask|use)\b| style=| href="(?!data:image\/svg\+xml,)/i,
  )
  const defined = new Set([...host.querySelectorAll('[id]')].map((el) => el.id))
  for (const [, id] of html.matchAll(/url\(#([^)]+)\)/g)) expect(defined.has(id), id).toBe(true)
  const names = [...host.querySelectorAll('[data-part]')].map((el) => el.getAttribute('data-part'))
  expect(new Set(names).size).toBe(names.length)
})

it('结束时通知一次并停下，再播从头开始；释放后画面移除、不再请求下一帧', () => {
  let run: FrameRequestCallback | undefined
  vi.stubGlobal('requestAnimationFrame', (next: FrameRequestCallback) => ((run = next), 1))
  vi.stubGlobal('cancelAnimationFrame', () => {
    run = undefined
  })
  const host = document.createElement('div')
  const ended = vi.fn()
  const scene = createScene({ host, ended })
  scene.seek(DURATION - 0.05)
  scene.play()
  for (let now = 1000; run && now < 5000; now += 40) run(now)
  expect(ended).toHaveBeenCalledTimes(1)
  expect(scene.time()).toBe(DURATION)
  scene.play()
  run!(6000)
  expect(scene.time()).toBe(0)
  scene.dispose()
  expect(run).toBeUndefined()
  expect(host.childElementCount).toBe(0)
})
