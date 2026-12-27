import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import type { ReactNode } from 'react'
import { authKeys } from '@/lib/auth'
import { msg } from '@/i18n'
import { api } from '@/lib/request/client'
import { ConfirmProvider } from '@/kit'
import { IntegrationsRuntimeSection } from '../../sections/IntegrationsSecurityRuntimeSection'
import { SchedulerStatus } from '../SchedulerStatus'
import L from '../messages.json'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

const report = {
  generatedAt: '2026-12-19T02:00:00Z',
  kinds: [
    {
      name: 'flow.reconcile',
      queuedCount: 3,
      dueQueuedCount: 2,
      runningCount: 1,
      expiredRunningCount: 1,
      reconcileCount: 2,
      maxLagSeconds: 75,
      failedCount24h: 4,
      recentFailures: [
        {
          taskId: 11,
          env: 'prod',
          state: 'reconcile',
          attempts: 2,
          lastError: '外部结果不确定',
          updatedAt: '2026-12-19T01:58:00Z',
        },
        {
          taskId: 12,
          env: '',
          state: 'failed',
          attempts: 5,
          lastError: '连接被拒绝',
          updatedAt: '2026-12-19T01:50:00Z',
        },
      ],
    },
    { name: 'system.maintenance', queuedCount: 0, runningCount: 0, recentFailures: [] },
  ],
}

function mount(
  node: ReactNode,
  permissions = ['system.integration:read', 'system.environment:read'],
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(authKeys.navigation(''), { permissions, platformPermissions: permissions })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
    if (url === '/system/scheduler/status') return report
    if (url === '/system/environments') return [{ id: 'prod', name: '生产环境' }]
    return {}
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>{node}</ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    calls: () => get.mock.calls.filter(([url]) => url === '/system/scheduler/status').length,
  }
}

const rowOf = (name: string) => screen.getByText(name).closest('tr') as HTMLElement

describe('集成配置 › 运行与保留的后台任务（P6-15）', () => {
  it('每类任务一行：中文名和原名、排队和最长已等、租约过期、待核对和 24 小时失败；都没有写“正常”', async () => {
    const { calls } = mount(<SchedulerStatus />)
    expect(await screen.findByText(L.kinds['flow.reconcile'])).toBeTruthy()
    const flow = rowOf(L.kinds['flow.reconcile'])
    expect(within(flow).getByText('flow.reconcile')).toBeTruthy()
    expect(within(flow).getByText('3')).toBeTruthy()
    expect(within(flow).getByText(L.lag.replace('{time}', '1 分 15 秒'))).toBeTruthy()
    expect(within(flow).getByText(L.expired.replace('{n}', '1'))).toBeTruthy()
    expect(within(flow).getByText(L.reconcile.replace('{n}', '2'))).toBeTruthy()
    expect(within(flow).getByText(L.failed.replace('{n}', '4'))).toBeTruthy()
    expect(within(rowOf(L.kinds['system.maintenance'])).getByText(L.normal)).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: msg.common.refresh }))
    await waitFor(() => expect(calls()).toBe(2))
  })

  it('展开一行看最近失败：环境名、状态、第几次和错误；平台级任务写“平台”；没有失败的写明', async () => {
    mount(<SchedulerStatus />)
    expect(await screen.findByText(L.kinds['flow.reconcile'])).toBeTruthy()
    fireEvent.click(
      screen.getByRole('button', { name: `${L.show} · ${L.kinds['flow.reconcile']}` }),
    )
    const failures = await screen.findByRole('table', {
      name: `${L.show} · ${L.kinds['flow.reconcile']}`,
    })
    const prod = within(failures).getByText('外部结果不确定').closest('tr') as HTMLElement
    expect(within(prod).getByText('生产环境')).toBeTruthy()
    expect(within(prod).getByText(msg.status.schedulerFailure.reconcile)).toBeTruthy()
    const platform = within(failures).getByText('连接被拒绝').closest('tr') as HTMLElement
    expect(within(platform).getByText(L.platform)).toBeTruthy()
    expect(within(platform).getByText(msg.status.schedulerFailure.failed)).toBeTruthy()
    expect(within(platform).getByText('5')).toBeTruthy()

    fireEvent.click(
      screen.getByRole('button', { name: `${L.show} · ${L.kinds['system.maintenance']}` }),
    )
    expect(await screen.findByText(L.noFailures)).toBeTruthy()
  })

  it('运行与保留分区：有集成配置读取权限才显示后台任务，没有不请求', async () => {
    const shown = mount(<IntegrationsRuntimeSection />)
    expect(await screen.findByText(L.title)).toBeTruthy()
    await waitFor(() => expect(shown.calls()).toBe(1))
    cleanup()
    vi.restoreAllMocks()

    const hidden = mount(<IntegrationsRuntimeSection />, ['system.environment:read'])
    expect(await screen.findByText(msg.admin.integrations.runtime.retentionTitle)).toBeTruthy()
    expect(screen.queryByText(L.title)).toBeNull()
    expect(hidden.calls()).toBe(0)
  })
})
