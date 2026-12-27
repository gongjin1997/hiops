// 侧栏列表的项级“更多”菜单（DESIGN.md「页签与侧栏」「键盘与可访问性」）：全程能用键盘；禁用项跳过并写原因；危险项排最后，不会被长按误触发；关闭后焦点回到同一行。
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { SideList } from '@/kit'
import type { SideItem } from '../side-list'

const rename = vi.fn()
const move = vi.fn()
const remove = vi.fn()
const copy = vi.fn()
const select = vi.fn()
const create = vi.fn()
const first = { key: 'rename', label: '重命名', onClick: rename }
const blocked = {
  key: 'move',
  label: '移动到',
  onClick: move,
  disabled: true,
  disabledReason: '当前分区已锁定',
} as const
const last = { key: 'remove', label: '删除', onClick: remove, danger: true }
const normal = { key: 'copy', label: '复制', onClick: copy }

function mount(menu: SideItem['menu'] = [first, blocked, last]) {
  const user = userEvent.setup()
  const view = render(
    <>
      <SideList
        label="分区"
        groups={[
          {
            label: '配置标签',
            items: [
              { key: 'a', label: '甲', count: 40, menu },
              { key: 'b', label: '乙', count: 41, menu },
              { key: 'c', label: '丙', menu: [false, null, undefined] },
            ],
          },
        ]}
        selected="a"
        onSelect={select}
        create={{ label: '新建分区', onClick: create }}
      />
      <button type="button">下一处</button>
    </>,
  )
  return { ...view, user }
}
type User = ReturnType<typeof userEvent.setup>

const trigger = (label = '乙') => screen.getByRole('button', { name: msg.common.moreOf(label) })
async function open(user: User, key = '{Enter}', label = '乙') {
  const target = trigger(label)
  target.focus()
  await user.keyboard(key)
  const menu = await screen.findByRole('menu')
  await waitFor(() => expect(menu.contains(document.activeElement)).toBe(true))
  expect(target.getAttribute('aria-controls')).toBe(menu.id)
  expect(target.getAttribute('aria-expanded')).toBe('true')
  return menu
}
async function focused(text: string) {
  await waitFor(() => expect(document.activeElement?.textContent).toBe(text))
  expect(document.activeElement?.getAttribute('role')).toBe('menuitem')
}
async function returned(label = '乙') {
  const target = trigger(label)
  await waitFor(() => expect(document.activeElement).toBe(target))
  expect(target.getAttribute('aria-expanded')).toBe('false')
  expect(screen.queryByRole('menu')).toBeNull()
  expect(select).not.toHaveBeenCalled()
}

afterEach(() => {
  cleanup()
  expect(move).not.toHaveBeenCalled()
  vi.clearAllMocks()
})

it.each(['{Enter}', ' ', '{ArrowDown}'])(
  '按 %s 打开后停在第一项，回车只执行它一次，主按钮不被触发',
  async (key) => {
    const { user } = mount()
    await open(user, key)
    await focused('重命名')
    expect(rename).not.toHaveBeenCalled()
    await user.keyboard('{Enter}')
    expect(rename).toHaveBeenCalledOnce()
    expect(remove).not.toHaveBeenCalled()
    await returned()
  },
)

it('上下移动跳过禁用项和分隔线，首尾循环，危险操作只在回车后触发', async () => {
  const { user } = mount()
  const menu = await open(user)
  const entries = within(menu).getAllByRole('menuitem')
  expect(entries).toHaveLength(3)
  expect(entries[1].getAttribute('aria-disabled')).toBe('true')
  expect(within(entries[1]).getByText(blocked.disabledReason)).toBeTruthy()
  expect(within(menu).getByRole('separator').nextElementSibling).toBe(entries[2])
  for (const [key, name] of [
    ['{ArrowDown}', '删除'],
    ['{ArrowDown}', '重命名'],
    ['{ArrowUp}', '删除'],
    ['{Home}', '重命名'],
    ['{End}', '删除'],
  ]) {
    await user.keyboard(key)
    await focused(name)
  }
  expect(remove).not.toHaveBeenCalled()
  await user.keyboard('{Enter}')
  expect(remove).toHaveBeenCalledOnce()
  expect(rename).not.toHaveBeenCalled()
  await returned()
})

it.each(['甲', '乙'])('从 %s 打开后 Esc 直接关闭并回到同一按钮', async (label) => {
  const { user } = mount()
  await open(user, '{Enter}', label)
  await user.keyboard('{Escape}')
  await returned(label)
  expect(rename).not.toHaveBeenCalled()
  expect(remove).not.toHaveBeenCalled()
})

it('没有危险项时不加分隔线', async () => {
  const { user } = mount([false, blocked, null, first, undefined, normal])
  const menu = await open(user)
  expect(within(menu).queryByRole('separator')).toBeNull()
})

it.each(['Enter', ' '])('按住 %s 打开菜单：重复按键不会接着执行第一项', async (key) => {
  const { user } = mount([last])
  await open(user)
  await focused('删除')
  for (let i = 0; i < 3; i++) fireEvent.keyDown(document.activeElement!, { key, repeat: true })
  expect(remove).not.toHaveBeenCalled()
  await user.keyboard(key === ' ' ? ' ' : '{Enter}')
  expect(remove).toHaveBeenCalledOnce()
  await returned()
})

it('全禁用也可阅读原因，键盘和鼠标均不执行，Esc 可退出', async () => {
  const { user } = mount([blocked])
  const menu = await open(user)
  await user.keyboard('{ArrowDown}{ArrowUp}{Enter}')
  expect(within(menu).getByText(blocked.disabledReason)).toBeTruthy()
  fireEvent.click(within(menu).getByText(blocked.label))
  await user.keyboard('{Escape}')
  await returned()
})

it('鼠标正常执行，空操作不提供菜单，列表主按钮和新建按钮仍独立', async () => {
  const { user } = mount([first, blocked, normal])
  expect(screen.queryByRole('button', { name: msg.common.moreOf('丙') })).toBeNull()
  await user.click(trigger())
  await user.click(within(await screen.findByRole('menu')).getByText('复制'))
  expect(copy).toHaveBeenCalledOnce()
  expect(select).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: /^丙/ }))
  expect(select).toHaveBeenCalledExactlyOnceWith('c')
  await user.click(screen.getByText('新建分区'))
  expect(create).toHaveBeenCalledOnce()
})

it('回调已经转移焦点时不抢回', async () => {
  const action = vi.fn(() => screen.getByText('下一处').focus())
  const { user } = mount([{ ...first, onClick: action }])
  await open(user)
  await user.keyboard('{Enter}')
  expect(action).toHaveBeenCalledOnce()
  await waitFor(() => expect(screen.queryByRole('menu')).toBeNull())
  expect(document.activeElement).toBe(screen.getByText('下一处'))
})

it('按选中项在左栏内向下、向上滚动，保留焦点和手动位置', () => {
  const items = ['首行', '中间', '末行'].map((label) => ({ key: label, label }))
  const view = (selected: string, rows = items) => (
    <SideList label="配置分组" groups={[{ items: rows }]} selected={selected} onSelect={select} />
  )
  const { rerender } = render(view('末行', []))
  const rect = vi
    .spyOn(HTMLElement.prototype, 'getBoundingClientRect')
    .mockImplementation(function (this: HTMLElement) {
      if (this.tagName === 'LI') {
        const top = this.textContent === '末行' ? 160 : 40
        return { top, bottom: top + 40 } as DOMRect
      }
      return { top: 80, bottom: 175 } as DOMRect
    })
  try {
    rerender(view('末行'))
    const list = screen.getByRole('list', { name: '配置分组' })
    const pane = list.parentElement!.parentElement!
    expect(pane.scrollTop).toBe(25)
    pane.scrollTop = 0
    rerender(view('末行', items.slice(0, 2)))
    list.querySelector('button')!.focus()
    const focused = document.activeElement
    rerender(view('末行'))
    expect(pane.scrollTop).toBe(25)
    expect(document.activeElement).toBe(focused)
    pane.scrollTop = 100
    rerender(
      view(
        '末行',
        items.map((i) => ({ ...i })),
      ),
    )
    expect(pane.scrollTop).toBe(100)
    rerender(view('首行'))
    expect(pane.scrollTop).toBe(60)
    expect(document.activeElement).toBe(focused)
  } finally {
    rect.mockRestore()
  }
})
