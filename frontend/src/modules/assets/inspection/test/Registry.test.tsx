import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { Component } from '../../routes'
import { matchesReport } from '../useRegistry'
import L from '../registry.json'
import H from '../messages.json'

const I = msg.assets.nodes.inspection
const permissions = ['node.agent:read', 'node.inspect:execute']
const nav = (environmentId = 'a', grants = permissions) => ({
  environmentId,
  permissions: grants,
  envPermissions: grants,
})
const first = {
  nodeId: 'one',
  name: '甲节点',
  address: '192.0.2.1',
  targetEnvironment: 'demo',
  status: 'offline',
  detail: '心跳超时或未上报',
}
const empty = {
  envId: 'a',
  totalNodes: 0,
  onlineNodes: 0,
  nodeTotal: 0,
  onlineTotal: 0,
  inspectedAt: '2026-10-02T03:04:05Z',
  nodeFindings: [],
}
const report = { ...empty, nodeTotal: 1, totalNodes: 1, nodeFindings: [first] }
const replied = () => Response.json(report)
const fail = (status: number) =>
  Response.json({ error: { message: 'private-error', details: {} } }, { status })
const calls: { path: string; init: RequestInit }[] = []
// 登记概况在只读抽屉里：抽屉没开就先打开，再在抽屉里点“开始巡检”
const drawer = async () => {
  if (!screen.queryByRole('dialog'))
    fireEvent.click(await screen.findByRole('button', { name: H.overview }))
  return screen.findByRole('dialog')
}
const start = async () =>
  fireEvent.click(await within(await drawer()).findByRole('button', { name: I.start }))

function mount(reply: () => Response | Promise<Response> = replied, navigation = nav()) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'a', name: '甲环境' },
    { id: 'b', name: '乙环境' },
  ])
  client.setQueryData(authKeys.me, { user: { id: 'me', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('a'), navigation)
  client.setQueryData(authKeys.navigation('b'), nav('b'))
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    calls.push({ path, init })
    return reply()
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/assets/*', element: <Component /> }],
    { initialEntries: ['/console/env/a/assets/nodes/inspection'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { router, client }
}

beforeEach(() => {
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  setUnauthenticatedHandler(null)
  for (const { path, init } of calls) {
    expect(path).toBe('/api/v1/environments/a/nodes/inspect')
    expect(init.method).toBe('POST')
    expect(init.body).toBe('{}')
  }
})

it.each([
  nav('a', permissions.slice(0, 1)),
  nav('a', permissions.slice(1)),
  nav('b'),
  { ...nav(), envPermissions: [] },
])('读权、执行权或归属不满足时不发起 %#', async (data) => {
  mount(replied, data)
  // 连节点都看不了时由路由拦下，其余由巡检页说明缺哪项权限
  await screen.findAllByText(new RegExp(`${L.denied}|没有权限`))
  expect(screen.queryByText(I.start)).toBeNull()
  expect(calls).toHaveLength(0)
})

it('只显式发起一次，零条不能当全部在线', async () => {
  mount(() => Response.json(empty))
  expect(calls).toHaveLength(0)
  const trigger = await within(await drawer()).findByText(I.start)
  expect(calls).toHaveLength(0)
  fireEvent.click(trigger)
  fireEvent.click(trigger)
  await screen.findByText(L.emptyNodes)
  const nodesRegion = screen.getByRole('region', { name: I.nodesTitle })
  expect(within(nodesRegion).getByRole('heading', { name: I.nodesTitle })).toBeTruthy()
  expect(screen.queryByText(H.exportPage)).toBeNull()
  expect(calls).toHaveLength(1)
})

it('本次没有异常与没有节点分开', async () => {
  mount(() =>
    Response.json({
      ...report,
      onlineNodes: 1,
      onlineTotal: 1,
      nodeFindings: [{ ...first, status: 'online' }],
    }),
  )
  await start()
  await screen.findByText(first.name)
  fireEvent.click(screen.getByRole('switch', { name: I.onlyBad }))
  await screen.findByText(L.noProblems)
  expect(screen.queryByText(L.emptyNodes)).toBeNull()
  expect(calls).toHaveLength(1)
})

it.each([401, 403, 404, 500, 200])('重取失败或错属 %i 清除旧报告、详情与导出', async (status) => {
  mount(() =>
    calls.length === 1
      ? replied()
      : status === 200
        ? Response.json({ ...report, envId: 'b' })
        : fail(status),
  )
  await start()
  await screen.findByText(first.name)
  expect(screen.getByText(H.exportPage)).toBeTruthy()
  await start()
  await screen.findByText(
    status === 200 ? L.invalid : status === 500 ? msg.common.errors.internal : L.denied,
  )
  expect(screen.queryByText(first.name)).toBeNull()
  expect(screen.queryByText(H.exportPage)).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-error')
  expect(calls).toHaveLength(2)
})

it.each(['切环境', '切主体', '撤权', '离开子页'])(
  '%s 后取消在途回执，不显示旧结果或因迟到的 401 跳转',
  async (change) => {
    let finish!: (r: Response) => void
    const deferred = new Promise<Response>((r) => {
      finish = r
    })
    const { client, router } = mount(() => (calls.length === 1 ? replied() : deferred))
    const redirect = vi.fn()
    setUnauthenticatedHandler(redirect)
    await start()
    await screen.findByText(first.name)
    await start()
    expect(screen.queryByText(first.name)).toBeNull()
    expect(screen.queryByText(H.exportPage)).toBeNull()
    if (change === '切环境')
      await act(() => router.navigate('/console/env/b/assets/nodes/inspection'))
    if (change === '切主体')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'other', subjectType: 'user' } })
      })
    if (change === '撤权')
      act(() => {
        client.setQueryData(authKeys.navigation('a'), nav('a', [permissions[0]]))
      })
    // 离开巡检子页：去一个不发请求的地址，免得列表请求混进记录
    if (change === '离开子页') await act(() => router.navigate('/console/env/a/assets/missing'))
    await waitFor(() => expect(calls[1].init.signal?.aborted).toBe(true))
    await act(async () => {
      finish(change === '切主体' || change === '撤权' ? replied() : fail(401))
      await deferred
    })
    expect(redirect).not.toHaveBeenCalled()
    expect(screen.queryByText(first.name)).toBeNull()
    expect(screen.queryByText(H.exportPage)).toBeNull()
    expect(calls).toHaveLength(2)
  },
)

it('每页最多 200 个节点', () => {
  const nodes = Array.from({ length: 201 }, (_, i) => ({ ...first, nodeId: String(i) }))
  const capped = { ...report, nodeTotal: 201, totalNodes: 200, nodeFindings: nodes.slice(0, 200) }
  expect(matchesReport(capped, 'a')).toBe(true)
  expect(matchesReport({ ...capped, totalNodes: 201 }, 'a')).toBe(false)
  expect(matchesReport({ ...capped, totalNodes: 201, nodeFindings: nodes }, 'a')).toBe(false)
})

it.each([
  { totalNodes: 2 },
  { onlineNodes: 2 },
  { nodeFindings: null },
  { totalNodes: 2, nodeFindings: [first, first] },
  { nodeTotal: 0 },
  { inspectedAt: 'invalid' },
  { onlineTotal: 1.1 },
])('不采信残缺或矛盾的报告 %#', (patch) => {
  expect(matchesReport({ ...report, ...patch } as typeof report, 'a')).toBe(false)
})

it('节点的状态写中文，认不得的状态写“未知”，不露出原码', async () => {
  const node = (status: string) => ({ ...first, nodeId: status, name: `node-${status}`, status })
  mount(() =>
    Response.json({
      ...empty,
      nodeTotal: 4,
      onlineTotal: 1,
      totalNodes: 4,
      onlineNodes: 1,
      nodeFindings: ['online', 'offline', 'retired', 'raw_code'].map(node),
    }),
  )
  await start()
  const row = async (name: string, label: string, tone: string) => {
    const tr = (await screen.findByText(name)).closest('tr')!
    expect(within(tr).getByText(label)).toBeTruthy()
    expect(tr.querySelector(`[data-tone=${tone}]`)).toBeTruthy()
  }
  await row('node-online', I.status.online!, 'success')
  await row('node-offline', I.status.offline!, 'error')
  await row('node-retired', I.status.retired!, 'neutral')
  await row('node-raw_code', L.unknown, 'neutral')
  expect(document.body.textContent).not.toMatch(/(?<!node-)raw_code/)
})
