import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { AcceptanceReport } from '../../api'
import { Ledger } from '../Ledger'
import { buildEnvironmentDisplayMap, checkedPage, checkedReport } from '../model'
import M from '../messages.json'

const platform = 'system.environment:read'
const read = 'delivery.project:read'
const all = '/api/v1/system/delivery/ledger'
const ledger = (id: string) => '/api/v1/environments/' + id + '/delivery/ledger'
const row = (name: string, envId = 'main') => ({
  envId,
  projectName: name,
  projectId: 'demo',
  id: 'report',
  scenario: 'deploy',
  product: 'suite',
  version: '1.0',
  status: 'accepted',
  acceptedAt: '2026-12-20T07:00:00Z',
  reportDigest: 'digest',
})
const page = (name: string, env?: string, nextCursor?: string) =>
  Response.json({ items: [row(name, env)], nextCursor })
const navigation = (environmentId: string, admin = true) => ({
  environmentId,
  permissions: [read, platform, 'ops.record:read'],
  platformPermissions: admin ? [platform] : [],
})
const actor = (id: string, admin = true) => ({
  user: { subjectType: 'user', id },
  platformPermissions: admin ? [platform] : [],
})
const calls: URL[] = []
const deferred = () => {
  let resolve!: (r: Response) => void
  const promise = new Promise<Response>((r) => {
    resolve = r
  })
  return { promise, resolve }
}

function mount(
  reply: (url: URL) => Promise<Response> | Response,
  admin = true,
  envs: Array<{ id: string; name: string }> = [
    { id: 'main', name: '默认环境' },
    { id: 'lab', name: '测试环境' },
  ],
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, actor('alice', admin))
  client.setQueryData(envKeys.list, envs)
  for (const env of ['main', 'lab'])
    client.setQueryData(authKeys.navigation(env), navigation(env, admin))
  vi.stubGlobal(
    'fetch',
    vi.fn((path: string, init?: RequestInit) => {
      expect(init?.method || 'GET').toBe('GET')
      const url = new URL(path, 'http://localhost')
      calls.push(url)
      return Promise.resolve(reply(url))
    }),
  )
  const tree = (env: string) => (
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <Ledger env={env} />
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>
  )
  const view = render(tree('main'))
  return { client, switchEnv: () => view.rerender(tree('lab')) }
}

beforeEach(() => {
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

async function setScope(label: string) {
  fireEvent.mouseDown(screen.getByRole('combobox', { name: '范围' }))
  fireEvent.click(await screen.findByRole('option', { name: label }))
  fireEvent.click(screen.getByRole('button', { name: '查询' }))
}

it('环境中同名权限不能替代平台权限', async () => {
  mount(() => page('本地'), false)
  await screen.findByText('本地')
  expect(screen.queryByRole('combobox', { name: '范围' })).toBeNull()
  expect(calls.map((u) => u.pathname)).toEqual([ledger('main')])
})

it.each(['user', 'platform', 'nav', 'env'])(
  '平台请求未完成时切换 %s 丢弃旧范围及回执',
  async (kind) => {
    const late = deferred()
    let n = 0
    const { client, switchEnv } = mount((u) =>
      u.pathname === all
        ? late.promise
        : page('本地' + ++n, u.pathname === ledger('lab') ? 'lab' : 'main'),
    )
    await screen.findByText('本地1')
    await setScope('全部环境')
    await waitFor(() => expect(calls.at(-1)?.pathname).toBe(all))
    act(() => {
      if (kind === 'env') switchEnv()
      else if (kind === 'nav')
        client.setQueryData(authKeys.navigation('main'), navigation('main', false))
      else
        client.setQueryData(
          authKeys.me,
          actor(kind === 'user' ? 'bob' : 'alice', kind !== 'platform'),
        )
    })
    await screen.findByText('本地2')
    await act(async () => {
      late.resolve(page('迟到的跨环境记录', 'lab'))
      await late.promise
    })
    expect(screen.queryByText('迟到的跨环境记录')).toBeNull()
    if (kind === 'platform' || kind === 'nav')
      expect(screen.queryByRole('combobox', { name: '范围' })).toBeNull()
    expect(calls.filter((u) => u.pathname === all)).toHaveLength(1)
  },
)

it('撤权隐藏已经展示的报告，恢复权限不自动重开', async () => {
  const { client } = mount((u) =>
    u.pathname === all
      ? page('外部', 'lab')
      : u.pathname.endsWith('/acceptance-report')
        ? Response.json({ ...row('外部', 'lab'), acceptedBy: '审核样本' })
        : page('本地'),
  )
  await screen.findByText('本地')
  await setScope('全部环境')
  fireEvent.click(await screen.findByText('外部'))
  await screen.findByText('审核样本')
  expect(calls.at(-1)?.pathname).toBe(
    '/api/v1/environments/lab/delivery/projects/demo/acceptance-report',
  )
  act(() => {
    client.setQueryData(authKeys.navigation('main'), navigation('main', false))
  })
  await screen.findByText('本地')
  expect(screen.queryByText('审核样本')).toBeNull()
  expect(screen.queryByText('外部')).toBeNull()
  act(() => {
    client.setQueryData(authKeys.navigation('main'), navigation('main'))
  })
  await screen.findByRole('combobox', { name: '范围' })
  expect(screen.queryByText('审核样本')).toBeNull()
  expect(calls.filter((u) => u.pathname === all)).toHaveLength(1)
})

it('下一页迟回不能替换新搜索的结果，原游标不进入新检索', async () => {
  const late = deferred()
  mount((u) =>
    u.searchParams.has('cursor')
      ? late.promise
      : u.searchParams.has('q')
        ? page('命中')
        : page('首页记录', 'main', 'next+/='),
  )
  await screen.findByText('首页记录')
  fireEvent.click(screen.getByText('下一页'))
  await waitFor(() => expect(calls.at(-1)?.searchParams.get('cursor')).toBe('next+/='))
  const input = screen.getByLabelText(M.search)
  fireEvent.change(input, { target: { value: ' 关键词_% ' } })
  fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
  await screen.findByText('命中')
  await act(async () => {
    late.resolve(page('旧页'))
    await late.promise
  })
  expect(screen.queryByText('旧页')).toBeNull()
  expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({ q: '关键词_%', limit: '20' })
})

it.each([
  { id: 'other' },
  { envId: 'lab' },
  { projectId: 'another' },
  { reportDigest: 'bad' },
  { acceptedAt: '2026-12-19T07:00:00Z' },
  { planDigest: 'wrong-plan' },
])('拒绝错属报告 %#', (fields) => {
  const entry = { ...row('来源'), planDigest: 'plan-sha' }
  expect(() =>
    checkedReport(entry, { ...entry, ...fields } as unknown as AcceptanceReport),
  ).toThrow(M.reportFailed)
})
it.each(['..', '.', 'a/b', 'a?b', ''])('无效目标 %#', (projectId) => {
  expect(() => checkedPage({ items: [{ ...row('来源'), projectId }] }, 'main', true, [])).toThrow()
})
it.each(['', '2026-02-30T12:00:00Z', '0001-01-01T00:00:00Z', '2026-12-12'])(
  '拒绝无效的验收时间 %#',
  (acceptedAt) => {
    expect(() =>
      checkedPage({ items: [{ ...row('来源'), acceptedAt }] }, 'main', false, []),
    ).toThrow(M.failed)
  },
)
it('拒绝游标回环、重复和跨环境行', () => {
  const entry = row('来源')
  expect(() => checkedPage({ items: [entry], nextCursor: 'old' }, 'main', false, ['old'])).toThrow(
    M.invalidCursor,
  )
  expect(() => checkedPage({ items: [entry, entry] }, 'main', false, [])).toThrow()
  expect(() => checkedPage({ items: [entry] }, 'lab', false, [])).toThrow()
})

it('台账报告抽屉完整展示关联入口、导出按钮与固化明细及豁免记录', async () => {
  const openSpy = vi.spyOn(window, 'open').mockImplementation(() => null)
  const fullReport = {
    ...row('订单首装', 'main'),
    versionId: 'v1',
    manifestDigest: 'manifest-sha-1',
    planDigest: 'plan-sha-1',
    executor: 'ops-user',
    acceptedBy: '验收主管',
    acceptedAt: '2026-12-20T07:00:00Z',
    signedBy: '客户代表',
    signedAt: '2026-12-20T07:10:00Z',
    signoffNote: '现网同版本核对一致',
    snapshot: {
      projectName: '订单首装',
      items: [
        {
          id: 'pi-1',
          projectId: 'demo',
          envId: 'main',
          seq: 1,
          tier: 'M2',
          serviceName: 'orders-api',
          targetKey: 'host-01',
          targetKind: 'host',
          action: 'install',
          toVersion: '1.0',
          templateRef: 'tpl-orders',
          templateVersion: 'tpl-v2.3',
          artifactDigest: 'art-sha-999999999999',
          replicas: 1,
          executionStatus: 'succeeded',
          checkStatus: 'passed',
          executionId: 'run-exec-1',
          logTargetId: 'ledger-target',
          attemptCount: 1,
          waived: false,
          durationMs: 1200,
        },
      ],
      waivers: [
        {
          id: 'w-1',
          stepKey: 'precheck',
          planItemId: 'pi-1',
          reason: '测试端口预占说明',
          actorId: 'admin',
          actorName: '豁免确认人',
          createdAt: '2026-12-20T06:55:00Z',
        },
      ],
    },
  }
  mount((u) =>
    u.pathname.endsWith('/acceptance-report')
      ? Response.json(fullReport)
      : Response.json({
          items: [{ ...row('订单首装', 'main'), planDigest: 'plan-sha-1', signedBy: '客户代表' }],
        }),
  )

  fireEvent.click(await screen.findByText('订单首装'))
  expect(await screen.findByText('现网同版本核对一致')).toBeTruthy()

  const projLink = screen.getByRole('link', { name: '查看交付工程' })
  expect(projLink.getAttribute('href')).toBe('/console/env/main/delivery/projects/demo/accept')
  const catLink = screen.getByRole('link', { name: '查看现网实例' })
  expect(catLink.getAttribute('href')).toBe(
    '/console/env/main/delivery/versions/v1/instances?service=orders-api',
  )

  // 固化明细含服务、主机、执行日志链接，展开行可见模板版本与制品摘要
  expect(screen.getByText('orders-api')).toBeTruthy()
  expect(screen.getByText('host-01')).toBeTruthy()
  const logLink = screen.getByRole('link', { name: '日志' })
  expect(logLink.getAttribute('href')).toBe(
    '/console/env/main/ops/runs/run-exec-1?target=ledger-target',
  )
  fireEvent.click(screen.getByRole('button', { name: /展开计划明细/ }))
  expect(await screen.findByText('tpl-v2.3')).toBeTruthy()
  expect(screen.getByText('tpl-orders')).toBeTruthy()
  expect(screen.getByText('测试端口预占说明')).toBeTruthy()
  expect(screen.getByText('豁免确认人')).toBeTruthy()

  // 导出报告支持 PDF / Excel / JSON
  fireEvent.click(screen.getByRole('button', { name: /导出报告/ }))
  fireEvent.click(await screen.findByText('导出 PDF'))
  expect(openSpy).toHaveBeenCalledWith(
    '/api/v1/environments/main/delivery/projects/demo/acceptance-report?format=pdf',
    '_blank',
    'noopener,noreferrer',
  )
})

it('全部环境台账与报告抽屉复用有权可见环境名，同名保留短编号辨识，无权或缺映射安全回退且不跨权查询（F-P604-02）', async () => {
  const envA = '0973bdc7830041234567890abcdef001'
  const envB = 'c754d58f520041234567890abcdef002'
  const envC = 'd899a11e660041234567890abcdef003'
  const envDeleted = 'deadbeef000041234567890abcdef999'

  // 1. 纯映射函数校验：先按 ID 去重再统计重名，同名附短编号辨识，完整 ID 留悬停提示
  const map = buildEnvironmentDisplayMap([
    [
      { id: envA, name: '生产环境' },
      { id: envB, name: '生产环境' },
      { id: envC, name: '预发验证' },
    ],
    [{ id: envC, name: '预发验证' }],
  ])
  expect(map.get(envA)).toEqual({ label: '生产环境（0973bdc7）', title: `生产环境（${envA}）` })
  expect(map.get(envB)).toEqual({ label: '生产环境（c754d58f）', title: `生产环境（${envB}）` })
  expect(map.get(envC)).toEqual({ label: '预发验证', title: `预发验证（${envC}）` })
  expect(map.get(envDeleted)).toBeUndefined()

  // 2. 平台有权用户切到全部环境：非成员环境通过 /system/environments 补充名称，缺失/已移除环境回退“未知环境”而不露 32 位内部编号
  const rows = [
    { ...row('工程甲', envA), id: 'r-a', projectId: 'p-a' },
    { ...row('工程乙', envB), id: 'r-b', projectId: 'p-b' },
    { ...row('工程丙', envC), id: 'r-c', projectId: 'p-c' },
    { ...row('工程丁', envDeleted), id: 'r-d', projectId: 'p-d' },
  ]
  mount(
    (u) => {
      if (u.pathname === all) return Response.json({ items: rows })
      if (u.pathname === '/api/v1/system/environments') {
        return Response.json([
          { id: envA, name: '生产环境' },
          { id: envB, name: '生产环境' },
          { id: envC, name: '预发验证' },
        ])
      }
      if (u.pathname.endsWith('/acceptance-report')) {
        return Response.json({
          ...rows[0],
          acceptedBy: '验收人甲',
          acceptedAt: '2026-12-20T07:00:00Z',
        })
      }
      return page('本地工程', 'main')
    },
    true,
    [
      { id: 'main', name: '默认环境' },
      { id: envA, name: '生产环境' },
    ],
  )

  await screen.findByText('本地工程')
  // 本环境范围不发 /system/environments
  expect(calls.some((u) => u.pathname === '/api/v1/system/environments')).toBe(false)

  await setScope('全部环境')
  expect(await screen.findByText('生产环境（0973bdc7）')).toBeTruthy()
  expect(screen.getByText('生产环境（c754d58f）')).toBeTruthy()
  expect(screen.getByText('预发验证')).toBeTruthy()
  expect(screen.getByText(M.unknownEnv)).toBeTruthy()
  // 表格中不直接露出 32 位内部环境编号
  expect(document.body.textContent).not.toContain(envA)
  expect(document.body.textContent).not.toContain(envDeleted)

  // 点开报告抽屉同样显示可读环境名（含同名短编号辨识）而非 32 位内部编号
  fireEvent.click(screen.getByText('工程甲'))
  await screen.findByText('验收人甲')
  const drawer = document.querySelector("[role='dialog']")!
  expect(drawer.textContent).toContain('生产环境（0973bdc7）')
  expect(drawer.textContent).not.toContain(envA)
})

it('无平台环境权限时仅用当前可见环境名，绝不跨权请求 /system/environments（F-P604-02）', async () => {
  mount(() => page('仅本环境', 'main'), false, [{ id: 'main', name: '默认环境' }])
  await screen.findByText('仅本环境')
  expect(calls.some((u) => u.pathname === '/api/v1/system/environments')).toBe(false)
})

it('台账等待下一页时保留旧行，旧游标和报告不能重复使用', async () => {
  const late = deferred()
  mount((u) => (u.searchParams.has('cursor') ? late.promise : page('本地首页', 'main', 'go-next')))
  const previous = await screen.findByText('本地首页')
  fireEvent.click(screen.getByText('下一页'))
  await waitFor(() => expect(calls.at(-1)?.searchParams.get('cursor')).toBe('go-next'))
  expect(screen.getByText('本地首页')).toBe(previous)
  expect(previous.closest('button')?.disabled).toBe(true)
  expect(screen.queryByText('下一页')).toBeNull()
  expect(screen.queryByText('上一页')).toBeNull()
  await act(async () => {
    late.resolve(page('续页'))
    await late.promise
  })
  const next = await screen.findByText('续页')
  expect(next.closest('button')?.disabled).toBe(false)
  expect(screen.queryByText('本地首页')).toBeNull()
  expect(screen.getByText('上一页')).toBeTruthy()
})

it('台账从全部环境回到本环境时立即隐藏平台行，即使新请求仍在途', async () => {
  const late = deferred()
  let count = 0
  mount((u) =>
    u.pathname === all
      ? page('仅平台可见', 'lab')
      : ++count === 1
        ? page('本地首页')
        : late.promise,
  )
  await screen.findByText('本地首页')
  await setScope('全部环境')
  await screen.findByText('仅平台可见')
  await setScope('本环境')
  await waitFor(() => expect(count).toBe(2))
  expect(screen.queryByText('仅平台可见')).toBeNull()
  await act(async () => {
    late.resolve(page('新首页'))
    await late.promise
  })
  await screen.findByText('新首页')
})
