import * as React from 'react'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { Toolbar, type BatchAction } from '@/kit'

// 测试环境量不到宽度：按调用顺序给出工具栏和右侧两组的宽度（Toolbar 每次渲染先量整行、再量右侧）
const size = vi.hoisted(() => ({ bar: 0, right: 0, calls: 0 }))
vi.mock('@/lib/compat/useElementWidth', () => ({
  useElementWidth: () => (size.calls++ % 2 === 0 ? size.bar : size.right),
}))

const run = vi.fn()
const exportRows = vi.fn()
const restart = vi.fn()
const remove = vi.fn()
const ACTIONS: BatchAction[] = [
  { key: 'remove', label: '移出分组', danger: true, onClick: remove },
  { key: 'run', label: '执行命令', onClick: run },
  { key: 'export', label: '导出', onClick: exportRows },
  { key: 'restart', label: '重启服务', onClick: restart },
]

function mount(bar: number, right: number) {
  size.bar = bar
  size.right = right
  size.calls = 0
  return render(
    <>
      <Toolbar
        onRefresh={() => undefined}
        batch={{ count: 3, unit: '台', actions: ACTIONS, onClear: () => undefined }}
      />
    </>,
  )
}

const region = () => screen.getByRole('region', { name: msg.common.selectedAnnounce('3', '台') })
const names = (el: HTMLElement) =>
  within(el)
    .getAllByRole('button')
    .map((b) => b.textContent)

beforeEach(() => vi.clearAllMocks())
afterEach(cleanup)

it('宽度够时批量操作全部平铺，危险的在最后；刷新留在右侧', () => {
  mount(1200, 120)
  expect(names(region())).toEqual([
    msg.common.clearSelection,
    '执行命令',
    '导出',
    '重启服务',
    '移出分组',
  ])
  expect(screen.getByRole('button', { name: msg.common.refresh })).toBeTruthy()
})

it('放不下时工具栏仍是一行：后面的操作收进“更多”，危险的在菜单最后', async () => {
  // 可用 700 - 120 - 64 = 516，去掉数量和“取消选择”后 340：放得下“执行命令”“导出”和“更多”
  mount(700, 120)
  expect(names(region())).toEqual([msg.common.clearSelection, '执行命令', '导出', msg.common.more])
  fireEvent.click(within(region()).getByRole('button', { name: msg.common.more }))
  const items = await screen.findAllByRole('menuitem')
  expect(items.map((i) => i.textContent)).toEqual(['重启服务', '移出分组'])
  fireEvent.click(items[1])
  expect(remove).toHaveBeenCalledTimes(1)
})

it('一个都放不下时全部收进“批量操作”', async () => {
  mount(400, 120)
  expect(names(region())).toEqual([msg.common.clearSelection, msg.common.batchActions])
  fireEvent.click(within(region()).getByRole('button', { name: msg.common.batchActions }))
  const items = await screen.findAllByRole('menuitem')
  expect(items.map((i) => i.textContent)).toEqual(['执行命令', '导出', '重启服务', '移出分组'])
  fireEvent.click(items[0])
  expect(run).toHaveBeenCalledTimes(1)
})

it('文字条件写成 moreFields：在“更多筛选”里带标签竖排，生效的条件计入按钮上的数字', async () => {
  size.bar = 1200
  size.right = 120
  size.calls = 0
  render(
    <>
      <Toolbar
        onRefresh={() => undefined}
        moreFields={[
          { key: 'app', label: '按应用', value: 'orders', onChange: vi.fn() },
          { key: 'target', label: '按状态', value: '', onChange: vi.fn() },
        ]}
      />
    </>,
  )
  const more = screen.getByRole('button', { name: new RegExp(msg.common.moreFilters) })
  expect(more.textContent).toBe(msg.common.moreFilters + '1')
  fireEvent.click(more)
  expect(await screen.findByText('按状态')).toBeTruthy()
  expect((screen.getByLabelText('按应用') as HTMLInputElement).value).toBe('orders')
})

function conditions(over: Partial<React.ComponentProps<typeof Toolbar>> = {}) {
  size.bar = 1200
  size.right = 120
  size.calls = 0
  const calls = { q: vi.fn(), status: vi.fn(), version: vi.fn(), refresh: vi.fn() }
  render(
    <Toolbar
      search={{ value: '', onChange: calls.q, placeholder: '搜索主机' }}
      filters={[
        {
          key: 'version',
          label: '版本',
          required: true,
          value: 'v1',
          onChange: calls.version,
          options: [
            { value: 'v1', label: '一版' },
            { value: 'v2', label: '二版' },
          ],
        },
      ]}
      moreFields={[{ key: 'app', label: '应用', value: '', onChange: calls.status }]}
      onRefresh={calls.refresh}
      {...over}
    />,
  )
  return calls
}
const button = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name })

it('改条件不会马上查，点“查询”一起生效；没改时点“查询”就是刷新', () => {
  const calls = conditions()
  // 没有条件时没什么可重置，不摆一个灰的
  expect(screen.queryByRole('button', { name: msg.common.reset })).toBeNull()
  fireEvent.click(button(msg.common.query))
  expect(calls.refresh).toHaveBeenCalledTimes(1)
  fireEvent.change(screen.getByPlaceholderText('搜索主机'), { target: { value: 'web' } })
  expect(calls.q).not.toHaveBeenCalled()
  expect(button(msg.common.query).getAttribute('aria-describedby')).toBeTruthy()
  fireEvent.click(button(msg.common.query))
  expect(calls.q).toHaveBeenCalledWith('web')
  expect(calls.status).not.toHaveBeenCalled()
  expect(calls.refresh).toHaveBeenCalledTimes(1)
})

it('在搜索框里回车等于点“查询”，“重置”清空已生效的条件', () => {
  const calls = conditions({
    search: { value: 'old', onChange: (v) => calls.q(v), placeholder: '搜索主机' },
  })
  const input = screen.getByPlaceholderText('搜索主机')
  fireEvent.change(input, { target: { value: 'web' } })
  fireEvent.keyDown(input, { key: 'Enter' })
  expect(calls.q).toHaveBeenLastCalledWith('web')
  fireEvent.click(button(msg.common.reset))
  expect(calls.q).toHaveBeenLastCalledWith('')
  expect(calls.version).not.toHaveBeenCalled()
})

it('怎么让都放不下时，“查询”“重置”只留图标，名称和功能不变', () => {
  const { container } = render(<div />)
  const calls = conditions({ search: { value: 'a', onChange: vi.fn(), placeholder: '搜索主机' } })
  expect(button(msg.common.reset).textContent).toBe(msg.common.reset)
  cleanup()
  size.bar = 480
  size.right = 370
  size.calls = 0
  render(
    <Toolbar
      search={{ value: 'old', onChange: calls.q, placeholder: '搜索主机' }}
      onRefresh={calls.refresh}
    />,
    { container: document.body.appendChild(container) },
  )
  expect(button(msg.common.query).textContent).toBe('')
  fireEvent.click(button(msg.common.reset))
  expect(calls.q).toHaveBeenCalledWith('')
})

it('选中的值比没选时长，筛选框跟着放宽，不把选了什么截掉；太长的到 240 为止', () => {
  const filter = (value?: string) => ({
    key: 'status',
    label: '状态',
    width: 112,
    value,
    onChange: vi.fn(),
    options: [
      { value: 'failed', label: '失败' },
      { value: 'manual', label: '需人工处理' },
      { value: 'long', label: '一二三四五六七八九十一二三四五六七八九十' },
    ],
  })
  const width = () =>
    screen.getByRole('combobox', { name: '状态' }).closest<HTMLElement>('[style*="width"]')!.style
      .width
  Object.assign(size, { bar: 0, right: 0, calls: 0 })
  const view = render(<Toolbar filters={[filter()]} />)
  expect(width()).toBe('112px')
  for (const [value, want] of [
    ['failed', '130px'],
    ['manual', '172px'],
    ['long', '240px'],
  ]) {
    view.rerender(<Toolbar filters={[filter(value)]} />)
    expect(width()).toBe(want)
  }
})

it('没有搜索和筛选时更新时间靠左，有搜索时和刷新放在右边', () => {
  const at = Date.parse('2026-12-01T08:00:00Z')
  const side = () => {
    size.calls = 0
    const time = screen.getByText(/^更新于/)
    return time.closest('[role="toolbar"] > div') === screen.getByRole('toolbar').firstElementChild
  }
  size.bar = 1200
  size.right = 200
  size.calls = 0
  const { rerender } = render(<Toolbar updatedAt={at} onRefresh={() => undefined} />)
  expect(side()).toBe(true)
  rerender(
    <Toolbar
      updatedAt={at}
      onRefresh={() => undefined}
      search={{ value: '', onChange: () => undefined, placeholder: '搜索' }}
    />,
  )
  expect(side()).toBe(false)
})
