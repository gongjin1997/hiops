import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { HostAssetView } from '@/api/schema'
import { evidence, summarize, type HomeIncident } from '@/lib/overview/health'
import { inProgress, readPrecheckProjects } from '@/lib/overview/projects'
import { projectStageProgress } from '@/lib/overview/projectStage'
import { HomePage } from '../pages/HomePage'
import { Component } from '../routes'

const host = (id: string, online: boolean): HostAssetView => ({
  labels: {},
  locationManual: false,
  topologyManual: false,
  revision: 1,
  id,
  hostName: id,
  address: '192.0.2.1',
  lifecycleStatus: 'active',
  nodeId: id,
  nodeOnline: online,
})
const incident = (sourceId: string, state: string, sourceResolvedAt?: string): HomeIncident => ({
  id: 1,
  kind: 'node',
  sourceId,
  state,
  sourceResolvedAt,
  name: sourceId,
  lastSeen: '',
})
const project = (id: string, envId = 'a') => ({
  id,
  envId,
  name: id,
  status: 'running',
  scenario: 'deploy',
  updatedAt: '',
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('进行中与停止、待调测、待验收及调测失败分开', () => {
  expect(
    [
      'running',
      'stopped',
      'failed',
      'verifying',
      'verify_failed',
      'planned',
      'draft',
      'pending_verification',
      'pending_acceptance',
      'accepted',
      'abandoned',
    ].filter(inProgress),
  ).toEqual(['running', 'verifying'])
})

it('预检匹配的同名工程按编号和完整游标逐页读回', async () => {
  const nextCursor = '+a/b?c=1'
  const fetcher = vi.fn(async (url: string) => {
    const params = new URL(url, 'https://fixture.invalid').searchParams
    expect(params.get('precheckId')).toBe('run+1')
    const cursor = params.get('cursor')
    if (cursor) expect(cursor).toBe(nextCursor)
    return Response.json({
      items: [{ ...project(cursor ? '2' : '1'), name: 'same' }],
      nextCursor: cursor ? undefined : nextCursor,
    })
  })
  vi.stubGlobal('fetch', fetcher)
  const rows = await readPrecheckProjects('a', 'run+1', new AbortController().signal, () => true)
  expect(rows.map((x) => x.id)).toEqual(['1', '2'])
  expect(fetcher).toHaveBeenCalledTimes(2)
})
it.each([
  { items: [project('1')] },
  { items: [project('2', 'b')] },
  { items: [project('2')], nextCursor: 'a' },
  { items: [], nextCursor: 'b' },
  { items: null },
  { items: [project('')] },
])('错误续页不返回部分预检候选 %#', async (page) => {
  const fn = vi
    .fn()
    .mockResolvedValueOnce(Response.json({ items: [project('1')], nextCursor: 'a' }))
    .mockResolvedValueOnce(Response.json(page))
  vi.stubGlobal('fetch', fn)
  await expect(
    readPrecheckProjects('a', 'run+1', new AbortController().signal, () => true),
  ).rejects.toThrow()
  expect(fn).toHaveBeenCalledTimes(2)
})

it('在线、有告警、失联和未接入分别判定', () => {
  const classify = evidence([
    incident('lost', 'acknowledged'),
    incident('online', 'closed'),
    incident('resolved', 'closed', '2026-12-12T00:00:00Z'),
  ])
  const plain = { ...host('plain', false), nodeId: undefined }
  const data = summarize(
    [host('lost', false), host('down', false), host('online', true), host('resolved', true), plain],
    classify,
  )
  expect(data.counts).toEqual({ ok: 1, warn: 1, err: 2, idle: 1, unknown: 0 })
  expect(data.abnormal).toBe(3)
  expect(classify(host('lost', false)).why).not.toBe(classify(host('down', false)).why)
  expect(evidence()(host('down', false)).state).toBe('err')
})
it('读不到告警时写未确认；有多少条恢复了的都不影响判断', () => {
  const row = host('online', true)
  const capped = Array.from({ length: 300 }, (_, i) => incident(String(i), 'resolved'))
  expect(evidence()(row).state).toBe('unknown')
  expect(evidence(capped)(row).state).toBe('ok')
  capped[0] = incident('online', 'closed')
  expect(evidence(capped)(row).state).toBe('warn')
})

it.each(['权限', '环境', '身份', '错属'])(
  '切换%s中断请求，迟回的工程摘要不能进入新范围',
  async (kind) => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    const nav = (
      environmentId: string,
      permissions = ['cmdb.asset:read', 'delivery.project:read'],
    ) => ({ environmentId, permissions })
    client.setQueryData(authKeys.me, { user: { id: 'u' } })
    client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
    client.setQueryData(envKeys.list, [{ id: 'a' }, { id: 'b' }])
    for (const id of ['a', 'b']) client.setQueryData(authKeys.navigation(id), nav(id))
    let changed = false
    const held: Array<() => void> = []
    const signals: AbortSignal[] = []
    const requests: string[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string, init: RequestInit) => {
        requests.push(url)
        const env = url.includes('/b/') ? 'b' : 'a'
        expect(init.method).toBe('GET')
        const data = (key: string) =>
          Response.json(
            url.endsWith('/hosts')
              ? { items: [host(key, false)], total: 1 }
              : { items: [project(key, env)], total: 1, active: 1, stopped: 0 },
          )
        if (changed) return data('fresh')
        signals.push(init.signal!)
        return new Promise<Response>((resolve) => held.push(() => resolve(data('late'))))
      }),
    )
    const router = createMemoryRouter([{ path: '/console/env/:env/home', element: <HomePage /> }], {
      initialEntries: ['/console/env/a/home'],
    })
    const style = window.getComputedStyle.bind(window)
    vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
    render(
      <TestShell>
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TestShell>,
    )
    await waitFor(() => expect(held).toHaveLength(2))
    expect(
      requests.map((url) => new URL(url, location.origin).pathname.split('/').pop()).sort(),
    ).toEqual(['hosts', 'project-overview'])
    changed = true
    await act(async () => {
      if (kind === '环境') await router.navigate('/console/env/b/home')
      else if (kind === '身份') client.setQueryData(authKeys.me, { user: { id: 'u2' } })
      else client.setQueryData(authKeys.navigation('a'), kind === '权限' ? nav('a', []) : nav('b'))
    })
    await waitFor(() => expect(signals.every((s) => s.aborted)).toBe(true))
    await act(async () => held.forEach((release) => release()))
    if (kind === '身份' || kind === '环境') {
      expect(await screen.findByText('fresh')).toBeTruthy()
      expect(await screen.findByRole('gridcell', { name: /fresh/ })).toBeTruthy()
    } else expect(requests).toHaveLength(2)
    expect(requests.some((url) => url.includes('/delivery/scenarios'))).toBe(false)
    expect(screen.queryByText('late')).toBeNull()
    expect(screen.queryByRole('gridcell', { name: /late/ })).toBeNull()
    expect(requests.some((url) => url.includes('cursor='))).toBe(false)
  },
)

it('空环境从总览直达基础软件或交付工程，权限变化时收回对应入口', async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(envKeys.list, [{ id: 'a', name: '甲区' }])
  const access = (...permissions: string[]) => {
    client.setQueryData(authKeys.navigation('a'), {
      environmentId: 'a',
      permissions: ['delivery.project:read', 'delivery.project:write', ...permissions],
    })
  }
  access('deploy.template:read', 'deploy.stack:execute')
  const requests: string[] = []
  vi.stubGlobal('fetch', async (url: string) => {
    requests.push(url)
    return Response.json({ items: [], total: 0, active: 0, stopped: 0 })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/home/*', element: <Component /> }],
    { initialEntries: ['/console/env/a/home'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  const prepare = await screen.findByRole('link', { name: '准备基础环境' })
  expect(prepare.getAttribute('href')).toBe('/console/env/a/apps/templates/software')
  expect(screen.getByRole('link', { name: '新建工程' }).getAttribute('href')).toBe(
    '/console/env/a/delivery/projects/new',
  )
  expect(requests).toEqual(['/api/v1/environments/a/delivery/project-overview'])
  act(() => access('deploy.template:read'))
  await waitFor(() => expect(screen.queryByRole('link', { name: '准备基础环境' })).toBeNull())
  expect(screen.getByRole('link', { name: '新建工程' })).toBeTruthy()
  expect(new Set(requests).size).toBe(1)
})

it('运维总览直接是统计卡和两列卡片：没有视图页签，平台管理员也不读跨环境指标（页面设计「运维总览」）', async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(envKeys.list, [{ id: 'a', name: '甲区' }])
  client.setQueryData(authKeys.navigation('a'), {
    environmentId: 'a',
    permissions: ['observe.metric:read', 'delivery.project:read', 'cmdb.asset:read'],
    platformPermissions: ['system.environment:read'],
  })
  const requests: string[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      requests.push(url)
      if (url.endsWith('/delivery/project-overview'))
        return Response.json({ items: [], total: 0, active: 0, stopped: 0 })
      if (url.includes('/overview?days=14'))
        return Response.json({ days: [], business: { envId: 'a' } })
      return Response.json(
        url.includes('/hosts')
          ? { items: [], total: 0 }
          : url.includes('/incidents?')
            ? []
            : { items: [] },
      )
    }),
  )
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/home/*', element: <Component /> }],
    { initialEntries: ['/console/env/a/home'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  expect(await screen.findByText('进行中的工程')).toBeTruthy()
  for (const name of ['运行概况', '本环境版本分布', '跨环境版本分布'])
    expect(screen.queryByRole('tab', { name })).toBeNull()
  await waitFor(() => expect(requests.length).toBeGreaterThan(0))
  await waitFor(() =>
    expect(requests.filter((url) => url.includes('/overview?days=14'))).toHaveLength(1),
  )
  expect(requests.some((url) => url.includes('/metrics/business'))).toBe(false)
  // 健康状态和待处理的数都只要没有恢复的，不和历史告警抢 300 条的名额
  const feeds = () =>
    requests.filter((url) => url.includes('/incidents')).map((u) => u.split('?')[1])
  await waitFor(() => expect(feeds().sort()).toEqual(['state=open', 'state=unresolved&kind=node']))
})

it.each([
  { label: '1280 窄栏', narrow: true },
  { label: '1920 宽栏', narrow: false },
])(
  '最近的工程时间列使用 TIME_WIDTH 完整展示跨日历史时间且保留今昨相对时间（$label）',
  async ({ narrow }) => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-12-18T02:00:00Z')) // 2026-12-18 10:00:00 Asia/Shanghai
    const origMatchMedia = window.matchMedia
    window.matchMedia = vi.fn((query: string) => ({
      matches: query === '(max-width: 1359px)' ? narrow : false,
      media: query,
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(),
    })) as unknown as typeof window.matchMedia
    try {
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Infinity } },
      })
      client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
      client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
      client.setQueryData(envKeys.list, [{ id: 'a', name: '甲区' }])
      client.setQueryData(authKeys.navigation('a'), {
        environmentId: 'a',
        permissions: ['delivery.project:read'],
      })
      const rows = [
        {
          id: 'p-today',
          envId: 'a',
          name: '今天扩容工程',
          scenario: 'scaleOut',
          scenarioLabel: '规格扩容',
          stageCount: 4,
          stageNumber: 3,
          stageLabel: '执行与调测',
          status: 'running',
          updatedAt: '2026-12-18T01:45:00Z',
        },
        {
          id: 'p-yday',
          envId: 'a',
          name: '昨天升级工程',
          scenario: 'upgrade',
          scenarioLabel: '补丁升级',
          stageCount: 4,
          stageNumber: 4,
          stageLabel: '验收',
          status: 'pending_acceptance',
          updatedAt: '2026-12-17T10:30:00Z',
        },
        {
          id: 'p-old',
          envId: 'a',
          name: '历史部署工程',
          scenario: 'deploy',
          scenarioLabel: '版本部署',
          stageCount: 4,
          stageNumber: 3,
          stageLabel: '部署与调测',
          status: 'verify_failed',
          updatedAt: '2026-12-15T08:24:11Z',
        },
      ]
      vi.stubGlobal(
        'fetch',
        vi.fn(async (url: string) =>
          Response.json(
            url.endsWith('/delivery/project-overview')
              ? { items: rows, total: rows.length, active: 0, stopped: 0 }
              : { items: [] },
          ),
        ),
      )
      const router = createMemoryRouter(
        [{ path: '/console/env/:env/home', element: <HomePage /> }],
        { initialEntries: ['/console/env/a/home'] },
      )
      const { container } = render(
        <TestShell>
          <QueryClientProvider client={client}>
            <RouterProvider router={router} />
          </QueryClientProvider>
        </TestShell>,
      )
      expect(await screen.findByText('15 分钟前')).toBeTruthy()
      expect(screen.getByText('昨天 18:30')).toBeTruthy()
      expect(screen.getByText('2026-12-15 16:24:11')).toBeTruthy()

      const cols = Array.from(container.querySelectorAll('[data-table-scroll] colgroup col')).map(
        (c) => (c as HTMLElement).style.width,
      )
      // 末列是时间列 188 加外侧留白 8；首列弹性，最小总宽不超过左栏（1200 宽时 572，1366 宽时 677），不横滚
      // 窄栏收起“场景”，宽度让给工程名称
      expect(cols).toEqual(
        narrow ? ['', '144px', '100px', '196px'] : ['', '96px', '144px', '108px', '196px'],
      )
      expect(screen.queryByRole('columnheader', { name: '场景' }) === null).toBe(narrow)
      const bodyTable = container.querySelector('[data-table-scroll] table') as HTMLElement | null
      expect(parseFloat(bodyTable!.style.minWidth)).toBeLessThanOrEqual(narrow ? 572 : 677)
    } finally {
      window.matchMedia = origMatchMedia
      vi.useRealTimers()
    }
  },
)

it.each([
  [4, 1, 'draft', 0, false, false],
  [4, 2, 'planned', 1, false, false],
  [4, 3, 'running', 2, false, false],
  [4, 3, 'stopped', 2, false, false],
  [4, 3, 'failed', 2, true, false],
  [4, 3, 'verify_failed', 2, true, false],
  [4, 3, 'pending_verification', 2, false, false],
  [4, 4, 'pending_acceptance', 3, false, false],
  [4, 4, 'accepted', 4, false, true],
  [3, 2, 'planned', 1, false, false],
  [3, 2, 'verify_failed', 1, true, false],
  [4, 2, 'abandoned', 1, false, false],
] as const)(
  '总阶段数 %i，当前第 %i 阶段，状态 %s',
  (stageCount, stageNumber, status, done, failed, allOk) => {
    const stageLabel = '服务部署'
    expect(projectStageProgress({ stageCount, stageNumber, status, stageLabel })).toEqual({
      total: stageCount,
      stage: stageLabel,
      done,
      failed,
      allOk,
    })
  },
)

it('首页最近工程按更新时间排首位、展示真实阶段进度，主机按业务节点分组，退役的不算', async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(envKeys.list, [{ id: 'a', name: '甲区' }])
  client.setQueryData(authKeys.navigation('a'), {
    environmentId: 'a',
    permissions: ['delivery.project:read', 'cmdb.asset:read', 'observe.metric:read'],
  })
  const projects = [
    ...Array.from({ length: 9 }, (_, i) => ({
      id: `proj-new-0${9 - i}`,
      envId: 'a',
      name: `较新创建工程-${9 - i}`,
      scenario: 'deploy',
      scenarioLabel: '版本部署',
      stageCount: 4,
      stageNumber: 2,
      stageLabel: '部署前准备',
      status: 'planned',
      currentStep: 'prepare',
      updatedAt: `2026-12-18T0${9 - i}:00:00Z`,
    })),
    {
      id: 'proj-old-hot',
      envId: 'a',
      name: '最旧创建最新更新工程',
      scenario: 'deploy',
      scenarioLabel: '版本部署',
      stageCount: 4,
      stageNumber: 3,
      stageLabel: '部署与调测',
      status: 'stopped',
      currentStep: 'deploy_run',
      updatedAt: '2026-12-20T01:00:00Z',
    },
  ]
  const hosts = Array.from({ length: 1002 }, (_, i) => ({
    ...host(`h-${i}`, true),
    ...(i === 1001 && { lifecycleStatus: 'retired' }),
    topologyNodeName: i < 600 ? '交易模块' : '账务模块',
  }))
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      if (url.endsWith('/delivery/project-overview'))
        return Response.json({
          items: [projects[9], ...projects.slice(0, 7)],
          total: 221,
          active: 11,
          stopped: 7,
        })
      if (url.includes('/hosts')) return Response.json({ items: hosts, total: hosts.length })
      if (url.includes('/incidents?')) return Response.json([])
      if (url.includes('/overview/attention'))
        return Response.json({
          envId: 'a',
          total: 0,
          countsByType: {
            manifest_revision: 0,
            manual_removal: 0,
            workflow_checkpoint: 0,
            precheck_expired: 0,
          },
          items: [],
          nextCursor: '',
        })
      return Response.json({ items: [] })
    }),
  )
  const router = createMemoryRouter([{ path: '/console/env/:env/home', element: <HomePage /> }], {
    initialEntries: ['/console/env/a/home'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  const firstLink = await screen.findByRole('link', { name: '最旧创建最新更新工程' })
  expect(firstLink.getAttribute('href')).toBe('/console/env/a/delivery/projects/proj-old-hot')
  expect(screen.getByText('已停止 7 · 共 221 个')).toBeTruthy()
  expect(screen.getByText('11')).toBeTruthy()
  expect(
    vi
      .mocked(fetch)
      .mock.calls.map(([url]) => String(url))
      .filter((u) => u.includes('/delivery/')),
  ).toEqual(['/api/v1/environments/a/delivery/project-overview'])
  expect(screen.getByRole('img', { name: '第 3 阶段，共 4 阶段：部署与调测' })).toBeTruthy()
  expect(
    vi.mocked(fetch).mock.calls.some(([url]) => String(url).includes('/delivery/scenarios')),
  ).toBe(false)
  expect(await screen.findByText('1,001 台，按业务节点分组')).toBeTruthy()
  expect(screen.getByText('交易模块')).toBeTruthy()
  expect(screen.getByText('账务模块')).toBeTruthy()
})
