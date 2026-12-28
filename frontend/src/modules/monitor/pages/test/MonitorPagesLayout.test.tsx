import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { NARROW_TABLE, stubTableWidth } from '@/testing/table'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { AlertsPage } from '../AlertsPage'
import { ChecksPage } from '../ChecksPage'

beforeEach(() => stubTableWidth(NARROW_TABLE))
afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function renderMonitor(path: string, element: React.ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '平台管理员', isAdmin: true, subjectType: 'user' },
  })
  client.setQueryData(envKeys.list, [
    { id: 'lab', appId: 'app-lab', name: '实施验证', class: 'staging' },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: [
      'observe.metric:read',
      'observe.alert:read',
      'observe.alert:handle',
      'observe.check:write',
    ],
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/monitor/*', element }], {
    initialEntries: [path],
  })
  return render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
}

describe('监控列表页默认列精简与统一状态字典（DEF-FE-B2-08 / W08）', () => {
  it('告警事件默认隐藏首次发生与恢复时间（可恢复），状态走 alert 字典', async () => {
    vi.stubGlobal('fetch', async (url: string) => {
      const path = new URL(url, 'http://local').pathname
      if (path.endsWith('/incidents')) {
        return Response.json([
          {
            id: 1,
            name: '节点失联告警',
            kind: 'host_offline',
            sourceId: 'h1',
            state: 'open',
            revision: 1,
            firstSeen: '2026-12-17T07:00:00Z',
            lastSeen: '2026-12-17T08:00:00Z',
          },
        ])
      }
      return Response.json({ items: [] })
    })

    renderMonitor('/console/env/lab/monitor/alerts', <AlertsPage />)
    expect(await screen.findByText('节点失联告警')).toBeTruthy()
    expect(screen.getByText(msg.status.alert.open)).toBeTruthy()
    expect(
      screen.queryByRole('columnheader', { name: msg.monitor.alerts.cols.firstSeen }),
    ).toBeNull()
    expect(
      screen.queryByRole('columnheader', { name: msg.monitor.alerts.cols.resolvedAt }),
    ).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
    const colList = await screen.findByRole('list', { name: msg.common.columnSettings })
    fireEvent.click(
      within(colList).getByRole('checkbox', { name: msg.monitor.alerts.cols.firstSeen }),
    )
    expect(
      await screen.findByRole('columnheader', { name: msg.monitor.alerts.cols.firstSeen }),
    ).toBeTruthy()
  })

  it('服务检查默认隐藏执行方、周期与失败阈值（可恢复），结果走 checkVerdict 字典', async () => {
    vi.stubGlobal('fetch', async (url: string) => {
      const path = new URL(url, 'http://local').pathname
      if (path.endsWith('/checks')) {
        return Response.json({
          items: [
            {
              id: 'chk-1',
              envId: 'lab',
              name: '核心接口探活',
              checkType: 'http',
              executor: 'server',
              config: { method: 'GET', url: 'http://127.0.0.1/health' },
              periodSeconds: 60,
              lastVerdict: 'passed',
              consecutiveFailures: 0,
              alertAfterFailures: 3,
              lastRunAt: '2026-12-17T08:00:00Z',
            },
          ],
        })
      }
      return Response.json({ items: [] })
    })

    renderMonitor('/console/env/lab/monitor/checks', <ChecksPage />)
    expect(await screen.findByRole('link', { name: '核心接口探活' })).toBeTruthy()
    expect(screen.getByText(msg.status.checkVerdict.passed)).toBeTruthy()
    expect(
      screen.queryByRole('columnheader', { name: msg.monitor.checks.cols.executor }),
    ).toBeNull()
    expect(screen.queryByRole('columnheader', { name: msg.monitor.checks.cols.period })).toBeNull()
    expect(
      screen.queryByRole('columnheader', { name: msg.monitor.checks.cols.failures }),
    ).toBeNull()
  })
})
