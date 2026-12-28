import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { NARROW_TABLE, stubTableWidth } from '@/testing/table'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { appsKeys } from '../../api'
import { StacksPage } from '../StacksPage'

beforeEach(() => stubTableWidth(NARROW_TABLE))
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('StacksPage 单行紧凑绑定、默认隐藏次要列、W08 状态与内置账号展示（DEF-FE-B2-02）', () => {
  it('formatActorName 将 initial-admin 映射为中文“初始管理员”，保留普通用户姓名', () => {
    expect(formatActorName('initial-admin')).toBe(msg.audit.initialAdmin)
    expect(formatActorName('李工')).toBe('李工')
    expect(formatActorName('')).toBe('')
  })

  it('应用堆栈列表默认隐藏服务名/创建人、单行渲染模板绑定、使用统一状态字典且支持列设置恢复创建人显示初始管理员', async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
    client.setQueryData(envKeys.list, [
      { id: 'lab', appId: 'app-lab', name: '实施验证', class: 'staging' },
    ])
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: ['deploy.stack:read', 'deploy.stack:execute', 'deploy.template:read'],
    })
    vi.stubGlobal('fetch', async (url: string) => {
      const path = new URL(url, 'http://local').pathname
      if (path.endsWith('/deploy/stacks')) {
        return Response.json({
          items: [
            {
              id: 'stk-1',
              name: 'redis-cluster-deploy-01',
              templateId: 'tpl-1',
              templateName: 'redis-cluster-native',
              templateVersion: '1.0.0',
              templateRevision: 'abcdef1234567890abcdef1234567890',
              serviceName: 'redis-core',
              status: 'succeeded',
              canRetry: false,
              createdBy: 'initial-admin',
              createdAt: '2026-12-17T08:00:00Z',
            },
          ],
        })
      }
      return Response.json({ items: [] })
    })

    const router = createMemoryRouter(
      [{ path: '/console/env/:env/apps/stacks', element: <StacksPage /> }],
      {
        initialEntries: ['/console/env/lab/apps/stacks'],
      },
    )
    const { container } = render(
      <TestShell>
        <QueryClientProvider client={client}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </TestShell>,
    )

    expect(await screen.findByRole('link', { name: 'redis-cluster-deploy-01' })).toBeTruthy()
    // 模板绑定紧凑单行展示（无 CopyText 换行块）
    expect(screen.getByRole('link', { name: 'redis-cluster-native · 1.0.0' })).toBeTruthy()
    expect(container.querySelector('[data-copy-state]')).toBeNull()
    // 默认隐藏服务名和创建人列，控制 1280 表宽不溢出
    expect(screen.queryByRole('columnheader', { name: msg.apps.stacks.cols.service })).toBeNull()
    expect(screen.queryByRole('columnheader', { name: msg.apps.stacks.cols.creator })).toBeNull()
    // 打开列设置恢复创建人列后，initial-admin 映射为“初始管理员”而非原始英文
    fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
    const colList = await screen.findByRole('list', { name: msg.common.columnSettings })
    fireEvent.click(within(colList).getByRole('checkbox', { name: msg.apps.stacks.cols.creator }))
    expect(await screen.findByText(msg.audit.initialAdmin)).toBeTruthy()
    expect(document.body.textContent).not.toContain('initial-admin')
  })

  it('按原版本再次部署并保留重试、权限、菜单和生产确认（DEF-P5-26-STACKS-HORIZ-01）', async () => {
    const requests: { method: string; path: string; body?: unknown }[] = []
    const stackRows = [
      {
        id: 'stk-fail',
        name: '失败样例堆栈',
        templateId: 'tpl-mysql',
        templateName: 'MySQL 样例模板',
        templateVersion: 'v1.3',
        templateRevision: 'rev-102',
        status: 'failed',
        canRetry: true,
        createdBy: 'initial-admin',
        createdAt: '2026-12-14T15:30:00Z',
      },
      {
        id: 'stk-cancel',
        name: '取消样例堆栈',
        templateId: 'tpl-pg',
        templateName: 'PostgreSQL 样例模板',
        templateVersion: 'v1.3',
        templateRevision: 'rev-111',
        status: 'cancelled',
        canRetry: true,
        createdBy: 'initial-admin',
        createdAt: '2026-12-14T15:29:00Z',
      },
      {
        id: 'stk-run',
        name: '运行样例堆栈',
        templateId: 'tpl-kafka',
        templateName: 'Kafka 样例模板',
        templateVersion: 'v1.3',
        templateRevision: 'rev-120',
        status: 'running',
        canRetry: false,
        createdBy: 'initial-admin',
        createdAt: '2026-12-14T15:28:00Z',
      },
      {
        id: 'stk-ok',
        name: '成功样例堆栈',
        templateId: 'tpl-redis',
        templateName: 'Redis 样例模板',
        templateVersion: 'v1.3',
        templateRevision: 'rev-129',
        status: 'succeeded',
        canRetry: false,
        createdBy: 'initial-admin',
        createdAt: '2026-12-14T15:31:00Z',
      },
    ]

    function mountStacks(
      opts: { envClass?: 'staging' | 'production'; permissions?: string[] } = {},
    ) {
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Infinity } },
      })
      client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
      client.setQueryData(envKeys.list, [
        { id: 'prod', appId: 'app-prod', name: '华东生产', class: opts.envClass ?? 'staging' },
      ])
      client.setQueryData(authKeys.navigation('prod'), {
        environmentId: 'prod',
        permissions: opts.permissions ?? [
          'deploy.stack:read',
          'deploy.stack:execute',
          'deploy.template:read',
        ],
      })
      vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
        const u = new URL(url, 'http://local')
        const method = init?.method ?? 'GET'
        requests.push({
          method,
          path: u.pathname,
          body: init?.body ? JSON.parse(String(init.body)) : undefined,
        })
        if (method === 'GET' && u.pathname.endsWith('/deploy/stacks')) {
          return Response.json({ items: stackRows })
        }
        if (
          method === 'POST' &&
          (u.pathname.endsWith('/actions/retry') || u.pathname.endsWith('/actions/cancel'))
        ) {
          return Response.json({ ...stackRows[0], status: 'running' })
        }
        return Response.json({ items: [] })
      })

      const router = createMemoryRouter(
        [
          { path: '/console/env/:env/apps/stacks', element: <StacksPage /> },
          { path: '/console/env/:env/apps/stacks/new', element: <div>新建堆栈页</div> },
          { path: '/console/env/:env/apps/stacks/:id', element: <div>堆栈详情页</div> },
        ],
        { initialEntries: ['/console/env/prod/apps/stacks'] },
      )

      return {
        client,
        router,
        ...render(
          <TestShell>
            <QueryClientProvider client={client}>
              <ConfirmProvider>
                <RouterProvider router={router} />
              </ConfirmProvider>
            </QueryClientProvider>
          </TestShell>,
        ),
      }
    }

    // 1. 生产环境：名称就是详情链接，行内不再有“详情”；操作列宽按 244 + 8px 边缘留足空间防 11px 横溢
    const prodView = mountStacks({ envClass: 'production' })
    const failRow = (await screen.findByRole('link', { name: '失败样例堆栈' })).closest('tr')!
    const cancelRow = screen.getByRole('link', { name: '取消样例堆栈' }).closest('tr')!
    const runRow = screen.getByRole('link', { name: '运行样例堆栈' }).closest('tr')!
    const okRow = screen.getByRole('link', { name: '成功样例堆栈' }).closest('tr')!

    const cols = Array.from(prodView.container.querySelectorAll('colgroup col'))
    const opsWidth = parseInt(
      cols[cols.length - 1]?.getAttribute('style')?.match(/width:\s*(\d+)px/)?.[1] ?? '0',
      10,
    )
    expect(opsWidth).toBe(252)

    // 成功行只有“再次部署”
    expect(within(okRow).getByRole('button', { name: '再次部署' })).toBeTruthy()
    expect(within(okRow).queryByRole('button', { name: msg.common.more })).toBeNull()
    expect(within(okRow).queryByRole('button', { name: msg.apps.stacks.retry })).toBeNull()

    // 失败行与取消行两项长操作均直接显示，不收进“更多”
    for (const row of [failRow, cancelRow]) {
      expect(within(row).getByRole('button', { name: '再次部署' })).toBeTruthy()
      expect(within(row).getByRole('button', { name: msg.apps.stacks.retry })).toBeTruthy()
      expect(within(row).queryByRole('button', { name: msg.common.more })).toBeNull()
    }

    // 运行行：“再次部署”直显，“终止”危险操作收在“更多”菜单且键盘 Esc 可收起回焦
    expect(within(runRow).getByRole('button', { name: '再次部署' })).toBeTruthy()
    const moreBtn = within(runRow).getByRole('button', { name: msg.common.more })
    fireEvent.click(moreBtn)
    const cancelItem = await screen.findByRole('menuitem', { name: msg.apps.stacks.cancel })
    expect(cancelItem).toBeTruthy()
    fireEvent.keyDown(cancelItem, { key: 'Escape' })
    await waitFor(() => expect(document.activeElement).toBe(moreBtn))

    fireEvent.click(within(failRow).getByRole('button', { name: msg.apps.stacks.retry }))

    // 生产环境必须弹出输入环境名确认框
    const confirmDialog = await screen.findByRole('dialog')
    const okBtn = within(confirmDialog).getByRole<HTMLButtonElement>('button', {
      name: msg.apps.stacks.retry,
    })
    expect(okBtn.disabled).toBe(true)
    fireEvent.change(within(confirmDialog).getByRole('textbox'), { target: { value: '华东生产' } })
    expect(okBtn.disabled).toBe(false)
    fireEvent.click(okBtn)
    await waitFor(() =>
      expect(
        requests.some((r) => r.method === 'POST' && r.path.endsWith('/stk-fail/actions/retry')),
      ).toBe(true),
    )
    const retryReq = requests.find(
      (r) => r.method === 'POST' && r.path.endsWith('/stk-fail/actions/retry'),
    )
    expect(retryReq?.body).toEqual({ confirmEnvironment: '华东生产' })

    // 再次部署指定创建堆栈时的版本号。
    fireEvent.click(within(cancelRow).getByRole('button', { name: '再次部署' }))
    expect(await screen.findByText('新建堆栈页')).toBeTruthy()
    expect(prodView.router.state.location.search).toBe('?templateId=tpl-pg&templateVersion=v1.3')

    // 2. 仅有执行权无模板读权：隐藏“再次部署”，保留“重试失败步骤”，操作列按 132 + 12px 渲染
    cleanup()
    const execOnlyView = mountStacks({ permissions: ['deploy.stack:read', 'deploy.stack:execute'] })
    const execOnlyFailRow = (await screen.findByRole('link', { name: '失败样例堆栈' })).closest(
      'tr',
    )!
    expect(within(execOnlyFailRow).queryByRole('button', { name: '再次部署' })).toBeNull()
    expect(
      within(execOnlyFailRow).getByRole('button', { name: msg.apps.stacks.retry }),
    ).toBeTruthy()
    const execCols = Array.from(execOnlyView.container.querySelectorAll('colgroup col'))
    const execOpsWidth = parseInt(
      execCols[execCols.length - 1]?.getAttribute('style')?.match(/width:\s*(\d+)px/)?.[1] ?? '0',
      10,
    )
    expect(execOpsWidth).toBe(140)

    // 3. 只读权限：不显示空操作列，行内没有任何操作按钮，名称链接仍可进详情
    cleanup()
    mountStacks({ permissions: ['deploy.stack:read'] })
    const roRow = (await screen.findByRole('link', { name: '失败样例堆栈' })).closest('tr')!
    expect(screen.queryByRole('columnheader', { name: msg.apps.stacks.cols.actions })).toBeNull()
    expect(within(roRow).queryByRole('button', { name: '再次部署' })).toBeNull()
    expect(within(roRow).queryByRole('button', { name: msg.common.more })).toBeNull()

    cleanup()
    const shifted = mountStacks({ envClass: 'production' })
    const row = (await screen.findByRole('link', { name: '失败样例堆栈' })).closest('tr')!
    const posted = () => requests.filter((r) => r.method === 'POST').length
    const initial = posted()
    fireEvent.click(within(row).getByRole('button', { name: msg.apps.stacks.retry }))
    await screen.findByRole('dialog')
    // 即使执行状态未变，新出现的待核对目标也会撤销重试确认。
    async function refreshEligibility(allowed: boolean) {
      stackRows[0]!.canRetry = allowed
      await act(async () => {
        await shifted.client.refetchQueries({ queryKey: appsKeys.stacks('prod') })
      })
    }
    await refreshEligibility(false)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(within(row).queryByRole('button', { name: msg.apps.stacks.retry })).toBeNull()
    expect(posted()).toBe(initial)

    await refreshEligibility(true)
    fireEvent.click(await within(row).findByRole('button', { name: msg.apps.stacks.retry }))
    await screen.findByRole('dialog')
    await act(async () => {
      shifted.client.setQueryData(authKeys.navigation('prod'), {
        environmentId: 'prod',
        permissions: ['deploy.stack:read'],
      })
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(posted()).toBe(initial)
    expect(within(row).queryByRole('button', { name: msg.apps.stacks.retry })).toBeNull()
  })

  it('带警告完成的堆栈在列表页也支持重新执行带警告的步骤（与详情页 P-07 一致）', async () => {
    const requests: { method: string; path: string; body?: unknown }[] = []
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
    client.setQueryData(envKeys.list, [
      { id: 'lab', appId: 'app-lab', name: '实施验证', class: 'staging' },
    ])
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: ['deploy.stack:read', 'deploy.stack:execute', 'deploy.template:read'],
    })
    vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
      const u = new URL(url, 'http://local')
      const method = init?.method ?? 'GET'
      requests.push({
        method,
        path: u.pathname,
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      })
      if (method === 'GET' && u.pathname.endsWith('/deploy/stacks')) {
        return Response.json({
          items: [
            {
              id: 'stk-warn',
              name: '带警告演练堆栈',
              templateId: 'tpl-1',
              templateName: '标准模板',
              templateVersion: '2.0.0',
              templateRevision: 'rev-2',
              status: 'succeeded_with_warnings',
              canRetry: true,
              createdBy: 'initial-admin',
              createdAt: '2026-12-20T06:00:00Z',
            },
          ],
        })
      }
      if (method === 'POST' && u.pathname.endsWith('/stk-warn/actions/retry')) {
        return Response.json({ id: 'stk-warn', status: 'running' })
      }
      return Response.json({ items: [] })
    })

    const router = createMemoryRouter(
      [{ path: '/console/env/:env/apps/stacks', element: <StacksPage /> }],
      {
        initialEntries: ['/console/env/lab/apps/stacks'],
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

    const warnRow = (await screen.findByRole('link', { name: '带警告演练堆栈' })).closest('tr')!
    expect(within(warnRow).getByRole('button', { name: msg.apps.stacks.deployAgain })).toBeTruthy()
    const retryWarnBtn = within(warnRow).getByRole('button', { name: msg.apps.stacks.retryWarned })
    fireEvent.click(retryWarnBtn)
    await waitFor(() =>
      expect(
        requests.some((r) => r.method === 'POST' && r.path.endsWith('/stk-warn/actions/retry')),
      ).toBe(true),
    )
  })
})

it('待核对的堆栈列表每十五秒刷新，切换绑定或环境时立即移除旧堆栈并取消上次读取', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const envs = (appId: string) => [
    { id: 'lab', appId, name: '甲区', class: 'staging' },
    { id: 'other', appId: 'b', name: '乙区', class: 'staging' },
  ]
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '执行人' } })
  client.setQueryData(envKeys.list, envs('a'))
  for (const env of ['lab', 'other']) {
    client.setQueryData(authKeys.navigation(env), {
      environmentId: env,
      permissions: ['deploy.stack:read', 'deploy.stack:execute'],
    })
  }
  const calls: RequestInit[] = []
  let finish!: (r: Response) => void
  const delayed = new Promise<Response>((resolve) => {
    finish = resolve
  })
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const path = new URL(url, 'http://local').pathname
    if (!path.endsWith('/deploy/stacks')) return Response.json({ items: [] })
    calls.push(init)
    if (calls.length === 3) return delayed
    const second = path.includes('/other/')
    return Response.json({
      items: [
        {
          id: 's',
          name: second ? '乙区新堆栈' : '甲区原堆栈',
          status: second ? 'succeeded' : 'unconfirmed',
          canRetry: false,
          templateId: 'tpl',
          templateVersion: 'v1',
        },
      ],
    })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/stacks', element: <StacksPage /> }],
    { initialEntries: ['/console/env/lab/apps/stacks'] },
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
  await screen.findByText('甲区原堆栈')
  await act(() => vi.advanceTimersByTimeAsync(15_000))
  expect(calls).toHaveLength(2)
  await act(async () => {
    client.setQueryData(envKeys.list, envs('a2'))
  })
  await waitFor(() => expect(calls).toHaveLength(3))
  expect(screen.queryByText('甲区原堆栈')).toBeNull()
  await act(() => router.navigate('/console/env/other/apps/stacks'))
  await screen.findByText('乙区新堆栈')
  expect(calls[2]!.signal?.aborted).toBe(true)
  await act(async () => {
    finish(
      Response.json({ items: [{ id: 'old', name: '迟到堆栈', status: 'failed', canRetry: true }] }),
    )
  })
  await act(() => vi.advanceTimersByTimeAsync(45_000))
  expect(calls).toHaveLength(4)
  expect(screen.queryByText('迟到堆栈')).toBeNull()
  expect(screen.getByText('乙区新堆栈')).toBeTruthy()
})

it('堆栈状态和类型传给服务端，翻页沿用筛选，重置后从首页重新取数', async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '执行人' } })
  client.setQueryData(envKeys.list, [{ id: 'lab', appId: 'a', name: '甲区', class: 'staging' }])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['deploy.stack:read', 'deploy.stack:execute'],
  })
  const requests: Record<string, string>[] = []
  let reply!: (r: Response) => void
  const row = (name: string, status: string) => ({
    id: name,
    name,
    status,
    canRetry: status === 'failed',
    templateId: 'tpl',
    templateVersion: 'v1',
  })
  vi.stubGlobal('fetch', async (input: string) => {
    const url = new URL(input, 'http://local')
    if (!url.pathname.endsWith('/deploy/stacks')) return Response.json({ items: [] })
    const q = Object.fromEntries(url.searchParams)
    requests.push(q)
    if (q.before)
      return new Promise<Response>((done) => {
        reply = done
      })
    return Response.json(
      q.status === 'failed'
        ? { items: [row('失败记录甲', 'failed')], nextCursor: '42' }
        : { items: [row('最新部署', 'succeeded')] },
    )
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/stacks', element: <StacksPage /> }],
    { initialEntries: ['/console/env/lab/apps/stacks?q=orders&kind=template&status=failed'] },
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
  await waitFor(() => expect(requests).toHaveLength(1))
  const filters = { q: 'orders', kind: 'template', status: 'failed', limit: '20' }
  expect(requests[0]).toEqual(filters)
  await screen.findByText('失败记录甲')
  fireEvent.click(screen.getByRole('button', { name: msg.common.nextPage }))
  await waitFor(() => expect(requests).toHaveLength(2))
  expect(requests[1]).toEqual({ ...filters, before: '42' })
  expect(new URLSearchParams(router.state.location.search).get('before')).toBe('42')
  expect(screen.getByText('失败记录甲')).toBeTruthy()
  expect(
    screen.getByRole<HTMLButtonElement>('button', { name: msg.apps.stacks.retry }).disabled,
  ).toBe(true)
  await act(async () => {
    reply(Response.json({ items: [row('失败记录乙', 'failed')] }))
  })
  await screen.findByText('失败记录乙')
  expect(screen.queryByText('失败记录甲')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: msg.common.reset }))
  await screen.findByText('最新部署')
  expect(requests).toEqual([filters, { ...filters, before: '42' }, { limit: '20' }])
  expect(router.state.location.search).toBe('')
  expect(screen.queryByText('失败记录乙')).toBeNull()
  await act(() =>
    router.navigate('/console/env/lab/apps/stacks?kind=template&q=orders&status=succeeded'),
  )
  await waitFor(() => expect(requests.at(-1)).toEqual({ ...filters, status: 'succeeded' }))
})
