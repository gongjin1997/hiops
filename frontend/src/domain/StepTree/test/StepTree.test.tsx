import { render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { MemoryRouter } from '@/lib/router'
import { StepTree, type StepTreeItem } from '../StepTree'

const row = (key: string, level: 1 | 2 | 3): StepTreeItem => ({
  key,
  label: key,
  level,
  state: 'available',
  to: `/${key}`,
})
const items = [
  row('规划', 1),
  row('部署与调测', 1),
  row('部署', 2),
  row('部署/M1', 3),
  row('部署/M2', 3),
  row('部署/M3', 3),
  row('调测', 2),
  row('调测/M1', 3),
  row('验收', 1),
]

/** 每行 40 高，上下各留 8，容器高 200。 */
function tree(active: string) {
  return (
    <MemoryRouter>
      <StepTree items={items} active={active} label="步骤" />
    </MemoryRouter>
  )
}
const layout = () =>
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (
    this: HTMLElement,
  ) {
    if (this.tagName !== 'LI') return new DOMRect(0, 0, 272, 200)
    const at = [...this.parentElement!.children].indexOf(this)
    return new DOMRect(0, at * 40 + 8 - screen.getByRole('navigation').scrollTop, 272, 40)
  })
afterEach(() => vi.restoreAllMocks())

it('当前步骤连同下面各层一起滚进可见区，放不下时当前步骤留在最上面', () => {
  layout()
  const view = render(tree('规划'))
  const nav = screen.getByRole('navigation')
  expect(nav.scrollTop).toBe(0)
  // 部署到调测/M1 共 6 行，比容器高：当前行贴着顶部
  view.rerender(tree('部署'))
  expect(nav.scrollTop).toBe(80)
  // M2 和它后面的 M3 都看得见，不动
  view.rerender(tree('部署/M2'))
  expect(nav.scrollTop).toBe(80)
  view.rerender(tree('验收'))
  expect(nav.scrollTop).toBe(176)
  view.rerender(tree('规划'))
  expect(nav.scrollTop).toBe(0)
})
