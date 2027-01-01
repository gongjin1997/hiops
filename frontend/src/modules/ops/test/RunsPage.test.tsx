import { NARROW_TABLE, stubTableWidth } from '@/testing/table'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys, switchEnvPath } from '@/lib/env'
import { findOption } from '@/testing/select'
import { Component } from '../routes'

const base = '/api/v1/environments/lab'
const page = '/console/env/lab/ops/runs'
const date = '2024-02-29'
const read = 'ops.record:read'
const observe = 'observe.metric:read'
const check = {
  id: 'r1',
  type: 'ops_job',
  name: '探测一',
  typeLabel: '独立服务检查',
  detailPath: base + '/check-runs/r1',
}
const flow = {
  id: 'f1',
  type: 'workflow_run',
  name: '编排一',
  detailPath: base + '/workflows/runs/f1',
}
const calls: URL[] = []
function mount(
  suffix = '',
  items: object[] = [check, flow],
  permissions = [read, observe, 'ops.command:execute', 'deploy.stack:execute'],
  zone = '',
  pending?: Promise<void>,
  detail: { id?: string; envId?: string } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.navigation('lab'), { permissions })
  if (!pending) client.setQueryData(authKeys.bootstrap, { site: { timezone: zone } })
  client.setQueryData(envKeys.list, [{ id: 'lab' }])
  vi.stubGlobal(
    'fetch',
    vi.fn(async (path: string) => {
      const url = new URL(path, 'http://localhost')
      calls.push(url)
      if (url.pathname === '/api/v1/bootstrap') {
        await pending
        return Response.json({ site: { timezone: zone } })
      }
      if (url.pathname === base + '/executions') {
        return Response.json({
          items: items.map((r) => ({ status: 'failed', object: '', actor: '', ...r })),
          total: 32,
        })
      }
      if (url.pathname === check.detailPath) {
        return Response.json({
          id: 'r1',
          envId: 'lab',
          ...detail,
          status: 'failed',
          summary: '探测未通过',
          results: [{ checkName: '检查一', verdict: 'failed' }],
        })
      }
      if (url.pathname === base + '/ops/jobs/r1') {
        return Response.json({
          type: 'ops_job',
          id: 'r1',
          envId: 'lab',
          ...detail,
          name: '更新清单',
          actor: 'batch-runner',
          status: 'running',
          startedAt: '2026-03-13T12:00:00Z',
        })
      }
      return Response.json({
        id: 'k1',
        envId: 'lab',
        ...detail,
        name: '原执行',
        status: 'failed',
        steps: [
          { id: 'step', stepKey: 'step', name: '写入', executorType: 'script', status: 'failed' },
        ],
      })
    }),
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[page + suffix]}>
          <Routes>
            <Route path="/console/env/:env/ops/*" element={<Component />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return client
}
beforeEach(() => {
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('地址恢复日期、状态、类型、关键字与页码，重置回到首批', async () => {
  mount('?from=' + date + '&to=' + date + '&type=ops_job&status=failed&q=探测&pageSize=10&page=3')
  await screen.findByText(check.name)
  expect(Object.fromEntries(calls[0].searchParams)).toEqual({
    from: '2024-02-28T16:00:00.000Z',
    to: '2024-02-29T15:59:59.999999999Z',
    type: 'ops_job',
    status: 'failed',
    q: '探测',
    limit: '10',
    offset: '20',
  })
  await userEvent.click(screen.getByText('重置'))
  await waitFor(() =>
    expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({ limit: '10', offset: '0' }),
  )
})

it('同为运维作业时采用中文来源，检查详情允许刷新且没有重试命令', async () => {
  mount()
  await screen.findByText('独立服务检查')
  const link = screen.getByRole('link', { name: check.name })
  const href = link.getAttribute('href')!
  link.focus()
  await userEvent.keyboard('{Enter}')
  await screen.findByText('探测未通过')
  expect(calls.at(-1)?.pathname).toBe(check.detailPath)
  expect(screen.queryByText('重试失败项')).toBeNull()
  cleanup()
  mount(href.slice(page.length))
  await screen.findByText('检查一')
  expect(calls.at(-1)?.pathname).toBe(check.detailPath)
})

it('编排记录直接打开可继续操作的运行详情', async () => {
  mount('', [flow], [read, 'flow.workflow:read'])
  const link = await screen.findByRole('link', { name: flow.name })
  expect(link.getAttribute('href')).toBe('/console/env/lab/apps/workflows/runs/f1')
})
it('无编排权限或详情路径不匹配时只展示名称', async () => {
  mount('', [flow])
  expect((await screen.findByText(flow.name)).closest('a')).toBeNull()
  cleanup()
  mount('', [{ ...flow, detailPath: base + '/executions/f1' }], [read, 'flow.workflow:read'])
  expect((await screen.findByText(flow.name)).closest('a')).toBeNull()
})
it('编排没有第二个作业详情入口', async () => {
  mount('/f1?source=workflow_run')
  await screen.findByText('页面不存在')
  expect(calls).toHaveLength(0)
})

it('独立作业使用统一的执行人和时间，未结束时不显示零时间', async () => {
  mount('/r1?source=ops_job')
  await screen.findByText('batch-runner')
  expect(screen.queryByText(/0001-/)).toBeNull()
  expect(calls.at(-1)?.pathname).toBe(base + '/ops/jobs/r1')
})

it.each([
  ['/r1?source=ops_job', { envId: 'other' }],
  ['/r1?source=ops_job', { id: 'r2' }],
  ['/r1?source=check', { envId: 'other' }],
  ['/r1?source=check', { id: 'r2' }],
  ['/k1', { envId: 'other' }],
  ['/k1', { id: 'k2' }],
] as const)('详情 %s 拒绝其他环境或编号的回执 %o', async (path, detail) => {
  mount(path, [], [read, observe, 'deploy.stack:execute'], '', undefined, detail)
  await screen.findByText('返回的执行记录与当前记录不符，请重新读取。')
  expect(screen.queryByText(/原执行|探测未通过|检查一|重试失败项/)).toBeNull()
})

it('拒绝其他类型或编号的执行详情', async () => {
  mount('/k1?source=ops_job')
  await screen.findByText('返回的执行记录与当前记录不符，请重新读取。')
  expect(screen.queryByText('原执行')).toBeNull()
})

it('拒绝外部、跨环境、未知、错误编号和路径穿越来源', async () => {
  const paths = [
    'https://example.invalid' + check.detailPath,
    '/api/v1/environments/other/check-runs/r1',
    base + '/unknown/r1',
    base + '/check-runs/r2',
    base + '/check-runs/../r1',
    base + '/check-runs/%2e%2e',
    base + '/check-runs/r1?x=1',
  ]
  mount(
    '',
    paths.map((detailPath, i) => ({
      ...check,
      id: i === 5 ? '%2e%2e' : 'r1',
      name: '非法' + i,
      detailPath,
    })),
  )
  await screen.findByText('非法0')
  expect(screen.queryAllByRole('link', { name: /非法/ })).toHaveLength(0)
  expect(screen.queryByText('详情')).toBeNull()
})

it('无检查权限不显示入口，直达也不请求检查或内核', async () => {
  mount('', [check], [read])
  await screen.findByText(check.name)
  expect(screen.queryByRole('link', { name: check.name })).toBeNull()
  cleanup()
  mount('/r1?source=check', [], [read])
  await screen.findByText('没有权限访问此页面')
  expect(calls.map((url) => url.pathname)).toEqual([base + '/executions'])
})

it('有效旧内核链接保留原详情和控制权限', async () => {
  mount('/k1')
  await screen.findByText('重试失败项')
  expect(calls[0].pathname).toBe(base + '/executions/k1')
  cleanup()
  mount('/k1', [], [read])
  await screen.findAllByText('原执行')
  expect(screen.queryByText('重试失败项')).toBeNull()
})

it('列表含待核对记录时每十五秒刷新，转为需人工处理后停止', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  const item = { ...flow, status: 'unconfirmed' }
  mount('', [item])
  await screen.findByText(flow.name)
  const listReads = () => calls.filter((url) => url.pathname === base + '/executions')
  item.status = 'manual_intervention'
  await act(() => vi.advanceTimersByTimeAsync(14_999))
  expect(listReads()).toHaveLength(1)
  await act(() => vi.advanceTimersByTimeAsync(1))
  expect(listReads()).toHaveLength(2)
  await act(() => vi.advanceTimersByTimeAsync(45_000))
  expect(listReads()).toHaveLength(2)
})

it('未知详情来源不回退到内核', async () => {
  mount('/k1?source=unknown')
  await screen.findByText('页面不存在')
  expect(calls).toHaveLength(0)
})

const stack = {
  ...check,
  name: '部署',
  type: 'deploy_stack',
  stackId: 's1',
  detailPath: base + '/deploy/stacks/s1',
}
it('同一模板部署按堆栈编号打开，独立执行仍显示运行回执', async () => {
  mount(
    '',
    [
      stack,
      {
        ...check,
        id: 'r2',
        type: 'deploy_stack',
        name: '独立执行',
        detailPath: base + '/executions/r2',
      },
    ],
    [read, 'deploy.record:read'],
  )
  expect((await screen.findByRole('link', { name: '部署' })).getAttribute('href')).toBe(
    '/console/env/lab/apps/records/stacks/s1',
  )
  expect(screen.getByRole('link', { name: '独立执行' }).getAttribute('href')).toBe(page + '/r2')
})
it.each([
  [stack, [read]],
  [{ ...stack, stackId: 's2' }, [read, 'deploy.record:read']],
  [{ ...stack, detailPath: base + '/executions/r1' }, [read, 'deploy.record:read']],
  [
    { ...stack, detailPath: base.replace('lab', 'other') + '/deploy/stacks/s1' },
    [read, 'deploy.record:read'],
  ],
  [{ ...stack, type: 'ops_job' }, [read, 'deploy.record:read']],
])('不从无权限或不一致的堆栈记录跳转 %#', async (row, access) => {
  mount('', [row], access)
  expect((await screen.findByText('部署')).closest('a')).toBeNull()
})
it('相同标识的内核、检查和原生作业具有不同详情，发布原链接保留', async () => {
  mount(
    '',
    [
      check,
      { ...check, name: '内核', detailPath: base + '/executions/r1' },
      { ...check, name: '历史', detailPath: base + '/ops/jobs/r1' },
      { ...check, name: '发布', type: 'release', detailPath: base + '/releases/r1' },
    ],
    [read, observe, 'deploy.record:read'],
  )
  await screen.findByText(check.name)
  const href = (name: string) => screen.getByRole('link', { name }).getAttribute('href')
  expect(href('内核')).toBe(page + '/r1')
  expect(href('历史')).toBe(page + '/r1?source=ops_job')
  expect(href(check.name)).toBe(page + '/r1?source=check')
  expect(href('发布')).toBe('/console/env/lab/apps/records/releases/r1')
})

it.each(['', '/r1?source=check', '/f1?source=workflow_run', '/k1'])(
  '缺少执行读取权限不请求列表或详情 %s',
  async (path) => {
    mount(path, [], [observe])
    await screen.findByText('没有权限访问此页面')
    expect(calls).toHaveLength(0)
  },
)

it('时间筛选切回全部时间一次删除两个日期，保留状态与类型并回到第一页', async () => {
  mount('?from=' + date + '&to=' + date + '&type=ops_job&status=failed&page=2')
  await screen.findByText(check.name)
  fireEvent.mouseDown(screen.getByRole('combobox', { name: '时间' }))
  fireEvent.click(await findOption('全部时间'))
  fireEvent.click(screen.getByRole('button', { name: '查询' }))
  await waitFor(() =>
    expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({
      type: 'ops_job',
      status: 'failed',
      limit: '20',
      offset: '0',
    }),
  )
})

it.each([
  ['2024-03-10', '2024-03-10T05:00:00.000Z', '2024-03-11T03:59:59.999999999Z', '03-10'],
  ['2024-11-03', '2024-11-03T04:00:00.000Z', '2024-11-04T04:59:59.999999999Z', '11-03'],
])('现场日历 %s 等待设置后才请求完整闭区间', async (day, start, end, md) => {
  let release!: () => void
  const pending = new Promise<void>((resolve) => {
    release = resolve
  })
  mount('?from=' + day + '&to=' + day, [check], [read], 'America/New_York', pending)
  await waitFor(() => expect(calls.map((u) => u.pathname)).toEqual(['/api/v1/bootstrap']))
  expect(screen.queryByText(check.name)).toBeNull()
  await act(async () => {
    release()
    await pending
  })
  await waitFor(() => expect(calls).toHaveLength(2))
  await screen.findByText(check.name)
  expect(calls.map((u) => u.pathname)).toEqual(['/api/v1/bootstrap', base + '/executions'])
  expect(Object.fromEntries(calls[1].searchParams)).toEqual({
    from: start,
    to: end,
    limit: '20',
    offset: '0',
  })
  expect(screen.getByText('时间：').parentElement!.textContent).toBe(`时间：${md} 至 ${md}`)
  expect(screen.queryByText('UTC')).toBeNull()
})

it('同一页面现场时区变化后按新日界重查，旧结果不再显示', async () => {
  const client = mount(
    '?from=2024-03-10&to=2024-03-10&status=failed',
    [check],
    [read],
    'Asia/Shanghai',
  )
  await screen.findByText(check.name)
  expect(calls[0].searchParams.get('from')).toBe('2024-03-09T16:00:00.000Z')
  await act(async () => {
    client.setQueryData(authKeys.bootstrap, { site: { timezone: 'America/New_York' } })
  })
  await waitFor(() => expect(calls).toHaveLength(2))
  expect(Object.fromEntries(calls[1].searchParams)).toEqual({
    from: '2024-03-10T05:00:00.000Z',
    to: '2024-03-11T03:59:59.999999999Z',
    status: 'failed',
    limit: '20',
    offset: '0',
  })
  const keys = client.getQueryCache().findAll({ queryKey: ['lab', 'ops', 'executions'] })
  expect(keys.map((x) => x.queryKey.at(-1))).toEqual(['Asia/Shanghai', 'America/New_York'])
})

it('切换环境只清除执行列表的日期与分页，保留类型、状态和其他页面查询', () => {
  const search =
    '?range=today&from=2024-03-10&to=2024-03-11&status=failed&type=ops_job&page=3&before=x&pageSize=10'
  expect(switchEnvPath(page, search, 'next', 'ops/runs')).toBe(
    '/console/env/next/ops/runs?status=failed&type=ops_job&pageSize=10',
  )
  expect(switchEnvPath(page, search, 'lab', 'ops/runs')).toBe(page + search)
  expect(switchEnvPath('/console/env/lab/home', search, 'next', 'home')).toBe(
    '/console/env/next/home' + search,
  )
})

it('Chrome 88 没有 URLSearchParams.size 时清空日期不留下多余的问号', () => {
  const desc = Object.getOwnPropertyDescriptor(URLSearchParams.prototype, 'size')
  Object.defineProperty(URLSearchParams.prototype, 'size', {
    configurable: true,
    get: () => undefined,
  })
  try {
    expect(switchEnvPath(page, '?range=today&page=2', 'next', 'ops/runs')).toBe(
      '/console/env/next/ops/runs',
    )
    expect(switchEnvPath(page, '?range=today&status=failed', 'next', 'ops/runs')).toBe(
      '/console/env/next/ops/runs?status=failed',
    )
  } finally {
    if (desc) Object.defineProperty(URLSearchParams.prototype, 'size', desc)
  }
})

it('仅指定结束日时不填开始日，带偏移的旧链接保持瞬时精度', async () => {
  mount('?to=2024-10-06', [check], [read], 'Australia/Lord_Howe')
  await screen.findByText(check.name)
  expect(Object.fromEntries(calls[0].searchParams)).toEqual({
    to: '2024-10-06T12:59:59.999999999Z',
    limit: '20',
    offset: '0',
  })
  cleanup()
  const time = '2024-02-29T23:30:00.123456789-08:00'
  mount('?from=' + encodeURIComponent(time))
  await screen.findByText(check.name)
  expect(calls.at(-1)?.searchParams.get('from')).toBe(time)
  expect(screen.getByText('时间：').parentElement!.textContent).toBe('时间：03-01 至 现在')
})

it('非法时区不按浏览器时间或默认值提交查询', async () => {
  mount('?from=2024-11-03', [check], [read], 'Missing/Zone')
  await screen.findByText('浏览器无法识别现场时区，请联系管理员核对。')
  expect(calls).toHaveLength(0)
})

it('不使用同一偏移但来自不同时区的旧缓存', async () => {
  const client = mount('?from=2024-01-01', [check], [read], 'Asia/Shanghai')
  await screen.findByText(check.name)
  await act(async () => {
    client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Singapore' } })
  })
  await waitFor(() => expect(calls).toHaveLength(2))
  expect(calls[0].search).toBe(calls[1].search)
  const keys = client.getQueryCache().findAll({ queryKey: ['lab', 'ops', 'executions'] })
  expect(keys.map((x) => x.queryKey.at(-1))).toEqual(['Asia/Shanghai', 'Asia/Singapore'])
})

it('完整时刻按同一现场时间展示，结束时刻为空仍显示空值', async () => {
  const client = mount(
    '',
    [{ ...check, startedAt: '2024-12-31T16:00:02Z' }],
    [read],
    'Asia/Shanghai',
  )
  await screen.findByText('2025-01-01 00:00:02')
  expect(screen.getByText(check.name).closest('tr')?.textContent).toContain('—')
  await act(async () => {
    client.setQueryData(authKeys.bootstrap, { site: { timezone: 'UTC' } })
  })
  await screen.findByText('2024-12-31 16:00:02')
  expect(screen.queryByText('2025-01-01 00:00:02')).toBeNull()
})

it('筛出失败的执行时，每一行直接写出原因；不筛时停在状态上看', async () => {
  const failed = { ...flow, reason: 'Error: port 8080 already in use' }
  stubTableWidth(NARROW_TABLE)
  mount('?status=failed', [failed, check])
  expect(await screen.findByRole('columnheader', { name: '失败原因' })).toBeTruthy()
  expect(await screen.findByText(failed.reason)).toBeTruthy()
  expect(parseFloat(screen.getByRole('table').style.minWidth)).toBeLessThanOrEqual(NARROW_TABLE)
  cleanup()
  mount('', [failed])
  expect(await screen.findByTitle(failed.reason)).toBeTruthy()
  expect(parseFloat(screen.getByRole('table').style.minWidth)).toBeLessThanOrEqual(NARROW_TABLE)
  expect(screen.queryByRole('columnheader', { name: '失败原因' })).toBeNull()
})
