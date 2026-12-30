// DEF-FE-06 回归测试：运行指标中文路由摘要、双表默认隐藏次要列避免 1280 溢出与部署形态字典展示。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, MemoryRouter, Route, Routes, RouterProvider } from '@/lib/router'

import { authKeys } from '@/lib/auth'
import { MetricsPage } from '../pages/MetricsPage'
import { formatMetricRoute } from '@/lib/format/routeName'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('DEF-FE-06：运行指标路由摘要与 1280 列宽收口', () => {
  it('将常见 /api/v1 路由转为可读中文摘要', () => {
    expect(formatMetricRoute('GET /api/v1/environments/{project}/delivery/ledger')).toBe(
      '查询 · 交付台账',
    )
    expect(formatMetricRoute('GET /api/v1/environments/{project}/gateway/calls')).toBe(
      '查询 · 接口调用记录',
    )
    expect(formatMetricRoute('POST /api/v1/environments/{project}/releases')).toBe(
      '提交 · 发布记录',
    )
  })

  it.each([
    ['GET /api/v1/environments/{environment}/delivery/project-overview', '查询 · 交付工程概览'],
    ['GET /api/v1/environments/{environment}/notification-options', '查询 · 可用通知渠道'],
    [
      'GET /api/v1/environments/{environment}/ops/file-collect/directories/candidates',
      '查询 · 可选收集目录',
    ],
    [
      'GET /api/v1/environments/{environment}/ops/file-collect/directories/{id}',
      '查询 · 收集目录详情',
    ],
    ['PUT /api/v1/system/environments/{environment}/members/{user}', '更新 · 环境成员'],
    ['GET /api/v1/system/auth/settings', '查询 · 身份认证设置'],
    ['GET /api/v1/environments/{environment}/workflows/runs', '查询 · 编排运行'],
    ['GET /api/v1/other/members', '查询 · 平台接口 · other/members'],
  ])('按完整路径识别资源，保留未知子路径 %s', (route, label) => {
    expect(formatMetricRoute(route)).toBe(label)
  })

  it('同一个对象的列表、单条和子资源名称不重复', () => {
    const base = 'GET /api/v1/environments/{project}/delivery/ledger'
    const names = [base, `${base}/{id}`, `${base}/{id}/report`].map(formatMetricRoute)
    expect(new Set(names).size).toBe(3)
    expect(names[1]).toBe('查询 · 交付台账详情')
    expect(names[2]).toBe('查询 · 交付台账 · report')
  })

  it('路由与版本分布表默认隐藏次要列、翻译部署形态且展示中文路由摘要', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = new URL(input, 'http://localhost')
        if (url.pathname.endsWith('/telemetry')) {
          return Response.json({
            hours: 24,
            nodeTimeline: [],
            timeline: [],
            routes: [
              {
                route: 'GET /api/v1/environments/{project}/delivery/ledger',
                calls: 42,
                clientErrors: 1,
                serverErrors: 0,
                averageMs: 18,
                maxMs: 95,
              },
            ],
          })
        }
        if (!url.pathname.endsWith('/overview')) return Response.json({})
        return Response.json({
          nodes: 3,
          online: 3,
          artifacts: 2,
          configs: 4,
          days: [],
          business: {
            envId: 'lab',
            pendingExecutions: 0,
            runningExecutions: 0,
            maxPendingWaitSeconds: 0,
            unconfirmedCount: 0,
            manualInterventionCount: 0,
            failedPrecheckCount: 0,
            openIncidentsCount: 0,
            versionDistribution: [
              {
                product: '核心业务',
                serviceName: 'orders',
                version: '2.1.0',
                targetKind: 'host',
                instanceCount: 3,
                totalReplicas: 3,
              },
            ],
          },
        })
      }),
    )
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
    client.setQueryData(authKeys.me, { user: { id: 'u1', subjectType: 'user' } })
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: ['observe.metric:read', 'ops.record:read'],
    })

    const { container } = render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/console/env/lab/monitor/metrics']}>
          <Routes>
            <Route path="/console/env/:env/monitor/metrics" element={<MetricsPage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(await screen.findByText('查询 · 交付台账')).toBeTruthy()
    expect(await screen.findByText('主机')).toBeTruthy()
    expect(
      vi
        .mocked(fetch)
        .mock.calls.map(([path]) => String(path))
        .filter((url) => url.includes('/metrics/business')),
    ).toEqual([])
    const tables = container.querySelectorAll('[data-table-frame]')
    expect(tables.length).toBe(2)
    const routeHeaders = Array.from(tables[0].querySelectorAll('thead th')).map((th) =>
      th.textContent?.trim(),
    )
    expect(routeHeaders).toEqual(['接口路由', '调用量', '服务端错误', '平均耗时'])
    const versionHeaders = Array.from(tables[1].querySelectorAll('thead th')).map((th) =>
      th.textContent?.trim(),
    )
    expect(versionHeaders).toEqual(['服务', '版本', '部署形态', '实例数'])
  })

  it('切换环境立即中止慢请求、不跨环境残留旧遥测与版本分布，且晚到响应不污染新环境', async () => {
    const signals: AbortSignal[] = []
    const held: Array<() => void> = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, 'http://localhost')
        const env = url.pathname.includes('/env-b/') ? 'env-b' : 'env-a'
        if (
          env === 'env-a' &&
          (url.pathname.endsWith('/overview') || url.pathname.endsWith('/telemetry'))
        ) {
          if (init?.signal) signals.push(init.signal)
          return new Promise<Response>((resolve) => {
            held.push(() =>
              resolve(
                Response.json(
                  url.pathname.endsWith('/telemetry')
                    ? {
                        hours: 24,
                        timeline: [],
                        routes: [
                          {
                            route: 'GET /api/v1/environments/{project}/releases',
                            calls: 99,
                            clientErrors: 0,
                            serverErrors: 0,
                            averageMs: 12,
                            maxMs: 20,
                          },
                        ],
                      }
                    : {
                        nodes: 1,
                        online: 1,
                        days: [],
                        business: {
                          envId: 'env-a',
                          pendingExecutions: 2,
                          runningExecutions: 1,
                          maxPendingWaitSeconds: 10,
                          unconfirmedCount: 0,
                          manualInterventionCount: 0,
                          failedPrecheckCount: 0,
                          openIncidentsCount: 1,
                          versionDistribution: [
                            {
                              envId: 'env-a',
                              product: '甲产品',
                              serviceName: 'alpha-only-svc',
                              version: '1.0.0',
                              targetKind: 'host',
                              instanceCount: 2,
                              totalReplicas: 2,
                            },
                          ],
                        },
                      },
                ),
              ),
            )
          })
        }
        if (url.pathname.endsWith('/telemetry')) {
          return Response.json({ hours: 24, timeline: [], routes: [] })
        }
        return Response.json({
          nodes: 1,
          online: 1,
          days: [],
          business: {
            envId: 'env-b',
            pendingExecutions: 0,
            runningExecutions: 0,
            maxPendingWaitSeconds: 0,
            unconfirmedCount: 0,
            manualInterventionCount: 0,
            failedPrecheckCount: 0,
            openIncidentsCount: 0,
            versionDistribution: [
              {
                envId: 'env-b',
                product: '乙产品',
                serviceName: 'beta-svc',
                version: '2.0.0',
                targetKind: 'host',
                instanceCount: 2,
                totalReplicas: 2,
              },
              {
                envId: 'env-b',
                product: '乙产品',
                serviceName: 'beta-svc',
                version: '2.1.0',
                targetKind: 'container',
                instanceCount: 1,
                totalReplicas: 0,
              },
            ],
          },
        })
      }),
    )

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
    client.setQueryData(authKeys.me, { user: { id: 'u1', subjectType: 'user' } })
    client.setQueryData(authKeys.navigation('env-a'), {
      environmentId: 'env-a',
      permissions: ['observe.metric:read', 'ops.record:read'],
    })
    client.setQueryData(authKeys.navigation('env-b'), {
      environmentId: 'env-b',
      permissions: ['observe.metric:read', 'ops.record:read'],
    })

    const router = createMemoryRouter(
      [{ path: '/console/env/:env/monitor/metrics', element: <MetricsPage /> }],
      { initialEntries: ['/console/env/env-a/monitor/metrics'] },
    )
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )

    await waitFor(() => expect(held).toHaveLength(2))
    await act(async () => {
      await router.navigate('/console/env/env-b/monitor/metrics')
    })
    await waitFor(() => expect(signals.length).toBe(2))
    expect(signals.every((sig) => sig.aborted)).toBe(true)

    // 放行旧环境晚到响应，新环境仍只展示自身混合版本分布且无旧环境串染
    await act(async () => {
      held.forEach((release) => release())
    })
    expect(await screen.findByText('2.0.0')).toBeTruthy()
    expect(screen.getByText('2.1.0')).toBeTruthy()
    expect(screen.getByText('主机')).toBeTruthy()
    expect(screen.getByText('容器')).toBeTruthy()
    expect(screen.queryByText('alpha-only-svc')).toBeNull()
    expect(screen.queryByText('查询 · 发布记录')).toBeNull()
  })

  it('缺少 observe.metric:read 权限时不发起运行指标请求且展示无权限状态', async () => {
    const fetcher = vi.fn()
    vi.stubGlobal('fetch', fetcher)
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
    client.setQueryData(authKeys.me, { user: { id: 'u-ro', subjectType: 'user' } })
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: ['delivery.project:read'],
    })

    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/console/env/lab/monitor/metrics']}>
          <Routes>
            <Route path="/console/env/:env/monitor/metrics" element={<MetricsPage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(await screen.findByText(/没有权限|无权限/)).toBeTruthy()
    expect(fetcher).not.toHaveBeenCalled()
  })
})
