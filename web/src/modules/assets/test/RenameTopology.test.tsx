import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { msg } from '@/i18n'
import { assetKeys } from '../api'
import { Component } from '../routes'
import { allowsRename, nestedIds } from '../topology/create'
import R from '../topology/rename.json'
import L from '../topology/messages.json'

const read = 'cmdb.asset:read'
const write = 'cmdb.asset:write'
const row = { id: 'p/+甲', name: '原业务', appid: 'app-a', level: 'business', hostIds: ['h1'] }
const saved = { ...row, name: '新  业务' }
const base = '/api/v1/environments/a/cmdb/topology'
const put = 'PUT ' + base + '/' + encodeURIComponent(row.id) + '/name'
const get = 'GET ' + base + '?limit=200'
const tree = (items: object[]) => Response.json({ items, total: items.length })
const ack = (extra: object = {}, status = 200) =>
  Response.json(
    {
      id: row.id,
      name: saved.name,
      appid: row.appid,
      updatedBy: 'u1',
      updatedAt: '2024-02-29T20:30:00+08:00',
      ...extra,
    },
    { status },
  )
const reject = (status: number, field = 'name', code = 'topology_name_changed') =>
  Response.json(
    {
      error: {
        code: status === 422 ? 'VALIDATION_FAILED' : 'GATE_UNSATISFIED',
        message: 'private',
        details: {
          fields: [{ field, message: 'private' }],
          violations: [{ gate: 'topology', code }],
        },
      },
    },
    { status },
  )
const nav = (permissions = [read, write]) => ({ environmentId: 'a', permissions })
const me = (subjectType = 'user') => ({ user: { id: 'u1', subjectType } })

function mount(
  opts: {
    path?: string
    rows?: object[]
    permissions?: string[]
    respond?: (n: number) => Response | Promise<Response>
    refresh?: () => Response | Promise<Response>
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, me())
  client.setQueryData(envKeys.list, [
    { id: 'a', appId: row.appid },
    { id: 'b', appId: 'app-b' },
  ])
  client.setQueryData(authKeys.navigation('a'), nav(opts.permissions))
  client.setQueryData(authKeys.navigation('b'), { ...nav(), environmentId: 'b' })
  const calls: string[] = []
  const bodies: unknown[] = []
  const expired = vi.fn()
  setUnauthenticatedHandler(expired)
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const call = init.method + ' ' + url
    calls.push(call)
    if (init.method !== 'GET') {
      bodies.push(JSON.parse(String(init.body)))
      return opts.respond?.(bodies.length) ?? ack()
    }
    if (call === get)
      return calls.filter((c) => c === get).length === 1
        ? tree(opts.rows ?? [row])
        : (opts.refresh?.() ?? tree([saved]))
    if (url.includes('/b/cmdb/topology')) return tree([{ ...row, name: '乙业务', appid: 'app-b' }])
    if (url.endsWith('/hosts'))
      return tree([{ id: 'h1', hostName: '实例甲', address: '192.0.2.1' }])
    return Response.json([])
  })
  const url =
    '/console/env/a/assets/' +
    (opts.path ?? 'topology') +
    '?treeEnv=a&node=' +
    encodeURIComponent('biz:' + encodeURIComponent(row.id)) +
    '&pageSize=50'
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/assets/*', element: <Component /> },
      { path: '/login', element: <div /> },
    ],
    { initialEntries: [url] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, router, calls, bodies, expired, url }
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  setUnauthenticatedHandler(null)
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
const panel = () => within(screen.getByRole('dialog'))
const input = (name = R.after) => panel().getByLabelText<HTMLInputElement>(name)
const type = (value: string) => fireEvent.change(input(), { target: { value } })
const save = () => fireEvent.click(panel().getByRole('button', { name: msg.common.save }))
const draft = '  新  业务  '
async function open(name = row.name) {
  const item = await screen.findByRole('treeitem', { name })
  fireEvent.click(item.querySelector('button')!)
  fireEvent.click(await screen.findByRole('menuitem', { name: R.rename }))
  await screen.findByRole('dialog')
  expect(input(R.before).readOnly).toBe(true)
  type(draft)
}

it.each(['hosts', 'topology'])(
  '%s 只写名称和原名，双击及回车不重发，回读保留选择和筛选',
  async (path) => {
    const { router, calls, bodies, url } = mount({ path })
    await open()
    const n = calls.length
    act(() => {
      save()
      save()
      fireEvent.keyDown(input(), { key: 'Enter' })
    })
    await screen.findByText(R.done)
    expect(calls.slice(n)).toEqual([put, get])
    expect(bodies).toEqual([{ name: saved.name, expectedName: row.name }])
    expect(
      screen
        .getByRole('treeitem', { name: /新\s+业务/, selected: true })
        .getAttribute('aria-label'),
    ).toBe(saved.name)
    expect(router.state.location.pathname + router.state.location.search).toBe(url)
  },
)

it('归属校验包括两种应用标识、环境标识、内置、伪根和无归属，模块可重命名', () => {
  const target = { actorId: 'u1', appId: 'app-a', env: 'a', key: '' }
  for (const patch of [
    { appid: undefined },
    { appid: 'cmdb_system' },
    { appId: 'app-b' },
    { appid: 'app-b' },
    { envId: 'b' },
    { environmentId: 'b' },
    { projectId: 'b' },
    { name: ' ' },
    { child: [{ id: 'x' }] },
    { children: [{}] },
    { scope: 0 },
    { scope: '0' },
    { objId: 'm_tenant' },
    { obj_id: 'm_tenant' },
    { builtin: true },
    { builtIn: '1' },
    { isBuiltIn: true },
    { isBuiltin: 'true' },
    ...['all', 'unassigned', 'biz:x', 'res:x', '.', '..', ' x'].map((id) => ({ id })),
  ]) {
    expect(allowsRename({ ...row, ...patch }, target, new Set())).toBe(false)
  }
  expect(
    allowsRename({ ...row, level: 'module', appid: undefined, appId: 'app-a' }, target, new Set()),
  ).toBe(true)
  expect(allowsRename(row, target, nestedIds([{ ...saved, child: [{ instId: row.id }] }]))).toBe(
    false,
  )
})

it('内嵌及不明归属不提供重命名', async () => {
  const { bodies } = mount({
    rows: [{ ...row, appid: undefined, child: [{ ...saved, id: 'nested' }] }],
  })
  const parent = await screen.findByRole('treeitem', { name: row.name })
  expect(screen.getByRole('treeitem', { name: /新\s+业务/ }).querySelector('button')).toBeNull()
  fireEvent.click(parent.querySelector('button')!)
  await screen.findByRole('menu')
  expect(screen.queryByText(R.rename)).toBeNull()
  expect(bodies).toEqual([])
})
it('只读操作者没有写菜单', async () => {
  const { bodies } = mount({ permissions: [read] })
  expect(
    (await screen.findByRole('treeitem', { name: row.name })).querySelector('button'),
  ).toBeNull()
  expect(bodies).toEqual([])
})

it.each(['name', 'expectedName', 'body'])('422 %s 定位并保稿，隐藏自由文本', async (field) => {
  const { bodies } = mount({ respond: () => reject(422, field) })
  await open()
  save()
  await panel().findByText(field === 'expectedName' ? R.stale : L.invalid)
  await waitFor(() =>
    expect(document.activeElement).toBe(input(field === 'expectedName' ? R.before : R.after)),
  )
  expect(input().value).toBe(draft)
  expect(document.body.textContent).not.toContain('private')
  expect(bodies).toHaveLength(1)
})

it.each(['topology_name_changed', 'topology_name_referenced'])(
  '409 %s 保稿重读，不重发',
  async (code) => {
    const { calls } = mount({
      respond: () => reject(409, '', code),
      refresh: () => tree([{ ...row, name: '现名称' }]),
    })
    await open()
    const n = calls.length
    save()
    await panel().findByText(code.endsWith('referenced') ? R.referenced : R.conflict)
    await panel().findByText(/现名称/)
    expect(input().value).toBe(draft)
    expect(input().disabled).toBe(true)
    fireEvent.keyDown(input(), { key: 'Enter' })
    expect(calls.slice(n)).toEqual([put, get])
  },
)

it.each([
  () => ack({}, 202),
  () => ack({ id: 'other' }),
  () => ack({ name: 'wrong' }),
  () => ack({ appid: 'app-b' }),
  () => ack({ updatedBy: 'other' }),
  () => ack({ updatedAt: '2026-02-30T01:02:03Z' }),
  () => ack({ envId: 'b' }),
  () => reject(500),
  () => {
    throw new TypeError('offline')
  },
])('未确认结果 %# 锁写，仅主动刷新读取', async (respond) => {
  const { calls } = mount({ respond })
  await open()
  const n = calls.length
  save()
  await panel().findByText(R.unknown)
  expect(input().value).toBe(draft)
  expect(input().disabled).toBe(true)
  expect(screen.queryByText(R.done)).toBeNull()
  fireEvent.keyDown(input(), { key: 'Enter' })
  expect(calls.slice(n)).toEqual([put])
  fireEvent.click(panel().getByText(msg.common.refresh))
  await panel().findByText(/当前名称/)
  expect(calls.slice(n)).toEqual([put, get])
  expect(screen.queryByText(R.done)).toBeNull()
})

it('回读失败后只能主动读树，保留草稿和原选择', async () => {
  const { calls } = mount({
    refresh: vi
      .fn()
      .mockReturnValueOnce(reject(500))
      .mockReturnValueOnce(tree([saved])),
  })
  await open()
  const n = calls.length
  save()
  await panel().findByText(L.failed)
  expect(input().value).toBe(draft)
  expect(input().disabled).toBe(true)
  fireEvent.click(panel().getByText(msg.common.refresh))
  await panel().findByText(/当前名称/)
  expect(calls.slice(n)).toEqual([put, get, get])
  expect(screen.queryByText(R.done)).toBeNull()
})

it('不符的回读不报成功、不再次提交', async () => {
  const { bodies } = mount({ refresh: () => tree([row]) })
  await open()
  save()
  await panel().findByText(R.changed)
  expect(bodies).toHaveLength(1)
  expect(screen.queryByText(R.done)).toBeNull()
})

it('未更名、空白、超限和提交同轮撤权均不发 PUT', async () => {
  const { client, bodies } = mount()
  await open()
  for (const [v, issue] of [
    [' ' + row.name, R.same],
    ['　 ', L.required],
    ['甲'.repeat(22000), R.size],
  ]) {
    type(v)
    save()
    await panel().findByText(issue)
  }
  type(draft)
  act(() => {
    client.setQueryData(authKeys.navigation('a'), nav([read]))
    save()
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(bodies).toEqual([])
})
it('提交前缓存已改名时锁写', async () => {
  const { client, bodies } = mount()
  await open()
  await act(async () => {
    client.setQueryData(assetKeys.topology('a'), { items: [{ ...row, name: '新记录' }] })
  })
  save()
  await panel().findByText(R.stale)
  expect(bodies).toEqual([])
})
it.each([403, 404])('拒绝 %i 后不重发或读树', async (status) => {
  const { calls } = mount({ respond: () => reject(status) })
  await open()
  const n = calls.length
  save()
  await panel().findByText(status === 403 ? L.denied : R.gone)
  expect(calls.slice(n)).toEqual([put])
})
it('当前会话的 401 登录返回原地址', async () => {
  const { url, router } = mount({ respond: () => reject(401) })
  await open()
  save()
  await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
  expect(new URLSearchParams(router.state.location.search).get('returnTo')).toBe(url)
})

it.each(['换环境', '换主体', '撤权恢复'])(
  '%s 后旧 401 不跳转、不改新草稿、不追加读写',
  async (kind) => {
    let release!: (r: Response) => void
    const held = new Promise<Response>((resolve) => {
      release = resolve
    })
    const { client, router, calls, expired } = mount({ respond: () => held })
    await open()
    save()
    await waitFor(() => expect(calls).toContain(put))
    if (kind === '换环境') await act(() => router.navigate('/console/env/b/assets/topology'))
    else if (kind === '换主体')
      await act(async () => {
        client.setQueryData(authKeys.me, me('service_account'))
      })
    else {
      await act(async () => {
        client.setQueryData(authKeys.navigation('a'), nav([read]))
      })
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
      await act(async () => {
        client.setQueryData(authKeys.navigation('a'), nav())
      })
    }
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await open(kind === '换环境' ? '乙业务' : row.name)
    type('新草稿')
    const n = calls.length
    await act(async () => release(reject(401)))
    expect(expired).not.toHaveBeenCalled()
    expect(input().value).toBe('新草稿')
    expect(calls).toHaveLength(n)
  },
)
