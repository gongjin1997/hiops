import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { NARROW_TABLE, stubTableWidth } from '@/testing/table'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { RunsPage } from '../RunsPage'
import { ScriptsPage } from '../ScriptsPage'

beforeEach(() => stubTableWidth(NARROW_TABLE))
afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function renderOps(path: string, element: React.ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Tokyo' } })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '平台管理员', isAdmin: true, subjectType: 'user' },
  })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '实施验证', class: 'staging' }])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['ops.record:read', 'ops.script:write', 'ops.command:execute'],
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/ops/*', element }], {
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

describe('运维列表页默认列精简、内置账号中文化与统一状态字典（DEF-FE-B2-08 / B2-02 / W08）', () => {
  it('排队中、待执行和待配置可分别筛选，保留终止中与已跳过', async () => {
    const queries: (string | null)[] = []
    vi.stubGlobal('fetch', async (input: string) => {
      const url = new URL(input, 'http://local')
      if (url.pathname.endsWith('/executions')) queries.push(url.searchParams.get('status'))
      return Response.json({ items: [], total: 0 })
    })
    renderOps('/console/env/lab/ops/runs', <RunsPage />)
    fireEvent.mouseDown(await screen.findByRole('combobox', { name: msg.ops.runs.status }))
    const pending = await screen.findByRole('option', { name: '待执行' })
    for (const name of ['排队中', '待配置', '终止中', '已跳过']) {
      expect(screen.getByRole('option', { name })).toBeTruthy()
    }
    expect(screen.queryByRole('option', { name: '已暂停' })).toBeNull()
    fireEvent.click(pending)
    fireEvent.click(screen.getByRole('button', { name: msg.common.query }))
    await waitFor(() => expect(queries[queries.length - 1]).toBe('pending'))
  })

  it('执行记录默认隐藏结束时间（可恢复），并将 initial-admin 格式化为中文显示', async () => {
    vi.stubGlobal('fetch', async (url: string) => {
      const path = new URL(url, 'http://local').pathname
      if (path.endsWith('/executions')) {
        return Response.json({
          total: 1,
          items: [
            {
              id: 'run-1',
              type: 'ops_job',
              name: '巡检脚本执行',
              object: 'host-01',
              status: 'succeeded',
              actor: 'initial-admin',
              startedAt: '2026-12-17T08:00:00Z',
              finishedAt: '2026-12-17T08:01:00Z',
              detailPath: '/api/v1/environments/lab/executions/run-1',
            },
          ],
        })
      }
      return Response.json({ items: [], total: 0 })
    })

    renderOps('/console/env/lab/ops/runs', <RunsPage />)
    expect(await screen.findByRole('link', { name: '巡检脚本执行' })).toBeTruthy()
    expect(screen.getByText(msg.audit.initialAdmin)).toBeTruthy()
    expect(screen.queryByText('initial-admin')).toBeNull()
    expect(screen.queryByRole('columnheader', { name: msg.ops.runs.cols.finishedAt })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
    const colList = await screen.findByRole('list', { name: msg.common.columnSettings })
    fireEvent.click(within(colList).getByRole('checkbox', { name: msg.ops.runs.cols.finishedAt }))
    expect(
      await screen.findByRole('columnheader', { name: msg.ops.runs.cols.finishedAt }),
    ).toBeTruthy()
  })

  it('脚本仓库默认隐藏执行用户（可恢复），并使用统一 script 状态字典', async () => {
    vi.stubGlobal('fetch', async (url: string) => {
      const path = new URL(url, 'http://local').pathname
      if (path.endsWith('/ops/scripts')) {
        return Response.json({
          items: [
            {
              id: 'sc-1',
              envId: 'lab',
              scriptName: '日志清理脚本',
              type: 'shell',
              sha256: 'a'.repeat(64),
              executeUser: 'ops',
              status: 'approved',
              updatedAt: '2026-12-17T08:00:00Z',
            },
          ],
        })
      }
      return Response.json({ items: [] })
    })

    renderOps('/console/env/lab/ops/scripts', <ScriptsPage />)
    expect(await screen.findByText('日志清理脚本')).toBeTruthy()
    expect(screen.getByText(msg.status.script.approved)).toBeTruthy()
    expect(screen.queryByRole('columnheader', { name: msg.ops.scripts.cols.execUser })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
    const colList = await screen.findByRole('list', { name: msg.common.columnSettings })
    fireEvent.click(within(colList).getByRole('checkbox', { name: msg.ops.scripts.cols.execUser }))
    expect(
      await screen.findByRole('columnheader', { name: msg.ops.scripts.cols.execUser }),
    ).toBeTruthy()
  })
})
