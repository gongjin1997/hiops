import { describe, expect, it } from 'vitest'
import { msg } from '@/i18n'
import { dotText } from '../stage/wordmark'
import * as TL from '../stage/timeline'

describe('四幕分镜', () => {
  it('先确认资源再搭环境，环境就绪才部署，产品全部上线才服务用户', () => {
    const order = [
      ...TL.CHECKS,
      TL.CONFIRM,
      TL.CUES[1],
      TL.BUILD,
      TL.BASE,
      TL.CLUSTER,
      ...TL.SERVICES,
      TL.READY,
      TL.CUES[2],
      TL.DEPLOY,
      ...TL.PRODUCTS,
      TL.LIVE,
      ...TL.REQUESTS,
      TL.REQUESTS[1] + TL.ANSWER,
      TL.STILL,
      TL.DURATION,
    ]
    expect([...order].sort((a, b) => a - b)).toEqual(order)
    expect(TL.CHECKS).toHaveLength(msg.auth.stage.resources.length)
    expect(TL.SERVICES).toHaveLength(msg.auth.stage.services.length)
    expect(TL.PRODUCTS).toHaveLength(msg.auth.stage.products.length + 1)
  })
  it('落下时不会穿过落点，着地后停稳', () => {
    for (let t = 0; t < 2; t += 0.02) {
      expect(TL.fall(t, 0.5)).toBeGreaterThanOrEqual(0)
      expect(TL.fall(t, 0.5)).toBeLessThanOrEqual(1)
    }
    expect(TL.fall(2, 0.5)).toBeCloseTo(0, 6)
  })
  it('按键到点压到底，插值不越界', () => {
    expect(
      [TL.CONFIRM - 1, TL.CONFIRM, TL.CONFIRM + 1].map((t) => TL.press(t, TL.CONFIRM)),
    ).toEqual([0, 1, 0])
    expect([1, 2.5, 4].map((t) => TL.ease(t, 2, 3))).toEqual([0, 0.5, 1])
  })
})
it('原版 HAND INFRA 点阵，保留两个单词间的空格与全部七行', () => {
  const { cols, dots } = dotText('HAND INFRA')
  expect(cols).toBe(56)
  expect(dots).toHaveLength(9 * 5 * 7)
  expect(dots.some((p) => p.col >= 23 && p.col < 27)).toBe(false)
  expect(dots.filter((p) => p.row === 3 && p.col < 5).every((p) => p.on)).toBe(true)
  expect(dots.filter((p) => p.row === 0 && p.col >= 27 && p.col <= 31).map((p) => +p.on)).toEqual([
    0, 1, 1, 1, 0,
  ])
})
it('汇联易及既有产品标识均为无脚本、无外链的本地 SVG', () => {
  const files = import.meta.glob('../stage/products/*.svg', {
    query: '?raw',
    import: 'default',
    eager: true,
  })
  expect(Object.keys(files)).toContain('../stage/products/huilianyi.svg')
  for (const svg of Object.values(files)) {
    expect(svg).toMatch(/^\s*<svg/)
    expect(svg).toContain('viewBox=')
    expect(svg).not.toMatch(
      /<script|<foreignObject|<image|\son[a-z]+=|(?:href|src)="(?:https?:|\/\/)/i,
    )
  }
})
