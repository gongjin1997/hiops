import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { ConfirmProvider } from '@/kit'
import { colWidths, DRAWER_TABLE_WIDTH } from '@/testing/columns'
import { NodesPage } from '../../pages/NodesPage'
import type { NodeLifecycleOperationView } from '../../api'

// 执行节点 › 本地服务（页面设计「执行节点」，P6-09）：最近动作、提交查询状态、启动、重载、停止，停止先确认，没结束时不能再提交。
const nodes = [
  {
    id: 'src',
    projectId: 'lab',
    name: '源节点',
    address: '10.0.0.1',
    environment: 'z',
    status: 'online',
  },
  {
    id: 'other',
    projectId: 'lab',
    name: '另一台',
    address: '10.0.0.2',
    environment: 'z',
    status: 'online',
  },
]
const op = (
  id: string,
  action: string,
  status: string,
  extra: Partial<NodeLifecycleOperationView> = {},
): NodeLifecycleOperationView => ({
  id,
  nodeId: 'src',
  application: 'lab',
  action: action as NodeLifecycleOperationView['action'],
  status: status as NodeLifecycleOperationView['status'],
  actor: '管理员',
  createdAt: '2026-12-19T01:00:00Z',
  ...extra,
})
type Call = { method: string; path: string; body: unknown }
let calls: Call[] = []
let history: NodeLifecycleOperationView[] = []

function mount(perms: string[], reply?: (c: Call) => Response | undefined) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: perms,
    envPermissions: perms,
  })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
    const path = new URL(input, 'http://localhost').pathname.replace('/api/v1/environments/lab', '')
    const call = {
      method: init.method ?? 'GET',
      path,
      body: init.body ? JSON.parse(String(init.body)) : undefined,
    }
    calls.push(call)
    const handled = reply?.(call)
    if (handled) return handled
    if (path === '/nodes') return Response.json({ items: nodes })
    if (path === '/nodes/src/lifecycle') return Response.json({ nodeId: 'src', items: history })
    throw new Error(call.method + ' ' + path)
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <MemoryRouter initialEntries={['/console/env/lab/assets/nodes']}>
            <Routes>
              <Route path="/console/env/:env/assets/nodes" element={<NodesPage />} />
            </Routes>
          </MemoryRouter>
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
}

const admin = ['node.agent:read', 'node.agent:write', 'node.service:control']

async function openService(viaMore: boolean) {
  const row = (await screen.findByText('源节点')).closest('tr')!
  if (viaMore) {
    fireEvent.click(within(row).getByRole('button', { name: /更多/ }))
    fireEvent.click(await screen.findByRole('menuitem', { name: '本地服务' }))
  } else fireEvent.click(within(row).getByRole('button', { name: '本地服务' }))
  const title = await screen.findByText('本地服务 · 源节点')
  return title.closest<HTMLElement>('[role="dialog"]')!
}
const footerButton = (drawer: HTMLElement, name: string) =>
  within(drawer).getByRole<HTMLButtonElement>('button', { name })

beforeEach(() => {
  calls = []
  history = [
    op('old', 'status', 'succeeded', { state: 'active', finishedAt: '2026-12-19T01:00:05Z' }),
  ]
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('只读成员看得到最近动作和服务状态，发起人和结束时间在展开行里，没有提交按钮', async () => {
  mount(['node.agent:read'])
  const drawer = await openService(false)
  const row = within((await within(drawer).findByText('查询状态')).closest('tr')!)
  expect(row.getByText('已完成')).toBeTruthy()
  expect(row.getByText('运行中')).toBeTruthy()
  expect(row.queryByText('管理员')).toBeNull()
  const expand = row.getByRole('button', { name: /^展开动作详情 · 查询状态 / })
  fireEvent.click(expand)
  expect(await within(drawer).findByText('管理员')).toBeTruthy()
  expect(within(drawer).getByText('结束时间')).toBeTruthy()
  expect(expand.getAttribute('aria-expanded')).toBe('true')
  for (const name of ['启动', '停止', '重载'])
    expect(within(drawer).queryByRole('button', { name })).toBeNull()
  expect(calls.filter((c) => c.method !== 'GET')).toEqual([])
})

it('动作表的全部列放得进 720 宽的抽屉', async () => {
  mount(['node.agent:read'])
  const drawer = await openService(false)
  await within(drawer).findByText('查询状态')
  expect(
    within(drawer)
      .getAllByRole('columnheader')
      .map((h) => h.textContent),
  ).toEqual(['展开', '动作', '状态', '服务状态', '提交时间'])
  expect(colWidths(drawer).reduce((a, b) => a + b, 0)).toBeLessThanOrEqual(DRAWER_TABLE_WIDTH)
})

it('提交启动后等节点回执：没结束时按钮不可用，回执后显示结果', async () => {
  let reads = 0
  mount(admin, (c) => {
    if (c.method === 'POST' && c.path === '/node-lifecycle') {
      history = [op('n1', 'start', 'queued'), ...history]
      return Response.json({ id: 'n1' }, { status: 202 })
    }
    if (c.path === '/nodes/src/lifecycle' && history[0]?.id === 'n1') {
      reads += 1
      if (reads >= 2)
        history = [
          op('n1', 'start', 'succeeded', { state: 'active', finishedAt: '2026-12-19T01:01:00Z' }),
          ...history.slice(1),
        ]
    }
  })
  const drawer = await openService(true)
  await within(drawer).findByText('查询状态')
  fireEvent.click(footerButton(drawer, '启动'))
  await waitFor(() =>
    expect(calls.find((c) => c.method === 'POST')?.body).toEqual({
      nodeId: 'src',
      action: 'start',
    }),
  )
  expect(await within(drawer).findByText('等待节点领取')).toBeTruthy()
  expect(within(drawer).getByText('上一个动作还没结束，结束后才能提交新的动作。')).toBeTruthy()
  expect(footerButton(drawer, '停止').disabled).toBe(true)
  // 最新的一行是刚提交的启动
  const latest = () => within(within(drawer).getAllByRole('row')[1])
  await waitFor(() => expect(latest().getByText('已完成')).toBeTruthy(), { timeout: 4000 })
  expect(latest().getByText('启动')).toBeTruthy()
  expect(latest().getByText('运行中')).toBeTruthy()
  await waitFor(() => expect(footerButton(drawer, '停止').disabled).toBe(false))
})

it('停止要先确认，取消时不提交', async () => {
  mount(admin, (c) => {
    if (c.method === 'POST') {
      history = [op('n2', 'stop', 'queued'), ...history]
      return Response.json({ id: 'n2' }, { status: 202 })
    }
  })
  const drawer = await openService(true)
  await within(drawer).findByText('查询状态')
  fireEvent.click(footerButton(drawer, '停止'))
  const ask = async () => {
    const titles = await screen.findAllByText('停止 源节点 上的本地服务？')
    return titles[titles.length - 1].closest<HTMLElement>('[role="dialog"]')!
  }
  fireEvent.click(within(await ask()).getByRole('button', { name: '取消' }))
  await new Promise((r) => setTimeout(r, 50))
  expect(calls.some((c) => c.method === 'POST')).toBe(false)

  fireEvent.click(footerButton(drawer, '停止'))
  const again = await ask()
  fireEvent.click(within(again).getByRole('button', { name: '停止' }))
  await waitFor(() =>
    expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ nodeId: 'src', action: 'stop' }),
  )
})

it('服务端拒绝时显示原因，列表不变', async () => {
  mount(admin, (c) =>
    c.method === 'POST'
      ? Response.json({ error: { message: '本地服务控制需要当前环境管理员权限' } }, { status: 403 })
      : undefined,
  )
  const drawer = await openService(true)
  await within(drawer).findByText('查询状态')
  fireEvent.click(footerButton(drawer, '重载'))
  expect(await screen.findByText('本地服务控制需要当前环境管理员权限')).toBeTruthy()
  expect(within(drawer).queryByText('等待节点领取')).toBeNull()
})
