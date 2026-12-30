import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { NARROW_TABLE, stubTableWidth } from '@/testing/table'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { EnvironmentsPage } from '../EnvironmentsPage'

const E = msg.admin.env

beforeEach(() => stubTableWidth(NARROW_TABLE))
afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const envs = [
  {
    id: 'dev',
    name: '开发环境',
    class: 'dev',
    description: '',
    level: 'manage',
    selected: true,
    localDeploymentParameters: false,
  },
  {
    id: 'prod',
    name: '生产环境',
    class: 'prod',
    description: '',
    level: 'manage',
    selected: false,
    localDeploymentParameters: false,
  },
  {
    id: 'test',
    name: '测试环境',
    class: 'test',
    description: '',
    level: 'manage',
    selected: false,
    localDeploymentParameters: false,
  },
]

const breakdown = [
  {
    envId: 'dev',
    pendingExecutions: 0,
    runningExecutions: 0,
    unconfirmedCount: 0,
    manualInterventionCount: 0,
    failedPrecheckCount: 0,
    maxPendingWaitSeconds: 0,
  },
  {
    envId: 'prod',
    pendingExecutions: 2,
    runningExecutions: 1,
    unconfirmedCount: 1,
    manualInterventionCount: 1,
    failedPrecheckCount: 3,
    maxPendingWaitSeconds: 90,
  },
]

function mount(permissions: string[]) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(authKeys.navigation(''), { permissions, platformPermissions: permissions })
  const calls: string[] = []
  vi.stubGlobal('fetch', async (url: string) => {
    const path = new URL(url, 'http://local').pathname
    calls.push(path)
    if (path.endsWith('/system/environments')) return Response.json(envs)
    if (path.endsWith('/system/metrics/business'))
      return Response.json({ environmentQueueBreakdown: breakdown })
    return Response.json([])
  })
  const router = createMemoryRouter(
    [{ path: '/console/admin/environments', element: <EnvironmentsPage /> }],
    {
      initialEntries: ['/console/admin/environments'],
    },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return calls
}

const rowOf = (name: string) => screen.getByText(name).closest('tr') as HTMLElement
const metricCalls = (calls: string[]) =>
  calls.filter((p) => p.endsWith('/system/metrics/business')).length

describe('环境列表的运行情况（P6-15）', () => {
  it('按环境标识显示待推进、执行中、最长已等和要人处理的计数；没有记录或全为零写“空闲”', async () => {
    const calls = mount(['system.environment:read'])
    expect(await screen.findByText('生产环境')).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: E.cols.load })).toBeTruthy()
    // 1280 宽放不下：参数来源默认隐藏
    expect(screen.queryByRole('columnheader', { name: E.cols.paramMode })).toBeNull()

    const prod = rowOf('生产环境')
    expect(await within(prod).findByText(E.load.queue(2, 1))).toBeTruthy()
    // 要人处理的合成一个数，分项和最长等待写在提示里
    const summary = within(prod).getByText(E.load.attention(5)).closest('[title]')!
    for (const part of [
      E.load.unconfirmed(1),
      E.load.manual(1),
      E.load.precheck(3),
      E.load.maxWait('1 分 30 秒'),
    ])
      expect(summary.getAttribute('title')).toContain(part)

    expect(within(rowOf('开发环境')).getByText(E.load.idle)).toBeTruthy()
    expect(within(rowOf('测试环境')).getByText(E.load.idle)).toBeTruthy()

    // 工具栏刷新同时重新取运行情况
    const before = metricCalls(calls)
    fireEvent.click(screen.getByRole('button', { name: msg.common.refresh }))
    await waitFor(() => expect(metricCalls(calls)).toBe(before + 1))
  })

  it('没有平台环境读取权限时不显示这一列，也不请求跨环境指标', async () => {
    const calls = mount([])
    expect(await screen.findByText('生产环境')).toBeTruthy()
    expect(screen.queryByRole('columnheader', { name: E.cols.load })).toBeNull()
    expect(metricCalls(calls)).toBe(0)
  })
})
