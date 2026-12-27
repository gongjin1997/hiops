// 对象图标、名称和标签：颜色只说种类，状态另外用点，读屏听得到
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import { msg } from '@/i18n'
import { KindIcon, KindName, KindTag } from '@/kit'
import { type Kind, kindOf } from '@/lib/kind'
import { TestShell } from '@/testing/shell'

afterEach(cleanup)
const show = (node: React.ReactNode) => render(<TestShell>{node}</TestShell>)

it('每种对象都有名称；相邻层级的颜色不一样', () => {
  for (const kind of Object.keys(msg.kinds) as Kind[]) expect(kindOf(kind).label).toBeTruthy()
  const hues = (['business', 'set', 'module'] as const).map((k) => kindOf(k).hue)
  expect(new Set(hues).size).toBe(3)
})

it('图标对读屏隐藏，名称才是内容；名称太长时悬停看全', () => {
  show(<KindName kind="host">app-gateway-01</KindName>)
  const text = screen.getByText('app-gateway-01')
  expect(text.className).toContain('truncate')
  expect(document.querySelector('[data-kind=host]')?.getAttribute('aria-hidden')).toBe('true')
  expect(document.querySelector('[title="app-gateway-01"]')).toBeTruthy()
})

it('标签不写内容时用种类的名称，状态用点表示', () => {
  show(<KindTag kind="agent" tone="error" title="离线" />)
  const tag = document.querySelector('[data-tag]')!
  expect(tag.textContent).toContain(msg.kinds.agent)
  expect(tag.getAttribute('title')).toBe('离线')
  expect(tag.querySelectorAll('svg,[data-tone]').length).toBeGreaterThan(1)
})

it('没有颜色的种类用中性灰', () => {
  show(<KindIcon kind="other" />)
  expect(document.querySelector('[data-kind=other]')?.getAttribute('class')).toContain('muted')
})
