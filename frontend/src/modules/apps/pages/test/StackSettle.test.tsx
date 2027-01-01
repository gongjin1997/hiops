import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { configChangeKeys } from '@/lib/query/config'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { GroupDiagram } from '../../sections/GroupDiagram'
import { StackDetailPage } from '../StackDetailPage'
import { appsKeys } from '../../api'

const S = msg.apps.stacks

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function mount(
  status: string,
  targetStatus: string,
  options: {
    canRetry?: boolean
    canReconcile?: boolean
    canConfirm?: boolean
    canAbandon?: boolean
    configChanges?: { count: number; changed: number; parameterNames?: string[] }
    templateRevision?: string
    runGroupId?: string
    runGroupVersion?: string
    parameters?: Record<string, string>
  } = {},
  grants: string[] = [],
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '实施验证', class: 'staging' }])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['deploy.record:read', 'deploy.stack:execute', ...grants],
  })
  for (const key of configChangeKeys('lab')) client.setQueryData([...key, 'seed'], {})
  const posts: { path: string; body: unknown }[] = []
  const stack = {
    id: 'stk-1',
    name: 'redis-deploy',
    templateId: 'tpl-1',
    templateVersion: '1.0.0',
    serviceName: 'redis',
    status,
    canRetry: false,
    canReconcile: false,
    canConfirm: false,
    canAbandon: false,
    ...options,
    executionRunId: 'run-1',
    createdBy: 'u1',
    createdAt: '2026-12-20T08:00:00Z',
    parameters: options.parameters ?? {},
    run: {
      id: 'run-1',
      status,
      steps: [
        {
          id: 'st-1',
          stepKey: 's1',
          name: '安装',
          executorType: 'script',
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
  const logs = vi.fn(() =>
    Response.json({
      stackId: stack.id,
      executionRunId: stack.executionRunId,
      events: [
        {
          seq: 1,
          eventType: 'run.status',
          status: stack.status,
          message: '最新状态 ' + stack.status,
        },
      ],
    }),
  )
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const path = new URL(url, 'http://local').pathname
    if (init?.method === 'POST') {
      posts.push({ path, body: init.body ? JSON.parse(String(init.body)) : undefined })
      return Response.json(stack)
    }
    if (path.endsWith('/deploy/stacks/stk-1')) return Response.json(stack)
    return logs()
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/records/stacks/:id', element: <StackDetailPage /> }],
    {
      initialEntries: ['/console/env/lab/apps/records/stacks/stk-1'],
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
  return { posts, client, stack, logs }
}

it('失败后可按模板版本和服务改参部署，原执行仍可单独重试，未公开的参数不计为零', async () => {
  mount('failed', 'failed', { templateRevision: 'reva', canRetry: true }, ['deploy.template:read'])
  const link = await screen.findByRole('link', { name: S.deployAgain })
  expect(link.getAttribute('href')).toBe(
    '/console/env/lab/apps/records/new?templateId=tpl-1&templateVersion=1.0.0&sourceRevision=reva&serviceName=redis',
  )
  expect(screen.getByRole('button', { name: S.retry })).toBeTruthy()
  expect(screen.queryByRole('tab', { name: /可见参数/ })).toBeNull()
})
it('从组合部署详情再次部署只传来源与服务，不传可见参数', async () => {
  mount(
    'succeeded',
    'succeeded',
    { runGroupId: 'group', runGroupVersion: 'v1', parameters: { PORT: '6380' } },
    ['deploy.template:read'],
  )
  const link = await screen.findByRole('link', { name: S.deployAgain })
  expect(link.getAttribute('href')).toBe(
    '/console/env/lab/apps/records/new?templateId=group&templateVersion=v1&templateKind=group&serviceName=redis',
  )
  fireEvent.click(screen.getByRole('tab', { name: /可见参数/ }))
  expect(screen.getByText('6380')).toBeTruthy()
})
it('待核对的详情先处理当前执行', async () => {
  mount('unconfirmed', 'unconfirmed', { canConfirm: true }, ['deploy.template:read'])
  await screen.findByText('redis-deploy')
  expect(screen.queryByRole('link', { name: S.deployAgain })).toBeNull()
})

const granted = ['delivery.project:read', 'delivery.project:write', 'config.item:read']
it.each([undefined, 'bundle'])(
  '成功后列出已提交环境参数，继续交付只带环境，组合 %s',
  async (runGroupId) => {
    const { posts, client } = mount(
      'succeeded',
      'succeeded',
      {
        runGroupId,
        configChanges: { count: 3, changed: 2, parameterNames: ['DB_HOST', 'MQ_HOST'] },
      },
      granted,
    )
    expect(
      (await screen.findByRole('link', { name: S.detailPage.deliver })).getAttribute('href'),
    ).toBe('/console/env/lab/delivery/projects/new')
    expect(screen.getByRole('link', { name: S.detailPage.viewConfig }).getAttribute('href')).toBe(
      '/console/env/lab/config/items',
    )
    expect(screen.getByText(S.detailPage.configSummary(3, 2))).toBeTruthy()
    expect(screen.getByText(/DB_HOST、MQ_HOST/)).toBeTruthy()
    for (const key of configChangeKeys('lab'))
      expect(client.getQueryState([...key, 'seed'])?.isInvalidated).toBe(true)
    expect(posts).toHaveLength(0)
  },
)

it.each(['failed', 'unconfirmed', 'cancelled', 'running', 'succeeded'])(
  '未全成功或无创建权限时不引导发起交付 %s',
  async (status) => {
    const { posts, client } = mount(
      status,
      status,
      { configChanges: { count: 2, changed: 0, parameterNames: ['DB_PORT'] } },
      status === 'succeeded' ? [] : granted,
    )
    await screen.findByText(/DB_PORT/)
    expect(screen.queryByRole('link', { name: S.detailPage.deliver })).toBeNull()
    if (status === 'succeeded') expect(screen.queryByText(S.detailPage.viewConfig)).toBeNull()
    for (const key of configChangeKeys('lab'))
      expect(client.getQueryState([...key, 'seed'])?.isInvalidated).toBe(false)
    expect(posts).toHaveLength(0)
  },
)

it('待核对的堆栈直接给出核对、确认成功、确认失败，确认理由选填（P-08）', async () => {
  const { posts } = mount('unconfirmed', 'unconfirmed', {
    canConfirm: true,
    canAbandon: true,
    canReconcile: true,
  })
  await screen.findByRole('button', { name: S.confirmSucceeded })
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

it('失败堆栈还有待核对目标时不提供整栈重试', async () => {
  mount('failed', 'unconfirmed', { canReconcile: true })
  await screen.findByRole('button', { name: S.reconcile })
  expect(screen.queryByRole('button', { name: S.retry })).toBeNull()
  expect(screen.queryByRole('button', { name: S.confirmSucceeded })).toBeNull()
  expect(screen.queryByRole('button', { name: S.confirmFailed })).toBeNull()
})

it('未下发的任务可以放弃，不允许假设成功或核对不存在的回执', async () => {
  mount('manual_intervention', 'pending', { canAbandon: true })
  await screen.findByRole('button', { name: S.confirmFailed })
  expect(screen.queryByRole('button', { name: S.confirmSucceeded })).toBeNull()
  expect(screen.queryByRole('button', { name: S.reconcile })).toBeNull()
})

it('待核对任务结束会关闭旧确认并取回最后的执行日志', async () => {
  const { client, stack, logs, posts } = mount('unconfirmed', 'unconfirmed', { canConfirm: true })
  await screen.findByText(/最新状态 unconfirmed/)
  fireEvent.click(screen.getByRole('button', { name: S.confirmSucceeded }))
  await screen.findByRole('dialog')
  stack.status =
    stack.run.status =
    stack.run.steps[0].status =
    stack.run.steps[0].targets[0].status =
      'succeeded'
  stack.canConfirm = false
  await client.invalidateQueries({ queryKey: appsKeys.stack('lab', stack.id) })
  await screen.findByText(/最新状态 succeeded/)
  expect(screen.queryByText(/最新状态 unconfirmed/)).toBeNull()
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(logs).toHaveBeenCalledTimes(2)
  expect(posts).toEqual([])
})

it('需要人工处理的堆栈按服务端判断开放重试', async () => {
  const { posts } = mount('manual_intervention', 'failed', { canRetry: true })
  fireEvent.click(await screen.findByRole('button', { name: S.retry }))
  await waitFor(() =>
    expect(posts).toEqual([
      { path: '/api/v1/environments/lab/deploy/stacks/stk-1/actions/retry', body: {} },
    ]),
  )
})

it('带警告完成的堆栈可以重新执行带警告的步骤（P-07）', async () => {
  mount('succeeded_with_warnings', 'succeeded_with_warnings', { canRetry: true })
  expect(await screen.findByRole('button', { name: S.retryWarned })).toBeTruthy()
  expect(screen.queryByRole('button', { name: S.confirmSucceeded })).toBeNull()
})

it('堆栈详情将步骤执行类型与目标类型映射为中文，且编排图列表覆盖内置主机步骤（P6-08）', async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '实施验证', class: 'staging' }])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['deploy.record:read'],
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
          id: 'st-database',
          stepKey: 'init-sql',
          name: '初始化数据库',
          executorType: 'sqlTool',
          position: 2,
          status: 'succeeded',
          targets: [
            {
              id: 't-db',
              targetKey: 'database:/现场/postgres',
              targetKind: 'database',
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
          position: 3,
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
    [{ path: '/console/env/:env/apps/records/stacks/:id', element: <StackDetailPage /> }],
    {
      initialEntries: ['/console/env/lab/apps/records/stacks/stk-dual'],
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

  // 有失败步骤时默认停在它上面
  expect(await screen.findByText('调用接口')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: /分发配置文件/ }))
  expect(await screen.findByText('文件分发')).toBeTruthy()
  expect(screen.getAllByText('主机')).toHaveLength(2)
  expect(screen.queryByText('sendFile')).toBeNull()
  expect(screen.queryByText('host')).toBeNull()

  fireEvent.click(screen.getAllByRole('button', { name: /受控HTTPS回调通知/ }).at(-1)!)
  expect(await screen.findByText('调用接口')).toBeTruthy()
  expect(screen.getByText('外部')).toBeTruthy()
  // 原因只在顶部写一次
  expect(screen.getAllByText('接口响应与预期不符，请先核对上游结果')).toHaveLength(1)
  expect(screen.queryByText('sendAPI')).toBeNull()
  expect(screen.queryByText('external')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: /初始化数据库/ }))
  expect(await screen.findByText('数据库 · 现场/postgres')).toBeTruthy()
  expect(screen.getByText('数据库')).toBeTruthy()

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
              label: '替移除环境配置',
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
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '实施验证', class: 'staging' }])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['deploy.record:read'],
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
    [{ path: '/console/env/:env/apps/records/stacks/:id', element: <StackDetailPage /> }],
    {
      initialEntries: ['/console/env/lab/apps/records/stacks/stk-rb'],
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
  fireEvent.click(await screen.findByRole('button', { name: /分发配置文件/ }))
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
  expect(within(detail).getByText(`${digest.slice(0, 8)}…${digest.slice(-4)}`)).toBeTruthy()

  // 2. script：仅可信布尔回执显示退出码，缺失 success 不编造退出码，不泄露原始脚本正文
  fireEvent.click(screen.getByRole('button', { name: /双节点执行部署脚本/ }))
  expect(await screen.findByText('退出码 0')).toBeTruthy()
  expect(screen.getAllByText('退出码 0')).toHaveLength(1)
  expect(screen.queryByText(/PRIVATE_RAW_STDOUT/)).toBeNull()
  expect(screen.queryByText(/UNPROVEN_EXIT/)).toBeNull()

  // 3. sendAPI 成功：显示 HTTP 200 且不泄露上游正文
  fireEvent.click(screen.getAllByRole('button', { name: /受控HTTPS回调通知/ }).at(-1)!)
  expect(await screen.findByText('HTTP 200')).toBeTruthy()
  expect(screen.queryByText(/LEAKED_UPSTREAM_BODY/)).toBeNull()

  // 4. sendAPI 响应不匹配：同时呈现 HTTP 200 与业务失败说明且不泄露上游正文
  fireEvent.click(screen.getAllByRole('button', { name: /受控接口响应不匹配检查/ }).at(-1)!)
  expect(await screen.findByText('HTTP 200')).toBeTruthy()
  expect(screen.getAllByText('接口响应与预期不符，请先核对上游结果')).toHaveLength(1)
  expect(screen.queryByText(/LEAKED_UPSTREAM_BODY/)).toBeNull()
})
