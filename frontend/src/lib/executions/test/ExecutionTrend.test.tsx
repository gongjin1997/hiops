import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from '@/lib/router'
import { msg } from '@/i18n'
import { RunsPage } from '@/modules/ops/pages/RunsPage'
import { authKeys } from '@/lib/auth'
import { HomePage } from '@/modules/home/pages/HomePage'
import { MetricsPage } from '@/modules/monitor/pages/MetricsPage'
import { executionTrend, useExecutionOverview, type OverviewDay } from '../overview'

const days = Array.from({ length: 14 }, (_, i) => ({
  day: i < 9 ? '2024-02-' + (21 + i) : '2024-03-0' + (i - 8),
  total: i === 6 || i === 7 ? 2 : i === 13 ? 1 : 0,
  failed: i === 6 ? 2 : i === 7 ? 1 : 0,
  done: i === 7 || i === 13 ? 1 : 0,
}))
const list = '/console/env/lab/ops/runs'
const failed = list + '?from=2024-02-28&to=2024-03-05&status=failed'
// 运行指标一行放六张卡，标签省去“近”
const tile = /^近? ?7 天失败执行$/

function Location() {
  const location = useLocation()
  return <output>{location.pathname + location.search}</output>
}

function mount(page: string, data: OverviewDay[], allow = true) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  const permissions = ['observe.metric:read', ...(allow ? ['ops.record:read'] : [])]
  // 首页只在导航数据属于当前环境、且有登录用户时展示（4a74ceb7）。
  client.setQueryData(authKeys.me, { user: { id: 'owner', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions })
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) =>
      Response.json(
        url.includes('/overview')
          ? { days: data, total: 500, active: 99, business: { envId: 'lab' } }
          : { items: [] },
      ),
    ),
  )
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/console/env/lab/' + page + '?status=failed']}>
        <Routes>
          <Route path="/console/env/:env/home" element={<HomePage />} />
          <Route path="/console/env/:env/monitor/metrics" element={<MetricsPage />} />
          <Route path={list} element={<Location />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  // jsdom 核对表格及卡片，SVG 的渲染、命中和焦点在四档真实浏览器视口中验证。
  if (page === 'monitor/metrics') fireEvent.click(screen.getByText('数据表'))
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

describe.each(['home', 'monitor/metrics'])('%s 按总览现场日期下钻', (page) => {
  it('跨闰日取最后七天，键盘打开同环境失败明细', async () => {
    mount(page, days)
    await waitFor(() =>
      expect(screen.getByText(tile).closest('a')?.getAttribute('href')).toBe(failed),
    )
    const link = screen.getByText(tile).closest('a')!
    expect(link.textContent).toContain('较前 7 天减少 1 次')
    link.focus()
    await userEvent.keyboard('{Enter}')
    expect(screen.getByText(failed)).toBeTruthy()
  })
  it('完整的零值与缺失的失败字段各自处理', async () => {
    mount(
      page,
      days.map((d) => ({ ...d, total: 0, failed: 0, done: 0 })),
    )
    await screen.findByText('与前 7 天持平')
    expect(screen.getByText(tile).closest('a')?.getAttribute('href')).toBe(failed)
    expect(document.querySelectorAll('a[href*="from="]')).toHaveLength(1)
    cleanup()
    mount(
      page,
      days.map((d) => ({ ...d, total: 0, failed: undefined, done: 0 })),
    )
    await screen.findByText('近 14 天暂无执行记录')
    expect(screen.getByText(tile).closest('[data-stat]')?.textContent).toContain('—')
    expect(screen.getByText(tile).closest('a')).toBeNull()
    expect(screen.queryByText('与前 7 天持平')).toBeNull()
  })
  it('不足七日或无执行记录权限不创建失败链接', async () => {
    mount(page, days.slice(-3))
    await waitFor(() => expect(screen.getByText(tile).closest('a')).toBeNull())
    cleanup()
    mount(page, days, false)
    await screen.findByText('较前 7 天减少 1 次')
    expect(document.querySelector('a[href*="/ops/runs"]')).toBeNull()
  })
})

it('首页非空日期各有入口，空格打开成功当天且不继承失败筛选', async () => {
  mount('home', days)
  await screen.findByText('共 5 次，成功 2 次')
  const links = document.querySelectorAll<HTMLAnchorElement>(
    'a[href*="from="]:not([href*="status="])',
  )
  expect(links).toHaveLength(3)
  links[2].focus()
  await userEvent.keyboard(' ')
  expect(screen.getByText(list + '?from=2024-03-05&to=2024-03-05')).toBeTruthy()
})

it.each(['home', 'monitor/metrics'])('%s 日期断档不合成完整的 7 天', async (page) => {
  mount(
    page,
    days.filter((_, i) => i !== 9),
  )
  await waitFor(() =>
    expect(screen.getByText(tile).closest('[data-stat]')?.textContent).toContain('—'),
  )
  expect(screen.getByText(tile).closest('a')).toBeNull()
  expect(screen.queryByText('与前 7 天持平')).toBeNull()
})

it.each(['home', 'monitor/metrics'])(
  '%s 只缺前周失败数仍能进入最近七天，隐藏对比',
  async (page) => {
    mount(
      page,
      days.map((d, i) => (i ? d : { ...d, failed: undefined })),
    )
    await waitFor(() =>
      expect(screen.getByText(tile).closest('a')?.getAttribute('href')).toBe(failed),
    )
    expect(screen.queryByText(/前 7 天/)).toBeNull()
  },
)

it('首页和空态一致使用执行口径', () => {
  expect(msg.home.stats.failed7d).toBe('近 7 天失败执行')
  expect(msg.home.trend.title).toBe('近 14 天执行次数')
  expect(msg.home.trend.emptyTitle).toBe('近 14 天暂无执行记录')
})

it('标签不做瞬时换算，跳过、重复、倒序和无效日均拒绝', () => {
  for (const day of ['2024-02-30', '2024-02-28', '2024-02-27', '2024-02-29T00:00:00Z']) {
    expect(executionTrend(days.map((d, i) => (i === 8 ? { ...d, day } : d))).days).toEqual([])
  }
})

function drill(page: string, control = { zone: 'America/New_York' }) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const permissions = ['observe.metric:read', 'ops.record:read']
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'America/New_York' } })
  client.setQueryData(authKeys.me, { user: { id: 'owner', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions })
  const overview: URL[] = []
  const executions: URL[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (path: string) => {
      const url = new URL(path, 'http://localhost')
      if (url.pathname === '/api/v1/bootstrap')
        return Response.json({ site: { timezone: control.zone } })
      if (url.pathname.endsWith('/overview')) {
        overview.push(url)
        const start = control.zone === 'America/New_York' ? 1 : 2
        return Response.json({
          timezone: control.zone,
          business: { envId: 'lab' },
          nodes: 0,
          online: 0,
          days: Array.from({ length: 14 }, (_, i) => ({
            day: '2024-03-' + String(i + start).padStart(2, '0'),
            total: 1,
            done: 0,
            failed: 1,
          })),
        })
      }
      // 首页“待我处理”另有一条无日期的执行请求。
      if (
        url.pathname.endsWith('/executions') &&
        url.searchParams.get('status') !== 'unconfirmed,manual_intervention'
      )
        executions.push(url)
      return Response.json({ items: [], total: 0 })
    }),
  )
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/console/env/lab/' + page]}>
        <Routes>
          <Route path="/console/env/:env/home" element={<HomePage />} />
          <Route path="/console/env/:env/monitor/metrics" element={<MetricsPage />} />
          <Route path="/console/env/:env/ops/runs" element={<RunsPage />} />
        </Routes>
        <Location />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  if (page === 'monitor/metrics') fireEvent.click(screen.getByText('数据表'))
  return { client, overview, executions }
}

it.each(['home', 'monitor/metrics'])(
  '%s 七日失败跳转真实列表，跨夏令时保持首尾日期和状态',
  async (page) => {
    const { overview, executions } = drill(page)
    const url = list + '?from=2024-03-08&to=2024-03-14&status=failed'
    await waitFor(() => expect(screen.getByText(tile).closest('a')?.getAttribute('href')).toBe(url))
    expect(overview.map((x) => x.search)).toEqual(['?days=14'])
    fireEvent.click(screen.getByText(tile))
    await screen.findByText(url)
    await waitFor(() => expect(executions).toHaveLength(1))
    expect(executions[0].pathname).toBe('/api/v1/environments/lab/executions')
    expect(Object.fromEntries(executions[0].searchParams)).toEqual({
      status: 'failed',
      from: '2024-03-08T05:00:00.000Z',
      to: '2024-03-15T03:59:59.999999999Z',
      limit: '20',
      offset: '0',
    })
  },
)

it('单日柱进入执行列表按现场 23 小时日查询', async () => {
  const { executions } = drill('home')
  const url = list + '?from=2024-03-10&to=2024-03-10'
  await screen.findByText('共 14 次，成功 0 次')
  fireEvent.click(document.querySelector('a[href="' + url + '"]')!)
  await screen.findByText(url)
  await waitFor(() => expect(executions).toHaveLength(1))
  expect(Object.fromEntries(executions[0].searchParams)).toEqual({
    from: '2024-03-10T05:00:00.000Z',
    to: '2024-03-11T03:59:59.999999999Z',
    limit: '20',
    offset: '0',
  })
})

it('现场变化即使在缓存有效期内也重新读取日历，不能拿旧日期跳转', async () => {
  const setting = { zone: 'America/New_York' }
  const { client, overview, executions } = drill('home', setting)
  await screen.findByText('共 14 次，成功 0 次')
  setting.zone = 'Asia/Shanghai'
  await act(async () => {
    client.setQueryData(authKeys.bootstrap, { site: { timezone: setting.zone } })
  })
  const url = list + '?from=2024-03-09&to=2024-03-15&status=failed'
  await waitFor(() => expect(screen.getByText(tile).closest('a')?.getAttribute('href')).toBe(url))
  expect(overview.map((x) => x.search)).toEqual(['?days=14', '?days=14'])
  expect(document.querySelector('a[href*="from=2024-03-01"]')).toBeNull()
  fireEvent.click(screen.getByText(tile))
  await waitFor(() =>
    expect(executions[0]?.searchParams.get('from')).toBe('2024-03-08T16:00:00.000Z'),
  )
})

it('总览先检测到现场变化时刷新配置，旧时区查询不会取得新数据', async () => {
  const { client, overview } = drill('home', { zone: 'Asia/Shanghai' })
  await screen.findByText('共 14 次，成功 0 次')
  expect(overview).toHaveLength(2)
  expect(
    client.getQueriesData({ queryKey: ['lab', 'overview', 14, 'America/New_York'] }),
  ).toHaveLength(0)
  expect(
    client.getQueriesData({ queryKey: ['lab', 'overview', 14, 'Asia/Shanghai'] }),
  ).toHaveLength(1)
})

it('切换环境时撤销前一环境未完成的总览请求，响应不能串用', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.bootstrap, { site: {} })
  let resolveOld!: (response: Response) => void
  let aborted = false
  vi.stubGlobal(
    'fetch',
    vi.fn(async (path: string, opts: RequestInit) => {
      if (path.endsWith('/lab/overview?days=14')) {
        opts.signal?.addEventListener('abort', () => {
          aborted = true
        })
        return new Promise<Response>((resolve) => {
          resolveOld = resolve
        })
      }
      if (path.endsWith('/next/overview?days=14'))
        return Response.json({
          timezone: 'Asia/Shanghai',
          days: days.slice(-7),
          business: { envId: 'next' },
        })
      throw new Error(path)
    }),
  )
  const { result, rerender } = renderHook(
    (env: string) => useExecutionOverview(env, true, 'reader'),
    {
      initialProps: 'lab',
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    },
  )
  await waitFor(() => expect(resolveOld).toBeDefined())
  rerender('next')
  await waitFor(() => expect(result.current.data?.days).toHaveLength(7))
  expect(aborted).toBe(true)
  await act(async () => {
    resolveOld(Response.json({ days, business: { envId: 'lab' } }))
  })
  expect(result.current.data?.days).toEqual(days.slice(-7))
  expect(client.getQueryData(['lab', 'overview', 14, 'Asia/Shanghai', 'reader'])).toBeUndefined()
})

it('后端仍返回旧时区且刷新现场设置未变化时禁止错误跳转', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  vi.stubGlobal(
    'fetch',
    vi.fn(async (path: string) =>
      Response.json(
        path === '/api/v1/bootstrap'
          ? { site: { timezone: 'Asia/Shanghai' } }
          : { timezone: 'UTC', days },
      ),
    ),
  )
  const { result } = renderHook(() => useExecutionOverview('lab', true, 'reader'), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  })
  await waitFor(() => expect(result.current.error?.message).toBe(msg.common.siteTimeChanged))
  expect(result.current.data).toBeUndefined()
  expect(fetch).toHaveBeenCalledTimes(2)
})

it('切换同号主体时重读总览，跨环境的业务统计不能写入当前缓存', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  vi.stubGlobal(
    'fetch',
    vi
      .fn()
      .mockImplementationOnce(async () =>
        Response.json({ days, business: { envId: 'lab', openIncidentsCount: 6 } }),
      )
      .mockImplementationOnce(async () =>
        Response.json({ days, business: { envId: 'other', openIncidentsCount: 42 } }),
      ),
  )
  const { result, rerender } = renderHook(
    (actor: string) => useExecutionOverview('lab', true, actor),
    {
      initialProps: 'user:1',
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    },
  )
  await waitFor(() => expect(result.current.data?.business.openIncidentsCount).toBe(6))
  rerender('token:1')
  expect(result.current.data).toBeUndefined()
  await waitFor(() => expect(result.current.error?.message).toBe(msg.common.invalidOverview))
  expect(result.current.data).toBeUndefined()
  expect(fetch).toHaveBeenCalledTimes(2)
})
