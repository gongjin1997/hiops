// 执行记录详情（DESIGN.md「页面模式」的执行详情）：左栏是摘要和目标，右栏是进度、所选目标的事实和它的输出；类型显示中文名称。
// 待核对的处理按钮在右栏的提示条里，左栏的目标表没有操作列。
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { KernelRun } from '../api'
import { Component } from '../routes'
import { ConfirmProvider } from '@/kit'

const base = '/api/v1/environments/lab'

function run(status: string, targetStatus = status): KernelRun {
  return {
    id: 'r',
    envId: 'lab',
    name: '分发配置',
    createdAt: new Date().toISOString(),
    kind: 'ops_job',
    actor: 'owner',
    actorType: 'user',
    status,
    steps: [
      {
        id: 's',
        stepKey: 'dispatch',
        executorType: 'sendFile',
        runId: 'r',
        status,
        name: '分发',
        input: { hosts: ['node-1'] },
        targets: [
          {
            id: 't',
            runId: 'r',
            stepId: 's',
            status: targetStatus,
            targetKind: 'host',
            targetKey: 'node-1',
            attemptCount: 1,
            maxAttempts: 1,
            errorMessage:
              targetStatus === 'failed' ? '目标路径里的链接指向不存在的位置' : undefined,
          },
        ],
      },
    ],
  }
}

function mount(detail: KernelRun) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '甲区', class: 'staging' }])
  client.setQueryData(authKeys.me, { user: { id: 'owner', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('lab'), {
    permissions: ['ops.record:read', 'ops.command:execute'],
  })
  vi.stubGlobal('fetch', async (input: string) => {
    if (input === base + '/executions/r') return Response.json(detail)
    throw new Error(input)
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/ops/*', element: <Component /> }], {
    initialEntries: ['/console/env/lab/ops/runs/r'],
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

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('成功的作业：类型写中文，卡片头没有按钮，左栏目标表只有目标和状态', async () => {
  const { container } = mount(run('succeeded'))
  expect(await screen.findByText('文件分发', { selector: '[data-tag] *' })).toBeTruthy()
  expect(screen.getByText('主机')).toBeTruthy()
  expect(screen.queryByText('ops_job')).toBeNull()
  expect(screen.queryByText('host')).toBeNull()
  expect(
    screen.getByRole('heading', { name: '执行进度' }).parentElement!.querySelector('button'),
  ).toBeNull()
  // 右栏的描述列表也有 th，只看左栏的目标表
  expect(
    [...container.querySelectorAll('[data-table-frame] thead th')].map((h) => h.textContent),
  ).toEqual(['目标', '状态'])
})

it('失败的作业：重试在卡片头，默认选中失败目标，右栏写失败原因', async () => {
  mount(run('failed'))
  expect(await screen.findByRole('button', { name: '重试失败项' })).toBeTruthy()
  expect(screen.getByRole('button', { name: 'node-1' }).getAttribute('aria-pressed')).toBe('true')
  expect(screen.getByText('目标路径里的链接指向不存在的位置')).toBeTruthy()
  expect(screen.queryByText('重新核对结果')).toBeNull()
})

it('待核对的目标：处理按钮在右栏的提示条里', async () => {
  mount(run('unconfirmed'))
  expect(await screen.findByRole('button', { name: '重新核对结果' })).toBeTruthy()
  expect(screen.queryByRole('columnheader', { name: '操作' })).toBeNull()
})

it('点左栏的目标，右栏换成它的事实和输出；输出按终端颜色显示', async () => {
  const detail = run('succeeded')
  const [first] = detail.steps![0]!.targets!
  detail.steps![0]!.targets = [
    { ...first!, output: { message: '第一台', exitCode: 0 } },
    {
      ...first!,
      id: 't2',
      targetKey: 'node-2',
      output: { message: '\u001b[31m第二台\u001b[0m', exitCode: 3 },
    },
  ]
  mount(detail)
  expect(await screen.findByText('第一台')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: 'node-2' }))
  const text = await screen.findByText('第二台')
  expect(text.style.color).not.toBe('')
  expect(screen.queryByText('第一台')).toBeNull()
  expect(screen.getByText('3')).toBeTruthy()
})
