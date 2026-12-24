// DEF-FE-02 回归测试：核对发布、变更、编排列表的默认列、更多筛选和单层卡片（制品与配置页签已去掉，D49）。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ChangesPage } from '../pages/ChangesPage'
import { ReleasesPage } from '../pages/ReleasesPage'
import { WorkflowsPage } from '../pages/WorkflowsPage'

const PERMS = [
  'env.settings:read',
  'release.release:read',
  'release.release:execute',
  'flow.workflow:read',
  'flow.workflow:write',
  'ops.record:read',
  'ops.software:write',
  'config.file:read',
  'config.file:write',
  'node.agent:read',
]

function mountRoute(
  path: string,
  element: React.ReactNode,
  handler: (url: URL) => Response,
  perms: string[] = PERMS,
  isAdmin = true,
) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string) => handler(new URL(input, 'http://localhost'))),
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.me, {
    user: {
      id: isAdmin ? 'u1' : 'u-read',
      name: isAdmin ? '管理员' : '只读成员',
      username: isAdmin ? 'admin' : 'reader',
      isAdmin,
      subjectType: 'user',
    },
    platformPermissions: perms,
    envPermissions: perms,
    security: {
      mustChangePassword: false,
      passwordExpired: false,
      passwordExpiringSoon: false,
      passwordExpiresInDays: 90,
      mfaEnabled: false,
      mfaEnrollmentRequired: false,
    },
  })
  client.setQueryData(envKeys.list, [
    {
      id: 'lab',
      appId: 'app-lab',
      name: '实施验证',
      class: 'staging',
      role: isAdmin ? 'admin' : 'viewer',
      defaultTarget: 'east',
      legacyDelivery: false,
      selected: true,
    },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    items: [],
    platformPermissions: perms,
    envPermissions: perms,
    permissions: perms,
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/*', element }], {
    initialEntries: [path],
  })
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('DEF-FE-02：发布/制品/配置/变更列表布局与控件统一', () => {
  it('变更管理页是一张表格卡片，无常驻提示条，按页面设计「变更管理」默认展示批次进度、发起人与 DESIGN.md「状态与进度」历史状态', async () => {
    const { container } = mountRoute('/console/env/lab/release/changes', <ChangesPage />, (url) => {
      if (url.pathname.endsWith('/changes')) {
        return Response.json({
          items: [
            {
              id: 'chg-1234567890abcdef',
              projectId: 'lab',
              planKind: 'release',
              state: 'paused',
              nextBatch: 1,
              requester: 'alice',
              requesterName: '张工',
              createdAt: '2026-12-17T08:00:00Z',
              revision: 2,
              spec: {
                name: '订单灰度发布',
                application: 'orders',
                environment: 'east',
                artifactId: 'a'.repeat(32),
                configVersionId: 'c'.repeat(32),
                batches: [['n1'], ['n2']],
              },
            },
            {
              id: 'chg-orphan-no-spec',
              projectId: 'lab',
              planKind: 'release',
              state: 'rejected',
              nextBatch: 0,
              requester: 'bob',
              requesterName: '李工',
              createdAt: '2026-12-17T07:00:00Z',
              revision: 2,
              spec: {
                name: '无计划批次旧单',
                application: 'billing',
                environment: 'east',
                artifactId: 'b'.repeat(32),
                configVersionId: 'd'.repeat(32),
                batches: [],
              },
            },
          ],
        })
      }
      return Response.json({ items: [] })
    })

    expect(await screen.findByText('订单灰度发布')).toBeTruthy()
    expect(screen.getByText('等待下一批')).toBeTruthy()
    expect(screen.getByText('已驳回')).toBeTruthy()
    expect(screen.getByText('1 / 2')).toBeTruthy()
    expect(screen.getByText('张工')).toBeTruthy()
    expect(screen.getByText('李工')).toBeTruthy()
    // 顶层直接是单张 DataTable 卡片（无外层冗余 Panel 嵌套），不再有常驻的只读提示条
    const cards = container.querySelectorAll('[data-panel=card]')
    expect(cards).toHaveLength(1)
    expect(container.querySelector('[data-notice]')).toBeNull()
    // 7.12 默认列（变更名称/应用/部署目标/批次进度/状态/发起人/创建时间）全部可见；变更编号/制品编号/配置修订默认隐藏
    const headers = [...container.querySelectorAll('thead th')].map((th) => th.textContent?.trim())
    expect(headers).toEqual([
      '变更名称',
      '应用',
      '部署目标',
      '批次进度',
      '状态',
      '发起人',
      '创建时间',
    ])
    expect(headers).not.toContain('变更编号')
    expect(headers).not.toContain('制品编号')
    expect(headers).not.toContain('配置修订')
    // 默认列总宽在 1280×720（可用 1026px）下不横向溢出，且严格保持只读无行内操作按钮
    const table = container.querySelector<HTMLTableElement>('[data-table-scroll] table')
    expect(parseFloat(table?.style.minWidth ?? '')).toBeLessThanOrEqual(1014)
    expect(container.querySelectorAll('tbody button')).toHaveLength(0)
  })

  const releaseRows = (url: URL) => {
    if (url.pathname.endsWith('/releases')) {
      return Response.json({
        items: [
          {
            id: 'rel-1',
            projectId: 'lab',
            name: '核心发布单',
            application: 'orders',
            environment: 'east',
            artifactName: 'orders',
            artifactVersion: '1.0.0',
            configVersionId: 'c'.repeat(32),
            operation: 'deploy',
            nodeCount: 3,
            status: 'succeeded',
            createdAt: '2026-12-17T08:00:00Z',
          },
        ],
      })
    }
    return Response.json({ items: [] })
  }

  it('发布记录默认显示制品、隐藏类型/配置版本/节点数，应用和部署目标收进更多筛选', async () => {
    const { container } = mountRoute(
      '/console/env/lab/release/releases',
      <ReleasesPage />,
      releaseRows,
    )

    expect(await screen.findByText('核心发布单')).toBeTruthy()
    const relHeaders = [...container.querySelectorAll('thead th')].map((th) =>
      th.textContent?.trim(),
    )
    expect(relHeaders).toContain(msg.release.releases.cols.artifact)
    expect(relHeaders).toContain(msg.release.releases.cols.status)
    expect(relHeaders).toContain(msg.release.releases.cols.createdAt)
    expect(relHeaders).not.toContain(msg.release.releases.cols.nodes)
    expect(relHeaders).not.toContain(msg.release.releases.cols.op)
    // 不分页签（D49）
    expect(screen.queryByRole('tab')).toBeNull()
    // 额外文本筛选默认收进“更多筛选”气泡
    expect(screen.getByRole('button', { name: /更多筛选/ })).toBeTruthy()
    // 名称就是详情链接，行内不再放“详情”；成功的发布只剩“回滚”一个操作，直接显示，不收进“更多”（D74）
    expect(screen.getByRole('link', { name: '核心发布单' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: /^详\s?情$/ })).toBeNull() // 测试里的 ConfigProvider 会在两个汉字间插空格
    expect(container.querySelectorAll("tbody button[aria-haspopup='menu']")).toHaveLength(0)
    expect(screen.getByRole('button', { name: /^回\s?滚$/ })).toBeTruthy()
    // 默认列总宽放得下 1280×720：卡片里表格可用宽度实测 1014（W14 新装巡检曾在这里横向溢出 18px）
    const table = container.querySelector<HTMLTableElement>('[data-table-scroll] table')
    expect(parseFloat(table?.style.minWidth ?? '')).toBeLessThanOrEqual(1014)
  })

  it('发布记录：没有执行和回滚权限时不显示操作列', async () => {
    const readOnly = PERMS.filter((p) => p !== 'release.release:execute')
    const { container } = mountRoute(
      '/console/env/lab/release/releases',
      <ReleasesPage />,
      releaseRows,
      readOnly,
    )
    expect(await screen.findByText('核心发布单')).toBeTruthy()
    const headers = [...container.querySelectorAll('thead th')].map((th) => th.textContent?.trim())
    expect(headers).not.toContain(msg.release.releases.cols.actions)
    expect(container.querySelectorAll('tbody button')).toHaveLength(0)
  })

  it('发布记录在管理与只读两角色下 1280 表体总宽均不超 1026，且长值样本四态操作完整可达', async () => {
    const sampleItems = [
      {
        id: 'rel-running',
        projectId: 'lab',
        name: '核心支付网关全量灰发-20261218-超长发布单名称样本验证省略不撑宽',
        application: 'payment-gateway-core-service',
        environment: 'production-ap-east-01',
        artifactName: 'payment-gateway-core-bundle',
        artifactVersion: '2026.12.18-rc1024',
        configVersionId: 'a'.repeat(32),
        operation: 'deploy',
        nodeCount: 12,
        status: 'running',
        createdAt: '2026-12-18T05:00:00Z',
      },
      {
        id: 'rel-failed',
        projectId: 'lab',
        name: '订单中心回切演练失败单',
        application: 'order-center-api',
        environment: 'staging-zone-alpha',
        artifactName: 'order-center-api',
        artifactVersion: '1.9.4-hotfix',
        configVersionId: 'b'.repeat(32),
        operation: 'retry',
        nodeCount: 4,
        status: 'failed',
        createdAt: '2026-12-18T04:00:00Z',
      },
      {
        id: 'rel-succeeded',
        projectId: 'lab',
        name: '账务结算主链路成功单',
        application: 'ledger-worker',
        environment: 'production-west',
        artifactName: 'ledger-worker-pkg',
        artifactVersion: '3.2.0',
        configVersionId: 'c'.repeat(32),
        operation: 'deploy',
        nodeCount: 6,
        status: 'succeeded',
        createdAt: '2026-12-18T03:00:00Z',
      },
    ]
    const tableScrollWidth = (root: HTMLElement) => {
      const table = root.querySelector<HTMLTableElement>('[data-table-scroll] table')
      const raw = table?.style.minWidth || table?.style.minWidth || ''
      const px = parseInt(raw, 10)
      return Number.isFinite(px) ? px : 0
    }

    // 1. 管理员角色（有 execute 权限）：表总宽 <= 1004（适配 1280 宽下 1026px 表体及纵向滚动条），各态操作可达
    const adminView = mountRoute('/console/env/lab/release/releases', <ReleasesPage />, (url) => {
      if (url.pathname.endsWith('/releases')) return Response.json({ items: sampleItems })
      return Response.json({ items: [] })
    })
    expect(await screen.findByText('账务结算主链路成功单')).toBeTruthy()
    const adminWidth = tableScrollWidth(adminView.container)
    expect(adminWidth).toBeGreaterThan(0)
    expect(adminWidth).toBeLessThanOrEqual(1004)

    // 名称就是详情链接，行内不放“详情”（DESIGN.md「表格」）；每个状态只有一个操作
    const detailHref = (id: string) => `/console/env/lab/release/releases/${id}`
    const failedRow = screen.getByText('订单中心回切演练失败单').closest('tr') as HTMLElement
    expect(
      within(failedRow).getByRole('link', { name: '订单中心回切演练失败单' }).getAttribute('href'),
    ).toBe(detailHref('rel-failed'))
    expect(within(failedRow).getByRole('button', { name: msg.release.releases.retry })).toBeTruthy()
    expect(within(failedRow).getAllByRole('button')).toHaveLength(1)

    const runningRow = screen.getByText(/核心支付网关全量灰发/).closest('tr') as HTMLElement
    expect(
      within(runningRow)
        .getByRole('link', { name: /核心支付网关全量灰发/ })
        .getAttribute('href'),
    ).toBe(detailHref('rel-running'))
    expect(
      within(runningRow).getByRole('button', { name: msg.release.releases.cancel }),
    ).toBeTruthy()
    expect(within(runningRow).getAllByRole('button')).toHaveLength(1)

    const succeededRow = screen.getByText('账务结算主链路成功单').closest('tr') as HTMLElement
    expect(
      within(succeededRow).getByRole('link', { name: '账务结算主链路成功单' }).getAttribute('href'),
    ).toBe(detailHref('rel-succeeded'))
    expect(
      within(succeededRow).getByRole('button', { name: msg.release.releases.rollback }),
    ).toBeTruthy()
    expect(within(succeededRow).getAllByRole('button')).toHaveLength(1)

    // 2. 只读角色（仅 release.release:read）：操作列整列不显示（DESIGN.md「表格」），名称仍是详情链接，没有写入口
    cleanup()
    const readView = mountRoute(
      '/console/env/lab/release/releases',
      <ReleasesPage />,
      (url) => {
        if (url.pathname.endsWith('/releases')) return Response.json({ items: sampleItems })
        return Response.json({ items: [] })
      },
      ['release.release:read'],
      false,
    )
    expect(await screen.findByText('账务结算主链路成功单')).toBeTruthy()
    const readWidth = tableScrollWidth(readView.container)
    expect(readWidth).toBeGreaterThan(0)
    expect(readWidth).toBeLessThanOrEqual(960)
    expect(screen.queryByRole('button', { name: msg.release.releases.create })).toBeNull()
    const readHeaders = [...readView.container.querySelectorAll('thead th')].map((th) =>
      th.textContent?.trim(),
    )
    expect(readHeaders).not.toContain(msg.release.releases.cols.actions)
    expect(readView.container.querySelectorAll('tbody button')).toHaveLength(0)
    for (const item of sampleItems) {
      expect(screen.getByRole('link', { name: item.name }).getAttribute('href')).toBe(
        detailHref(item.id),
      )
    }
  })

  it('编排流程页是单层 DataTable 卡片，不分页签，避免卡片体与表体套嵌纵滚', async () => {
    const { container } = mountRoute(
      '/console/env/lab/release/workflows',
      <WorkflowsPage />,
      (url) => {
        if (url.pathname.endsWith('/workflows')) {
          return Response.json({ runs: [], templates: [] })
        }
        return Response.json({ items: [] })
      },
    )

    expect(await screen.findByText(msg.release.workflows.emptyTemplates)).toBeTruthy()
    expect(screen.queryByRole('tab')).toBeNull()
    const cards = container.querySelectorAll('[data-panel=card]')
    expect(cards).toHaveLength(1)
    // 卡片体内只包含 DataTable 单一外框子元素，不出现与 DataTable 并排的独立 Toolbar 撑高卡片体
    const cardBody = cards[0]!.querySelector('[data-panel-body]')
    expect(cardBody?.children).toHaveLength(1)
    expect(cardBody?.querySelector('[data-table-frame]')).toBeTruthy()
  })
})
