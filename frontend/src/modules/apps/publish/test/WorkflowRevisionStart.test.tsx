// P7-01 第 3 条（DEF-P703-02 / DEF-P703-03）回归测试：多修订编排从菜单选定旧修订启动，以及编排审计动作中文映射。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { formatAuditAction } from '@/lib/audit/format'
import { ConfirmProvider } from '@/kit'
import { WorkflowsPage } from '../pages/WorkflowsPage'

const PERMS = [
  'env.settings:read',
  'deploy.record:read',
  'release.release:execute',
  'ops.record:read',
  'config.file:read',
  'node.agent:read',
  'flow.workflow:read',
  'flow.workflow:write',
  'flow.workflow:execute',
]

const ART = {
  id: 'art-1',
  name: 'orders-pkg',
  version: '1.0.0',
  filename: 'orders-1.0.0.tar.gz',
  size: 16,
  sha256: 'a'.repeat(64),
  createdBy: 'op',
  createdAt: '2026-12-20T00:00:00Z',
}
const CFG = {
  id: 'cfg-1',
  versionId: 'cfg-v1',
  name: 'orders.conf',
  application: 'orders',
  version: 1,
  content: 'VER=1\n',
}
const NODE = {
  id: 'node-1',
  projectId: 'lab',
  name: 'p703-agent-1',
  address: '192.0.2.51',
  status: 'online',
  disabledAt: null,
}

const TPL_V2 = {
  id: 'tpl-multi',
  name: '多修订演练编排',
  revision: 2,
  createdAt: '2026-12-20T02:00:00Z',
  spec: {
    name: '多修订演练编排',
    steps: [
      {
        key: 'deploy_v2',
        kind: 'deploy',
        after: [],
        release: {
          name: '部署 v2',
          application: 'orders',
          artifactId: ART.id,
          configVersionId: CFG.versionId,
          nodeIds: [NODE.id],
        },
      },
      { key: 'gate_v2', kind: 'checkpoint', after: ['deploy_v2'] },
    ],
  },
}

const TPL_V1 = {
  id: 'tpl-multi',
  name: '多修订演练编排',
  revision: 1,
  createdAt: '2026-12-20T01:00:00Z',
  spec: {
    name: '多修订演练编排',
    steps: [
      {
        key: 'deploy_v1',
        kind: 'deploy',
        after: [],
        release: {
          name: '部署 v1',
          application: 'orders',
          artifactId: ART.id,
          configVersionId: CFG.versionId,
          nodeIds: [NODE.id],
        },
      },
    ],
  },
}

const previousRun = {
  id: 'latest',
  template: TPL_V2.id,
  revision: 1,
  state: 'failed',
  owner: '发起人',
  createdAt: '2026-05-04T04:00:00Z',
  endedAt: '2026-05-04T04:00:01Z',
}

function mountWorkflows(
  onStart: (body: unknown) => void,
  history?: (url: URL) => Response | Promise<Response>,
  revisions: {
    requests?: URL[]
    review?: (body: unknown) => Response | Promise<Response>
    software?: boolean
    read?: (id: number) => Response | Promise<Response>
  } = {},
) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost')
      const method = (init?.method ?? 'GET').toUpperCase()
      if (method === 'POST' && url.pathname.endsWith('/workflows/preview') && revisions.review)
        return revisions.review(JSON.parse(String(init?.body)))
      if (method === 'POST' && url.pathname.endsWith('/workflows/runs')) {
        const body = init?.body ? JSON.parse(String(init.body)) : {}
        onStart(body)
        return Response.json({ id: 'run-started-1' }, { status: 201 })
      }
      if (url.pathname.endsWith('/workflows'))
        return Response.json({
          templates: [
            {
              id: TPL_V2.id,
              name: TPL_V2.name,
              revision: 2,
              stepCount: 2,
              createdAt: TPL_V2.createdAt,
            },
          ],
          latestRuns: history ? [previousRun] : [],
        })
      if (url.pathname.endsWith('/workflows/template-options')) {
        revisions.requests?.push(url)
        return Response.json({
          items: [TPL_V2, TPL_V1].map((t) => ({
            id: t.id + ':' + t.revision,
            template: t.id,
            name: t.name,
            revision: t.revision,
            stepCount: t.spec.steps.length,
            waitsForAcceptance: false,
          })),
        })
      }
      if (url.pathname.includes('/workflows/templates/tpl-multi/revisions/')) {
        revisions.requests?.push(url)
        const id = Number(url.pathname.split('/').pop())
        return revisions.read?.(id) ?? Response.json(id === 1 ? TPL_V1 : TPL_V2)
      }
      if (history && url.pathname.endsWith('/runs')) return history(url)
      if (url.pathname.endsWith('/artifacts')) return Response.json({ items: [ART] })
      if (url.pathname.endsWith('/config-center/files')) return Response.json({ items: [CFG] })
      if (url.pathname.endsWith('/nodes')) return Response.json({ items: [NODE] })
      return Response.json({ items: [] })
    }),
  )
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, {
    user: { id: 'op-1', username: 'p703-op', name: '编排操作员' },
  })
  const perms = revisions.software
    ? [...PERMS, 'deploy.template:read', 'deploy.stack:execute', 'cmdb.asset:read']
    : PERMS
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: perms,
    envPermissions: perms,
  })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '实施验证', level: 'operate' }])
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/apps/workflows', element: <WorkflowsPage /> },
      { path: '/console/env/:env/apps/workflows/runs/:id', element: <div>RUN_DETAIL_OK</div> },
    ],
    { initialEntries: ['/console/env/lab/apps/workflows'] },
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
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('P7-01 第 3 条：编排选版启动与审计动作语义', () => {
  it('低频模板按旧修订实际结果显示，运行抽屉按模板独立翻页，重新打开从头读取', async () => {
    const pages: string[] = []
    mountWorkflows(
      () => {
        throw Error('查看历史不应发起运行')
      },
      (url) => {
        expect(url.pathname).toBe('/api/v1/environments/lab/workflows/templates/tpl-multi/runs')
        expect(url.searchParams.get('limit')).toBe('20')
        const cursor = url.searchParams.get('before') ?? ''
        pages.push(cursor)
        const row = {
          ...previousRun,
          id: cursor ? 'prior' : 'latest',
          owner: cursor ? '二页发起人' : '首页发起人',
        }
        return Response.json({ items: [row], nextCursor: cursor ? '' : 'opaque-1' })
      },
    )
    expect(await screen.findByText('多修订演练编排')).toBeTruthy()
    const row = screen.getByText('多修订演练编排').closest('tr')!
    expect(within(row).getByText('失败')).toBeTruthy()
    expect(screen.queryByText('未运行')).toBeNull()
    expect(pages).toEqual([])
    async function open() {
      fireEvent.click(screen.getByRole('button', { name: '多修订演练编排' }))
      const dialog = within(await screen.findByRole('dialog'))
      await dialog.findByText('首页发起人')
      return dialog
    }
    const history = await open()
    fireEvent.click(history.getByRole('button', { name: '下一页' }))
    await history.findByText('二页发起人')
    expect(history.queryByText('首页发起人')).toBeNull()
    expect(history.getByRole('button', { name: '上一页' })).toBeTruthy()
    expect(history.getByRole('table').closest('[data-table-frame="drawer"]')).toBeTruthy()
    fireEvent.click(history.getByRole('button', { name: '关闭窗口' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await open()
    expect(pages).toEqual(['', 'opaque-1', ''])
  })

  it('翻到下一页时保持旧行且锁定链接，出错后清空旧页，在同一游标重试', async () => {
    let respond!: (response: Response) => void
    const deferred = new Promise<Response>((resolve) => {
      respond = resolve
    })
    const pages: string[] = []
    mountWorkflows(
      () => {
        throw Error('历史只读')
      },
      (url) => {
        const cursor = url.searchParams.get('before') ?? ''
        pages.push(cursor)
        if (!cursor)
          return Response.json({
            items: [{ ...previousRun, owner: '已读记录' }],
            nextCursor: 'history-page-2',
          })
        if (pages.length === 2) return deferred
        return Response.json({ items: [{ ...previousRun, id: 'older', owner: '再次查询' }] })
      },
    )
    fireEvent.click(await screen.findByRole('button', { name: '多修订演练编排' }))
    const drawer = within(await screen.findByRole('dialog'))
    await drawer.findByText('已读记录')
    expect(drawer.getByRole('link').getAttribute('href')).toContain('/runs/latest')
    fireEvent.click(drawer.getByRole('button', { name: '下一页' }))
    await waitFor(() => expect(pages).toHaveLength(2))
    expect(drawer.getByText('已读记录')).toBeTruthy()
    expect(drawer.queryByRole('link')).toBeNull()
    respond(
      Response.json({ error: { code: 'INTERNAL', message: '读取历史暂时失败' } }, { status: 503 }),
    )
    await drawer.findByText('读取失败')
    expect(drawer.queryByText('这个模板还没有运行过')).toBeNull()
    expect(drawer.queryByText('已读记录')).toBeNull()
    fireEvent.click(drawer.getByRole('button', { name: '重试' }))
    await drawer.findByText('再次查询')
    expect(pages).toEqual(['', 'history-page-2', 'history-page-2'])
    expect(drawer.getByRole('link').getAttribute('href')).toContain('/runs/older')
  })

  it('DEF-P703-02：启动运行可覆盖参数，抽屉可切换至历史修订 v1 并按所选修订提交', async () => {
    const submitted: unknown[] = []
    const requests: URL[] = []
    mountWorkflows((b) => submitted.push(b), undefined, { requests })
    expect(await screen.findByText('多修订演练编排')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '启动运行' }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/\(v2\)/)).toBeTruthy()

    const deployment = within(await dialog.findByRole('group', { name: 'deploy_v2' }))
    fireEvent.click(await deployment.findByRole('checkbox', { name: /覆盖.*节点/ }))
    const revCombo = dialog.getByRole('combobox', { name: '模板修订' })
    fireEvent.mouseDown(revCombo)
    fireEvent.click(await screen.findByText('v1 · 1 步'))
    await waitFor(() => expect(dialog.getByText(/\(v1\)/)).toBeTruthy())
    await waitFor(() =>
      expect(dialog.getByRole('button', { name: '启动运行' }).hasAttribute('disabled')).toBe(false),
    )
    const options = requests.find((r) => r.pathname.endsWith('/template-options'))
    expect(options?.searchParams.has('deploy')).toBe(false)
    expect(options?.searchParams.get('limit')).toBe('20')
    expect(options?.searchParams.get('template')).toBe('tpl-multi')
    expect(
      requests
        .filter((r) => r.pathname.includes('/revisions/'))
        .map((r) => r.pathname.split('/').pop()),
    ).toEqual(['2', '1'])

    fireEvent.click(dialog.getByRole('button', { name: '启动运行' }))
    await waitFor(() => expect(submitted).toHaveLength(1))
    expect(submitted[0]).toEqual({ template: 'tpl-multi', revision: 1 })
  })

  it('只有一个启动入口。最新修订仅需人工确认时展示实际步骤，不自动跳到旧版', async () => {
    const start = vi.fn()
    const requests: URL[] = []
    mountWorkflows(start, undefined, {
      requests,
      read: () =>
        Response.json({
          ...TPL_V2,
          spec: { name: TPL_V2.name, steps: [{ key: 'only_gate', kind: 'checkpoint', after: [] }] },
        }),
    })
    const open = await screen.findByRole('button', { name: '启动运行' })
    expect(screen.queryByRole('button', { name: '带参数启动' })).toBeNull()
    fireEvent.click(open)
    const dialog = within(await screen.findByRole('dialog'))
    expect(await dialog.findByText('only_gate')).toBeTruthy()
    expect(dialog.queryByRole('checkbox')).toBeNull()
    expect(requests.map((r) => r.pathname)).toEqual([
      '/api/v1/environments/lab/workflows/templates/tpl-multi/revisions/2',
    ])
    fireEvent.click(dialog.getByRole('button', { name: '启动运行' }))
    await waitFor(() => expect(start).toHaveBeenCalledWith({ template: 'tpl-multi', revision: 2 }))
  })

  it('启动运行切换后拒绝错版定义，重新读取成功方可提交', async () => {
    const start = vi.fn()
    let n = 0
    mountWorkflows(start, undefined, {
      read: (id) => Response.json(id === 2 || !n++ ? TPL_V2 : TPL_V1),
    })
    fireEvent.click(await screen.findByRole('button', { name: '启动运行' }))
    const drawer = within(await screen.findByRole('dialog'))
    const button = drawer.getByRole('button', { name: '启动运行' })
    await waitFor(() => expect(button.hasAttribute('disabled')).toBe(false))
    fireEvent.mouseDown(drawer.getByRole('combobox', { name: '模板修订' }))
    fireEvent.click(await screen.findByText('v1 · 1 步'))
    const retry = await drawer.findByRole('button', { name: '重试' })
    expect(button.hasAttribute('disabled')).toBe(true)
    fireEvent.click(button)
    expect(start).not.toHaveBeenCalled()
    fireEvent.click(retry)
    await waitFor(() => expect(button.hasAttribute('disabled')).toBe(false))
    fireEvent.click(button)
    await waitFor(() => expect(start).toHaveBeenCalledWith({ template: 'tpl-multi', revision: 1 }))
    expect(n).toBe(2)
  })
  it('DEF-P703-03：环境审计动作字典区分全部编排生命周期与检查点决定', () => {
    expect(formatAuditAction('workflow.version')).toBe('保存编排修订')
    expect(formatAuditAction('workflow.run')).toBe('启动编排运行')
    expect(formatAuditAction('workflow.approve')).toBe('通过编排检查点')
    expect(formatAuditAction('workflow.reject')).toBe('拒绝编排检查点')
    expect(formatAuditAction('workflow.cancel')).toBe('终止编排运行')
    expect(formatAuditAction('workflow.retry')).toBe('重试编排步骤')
    expect(formatAuditAction('workflow.resume')).toBe('续跑编排运行')
    expect(formatAuditAction('workflow.succeeded')).toBe('编排运行成功')
    expect(formatAuditAction('workflow.failed')).toBe('编排运行失败')
    expect(formatAuditAction('workflow.cancelled')).toBe('编排运行已终止')
  })
})

it('编排添加步骤后按 Escape 先问，继续编辑保留步骤，丢弃后再开恢复初始模板', async () => {
  mountWorkflows(vi.fn())
  const open = async () => {
    fireEvent.click(await screen.findByRole('button', { name: '新建编排模板' }))
    return within(await screen.findByRole('dialog'))
  }
  const d = await open()
  fireEvent.click(d.getByRole('button', { name: '添加步骤' }))
  expect(d.getByDisplayValue('step-2')).toBeTruthy()
  fireEvent.keyDown(document, { key: 'Escape', code: 'Escape' })
  fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }))
  await waitFor(() => expect(screen.queryByText('离开此页？')).toBeNull())
  expect(d.getByDisplayValue('step-2')).toBeTruthy()
  fireEvent.click(d.getByRole('button', { name: '取消' }))
  fireEvent.click(await screen.findByRole('button', { name: '离开' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  const clean = await open()
  expect(clean.queryByDisplayValue('step-2')).toBeNull()
  fireEvent.click(clean.getByRole('button', { name: '取消' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

const software = (revision: number) => ({
  ...TPL_V2,
  revision,
  spec: {
    name: TPL_V2.name,
    steps: [
      {
        key: 'cache',
        kind: 'foundation',
        after: [],
        foundation: {
          action: 'install',
          template: 'Redis',
          version: '7.4',
          instance: 'orders-cache',
          host: 'cache-' + revision,
        },
      },
    ],
  },
})
const reviewOf = (revision: number) => ({
  digest: String(revision).repeat(64),
  targets: {
    cache: {
      planId: 'redis',
      revision: 'rev',
      environmentName: '实施验证',
      environmentClass: 'test',
      action: 'recheck',
      host: 'cache-' + revision,
      localOnly: true,
      maintenance: true,
      user: 'svc',
      nodeId: 'agent',
      parameters: { REDIS_PORT: '6379' },
      previousStackId: 'stack1',
    },
  },
})
async function openSoftware(
  start: () => void,
  review: (body: unknown) => Response,
  allowed = true,
) {
  mountWorkflows(start, undefined, {
    software: allowed,
    read: (id) => Response.json(software(id)),
    review,
  })
  fireEvent.click(await screen.findByRole('button', { name: '启动运行' }))
  return within(await screen.findByRole('dialog'))
}

it('启动基础软件自动预演，维护提示不阻断，切换修订后只发对应摘要', async () => {
  const start = vi.fn()
  const review = vi
    .fn()
    .mockImplementationOnce(() => Response.json(reviewOf(2)))
    .mockImplementationOnce(() => Response.json(reviewOf(1)))
  const dialog = await openSoftware(start, review)
  expect(await dialog.findByText(/本次只检查/)).toBeTruthy()
  expect(dialog.getByText('cache-2')).toBeTruthy()
  expect(dialog.getByText(/正在维护/)).toBeTruthy()
  expect(review).toHaveBeenCalledWith(software(2).spec)
  fireEvent.mouseDown(dialog.getByRole('combobox', { name: '模板修订' }))
  fireEvent.click(await screen.findByText('v1 · 1 步'))
  expect(await dialog.findByText('cache-1')).toBeTruthy()
  expect(dialog.queryByText('cache-2')).toBeNull()
  fireEvent.click(dialog.getByRole('button', { name: '启动运行' }))
  await waitFor(() =>
    expect(start).toHaveBeenCalledWith({
      template: 'tpl-multi',
      revision: 1,
      previewDigest: reviewOf(1).digest,
    }),
  )
})
it('介质缺失或主机与修订不符不能启动，修正后原处重新预演', async () => {
  const start = vi.fn()
  const review = vi
    .fn()
    .mockImplementationOnce(() =>
      Response.json({ error: { message: 'cache · 缺少对应介质' } }, { status: 422 }),
    )
    .mockImplementationOnce(() => Response.json(reviewOf(1)))
    .mockImplementationOnce(() => Response.json(reviewOf(2)))
  const dialog = await openSoftware(start, review)
  const button = dialog.getByRole('button', { name: '启动运行' })
  expect(await dialog.findByText(/缺少对应介质/)).toBeTruthy()
  expect(button.hasAttribute('disabled')).toBe(true)
  fireEvent.click(dialog.getByRole('button', { name: '重新预演' }))
  expect(await dialog.findByText(/预演结果与当前步骤不符/)).toBeTruthy()
  expect(button.hasAttribute('disabled')).toBe(true)
  fireEvent.click(dialog.getByRole('button', { name: '重新预演' }))
  expect(await dialog.findByText('cache-2')).toBeTruthy()
  expect(button.hasAttribute('disabled')).toBe(false)
  expect(start).not.toHaveBeenCalled()
})
it('没有软件执行权限时不请求基础软件预演', async () => {
  const review = vi.fn()
  const dialog = await openSoftware(vi.fn(), review, false)
  expect(await dialog.findByText(/需要查看软件方案/)).toBeTruthy()
  expect(dialog.getByRole('button', { name: '启动运行' }).hasAttribute('disabled')).toBe(true)
  expect(review).not.toHaveBeenCalled()
})
