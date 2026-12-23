import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'

import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { AlertsPage } from '../pages/AlertsPage'
import { MetricsPage } from '../pages/MetricsPage'

const base = '/console/env/lab/monitor/'
const check = 'c/1+2'
const instant = '2026-12-21T16:01:00Z'
const row = {
  kind: 'service_check',
  sourceId: check,
  revision: 2,
  firstSeen: instant,
  lastSeen: instant,
}
const items = [
  { ...row, id: 1, state: 'acknowledged', name: '处理中样例' },
  { ...row, id: 2, state: 'open', name: '新发样例', sourceId: check + '3' },
  { ...row, id: 3, state: 'closed', name: '关闭样例', kind: 'node' },
  { ...row, id: 4, state: 'resolved', name: '恢复样例' },
]

function mount(start = 'metrics') {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(authKeys.me, { user: { id: 'reader', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['observe.metric:read'],
  })
  const reads: URL[] = []
  vi.stubGlobal('fetch', async (url: string) => {
    const u = new URL(url, 'http://localhost')
    reads.push(u)
    if (u.pathname.endsWith('/incidents')) return Response.json(items)
    if (u.pathname.endsWith('/overview')) return Response.json({ nodes: 0, online: 0, days: [] })
    if (u.pathname.endsWith('/metrics/business'))
      return Response.json({ envId: 'lab', openIncidentsCount: 2 })
    if (u.pathname.endsWith('/check-metrics'))
      return Response.json({
        hours: 24,
        checks: [
          {
            checkId: check,
            checkName: '同号检查',
            runs: 3,
            passed: 1,
            failed: 2,
            timedOut: 0,
            passRate: 33.33,
          },
        ],
        timeline: [{ hour: instant, runs: 3, passed: 1, failed: 2, timedOut: 0 }],
      })
    return Response.json({ hours: 24, timeline: [], routes: [] })
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/monitor/metrics', element: <MetricsPage /> },
      { path: '/console/env/:env/monitor/alerts', element: <AlertsPage /> },
    ],
    { initialEntries: [base + start] },
  )
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  return { router, reads }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('活跃数点击后只含待处理和处理中，完整历史保留关闭及已恢复', async () => {
  const { router, reads } = mount()
  const tile = screen.getByText('活跃告警').closest('a')!
  await waitFor(() => expect(tile.textContent).toContain('2'))
  expect(tile.getAttribute('href')).toBe(base + 'alerts?state=active')
  expect(tile.textContent).toContain('处理中')
  fireEvent.click(tile)
  expect(await screen.findByText('处理中样例')).toBeTruthy()
  expect(screen.getByText('新发样例')).toBeTruthy()
  expect(screen.queryByText('恢复样例')).toBeNull()
  expect(screen.queryByText('关闭样例')).toBeNull()
  expect(reads.at(-1)?.searchParams.get('state')).toBe('active')
  // 筛选框已经写着“活跃告警”，不再另放一条说明
  expect(screen.queryByText('全部告警')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: '重置' }))
  expect(await screen.findByText('恢复样例')).toBeTruthy()
  expect(screen.getByText('关闭样例')).toBeTruthy()
  expect(router.state.location.search).toBe('')
})

it('从指标按检查原号进入本环境事件，近似编号、其他来源和写入按钮不可见', async () => {
  const { reads } = mount()
  fireEvent.mouseDown(screen.getByLabelText('按小时统计'))
  fireEvent.click(await screen.findByText('服务检查'))
  const history = await screen.findByRole('link', { name: '告警历史' })
  expect(history.getAttribute('href')).toBe(base + 'alerts?checkId=c%2F1%2B2')
  expect(screen.getByRole('link', { name: '同号检查' }).getAttribute('href')).toBe(
    base + 'checks?check=c%2F1%2B2',
  )
  expect(screen.getByText('33.33%')).toBeTruthy()
  fireEvent.click(history)
  expect(await screen.findByText('恢复样例')).toBeTruthy()
  expect(screen.getByText('处理中样例')).toBeTruthy()
  expect(screen.queryByText('新发样例')).toBeNull()
  expect(screen.queryByText('关闭样例')).toBeNull()
  expect(screen.queryByText('接手')).toBeNull()
  expect(screen.queryByText('关闭')).toBeNull()
  expect(reads.at(-1)?.searchParams.get('checkId')).toBe(check)
})
