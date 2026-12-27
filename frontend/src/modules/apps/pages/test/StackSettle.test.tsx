import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { GroupDiagram } from '../../sections/GroupDiagram'
import { StackDetailPage } from '../StackDetailPage'

const S = msg.apps.stacks

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function mount(status: string, targetStatus: string, executorType = 'script') {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(envKeys.list, [
    { id: 'lab', appId: 'app-lab', name: '实施验证', class: 'staging' },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['deploy.stack:read', 'deploy.stack:execute'],
  })
  const posts: { path: string; body: unknown }[] = []
  const stack = {
    id: 'stk-1',
    name: 'redis-deploy',
    templateId: 'tpl-1',
    templateVersion: '1.0.0',
    serviceName: 'redis',
    status,
    executionRunId: 'run-1',
    createdBy: 'u1',
    createdAt: '2026-12-20T08:00:00Z',
    parameters: {},
    run: {
      id: 'run-1',
      status,
      steps: [
        {
          id: 'st-1',
          stepKey: 's1',
          name: '安装',
          executorType,
          status: targetStatus,
          targets: [
            {
              id: 't-1',
              targetKey: '10.0.0.1',
              targetKind: 'host',
              status: targetStatus,
              attemptCount: 1,
              maxAttempts: 1,
            },
          ],
        },
      ],
    },
  }
  const reads: { path: string; signal?: AbortSignal | null }[] = []
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const path = new URL(url, 'http://local').pathname
    if (init?.method === 'POST') {
      posts.push({ path, body: init.body ? JSON.parse(String(init.body)) : undefined })
      return Response.json(stack)
    }
    reads.push({ path, signal: init?.signal })
    if (path.endsWith('/deploy/stacks/stk-1')) return Response.json(stack)
    return Response.json({ stackId: 'stk-1', executionRunId: 'run-1', events: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/stacks/:id', element: <StackDetailPage /> }],
    {
      initialEntries: ['/console/env/lab/apps/stacks/stk-1'],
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
  return { posts, reads, stack }
}

it('待核对的堆栈直接给出核对、确认成功、确认失败，确认理由选填（P-08）', async () => {
  const { posts } = mount('unconfirmed', 'unconfirmed')
  fireEvent.click(await screen.findByRole('button', { name: S.reconcile }))
  await waitFor(() =>
    expect(posts.map((p) => p.path)).toEqual([
      '/api/v1/environments/lab/deploy/stacks/stk-1/actions/reconcile',
    ]),
  )
  fireEvent.click(screen.getByRole('button', { name: S.confirmFailed }))
  const dialog = await screen.findByRole('dialog')
  fireEvent.click(within(dialog).getByRole('button', { name: S.confirmFailed }))
  await waitFor(() =>
    expect(posts.at(-1)?.path).toBe('/api/v1/environments/lab/deploy/stacks/stk-1/actions/abandon'),
  )
  expect(posts.at(-1)?.body).toEqual({})
})

it('带警告完成的堆栈可以重新执行带警告的步骤（P-07）', async () => {
  mount('succeeded_with_warnings', 'succeeded_with_warnings')
  expect(await screen.findByRole('button', { name: S.retryWarned })).toBeTruthy()
  const summary = screen.getByRole('heading', { name: 'redis-deploy' }).parentElement!
  expect(summary.querySelector('[data-tone="warning"] svg')).toBeTruthy()
  expect(screen.queryByRole('button', { name: S.confirmSucceeded })).toBeNull()
})

it('堆栈含待核对目标时不允许整次重试，主机操作不允许人工报成功', async () => {
  mount('failed', 'unconfirmed', 'addUser')
  expect(await screen.findByRole('button', { name: S.reconcile })).toBeTruthy()
  expect(screen.queryByRole('button', { name: S.retry })).toBeNull()
  expect(screen.queryByRole('button', { name: S.confirmSucceeded })).toBeNull()
})

it('堆栈等待回执时跟进执行和日志，进入终态后关闭旧确认框并停止刷新', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  const { reads, posts, stack } = mount('unconfirmed', 'unconfirmed')
  fireEvent.click(await screen.findByRole('button', { name: S.confirmFailed }))
  await screen.findByRole('dialog')
  const detail = () => reads.filter((r) => r.path.endsWith('/stacks/stk-1'))
  const logs = () => reads.filter((r) => r.path.endsWith('/stk-1/logs'))
  expect(detail()).toHaveLength(1)
  expect(logs()).toHaveLength(1)
  await act(() => vi.advanceTimersByTimeAsync(3000))
  expect(detail()).toHaveLength(2)
  expect(logs()).toHaveLength(2)
  const step = stack.run.steps[0]!
  stack.status = stack.run.status = step.status = step.targets[0]!.status = 'succeeded'
  await act(() => vi.advanceTimersByTimeAsync(3000))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByRole('button', { name: S.confirmFailed })).toBeNull()
  expect(detail()).toHaveLength(3)
  const logCount = logs().length
  expect(logCount).toBeGreaterThanOrEqual(3)
  await act(() => vi.advanceTimersByTimeAsync(12_000))
  expect(detail()).toHaveLength(3)
  expect(logs()).toHaveLength(logCount)
  expect([...detail(), ...logs()].every((r) => r.signal)).toBe(true)
  expect(posts).toEqual([])
})

it('堆栈详情将步骤执行类型与目标类型映射为中文，且编排图列表覆盖内置主机步骤（P6-08）', async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(envKeys.list, [
    { id: 'lab', appId: 'app-lab', name: '实施验证', class: 'staging' },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['deploy.stack:read'],
  })
  const stack = {
    id: 'stk-dual',
    name: 'p608-primary-stack',
    templateId: 'tpl-dual',
    templateName: 'p608-dual-node-svc',
    templateVersion: '1.0.0',
    templateRevision: 'r'.repeat(64),
    serviceName: 'p608-demo-svc',
    status: 'failed',
    executionRunId: 'run-dual',
    createdBy: 'initial-admin',
    createdAt: '2026-12-20T13:16:29Z',
    parameters: {},
    run: {
      id: 'run-dual',
      envId: 'lab',
      kind: 'template',
      name: 'p608-primary-stack',
      status: 'failed',
      steps: [
        {
          id: 'st-file',
          stepKey: 'distribute-cfg',
          name: '分发配置文件',
          executorType: 'sendFile',
          position: 1,
          status: 'succeeded',
          targets: [
            {
              id: 't-1',
              targetKey: 'p608-agent-1',
              targetKind: 'host',
              status: 'succeeded',
              attemptCount: 1,
              maxAttempts: 1,
            },
            {
              id: 't-2',
              targetKey: 'p608-agent-2',
              targetKind: 'host',
              status: 'succeeded',
              attemptCount: 1,
              maxAttempts: 1,
            },
          ],
        },
        {
          id: 'st-api',
          stepKey: 'notify-upstream',
          name: '受控HTTPS回调通知',
          executorType: 'sendAPI',
          position: 2,
          status: 'failed',
          targets: [
            {
              id: 't-3',
              targetKey: 'platform',
              targetKind: 'external',
              status: 'failed',
              attemptCount: 1,
              maxAttempts: 1,
              errorMessage: '接口响应与预期不符，请先核对上游结果',
            },
          ],
        },
      ],
    },
  }
  vi.stubGlobal('fetch', async (url: string) => {
    const path = new URL(url, 'http://local').pathname
    if (path.endsWith('/deploy/stacks/stk-dual')) return Response.json(stack)
    return Response.json({ stackId: 'stk-dual', executionRunId: 'run-dual', events: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/stacks/:id', element: <StackDetailPage /> }],
    {
      initialEntries: ['/console/env/lab/apps/stacks/stk-dual'],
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

  expect(await screen.findByText('文件分发')).toBeTruthy()
  expect(screen.getAllByText('主机')).toHaveLength(2)
  expect(screen.queryByText('sendFile')).toBeNull()
  expect(screen.queryByText('host')).toBeNull()

  fireEvent.click(screen.getByRole('button', { name: /受控HTTPS回调通知/ }))
  expect(await screen.findByText('调用接口')).toBeTruthy()
  expect(screen.getByText('外部')).toBeTruthy()
  expect(screen.getByText('接口响应与预期不符，请先核对上游结果')).toBeTruthy()
  expect(screen.queryByText('sendAPI')).toBeNull()
  expect(screen.queryByText('external')).toBeNull()

  cleanup()
  render(
    <GroupDiagram
      columns={[
        {
          key: 'm1',
          label: 'm1',
          source: '配置模板 · 1.0.0',
          steps: [
            {
              id: 'm1:sed',
              key: 'm1:sed',
              label: '替换应用配置',
              type: 'sedProfile',
              status: '',
              deps: [],
            },
          ],
        },
      ]}
    />,
  )
  fireEvent.click(screen.getByRole('button', { name: '列表视图' }))
  expect(await screen.findByText('文本替换')).toBeTruthy()
  expect(screen.queryByText('sedProfile')).toBeNull()
})

it('堆栈详情按白名单回读文件摘要路径、可信退出码与受控接口状态码且不泄露原始输出（P6-08）', async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(envKeys.list, [
    { id: 'lab', appId: 'app-lab', name: '实施验证', class: 'staging' },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['deploy.stack:read'],
  })
  const digest = '90a083ab7f781b0da593ca83649ce9a4ed91b8aba7d2c4f90a5d22faa31e3099'
  const stack = {
    id: 'stk-rb',
    name: 'p608-primary-stack',
    templateId: 'tpl-rb',
    templateName: 'p608-dual-node-svc',
    templateVersion: '1.0.0',
    templateRevision: 'r'.repeat(64),
    serviceName: 'p608-demo-svc',
    status: 'succeeded',
    executionRunId: 'run-rb',
    createdBy: 'initial-admin',
    createdAt: '2026-12-20T13:30:25Z',
    parameters: {},
    run: {
      id: 'run-rb',
      envId: 'lab',
      kind: 'template',
      name: 'p608-primary-stack',
      status: 'succeeded',
      steps: [
        {
          id: 'st-file',
          stepKey: 'distribute-cfg',
          name: '分发配置文件',
          executorType: 'sendFile',
          position: 1,
          status: 'succeeded',
          targets: [
            {
              id: 't-f1',
              targetKey: 'p608-agent-1',
              targetKind: 'host',
              status: 'succeeded',
              attemptCount: 1,
              maxAttempts: 1,
              output: {
                sha256: digest,
                message: '/opt/hiops/files/p608/app-config.conf',
                success: true,
                secret: 'SHOULD_NOT_LEAK',
              },
            },
            {
              id: 't-f2',
              targetKey: 'p608-agent-2',
              targetKind: 'host',
              status: 'succeeded',
              attemptCount: 1,
              maxAttempts: 1,
              output: { sha256: 'not-a-valid-sha', message: 'relative/unsafe\npath' },
            },
          ],
        },
        {
          id: 'st-script',
          stepKey: 'apply-svc',
          name: '双节点执行部署脚本',
          executorType: 'script',
          position: 2,
          status: 'succeeded',
          targets: [
            {
              id: 't-s1',
              targetKey: 'p608-agent-1',
              targetKind: 'host',
              status: 'succeeded',
              attemptCount: 1,
              maxAttempts: 1,
              output: { success: true, exitCode: 0, message: 'PRIVATE_RAW_STDOUT' },
            },
            {
              id: 't-s2',
              targetKey: 'p608-agent-2',
              targetKind: 'host',
              status: 'unconfirmed',
              attemptCount: 1,
              maxAttempts: 1,
              output: { exitCode: 0, message: 'UNPROVEN_EXIT' },
            },
          ],
        },
        {
          id: 'st-api-ok',
          stepKey: 'notify-upstream',
          name: '受控HTTPS回调通知',
          executorType: 'sendAPI',
          position: 3,
          status: 'succeeded',
          targets: [
            {
              id: 't-a1',
              targetKey: 'platform',
              targetKind: 'external',
              status: 'succeeded',
              attemptCount: 1,
              maxAttempts: 1,
              receipt: { state: 'succeeded', httpStatus: 200, body: 'LEAKED_UPSTREAM_BODY' },
              output: { state: 'succeeded', httpStatus: 200 },
            },
          ],
        },
        {
          id: 'st-api-bad',
          stepKey: 'invoke-mismatch',
          name: '受控接口响应不匹配检查',
          executorType: 'sendAPI',
          position: 4,
          status: 'failed',
          targets: [
            {
              id: 't-a2',
              targetKey: 'platform',
              targetKind: 'external',
              status: 'failed',
              attemptCount: 1,
              maxAttempts: 1,
              receipt: { state: 'failed', httpStatus: 200 },
              output: { state: 'failed', httpStatus: 200, rawBody: 'LEAKED_UPSTREAM_BODY' },
              errorMessage: '接口响应与预期不符，请先核对上游结果',
            },
          ],
        },
      ],
    },
  }
  vi.stubGlobal('fetch', async (url: string) => {
    const path = new URL(url, 'http://local').pathname
    if (path.endsWith('/deploy/stacks/stk-rb')) return Response.json(stack)
    return Response.json({ stackId: 'stk-rb', executionRunId: 'run-rb', events: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/stacks/:id', element: <StackDetailPage /> }],
    {
      initialEntries: ['/console/env/lab/apps/stacks/stk-rb'],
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

  // 1. sendFile：显示截断摘要与路径，展开显示完整路径与可复制 SHA-256，不接受无效摘要与多余敏感字段
  expect(
    await screen.findByText(
      /摘要 90a083ab7f78…1e3099 · \/opt\/hiops\/files\/p608\/app-config\.conf/,
    ),
  ).toBeTruthy()
  expect(screen.queryByText(/not-a-valid-sha/)).toBeNull()
  expect(screen.queryByText(/SHOULD_NOT_LEAK/)).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: '展开目标回读 · p608-agent-1' }))
  const detail = await screen.findByRole('group', { name: '目标回读详情 · p608-agent-1' })
  expect(within(detail).getByText('目标路径')).toBeTruthy()
  expect(within(detail).getByText('校验摘要')).toBeTruthy()
  expect(within(detail).getByText(`${digest.slice(0, 24)}…${digest.slice(-8)}`)).toBeTruthy()

  // 2. script：仅可信布尔回执显示退出码，缺失 success 不编造退出码，不泄露原始脚本正文
  fireEvent.click(screen.getByRole('button', { name: /双节点执行部署脚本/ }))
  expect(await screen.findByText('退出码 0')).toBeTruthy()
  expect(screen.getAllByText('退出码 0')).toHaveLength(1)
  expect(screen.queryByText(/PRIVATE_RAW_STDOUT/)).toBeNull()
  expect(screen.queryByText(/UNPROVEN_EXIT/)).toBeNull()

  // 3. sendAPI 成功：显示 HTTP 200 且不泄露上游正文
  fireEvent.click(screen.getByRole('button', { name: /受控HTTPS回调通知/ }))
  expect(await screen.findByText('HTTP 200')).toBeTruthy()
  expect(screen.queryByText(/LEAKED_UPSTREAM_BODY/)).toBeNull()

  // 4. sendAPI 响应不匹配：同时呈现 HTTP 200 与业务失败说明且不泄露上游正文
  fireEvent.click(screen.getByRole('button', { name: /受控接口响应不匹配检查/ }))
  expect(await screen.findByText('HTTP 200 · 接口响应与预期不符，请先核对上游结果')).toBeTruthy()
  expect(screen.queryByText(/LEAKED_UPSTREAM_BODY/)).toBeNull()
})

it('隔离中尚未下发的目标只能放弃，已下发的主机操作也必须核对回执', async () => {
  for (const [status, executor] of [
    ['pending', 'script'],
    ['running', 'deleteFile'],
  ] as const) {
    mount('manual_intervention', status, executor)
    expect(await screen.findByRole('button', { name: S.confirmFailed })).toBeTruthy()
    expect(screen.queryByRole('button', { name: S.confirmSucceeded })).toBeNull()
    expect(screen.queryByRole('button', { name: S.retry })).toBeNull()
    cleanup()
  }
})

it('整次堆栈的待核对目标改变后，关闭已有确认框并要求重新决定', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  const { posts, stack } = mount('unconfirmed', 'unconfirmed')
  fireEvent.click(await screen.findByRole('button', { name: S.confirmSucceeded }))
  await screen.findByRole('dialog')
  const targets = stack.run.steps[0]!.targets
  targets.push({ ...targets[0]!, id: 't-2', targetKey: '10.0.0.2' })
  await act(() => vi.advanceTimersByTimeAsync(3000))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.getByRole('button', { name: S.confirmSucceeded })).toBeTruthy()
  expect(posts).toEqual([])
})
