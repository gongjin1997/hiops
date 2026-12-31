// 接口详情（页面设计「接口列表」）：试调页签任何状态码都原样显示，带调用编号，没收到响应单独提示；
// 监控页签按顶部选的时段读统计，按现场日期补齐没有调用的日子。调用记录的详情按地址里的编号读取，
// 列表按游标翻页（DESIGN.md「分页」），翻页时沿用第一页实际用的起止。
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../routes'

vi.mock('@/domain/Chart/TimeSeries', () => ({
  TimeSeries: ({
    x,
    series,
    ariaLabel,
  }: {
    x: string[]
    series: { name: string; data: (number | null)[] }[]
    ariaLabel: string
  }) => (
    <table aria-label={ariaLabel}>
      <tbody>
        {x.map((day, i) => (
          <tr key={day}>
            <th>{day}</th>
            {series.map((sr) => (
              <td key={sr.name}>{String(sr.data[i])}</td>
            ))}
          </tr>
        ))}
      </tbody>
    </table>
  ),
}))
vi.mock('@/domain/Code/Code', () => ({
  CodeViewer: ({
    value,
    language,
    ariaLabel,
  }: {
    value: string
    language: string
    ariaLabel: string
  }) => (
    <pre aria-label={ariaLabel} data-language={language}>
      {value}
    </pre>
  ),
}))

const rule = {
  id: 'a1',
  name: '订单明细',
  revision: 3,
  method: 'GET',
  path: '/orders',
  service: 'orders',
  enabled: true,
  needAuthorize: false,
  isLimit: false,
  perMinute: 0,
  perHour: 0,
  perDay: 0,
  queryKeys: ['code'],
  createdAt: '2026-12-01T00:00:00Z',
  updatedAt: '2026-12-01T00:00:00Z',
}
const root = '/api/v1/environments/a/gateway'
const READ = ['gateway.rule:read', 'gateway.call:read']

type Handler = (url: URL, init: RequestInit) => Response | Promise<Response>

function mount(
  path: string,
  handler: Handler,
  permissions = READ,
  timezone = 'Asia/Shanghai',
  selectedRule = rule,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'a', name: '甲区' },
    { id: 'b', name: '乙区' },
  ])
  client.setQueryData(authKeys.me, { user: { id: 'operator' } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone, name: '现场', version: 'dev' } })
  for (const env of ['a', 'b'])
    client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions })
  const requests: URL[] = []
  vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url)
    if (url.pathname === `${root}/rules/a1`) return Response.json({ rule: selectedRule })
    if (url.pathname.endsWith('/gateway/rules')) return Response.json({ items: [rule], total: 1 })
    return handler(url, init)
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/api/*', element: <Component /> }], {
    initialEntries: ['/console/env/a/api/' + path],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { router, requests }
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  vi.useRealTimers()
})

const send = async () => fireEvent.click(await screen.findByRole('button', { name: /发起测试/ }))
const body = () => screen.getByLabelText('响应内容（只读）')

it('试调 200：按参数发请求，显示状态码、耗时、调用编号链接和缩进后的 JSON 正文', async () => {
  const { requests } = mount(
    'apis/a1/test',
    () =>
      new Response('{"ok":true}', {
        status: 200,
        headers: { 'Content-Type': 'application/json', 'X-HiOPS-Call-ID': 'call-200' },
      }),
  )
  fireEvent.change(await screen.findByPlaceholderText('取值'), { target: { value: 'A-1' } })
  await send()
  const link = await screen.findByRole('link', { name: 'call-200' })
  expect(link.getAttribute('href')).toBe('/console/env/a/api/calls/call-200')
  const invoked = requests.find((u) => u.pathname === `${root}/invoke/a1`)!
  expect(invoked.searchParams.get('code')).toBe('A-1')
  expect(screen.getByText('200')).toBeTruthy()
  expect(screen.getByText(/^\d+ ms$/)).toBeTruthy()
  expect(body().textContent).toBe('{\n  "ok": true\n}')
  expect(body().getAttribute('data-language')).toBe('json')
  expect(screen.queryByRole('alert')).toBeNull()
})

it('试调 422：平台拒绝也照样显示状态码和正文，写明没有调用记录', async () => {
  mount('apis/a1/test', () =>
    Response.json(
      { error: { code: 'VALIDATION_FAILED', message: '请求含未登记的查询参数' } },
      { status: 422 },
    ),
  )
  await send()
  expect(await screen.findByText('422')).toBeTruthy()
  expect(screen.getByText('平台未转发，没有调用记录')).toBeTruthy()
  expect(screen.queryByRole('link', { name: /call-/ })).toBeNull()
  expect(body().textContent).toContain('"code": "VALIDATION_FAILED"')
  expect(screen.queryByRole('alert')).toBeNull()
})

it('试调 502：上游的文本正文原样显示，调用编号可以点到调用记录', async () => {
  mount(
    'apis/a1/test',
    () =>
      new Response('upstream timeout', {
        status: 502,
        headers: { 'Content-Type': 'text/plain', 'X-HiOPS-Call-ID': 'call-502' },
      }),
  )
  await send()
  expect(await screen.findByText('502')).toBeTruthy()
  expect(screen.getByRole('link', { name: 'call-502' }).getAttribute('href')).toBe(
    '/console/env/a/api/calls/call-502',
  )
  expect(body().textContent).toBe('upstream timeout')
  expect(body().getAttribute('data-language')).toBe('text')
})

it('断网：写“没有收到完整的 HTTP 响应”，清掉上一次的结果', async () => {
  let online = true
  mount('apis/a1/test', () => {
    if (online)
      return new Response(null, { status: 204, headers: { 'X-HiOPS-Call-ID': 'call-204' } })
    throw new TypeError('Failed to fetch')
  })
  await send()
  expect(await screen.findByText('204')).toBeTruthy()
  expect(screen.getByText('没有响应正文')).toBeTruthy()
  online = false
  await send()
  const alert = await screen.findByRole('alert')
  expect(alert.textContent).toContain('没有收到完整的 HTTP 响应')
  expect(alert.textContent).toContain('网络连接失败')
  expect(screen.queryByText('204')).toBeNull()
  expect(screen.queryByText('响应结果')).toBeNull()
})

it('没有调用记录的查看权限时，调用编号只显示不链接', async () => {
  mount(
    'apis/a1/test',
    () => Response.json({ ok: true }, { headers: { 'X-HiOPS-Call-ID': 'call-201' } }),
    ['gateway.rule:read'],
  )
  await send()
  expect(await screen.findByText('call-201')).toBeTruthy()
  expect(screen.queryByRole('link', { name: 'call-201' })).toBeNull()
})

// 监控页签 ------------------------------------------------------------------------------------------------

const NOW = '2026-12-17T04:00:00.000Z' // 现场（Asia/Shanghai）12 月 17 日 12:00
const metrics = (
  callCount: number,
  successCount: number,
  failureCount: number,
  avgElapsedMs?: number,
  elapsedCount = 0,
) => ({
  callCount,
  successCount,
  failureCount,
  elapsedCount,
  ...(avgElapsedMs === undefined ? {} : { avgElapsedMs }),
})
const rows = (label: string) =>
  within(screen.getByRole('table', { name: label }))
    .getAllByRole('row')
    .map((r) => [
      r.querySelector('th')!.textContent,
      ...Array.from(r.querySelectorAll('td'), (c) => c.textContent),
    ])
const monitorCalls = (requests: URL[]) =>
  requests.filter((u) => u.pathname === `${root}/rules/a1/monitor`)

function frozen() {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date(NOW))
}

it('监控默认近 7 天：只带起点，数字来自按时段的接口，没调用的日子补 0，没有耗时写明', async () => {
  frozen()
  const { requests } = mount('apis/a1/monitor', () =>
    Response.json({
      ruleId: 'a1',
      timezone: 'Asia/Shanghai',
      ...metrics(5, 3, 1),
      trend: [
        { day: '2026-12-12', ...metrics(2, 1, 1) },
        { day: '2026-12-17', ...metrics(3, 2, 0) },
      ],
    }),
  )
  expect(await screen.findByText('按现场时区 Asia/Shanghai 分日')).toBeTruthy()
  const [first] = monitorCalls(requests)
  expect(first.searchParams.get('from')).toBe('2026-12-10T04:00:00.000Z')
  expect(first.searchParams.has('to')).toBe(false)
  expect(screen.getByText('其中 1 次没有结果')).toBeTruthy()
  expect(screen.getByText('没有耗时记录')).toBeTruthy()
  const daily = rows('每日调用')
  expect(daily.map((r) => r[0])).toEqual([
    '2026-12-10',
    '2026-12-11',
    '2026-12-12',
    '2026-12-13',
    '2026-12-14',
    '2026-12-15',
    '2026-12-16',
    '2026-12-17',
  ])
  expect(daily[1]).toEqual(['2026-12-11', '0', '0'])
  expect(daily[2]).toEqual(['2026-12-12', '2', '1'])
  expect(rows('每日平均耗时')[2]).toEqual(['2026-12-12', 'null'])
})

it('换时段：选“近 30 天”后按新起点重读并写进地址；平均 0 毫秒照样显示，和没有耗时分开', async () => {
  frozen()
  const { requests, router } = mount('apis/a1/monitor', (url) => {
    const month = url.searchParams.get('from') === '2026-11-17T04:00:00.000Z'
    return Response.json({
      ruleId: 'a1',
      timezone: 'Asia/Shanghai',
      ...(month ? metrics(9, 9, 0, 0.2, 9) : metrics(0, 0, 0)),
      trend: month ? [{ day: '2026-11-20', ...metrics(9, 9, 0, 0.2, 9) }] : [],
    })
  })
  await screen.findByText('没有耗时记录')
  fireEvent.mouseDown(screen.getByRole('combobox', { name: '时间' }))
  fireEvent.click((await screen.findAllByText('近 30 天')).at(-1)!)
  expect(await screen.findByText('耗时样本 9 次')).toBeTruthy()
  expect(router.state.location.search).toBe('?range=30d')
  expect(monitorCalls(requests).map((u) => u.searchParams.get('from'))).toEqual([
    '2026-12-10T04:00:00.000Z',
    '2026-11-17T04:00:00.000Z',
  ])
  const tile = screen.getByText('平均耗时').closest('[data-stat]')!
  expect(tile.textContent).toContain('0')
  expect(tile.textContent).toContain('ms')
  expect(screen.queryByText('没有耗时记录')).toBeNull()
  const daily = rows('每日调用')
  expect(daily).toHaveLength(31)
  expect(daily.find((r) => r[0] === '2026-11-20')).toEqual(['2026-11-20', '9', '0'])
  expect(rows('每日平均耗时').find((r) => r[0] === '2026-11-20')).toEqual(['2026-11-20', '0'])
})

it('地址里的自定义时段原样传给接口，日期按现场时区补齐', async () => {
  frozen()
  const from = '2026-12-01T16:00:00.000Z',
    to = '2026-12-03T15:59:59.000Z' // 现场 12-02 00:00 到 12-03 23:59:59
  const { requests } = mount(`apis/a1/monitor?range=custom&from=${from}&to=${to}`, () =>
    Response.json({
      ruleId: 'a1',
      timezone: 'Asia/Shanghai',
      ...metrics(1, 1, 0, 12, 1),
      trend: [{ day: '2026-12-03', ...metrics(1, 1, 0, 12, 1) }],
    }),
  )
  await screen.findByText('耗时样本 1 次')
  const [first] = monitorCalls(requests)
  expect([first.searchParams.get('from'), first.searchParams.get('to')]).toEqual([from, to])
  expect(rows('每日调用').map((r) => r[0])).toEqual(['2026-12-02', '2026-12-03'])
})

it('读不到统计时给出原因和重试，403 显示没有权限；时段选择一直可用', async () => {
  let status = 503
  mount('apis/a1/monitor', () =>
    Response.json(
      {
        error: {
          code: '',
          message: status === 403 ? '没有读取调用统计的权限' : '统计服务暂不可用',
        },
      },
      { status },
    ),
  )
  expect(await screen.findByText('统计服务暂不可用')).toBeTruthy()
  expect(screen.getByRole('combobox', { name: '时间' })).toBeTruthy()
  status = 403
  fireEvent.click(screen.getByRole('button', { name: /重试/ }))
  expect(await screen.findByText('没有权限查看')).toBeTruthy()
  expect(screen.getByText('没有读取调用统计的权限')).toBeTruthy()
  await waitFor(() => expect(screen.queryByText('统计服务暂不可用')).toBeNull())
})

// 调用记录：按编号打开 --------------------------------------------------------------------------------------

const call = (id: string, extra: Record<string, unknown> = {}) => ({
  id,
  ruleId: 'a1',
  name: '订单明细',
  callerType: 'user',
  callerId: 'operator',
  method: 'GET',
  status: 200,
  elapsedMs: 12,
  outcome: 'success',
  createdAt: '2026-12-17T03:00:00Z',
  ...extra,
})
const listed = (...items: ReturnType<typeof call>[]) =>
  Response.json({ items, total: items.length, limit: 50 })
const missing = () =>
  Response.json({ error: { code: 'NOT_FOUND', message: '调用记录不存在' } }, { status: 404 })
const summary = () =>
  within(screen.getByRole('dialog')).getByText('状态码').nextElementSibling?.textContent
const opened =
  (env = 'a') =>
  (url: URL) =>
    url.pathname.match(new RegExp(`^/api/v1/environments/${env}/gateway/calls/(.+)$`))?.[1]

it('直接打开 calls/{id}（刷新、分享、从试调结果点来）：按编号读这一条', async () => {
  const { requests } = mount('calls/c9', (url) =>
    opened()(url) === 'c9'
      ? Response.json(
          call('c9', {
            status: 502,
            upstreamStatus: 504,
            outcome: 'error',
          }),
        )
      : listed(call('c1')),
  )
  await waitFor(() => expect(summary()).toBe('502'))
  const drawer = within(screen.getByRole('dialog'))
  expect(drawer.getByText('c9')).toBeTruthy()
  expect(drawer.getByText('504')).toBeTruthy()
  expect(requests.some((u) => u.pathname === `${root}/calls/c9`)).toBe(true)
})

it('点行打开详情，关闭回到列表并保留筛选；浏览器返回也能关闭', async () => {
  const { router } = mount('calls?outcome=success', (url) => {
    const id = opened()(url)
    return id
      ? Response.json(call(id, { status: 200 + Number(id.slice(-1)) }))
      : listed(call('c1'), call('c2', { name: '库存查询' }))
  })
  const detail = async (name: string) =>
    fireEvent.click(
      within((await screen.findByText(name)).closest('tr')!).getByRole('button', { name }),
    )
  await detail('库存查询')
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/a/api/calls/c2'))
  expect(router.state.location.search).toBe('?outcome=success')
  await waitFor(() => expect(summary()).toBe('202'))
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: '关闭' }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/a/api/calls'))
  expect(router.state.location.search).toBe('?outcome=success')

  await detail('库存查询')
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/a/api/calls/c2'))
  await act(() => router.navigate(-1))
  expect(router.state.location.pathname).toBe('/console/env/a/api/calls')
  expect(router.state.location.search).toBe('?outcome=success')
})

it('编号不存在时提示不存在，不显示别的记录', async () => {
  mount('calls/nope', (url) => (opened()(url) ? missing() : listed(call('c1'))))
  expect(await screen.findByText('当前环境里没有编号为 nope 的调用记录。')).toBeTruthy()
  expect(within(screen.getByRole('dialog')).queryByText('c1')).toBeNull()
  expect(within(screen.getByRole('dialog')).queryByText('状态码')).toBeNull()
})

it('换环境：按新环境读同一个编号，读不到就提示不存在，不留旧环境的记录', async () => {
  const { router, requests } = mount('calls/c1', (url) => {
    if (opened('b')(url)) return missing()
    if (url.pathname.startsWith('/api/v1/environments/b/')) return listed()
    return opened()(url) ? Response.json(call('c1', { status: 201 })) : listed(call('c1'))
  })
  await waitFor(() => expect(summary()).toBe('201'))
  await act(() => router.navigate('/console/env/b/api/calls/c1'))
  expect(await screen.findByText('当前环境里没有编号为 c1 的调用记录。')).toBeTruthy()
  expect(screen.queryByText('201')).toBeNull()
  expect(requests.some((u) => u.pathname === '/api/v1/environments/b/gateway/calls/c1')).toBe(true)
})

it('响应迟到：先开 c1 再换到 c2，c1 的响应后到也不显示', async () => {
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  const { router } = mount('calls/c1', async (url) => {
    const id = opened()(url)
    if (id === 'c1') {
      await gate
      return Response.json(call('c1', { status: 500 }))
    }
    return id ? Response.json(call(id, { status: 204 })) : listed()
  })
  await screen.findByRole('dialog')
  await act(() => router.navigate('/console/env/a/api/calls/c2'))
  await waitFor(() => expect(summary()).toBe('204'))
  await act(async () => {
    release()
    await new Promise((r) => setTimeout(r, 20))
  })
  expect(summary()).toBe('204')
  expect(screen.queryByText('HTTP 500')).toBeNull()
})

// 调用记录：游标翻页 --------------------------------------------------------------------------------------

const PAGES: Record<string, { items: ReturnType<typeof call>[]; next?: string }> = {
  '': { items: [call('c1', { callerId: 'alice' })], next: 'n1' },
  n1: { items: [call('c2', { callerId: 'bob' })], next: 'n2' },
  n2: { items: [call('c3', { callerId: 'carol' })] },
}
const paged = (url: URL) => {
  const page = PAGES[url.searchParams.get('before') ?? '']
  return page
    ? Response.json({ ...page, total: 3, limit: 50 })
    : Response.json({ error: { code: '', message: '调用记录游标无效' } }, { status: 400 })
}
const listReads = (requests: URL[]) =>
  requests
    .filter((u) => u.pathname === `${root}/calls`)
    .map((u) => [
      u.searchParams.get('before'),
      u.searchParams.get('from'),
      u.searchParams.get('to'),
    ])
const WEEK_AGO = '2026-12-10T04:00:00.000Z'
const pinned = `from=${encodeURIComponent(WEEK_AGO)}`
const page = (name: '上一页' | '下一页') => fireEvent.click(screen.getByRole('button', { name }))

it('按游标翻页：下一页带游标和第一页的起点，过了一小时也不变，不带 offset；回到第一页去掉起点', async () => {
  frozen()
  const { requests, router } = mount('calls', paged)
  expect(await screen.findByText('alice')).toBeTruthy()
  vi.setSystemTime(new Date(Date.parse(NOW) + 3_600_000))
  page('下一页')
  expect(await screen.findByText('bob')).toBeTruthy()
  expect(router.state.location.search).toBe(`?before=n1&${pinned}`)
  // 翻页不算条件，没有可重置的
  expect(screen.queryByRole('button', { name: '重置' })).toBeNull()
  page('下一页')
  expect(await screen.findByText('carol')).toBeTruthy()
  expect(screen.getByRole('button', { name: '下一页' }).hasAttribute('disabled')).toBe(true)
  page('上一页')
  expect(await screen.findByText('bob')).toBeTruthy()
  expect(router.state.location.search).toBe(`?before=n1&${pinned}`)
  page('上一页')
  expect(await screen.findByText('alice')).toBeTruthy()
  expect(router.state.location.search).toBe('')
  expect(listReads(requests)).toEqual([
    [null, WEEK_AGO, null],
    ['n1', WEEK_AGO, null],
    ['n2', WEEK_AGO, null],
  ])
  expect(
    requests
      .filter((u) => u.pathname === `${root}/calls`)
      .every((u) => !u.searchParams.has('offset') && u.searchParams.get('limit') === '50'),
  ).toBe(true)
})

it('换时段去掉游标：选“全部时间”后不带起止，翻页也不带；重置回到近 7 天', async () => {
  frozen()
  const { requests, router } = mount('calls', paged)
  await screen.findByText('alice')
  page('下一页')
  await screen.findByText('bob')
  fireEvent.mouseDown(screen.getByRole('combobox', { name: '时间' }))
  fireEvent.click((await screen.findAllByText('全部时间')).at(-1)!)
  fireEvent.click(screen.getByRole('button', { name: '查询' }))
  expect(await screen.findByText('alice')).toBeTruthy()
  expect(router.state.location.search).toBe('?range=all')
  page('下一页')
  expect(await screen.findByText('bob')).toBeTruthy()
  expect(router.state.location.search).toBe('?range=all&before=n1')
  fireEvent.click(screen.getByRole('button', { name: '重置' }))
  await waitFor(() => expect(router.state.location.search).toBe(''))
  expect(listReads(requests)).toEqual([
    [null, WEEK_AGO, null],
    ['n1', WEEK_AGO, null],
    [null, null, null],
    ['n1', null, null],
  ])
})

it('自定义时段：起止原样带上，翻页和回到第一页都保留', async () => {
  const from = '2026-12-01T16:00:00.000Z',
    to = '2026-12-03T15:59:59.000Z'
  const custom = `?range=custom&from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`
  const { requests, router } = mount(`calls${custom}`, paged)
  await screen.findByText('alice')
  page('下一页')
  expect(await screen.findByText('bob')).toBeTruthy()
  expect(router.state.location.search).toBe(`${custom}&before=n1`)
  page('上一页')
  expect(await screen.findByText('alice')).toBeTruthy()
  expect(router.state.location.search).toBe(custom)
  expect(listReads(requests)).toEqual([
    [null, from, to],
    ['n1', from, to],
  ])
})

it('地址里的游标失效（换了账号或条件）：写明原因，点“回到第一页”按近 7 天重新读', async () => {
  frozen()
  const { requests, router } = mount('calls?before=stale&from=2026-12-01T00%3A00%3A00.000Z', paged)
  expect(await screen.findByText('这一页的翻页位置已失效，请回到第一页重新读取。')).toBeTruthy()
  expect(screen.getByText('调用记录游标无效')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: '回到第一页' }))
  expect(await screen.findByText('alice')).toBeTruthy()
  expect(router.state.location.search).toBe('')
  expect(screen.queryByText('这一页的翻页位置已失效，请回到第一页重新读取。')).toBeNull()
  expect(listReads(requests)).toEqual([
    ['stale', '2026-12-01T00:00:00.000Z', null],
    [null, WEEK_AGO, null],
  ])
})

it('监控与调用记录选“今天”按现场时区换算起点、不传 to，且翻页固定起点回首页清除', async () => {
  vi.useFakeTimers({ toFake: ['Date'] })
  // UTC 2026-12-17T15:30:00Z：东京已是 12-18 00:30，上海仍是 12-17 23:30，上海今天起点为 2026-12-16T16:00:00.000Z
  vi.setSystemTime(new Date('2026-12-17T15:30:00.000Z'))
  const shanghaiToday = '2026-12-16T16:00:00.000Z'

  const mon = mount(
    'apis/a1/monitor?range=today',
    () =>
      Response.json({
        ruleId: 'a1',
        timezone: 'Asia/Shanghai',
        ...metrics(1, 1, 0, 5, 1),
        trend: [{ day: '2026-12-17', ...metrics(1, 1, 0, 5, 1) }],
      }),
    READ,
    'Asia/Shanghai',
  )
  await screen.findByText('耗时样本 1 次')
  const [monReq] = monitorCalls(mon.requests)
  expect(monReq.searchParams.get('from')).toBe(shanghaiToday)
  expect(monReq.searchParams.has('to')).toBe(false)

  cleanup()
  const { requests, router } = mount('calls?range=today', paged, READ, 'Asia/Shanghai')
  expect(await screen.findByText('alice')).toBeTruthy()
  vi.setSystemTime(new Date('2026-12-17T16:30:00.000Z')) // 越过上海午夜
  page('下一页')
  expect(await screen.findByText('bob')).toBeTruthy()
  expect(router.state.location.search).toBe(
    `?range=today&before=n1&from=${encodeURIComponent(shanghaiToday)}`,
  )
  page('上一页')
  expect(await screen.findByText('alice')).toBeTruthy()
  expect(router.state.location.search).toBe('?range=today')
  fireEvent.click(screen.getByRole('button', { name: '刷新' }))
  await waitFor(() =>
    expect(listReads(requests)).toEqual([
      [null, shanghaiToday, null],
      ['n1', shanghaiToday, null],
      [null, '2026-12-17T16:00:00.000Z', null],
    ]),
  )
})

it('调用结果字典区分 fail（失败）与 error（错误）：列表和详情不显示英文，切筛选发精确参数并清游标', async () => {
  frozen()
  const failCall = call('cf1', {
    callerId: 'fail-caller',
    outcome: 'fail',
    status: 502,
  })
  const errCall = call('ce1', {
    callerId: 'err-caller',
    outcome: 'error',
    status: 500,
  })
  const { requests, router } = mount('calls', (url) => {
    const id = opened()(url)
    if (id === 'cf1') return Response.json(failCall)
    if (id === 'ce1') return Response.json(errCall)
    const out = url.searchParams.get('outcome')
    const before = url.searchParams.get('before')
    if (out === 'fail') {
      return Response.json({
        items: [before ? call('cf2', { callerId: 'fail-page2', outcome: 'fail' }) : failCall],
        total: 2,
        limit: 50,
        ...(before ? {} : { next: 'nf1' }),
      })
    }
    if (out === 'error') {
      return Response.json({ items: [errCall], total: 1, limit: 50 })
    }
    return Response.json({ items: [failCall, errCall], total: 2, limit: 50, next: 'n1' })
  })

  expect(await screen.findByText('fail-caller')).toBeTruthy()
  const failRow = screen.getByText('fail-caller').closest('tr')!
  const errRow = screen.getByText('err-caller').closest('tr')!
  expect(within(failRow).getByText('失败')).toBeTruthy()
  expect(within(failRow).queryByText('fail')).toBeNull()
  expect(within(errRow).getByText('错误')).toBeTruthy()

  // 打开 fail 记录详情核对中文显示
  fireEvent.click(within(failRow).getAllByRole('button')[0]!)
  const drawer = await screen.findByRole('dialog')
  await waitFor(() => expect(within(drawer).getByText('cf1')).toBeTruthy())
  expect(within(drawer).getByText('失败')).toBeTruthy()
  expect(within(drawer).queryByText('fail')).toBeNull()
  fireEvent.click(within(drawer).getByRole('button', { name: '关闭' }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/a/api/calls'))

  // 先翻到下一页，再切结果筛选为 fail：必须清游标并精确传 outcome=fail
  page('下一页')
  await waitFor(() => expect(router.state.location.search).toContain('before=n1'))

  fireEvent.mouseDown(screen.getByRole('combobox', { name: '调用结果' }))
  fireEvent.click((await screen.findAllByText('失败')).at(-1)!)
  fireEvent.click(screen.getByRole('button', { name: '查询' }))
  await waitFor(() => expect(router.state.location.search).toBe('?outcome=fail'))
  await waitFor(() => expect(screen.queryByText('err-caller')).toBeNull())
  expect(
    requests
      .filter((u) => u.pathname === `${root}/calls`)
      .at(-1)!
      .searchParams.get('outcome'),
  ).toBe('fail')
  expect(
    requests
      .filter((u) => u.pathname === `${root}/calls`)
      .at(-1)!
      .searchParams.get('before'),
  ).toBeNull()

  // 在 outcome=fail 下翻页，保持固定起点与 outcome=fail
  page('下一页')
  expect(await screen.findByText('fail-page2')).toBeTruthy()
  expect(router.state.location.search).toBe(`?outcome=fail&before=nf1&${pinned}`)

  // 再切结果筛选为 error：必须清游标并精确传 outcome=error
  fireEvent.mouseDown(screen.getByRole('combobox', { name: '调用结果' }))
  fireEvent.click((await screen.findAllByText('错误')).at(-1)!)
  fireEvent.click(screen.getByRole('button', { name: '查询' }))
  await waitFor(() => expect(router.state.location.search).toBe('?outcome=error'))
  const lastErrReq = requests.filter((u) => u.pathname === `${root}/calls`).at(-1)!
  expect(lastErrReq.searchParams.get('outcome')).toBe('error')
  expect(lastErrReq.searchParams.get('before')).toBeNull()
  expect(lastErrReq.searchParams.has('offset')).toBe(false)
})

it('同名查询值按输入顺序透传，保留空项', async () => {
  const { requests } = mount('apis/a1/test', () => new Response(null, { status: 204 }))
  fireEvent.change(await screen.findByPlaceholderText('取值'), { target: { value: 'first' } })
  for (const v of ['', 'last']) {
    fireEvent.click(screen.getByText('添加字段'))
    fireEvent.change(screen.getAllByPlaceholderText('字段名').at(-1)!, {
      target: { value: 'code' },
    })
    fireEvent.change(screen.getAllByPlaceholderText('取值').at(-1)!, { target: { value: v } })
  }
  await send()
  await screen.findByText('204')
  const req = requests.find((u) => u.pathname === root + '/invoke/a1')
  expect(req?.searchParams.getAll('code')).toEqual(['first', '', 'last'])
})

it.each([
  ['PUT', 'body'],
  ['PATCH', 'body'],
  ['HEAD', 'query'],
  ['DELETE', 'query'],
])('%s 接口也能测试，参数放在该放的地方；DELETE 先确认', async (method, where) => {
  let sent: unknown
  const { requests } = mount(
    'apis/a1/test',
    (_, init) => {
      sent = init.body && JSON.parse(String(init.body))
      return new Response(null, { status: 204 })
    },
    [...READ, 'gateway.rule:write'],
    'Asia/Tokyo',
    { ...rule, method },
  )
  fireEvent.change(await screen.findByPlaceholderText('取值'), { target: { value: 'first' } })
  await send()
  if (method === 'DELETE') {
    const dialog = await screen.findByRole('dialog')
    expect(requests.some((r) => r.pathname.includes('/invoke/'))).toBe(false)
    fireEvent.click(within(dialog).getByRole('button', { name: '发起测试' }))
  }
  await screen.findByText('204')
  const req = requests.find((r) => r.pathname === root + '/invoke/a1')!
  if (where === 'query') expect(req.searchParams.get('code')).toBe('first')
  else expect(sent).toEqual({ code: 'first' })
})

it.each(['POST', 'PUT', 'PATCH', 'DELETE'])('只读成员没有 %s 试调入口', async (method) => {
  const { requests } = mount(
    'apis/a1/test',
    () => new Response(null, { status: 204 }),
    READ,
    'Asia/Tokyo',
    { ...rule, method },
  )
  await screen.findByText('订单明细')
  expect(screen.queryByRole('button', { name: /发起测试/ })).toBeNull()
  expect(requests.some((r) => r.pathname.includes('/invoke/'))).toBe(false)
})

it('POST 同名字段拒绝底层覆盖，保留当前编辑值', async () => {
  const { requests } = mount(
    'apis/a1/test',
    () => new Response(null, { status: 204 }),
    [...READ, 'gateway.rule:write'],
    'Asia/Tokyo',
    { ...rule, method: 'POST' },
  )
  fireEvent.change(await screen.findByPlaceholderText('取值'), { target: { value: 'first' } })
  fireEvent.click(screen.getByText('添加字段'))
  fireEvent.change(screen.getAllByPlaceholderText('字段名').at(-1)!, { target: { value: 'code' } })
  await send()
  expect(await screen.findByText(/请求体中有同名字段/)).toBeTruthy()
  expect(screen.getByDisplayValue('first')).toBeTruthy()
  expect(requests.some((r) => r.pathname.includes('/invoke/'))).toBe(false)
})

it('只读调用权限按状态码和结果筛选，不额外读取接口列表或展示异号摘要', async () => {
  const { requests } = mount(
    'calls/expected?status=503&outcome=fail',
    (url) =>
      url.pathname.endsWith('/expected')
        ? Response.json(call('another'))
        : Response.json({ items: [], total: 0, limit: 50 }),
    ['gateway.call:read'],
  )
  expect(await screen.findByText(/返回的调用编号/)).toBeTruthy()
  expect(screen.queryByText('HTTP 200')).toBeNull()
  expect(requests.some((r) => r.pathname.endsWith('/rules'))).toBe(false)
  const query = requests.find((r) => r.pathname === root + '/calls')?.searchParams
  expect(query?.get('status')).toEqual('503')
  expect(query?.get('outcome')).toEqual('fail')
})

it('概览不重复左栏写过的内容；静态附加写清放在哪、叫什么，不占请求参数名那一列', async () => {
  const selected = {
    ...rule,
    appId: 'shop',
    tags: ['对外'],
    parameters: [
      { type: 'static', targetIn: 'header', target: 'X-Channel', value: 'ops' },
      { type: 'query', source: 'status', targetIn: 'query', target: 'orderStatus' },
      { type: 'body', source: 'no', targetIn: 'query', target: 'orderNo' },
    ],
  }
  mount(
    'apis/a1/overview',
    () => Response.json({ items: [{ id: 'u1', alias: 'orders', name: '订单中心' }] }),
    READ,
    'Asia/Shanghai',
    selected,
  )
  const table = await screen.findByRole('table', { name: '参数映射' })
  const cells = within(table)
    .getAllByRole('row')
    .map((r) =>
      within(r)
        .queryAllByRole('cell')
        .map((c) => c.textContent),
    )
    .filter((r) => r.length)
  expect(cells).toEqual([
    ['静态附加', '—', '请求头 / X-Channel', 'ops'],
    ['查询参数', 'status', '查询参数 / orderStatus', '—'],
    ['请求体', 'no', '查询参数 / orderNo', '—'],
  ])
  // 上游服务写名称，不写别名；路径、上游只在左栏出现一次
  expect(await screen.findByText('订单中心')).toBeTruthy()
  expect(screen.getAllByText('/orders')).toHaveLength(1)
  expect(screen.getAllByText('上游服务')).toHaveLength(1)
})
