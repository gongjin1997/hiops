import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { recentDeployments } from '../recentDeployments'
import { HomePage } from '../pages/HomePage'

const env = 'lab',
  stackRead = 'deploy.record:read',
  projectRead = 'delivery.project:read'
const start = '2026-06-15T01:23:45.123456Z'
const sample = (id: string, startedAt = start) => ({
  id,
  name: '部署' + id,
  status: 'succeeded',
  kind: 'template' as const,
  startedAt,
  parameters: { key: 'private' },
})
const response = { envId: env, hasDeployments: true, items: [sample('a')] }
const rows = (...items: Parameters<typeof recentDeployments>[1]['items']) =>
  recentDeployments(env, { ...response, items }).rows
describe('最近部署摘要', () => {
  it('保留服务端微秒和同刻顺序、组合模板和执行状态，只缓存展示字段', () => {
    const first = sample('a', '2026-06-15T09:23:45.123457+08:00')
    const list = rows({ ...first, kind: 'run-group', status: 'failed' }, sample('z'), sample('b'))
    expect(list.map((i) => i.key)).toEqual(['stack:a', 'stack:z', 'stack:b'])
    expect(list[0]).toMatchObject({
      kind: '组合模板',
      label: '失败',
      tone: 'error',
      at: first.startedAt,
    })
    expect(JSON.stringify(list)).not.toContain('private')
  })
  it('同编号的堆栈和软件发布都保留，各自打开详情', () => {
    const list = rows(sample('a'), { ...sample('a'), kind: 'release', status: 'unconfirmed' })
    expect(list.map((r) => r.key)).toEqual(['stack:a', 'release:a'])
    expect(list[1].label).toBe('待核对')
    expect(list[1].to).toBe('/console/env/lab/apps/records/releases/a')
    expect(list[1].kind).toBe('软件发布')
  })
  it('八条结果的详情链接使用编码后的堆栈编号', () => {
    const list = rows(sample('id +#'), ...Array.from({ length: 7 }, (_, i) => sample('n' + i)))
    expect(list).toHaveLength(8)
    expect(list[0].to).toBe('/console/env/lab/apps/records/stacks/id%20%2B%23')
  })
  it.each([null, '', '0001-01-01T00:00:00Z', '2026-02-30T00:00:00Z', '2026-06-15', 'bad'])(
    '缺少可信时间 %s 时绝不以创建或结束时间代替',
    (at) => {
      const finished = { ...sample('a', at!), createdAt: start, finishedAt: start }
      expect(rows(finished)).toEqual([])
    },
  )
  it('空列表和没有可核实执行各自呈现', () => {
    for (const hasDeployments of [true, false]) {
      expect(recentDeployments(env, { envId: env, items: [], hasDeployments })).toEqual({
        rows: [],
        hasDeployments,
      })
    }
  })
  it.each([
    { envId: 'other' },
    { items: null! },
    { hasDeployments: false },
    { hasDeployments: undefined! },
    { items: Array.from({ length: 9 }, (_, i) => sample('n' + i)) },
  ])('拒绝跨环境、缺标记、超出约定上限或矛盾结果 %#', (patch) => {
    expect(() => recentDeployments(env, { ...response, ...patch })).toThrow(/最近部署数据/)
  })
  it('拒绝错误类型、重复堆栈以及与页面冲突的编号', () => {
    const other = { ...sample('other'), kind: 'job' } as unknown as ReturnType<typeof sample>
    expect(rows(other, sample('s'), sample('s')).map((r) => r.key)).toEqual(['stack:s'])
    expect(rows(...['new', 'App', 'run-groups', '..', 'a/b', ''].map((id) => sample(id)))).toEqual(
      [],
    )
  })
})

const endpoint = '/api/v1/environments/lab/deploy/recent-deployments'
const calls = () => vi.mocked(fetch).mock.calls.filter(([url]) => url === endpoint)
const deployment = () => screen.getByRole('tab', { name: '最近部署' })
function mount(permissions: string[], reply = () => Response.json(response)) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u' } })
  client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions })
  client.setQueryData(envKeys.list, [{ id: env }])
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => (url === endpoint ? reply() : Response.json({ items: [] }))),
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/console/env/lab/home']}>
          <Routes>
            <Route path="/console/env/:env/home" element={<HomePage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return client
}
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  const methods = vi.mocked(fetch)?.mock?.calls.map(([, i]) => i?.method) ?? []
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  expect(methods.every((m) => m === 'GET')).toBe(true)
})
describe('运维总览按环境授权', () => {
  it('工程默认可见，激活部署才读取，切回工程保留原入口', async () => {
    mount([projectRead, stackRead])
    expect(calls()).toHaveLength(0)
    expect(screen.getByRole('tab', { name: '最近的工程' }).getAttribute('aria-selected')).toBe(
      'true',
    )
    fireEvent.click(deployment())
    expect((await screen.findByRole('link', { name: '部署a' })).getAttribute('href')).toBe(
      '/console/env/lab/apps/records/stacks/a',
    )
    expect(screen.getByText('2026-06-15 09:23:45')).toBeTruthy()
    fireEvent.click(screen.getByRole('tab', { name: '最近的工程' }))
    expect(screen.queryByText('部署a')).toBeNull()
    expect(calls()).toHaveLength(1)
    expect(
      vi.mocked(fetch).mock.calls.some(([url]) => String(url).endsWith('/deploy/stacks')),
    ).toBe(false)
  })
  it.each([
    [false, '本环境还没有部署记录'],
    [true, '没有可核实开始时间的部署'],
  ] as const)('按可见堆栈呈现空状态 %s', async (hasDeployments, label) => {
    mount([stackRead, 'deploy.template:read', 'deploy.stack:execute'], () =>
      Response.json({ envId: env, hasDeployments, items: [] }),
    )
    await screen.findByText(label)
    expect(screen.queryByRole('link', { name: '准备基础环境' })?.getAttribute('href')).toBe(
      hasDeployments ? undefined : '/console/env/lab/apps/templates/software',
    )
    expect(screen.queryByRole('link', { name: '新建工程' })).toBeNull()
    expect(calls()).toHaveLength(1)
  })
  it('无权时不出现部署入口也不取数', () => {
    mount([projectRead])
    expect(screen.queryByText('最近部署')).toBeNull()
    expect(calls()).toHaveLength(0)
  })
  it('仅堆栈可读时直达，撤权清除行与链接', async () => {
    const client = mount([stackRead])
    await screen.findByText('部署a')
    act(() => {
      client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions: [] })
    })
    await waitFor(() => expect(screen.queryByText('部署a')).toBeNull())
    expect(screen.queryByText('部署记录')).toBeNull()
    expect(calls()).toHaveLength(1)
  })
  it('刷新回 403 时立即移除旧结果和详情入口', async () => {
    let allowed = true
    mount([stackRead], () =>
      allowed
        ? Response.json(response)
        : Response.json({ error: { message: '无权' } }, { status: 403 }),
    )
    await screen.findByText('部署a')
    allowed = false
    fireEvent.click(
      within(screen.getByRole('region', { name: '最近活动' })).getByRole('button', {
        name: '刷新',
      }),
    )
    await waitFor(() => expect(screen.queryByText('部署a')).toBeNull())
    expect(screen.queryByText('部署记录')).toBeNull()
    expect(calls()).toHaveLength(2)
  })

  it.each([
    {
      label: '1280 窄栏',
      narrow: true,
      wantWidths: ['', '96px', '92px', '100px', '196px'],
      maxTable: 635,
    },
    {
      label: '1920 宽栏',
      narrow: false,
      wantWidths: ['', '104px', '116px', '116px', '196px'],
      maxTable: 700,
    },
  ])(
    '最近部署五列按视口收口并完整展示开始时间（$label）',
    async ({ narrow, wantWidths, maxTable }) => {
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
        mount([projectRead, stackRead], () =>
          Response.json({
            ...response,
            items: [
              {
                ...sample('a', '2026-12-15T08:12:42.917234Z'),
                serviceName: 'redis-cluster',
                kind: 'run-group',
              },
            ],
          }),
        )
        fireEvent.click(deployment())
        expect(await screen.findByText('2026-12-15 16:12:42')).toBeTruthy()
        expect(screen.getByText('组合模板')).toBeTruthy()
        const region = screen.getByRole('region', { name: '最近活动' })
        const cols = Array.from(region.querySelectorAll('[data-table-scroll] colgroup col')).map(
          (c) => (c as HTMLElement).style.width,
        )
        expect(cols).toEqual(wantWidths)
        const bodyTable = region.querySelector('[data-table-scroll] table') as HTMLElement | null
        expect(parseFloat(bodyTable!.style.minWidth)).toBeLessThanOrEqual(maxTable)
      } finally {
        window.matchMedia = origMatchMedia
      }
    },
  )
})
