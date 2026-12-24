// 按位置定样子（DESIGN.md「按钮」「表格」「展示」「加载、空、出错、无权限」）：页面不写 size，底座在卡片头、提示条、小卡片的空态里统一用小号；
// 统计卡空格也能打开；阶段条不重复状态；卡片里的表格首末列补外侧内边距。
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import type { ReactNode } from 'react'
import { Button } from '@/kit'
import { createMemoryRouter, MemoryRouter, RouterProvider } from '@/lib/router'
import {
  DataTable,
  EmptyState,
  ErrorState,
  LOADED,
  Notice,
  Panel,
  StageBar,
  StatTile,
  type Column,
} from '@/kit'

afterEach(cleanup)

const wrap = (node: ReactNode) => render(<MemoryRouter>{node}</MemoryRouter>)
const small = (name: string) => screen.getByRole('button', { name }).classList.contains('h-8')

it('卡片头、提示条、小卡片空态里的按钮自动是小号；区块空态和卡片正文里的按钮是默认尺寸', () => {
  wrap(
    <Panel title="卡片" extra={<Button>头部</Button>}>
      <Notice action={<Button>提示</Button>}>提示条</Notice>
      <EmptyState title="暂无" action={<Button>空态</Button>} />
      <EmptyState compact title="近 14 天暂无" action={<Button>小卡片</Button>} />
      <ErrorState error={new Error('读取失败')} onRetry={() => undefined} />
      <Button>正文</Button>
    </Panel>,
  )
  expect(small('头部')).toBe(true)
  expect(small('提示')).toBe(true)
  expect(small('小卡片')).toBe(true)
  expect(small('空态')).toBe(false)
  expect(small('重试')).toBe(false)
  expect(small('正文')).toBe(false)
})

it('空态里的几个出路排成一组：同一个父元素，按钮仍是默认尺寸', () => {
  wrap(
    <EmptyState
      title="还没有巡检结果"
      action={
        <>
          <Button>登记概况</Button>
          <Button>按主机巡检</Button>
        </>
      }
    />,
  )
  const overview = screen.getByRole('button', { name: '登记概况' })
  const start = screen.getByRole('button', { name: '按主机巡检' })
  expect(overview.parentElement).toBe(start.parentElement)
  expect(small('登记概况')).toBe(false)
  expect(small('按主机巡检')).toBe(false)
})

it('小卡片里的空态不带图标，正常空态带图标', () => {
  const { container } = wrap(
    <>
      <EmptyState compact title="近 14 天暂无执行记录" />
      <EmptyState title="暂无工程" />
    </>,
  )
  const [compact, normal] = screen.getAllByRole('status')
  expect(compact.textContent).toBe('近 14 天暂无执行记录')
  expect(compact.querySelector('svg')).toBeNull()
  expect(normal.querySelector('svg')).not.toBeNull()
  expect(container.querySelectorAll('svg')).toHaveLength(1)
})

it('统计卡是链接时，空格和 Enter 一样能打开；按住不重复、带修饰键不处理', async () => {
  const router = createMemoryRouter([
    { path: '/', element: <StatTile label="异常主机" value="3" to="/hosts" /> },
    { path: '/hosts', element: <p>主机资产</p> },
  ])
  render(<RouterProvider router={router} />)
  const link = screen.getByRole('link', { name: /异常主机/ })
  fireEvent.keyDown(link, { key: ' ', shiftKey: true })
  fireEvent.keyDown(link, { key: ' ', repeat: true })
  expect(router.state.location.pathname).toBe('/')
  fireEvent.keyDown(link, { key: ' ' })
  expect(await screen.findByText('主机资产')).toBeTruthy()
})

it('阶段条写阶段位置或阶段名称，不写状态', () => {
  wrap(
    <>
      <StageBar total={4} done={2} />
      <StageBar total={4} done={1} stage="部署" />
    </>,
  )
  const [count, named] = screen.getAllByRole('img')
  expect(count.textContent).toBe('3/4')
  expect(count.getAttribute('aria-label')).toBe('第 3 阶段，共 4 阶段')
  expect(named.textContent).toBe('部署')
  expect(named.getAttribute('aria-label')).toBe('第 2 阶段，共 4 阶段：部署')
})

interface Row {
  id: string
  name: string
  at: string
}
const COLS: Column<Row>[] = [
  { key: 'name', title: '名称', dataIndex: 'name', width: 200 },
  { key: 'mid', title: '中间', dataIndex: 'id', width: 100 },
  { key: 'at', title: '时间', dataIndex: 'at', width: 120 },
]
const widths = (container: HTMLElement) =>
  [...container.querySelectorAll<HTMLTableColElement>('colgroup col')]
    .map((c) => c.style.width)
    .slice(0, 3)

it.each([
  ['bare', ['', '100px', '128px']],
  ['inset', ['', '100px', '120px']],
] as const)(
  '%s 表格：首列吃掉多出来的宽度，贴着卡片边的末列补上外侧多出的 8',
  (variant, expected) => {
    const { container } = wrap(
      <DataTable<Row>
        variant={variant}
        columns={COLS}
        rowKey={(r) => r.id}
        data={[{ id: '1', name: 'a', at: 'b' }]}
        query={LOADED}
        noFoot
        empty={{ title: '暂无' }}
        ariaLabel="表格"
      />,
    )
    expect(widths(container)).toEqual(expected)
  },
)
