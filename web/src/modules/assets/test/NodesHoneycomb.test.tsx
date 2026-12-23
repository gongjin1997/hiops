import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { NodesPage } from '../pages/NodesPage'

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function node(i: number) {
  return {
    id: 'id-' + i,
    projectId: 'lab',
    name: 'sample-' + i,
    address: '192.0.2.1',
    environment: 'zone-' + (i % 20),
    status: i === 20 ? 'offline' : i === 40 ? 'registered' : 'online',
    disabledAt: i === 60 ? '2026-01-01T00:00:00Z' : null,
  }
}

// url 接在 nodes 后面：列表是 "?view=hex"，巡检子页是 "/inspection"
function mount(n: number, url = '?view=hex') {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  if (url.startsWith('/inspection')) {
    const permissions = ['node.agent:read', 'node.inspect:execute']
    client.setQueryData(authKeys.me, { user: { id: 'member', subjectType: 'user' } })
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions,
      envPermissions: permissions,
    })
  } else client.setQueryData(authKeys.navigation('lab'), { permissions: ['node.agent:read'] })
  const items = Array.from({ length: n }, (_, i) => node(i))
  const calls: string[] = []
  vi.stubGlobal('fetch', async (path: string) => {
    calls.push(path)
    if (path.endsWith('/nodes'))
      return Response.json({ items: [...items, { ...node(9000), projectId: 'other' }] })
    if (path.endsWith('/salt/inspect'))
      return Response.json({
        envId: 'lab',
        totalNodes: 200,
        onlineNodes: items.slice(0, 200).filter((x) => x.status === 'online').length,
        saltMasters: 1,
        saltBindings: 0,
        managedFiles: 0,
        nodeFindings: items
          .slice(0, 200)
          .map((x) => ({ nodeId: x.id, name: x.name, status: x.status, address: x.address })),
        masterFindings: [{ id: 1, endpoint: 'synthetic', status: 'active', running: 'success' }],
      })
    throw new Error(path)
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/console/env/lab/assets/nodes' + url]}>
          <Routes>
            <Route path="/console/env/:env/assets/nodes" element={<NodesPage />} />
            <Route path="/console/env/:env/assets/nodes/:tab" element={<NodesPage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return calls
}

it('19 个节点直接显示表格，其他环境数据不进入计数', async () => {
  mount(19)
  await screen.findByText('sample-0')
  expect(screen.queryByText('蜂窝视图')).toBeNull()
  expect(screen.queryByText('sample-9000')).toBeNull()
})

it('20 个节点可切换，图例没有告警项，隐藏状态不改变数量', async () => {
  mount(20)
  await screen.findByRole('grid')
  const legend = within(screen.getByRole('group', { name: '图例' }))
  expect(legend.queryByText('告警')).toBeNull()
  const online = legend.getByRole('button', { name: /在线/ })
  fireEvent.click(online)
  await waitFor(() =>
    expect(legend.getByRole('button', { name: /在线/ }).getAttribute('aria-pressed')).toBe('false'),
  )
  expect(screen.getAllByRole('gridcell')).toHaveLength(20)
})

it('5001 个节点按部署目标聚合，计入未上报与停用，空格选择、回车查看并定位到表格页', async () => {
  const calls = mount(5001)
  const summary = await screen.findByRole('grid')
  expect(summary.querySelectorAll('[role=gridcell]')).toHaveLength(20)
  const zone = screen.getByRole('gridcell', { name: /^zone-0、离线、共 251 个/ })
  expect(zone.getAttribute('aria-label')).toContain('未上报或已停用 2 个')
  fireEvent.keyDown(summary, { key: 'Enter' })
  const grid = screen.getByRole('grid')
  fireEvent.keyDown(grid, { key: 'ArrowRight' })
  fireEvent.keyDown(grid, { key: ' ' })
  expect(grid.querySelector('[aria-selected=true]')?.getAttribute('aria-label')).toContain(
    'sample-20',
  )
  fireEvent.keyDown(grid, { key: 'Enter' })
  expect(within(await screen.findByRole('dialog')).getByText('sample-20')).toBeTruthy()
  fireEvent.click(within(screen.getByRole('dialog')).getByText('关闭'))
  fireEvent.click(screen.getByText('表格视图'))
  await screen.findByText('sample-20')
  expect(document.querySelector('tr[data-row-key=id-20] [aria-checked=true]')).toBeTruthy()
  expect(calls).toEqual(['/api/v1/environments/lab/nodes'])
})

it('搜索只取当前结果，状态与视图从地址恢复', async () => {
  mount(80, '?view=hex&status=registered')
  await screen.findByText('sample-40')
  expect(screen.queryByText('sample-0')).toBeNull()
  expect(screen.queryByText('蜂窝视图')).toBeNull()
})

it('旧地址 nodes/agents 带着筛选和视图回到列表', async () => {
  mount(80, '/agents?view=hex&status=registered')
  await screen.findByText('sample-40')
  expect(screen.queryByText('sample-0')).toBeNull()
})

it('登记概况只取接口返回的节点，主控汇总单列一张表，不伪装成主机检查', async () => {
  const calls = mount(5001, '/inspection')
  fireEvent.click(await screen.findByRole('button', { name: '登记概况' }))
  const drawer = within(await screen.findByRole('dialog'))
  fireEvent.click(drawer.getByRole('button', { name: '开始巡检' }))
  await drawer.findByText('198 / 200')
  expect(drawer.queryByRole('grid')).toBeNull()
  const masters = drawer.getByRole('region', { name: 'Salt 主控' })
  expect(within(masters).getByText('synthetic')).toBeTruthy()
  const nodes = drawer.getByRole('region', { name: 'Go Agent 节点' })
  expect(within(nodes).queryByText('synthetic')).toBeNull()
  fireEvent.click(drawer.getByRole('switch', { name: '只看异常' }))
  await within(nodes).findByText('sample-20')
  expect(within(nodes).getByText('sample-40')).toBeTruthy()
  expect(within(nodes).queryByText('sample-0')).toBeNull()
  expect(calls).toEqual(['/api/v1/environments/lab/salt/inspect'])
})
