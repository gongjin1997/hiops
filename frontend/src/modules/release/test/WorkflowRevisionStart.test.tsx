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
  'release.release:read',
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
    read?: (id: number) => Response | Promise<Response>
    deployRevision?: number
  } = {},
) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost')
      const method = (init?.method ?? 'GET').toUpperCase()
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
              deployRevision: revisions.deployRevision ?? 2,
            },
          ],
          latestRuns: history ? [previousRun] : [],
        })
      if (url.pathname.endsWith('/workflows/template-options')) {
        revisions.requests?.push(url)
        return Response.json({
          items: [TPL_V2, TPL_V1]
            .filter(
              (t) =>
                !url.searchParams.has('deploy') || t.revision <= (revisions.deployRevision ?? 2),
            )
            .map((t) => ({
              id: t.id + ':' + t.revision,
              template: t.id,
              name: t.name,
              revision: t.revision,
              stepCount: t.spec.steps.length,
              hasDeliveryPlan: false,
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
      if (url.pathname.endsWith('/configs')) return Response.json({ items: [CFG] })
      if (url.pathname.endsWith(`/configs/${CFG.id}/versions`))
        return Response.json({ items: [CFG] })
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
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: PERMS,
    envPermissions: PERMS,
  })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '实施验证', level: 'operate' }])
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/release/workflows', element: <WorkflowsPage /> },
      { path: '/console/env/:env/release/workflows/runs/:id', element: <div>RUN_DETAIL_OK</div> },
    ],
    { initialEntries: ['/console/env/lab/release/workflows'] },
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

  it('DEF-P703-02：启动运行时可选历史修订 v1 并按选定修订提交运行', async () => {
    const submitted: unknown[] = []
    const requests: URL[] = []
    mountWorkflows((b) => submitted.push(b), undefined, { requests })
    expect(await screen.findByText('多修订演练编排')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '启动运行' }))
    const dialog = within(await screen.findByRole('dialog'))
    const revCombo = dialog.getByRole('combobox', { name: '模板修订' })
    fireEvent.mouseDown(revCombo)
    const v1Opt = await screen.findByText('v1 · 1 步')
    expect(
      requests.map((r) => [
        r.searchParams.get('template'),
        r.searchParams.get('limit'),
        r.searchParams.get('deploy'),
      ]),
    ).toEqual([['tpl-multi', '20', null]])
    fireEvent.click(v1Opt)
    fireEvent.click(dialog.getByRole('button', { name: '启动运行' }))

    await waitFor(() => expect(submitted).toHaveLength(1))
    expect(submitted[0]).toEqual({ template: 'tpl-multi', revision: 1 })
  })

  it('DEF-P703-02：带参数启动抽屉可切换至历史修订 v1 并按所选修订提交', async () => {
    const submitted: unknown[] = []
    const requests: URL[] = []
    mountWorkflows((b) => submitted.push(b), undefined, { requests })
    expect(await screen.findByText('多修订演练编排')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '带参数启动' }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/\(v2\)/)).toBeTruthy()

    const revCombo = dialog.getByRole('combobox', { name: '模板修订' })
    fireEvent.mouseDown(revCombo)
    fireEvent.click(await screen.findByText('v1 · 1 步'))
    await waitFor(() => expect(dialog.getByText(/\(v1\)/)).toBeTruthy())
    await waitFor(() =>
      expect(dialog.getByRole('button', { name: '启动运行' }).hasAttribute('disabled')).toBe(false),
    )
    const options = requests.find((r) => r.pathname.endsWith('/template-options'))
    expect(options?.searchParams.get('deploy')).toBe('1')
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

  it('最新修订没有发布时，带参数启动仅读取含发布的最后一个修订', async () => {
    const requests: URL[] = []
    const start = vi.fn()
    mountWorkflows(start, undefined, { requests, deployRevision: 1 })
    const open = await screen.findByRole('button', { name: '带参数启动' })
    expect(requests).toEqual([])
    fireEvent.click(open)
    const drawer = within(await screen.findByRole('dialog'))
    expect(drawer.getByText(/\(v1\)/)).toBeTruthy()
    expect(drawer.queryByRole('combobox', { name: '模板修订' })).toBeNull()
    const button = drawer.getByRole('button', { name: '启动运行' })
    await waitFor(() => expect(button.hasAttribute('disabled')).toBe(false))
    expect(requests.map((r) => r.pathname)).toEqual([
      '/api/v1/environments/lab/workflows/templates/tpl-multi/revisions/1',
    ])
    fireEvent.click(button)
    await waitFor(() => expect(start).toHaveBeenCalledWith({ template: 'tpl-multi', revision: 1 }))
  })
  it('带参数启动切换后拒绝错版定义，重新读取成功方可提交', async () => {
    const start = vi.fn()
    let n = 0
    mountWorkflows(start, undefined, {
      read: (id) => Response.json(id === 2 || !n++ ? TPL_V2 : TPL_V1),
    })
    fireEvent.click(await screen.findByRole('button', { name: '带参数启动' }))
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
