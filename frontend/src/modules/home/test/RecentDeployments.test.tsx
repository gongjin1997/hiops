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
  stackRead = 'deploy.stack:read',
  projectRead = 'delivery.project:read'
const start = '2026-06-15T01:23:45.123456Z'
const sample = (id: string, startedAt: string | null = start) => ({
  id,
  name: '部署' + id,
  executionRunId: 'run' + id,
  createdAt: '2026-12-01T00:00:00Z',
  status: 'succeeded',
  parameters: { key: 'private' },
  run: {
    id: 'run' + id,
    envId: env,
    kind: 'template',
    name: '执行',
    createdAt: '2026-10-09T11:30:00Z',
    startedAt,
    status: 'running',
  },
})
const rows = (...items: Parameters<typeof recentDeployments>[1]['items']) =>
  recentDeployments(env, { items }).rows
describe('最近部署按实际执行排序', () => {
  it('按开始时间与微秒排序，包含运行组，状态与堆栈相同，只留下展示字段', () => {
    const first = sample('a', '2026-06-15T09:23:45.123457+08:00')
    const list = rows(sample('z'), {
      ...first,
      createdAt: '2026-01-01T00:00:00Z',
      runGroupId: 'group',
      status: 'failed',
    })
    expect(list.map((i) => i.key)).toEqual(['a', 'z'])
    expect(list[0]).toMatchObject({
      kind: '运行组堆栈',
      label: '失败',
      tone: 'error',
      at: first.run.startedAt,
    })
    expect(JSON.stringify(list)).not.toContain('private')
  })
  it('先排序再截取 8 条，链接用堆栈编号并编码', () => {
    const list = rows(
      ...Array.from({ length: 10 }, (_, i) => sample('n' + i, '2026-01-02T00:00:0' + i + 'Z')),
      sample('id +#'),
    )
    expect(list).toHaveLength(8)
    expect(list[0].to).toBe('/console/env/lab/apps/stacks/id%20%2B%23')
    expect(list.at(-1)?.key).toBe('n3')
  })
  it.each([null, '', '0001-01-01T00:00:00Z', '2026-02-30T00:00:00Z', '2026-06-15', 'bad'])(
    '缺少可信时间 %s 时绝不以创建或结束时间代替',
    (at) => {
      const stack = sample('a', at)
      const finished = { ...stack, run: { ...stack.run, finishedAt: start } }
      expect(rows(finished)).toEqual([])
    },
  )
  it('空列表、无法确认和失败各自呈现', () => {
    expect(recentDeployments(env, { items: [] })).toEqual({ rows: [], hasStacks: false })
    expect(recentDeployments(env, { items: [{ ...sample('a'), run: undefined }] })).toEqual({
      rows: [],
      hasStacks: true,
    })
    expect(() => recentDeployments(env, { items: null! })).toThrow(/部署堆栈列表/)
  })
  it('拒绝跨环境、错配执行、其他类型以及与页面冲突的编号', () => {
    const s = sample('s')
    expect(
      rows(
        { ...s, envId: 'b' },
        { ...s, run: { ...s.run, envId: 'b' } },
        { ...s, executionRunId: 'bad' },
        { ...s, run: { ...s.run, kind: 'job' } },
        ...['new', 'App', 'run-groups', '..', 'a/b', ''].map((id) => sample(id)),
      ),
    ).toEqual([])
  })
})

const endpoint = '/api/v1/environments/lab/deploy/stacks'
const calls = () => vi.mocked(fetch).mock.calls.filter(([url]) => url === endpoint)
const deployment = () => screen.getByRole('tab', { name: '最近部署' })
function mount(permissions: string[], reply = () => Response.json({ items: [sample('a')] })) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u' } })
  client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions })
  client.setQueryData(envKeys.list, [{ id: env, appId: 'app' }])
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
      '/console/env/lab/apps/stacks/a',
    )
    expect(screen.getByText('2026-06-15 09:23:45')).toBeTruthy()
    fireEvent.click(screen.getByRole('tab', { name: '最近的工程' }))
    expect(screen.queryByText('部署a')).toBeNull()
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
    expect(screen.queryByText('部署堆栈')).toBeNull()
    expect(calls()).toHaveLength(1)
  })
  it('刷新回 403 时立即移除旧结果和详情入口', async () => {
    let allowed = true
    mount([stackRead], () =>
      allowed
        ? Response.json({ items: [sample('a')] })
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
    expect(screen.queryByText('部署堆栈')).toBeNull()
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
            items: [
              {
                ...sample('a', '2026-12-15T08:12:42.917234Z'),
                serviceName: 'redis-cluster',
                runGroupId: 'rg-1',
              },
            ],
          }),
        )
        fireEvent.click(deployment())
        expect(await screen.findByText('2026-12-15 16:12:42')).toBeTruthy()
        expect(screen.getByText('运行组堆栈')).toBeTruthy()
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
