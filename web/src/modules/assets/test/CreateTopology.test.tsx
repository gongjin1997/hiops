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
import { createdId, requestBody, type NodeInput } from '../topology/create'
import L from '../topology/messages.json'

const B = msg.assets.topology.business
const read = 'cmdb.asset:read'
const write = 'cmdb.asset:write'
const page = (env: string, path: string) => '/console/env/' + env + '/assets/' + path
const base = (env: string) => '/api/v1/environments/' + env + '/cmdb/topology'
const parent = { id: 'p/+甲', name: '业务甲', level: 'business', appid: 'app-a' }
const child = { id: 'c', name: '集群甲', parentId: parent.id, level: 'cluster', appid: 'app-a' }
const initial = [
  parent,
  child,
  { id: 'm', name: '模块甲', parentId: 'c', level: 'module', appid: 'app-a' },
]
const target = { appId: 'app-a', actorId: 'u1' }
const id = 'new/节点 #+%2F'
const hidden = 'synthetic-private-marker'
const error = (status: number, fields?: unknown) =>
  Response.json(
    {
      error: {
        code: status === 422 ? 'VALIDATION_FAILED' : 'ERROR',
        message: hidden,
        details: { fields },
      },
    },
    { status },
  )
function receipt(v: NodeInput) {
  return {
    ...v,
    id,
    parentId: v.parentId ?? '',
    level: v.level ?? '',
    hostIds: v.hostIds ?? null,
    description: v.description ?? '',
    appid: 'app-a',
    updatedBy: 'u1',
    updatedAt: '2024-02-29T22:30:00.123456789+08:00',
  }
}
const ok = (v: NodeInput) => Response.json(receipt(v), { status: 201 })
const nav = (env: string, permissions = [read, write]) => ({ environmentId: env, permissions })
const me = (userId = 'u1', subjectType = 'user') => ({ user: { id: userId, subjectType } })
const envs = (appId = 'app-a') => [
  { id: 'a', name: '甲区', appId },
  { id: 'b', name: '乙区', appId: 'app-b' },
]
function mount(
  opts: {
    path?: string
    search?: string
    permissions?: string[]
    rows?: object[]
    respond?: (body: NodeInput, n: number) => Response | Promise<Response>
    refresh?: (n: number) => Response | Promise<Response>
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, me())
  client.setQueryData(envKeys.list, envs())
  for (const env of ['a', 'b'])
    client.setQueryData(authKeys.navigation(env), nav(env, opts.permissions))
  const reads: string[] = []
  const writes: NodeInput[] = []
  const calls: string[] = []
  const expired = vi.fn()
  setUnauthenticatedHandler(expired)
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    calls.push(init.method + ' ' + url)
    if (init.method !== 'GET') {
      const body = JSON.parse(String(init.body))
      writes.push(body)
      return opts.respond?.(body, writes.length) ?? ok(body)
    }
    const env = url.includes('/b/') ? 'b' : 'a'
    if (url === base(env) + '?limit=200') {
      reads.push(url)
      if (reads.length > 1 && opts.refresh) return opts.refresh(reads.length)
      const items =
        env === 'b'
          ? [{ ...parent, name: '业务乙', appid: 'app-b' }]
          : [...(opts.rows ?? initial), ...writes.slice(-1).map(receipt)]
      return Response.json({ items, total: items.length })
    }
    if (url.endsWith('/hosts'))
      return Response.json({
        items: [{ id: 'h1', hostName: '主机甲', address: '192.0.2.1' }],
        total: 1,
      })
    return Response.json([])
  })
  const path = opts.path ?? 'topology'
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/assets/*', element: <Component /> },
      { path: '/login', element: <div /> },
    ],
    { initialEntries: [page('a', path) + (opts.search ?? '')] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, router, writes, reads, calls, expired, path }
}
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  setUnauthenticatedHandler(null)
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
const panel = () => within(screen.getByRole('dialog'))
const input = (name: string) => panel().getByRole<HTMLInputElement>('textbox', { name })
const type = (name: string, value: string) => fireEvent.change(input(name), { target: { value } })
const submit = () => fireEvent.click(panel().getByRole('button', { name: B.add }))
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
async function open(name?: string) {
  if (name) {
    const item = await screen.findByRole('treeitem', { name })
    fireEvent.click(item.querySelector('button')!)
    fireEvent.click(await screen.findByRole('menuitem', { name: B.addChild }))
  } else fireEvent.click(await screen.findByRole('button', { name: B.add }))
  await screen.findByRole('dialog')
  type(B.name, '  新  节点  ')
}

for (const path of ['hosts', 'topology']) {
  it.each([
    [undefined, undefined, 'business'],
    [parent.name, parent.id, 'cluster'],
    [child.name, child.id, 'module'],
  ] as const)(path + ' 完整 201 后选中正确节点并保留筛选 %#', async (name, parentId, level) => {
    const { router, calls, writes, reads } = mount({
      path,
      search: '?q=主机&channel=none&page=4&pageSize=50&before=cursor',
    })
    await open(name)
    expect(input(B.facts.parent).value).toBe(name ?? B.root)
    expect(input(B.facts.parent).readOnly).toBe(true)
    type(B.description, '  第一行\n  第二行  ')
    submit()
    await closed()
    await screen.findByText(B.added)
    expect(writes).toStrictEqual([
      { name: '新  节点', level, description: '第一行\n  第二行', ...(parentId && { parentId }) },
    ])
    expect(calls.filter((c) => !c.startsWith('GET '))).toEqual(['POST ' + base('a')])
    expect(reads).toHaveLength(2)
    expect(Object.fromEntries(new URLSearchParams(router.state.location.search))).toEqual({
      q: '主机',
      channel: 'none',
      pageSize: '50',
      treeEnv: 'a',
      node: 'biz:' + encodeURIComponent(id),
    })
    const selected = await screen.findByRole('treeitem', { selected: true, name: /新\s+节点/ })
    expect(selected.getAttribute('aria-label')).toBe('新  节点')
  })
  it(path + ' 422 映射首错，清一处保留其余字段，手动修正后只再提交一次', async () => {
    const { writes, reads } = mount({
      path,
      respond: (v, n) =>
        n === 1
          ? error(422, [
              { field: 'hostIds[1]', message: hidden },
              { field: 'hostIds[1]' },
              { field: 'description' },
              { field: 'name', message: hidden },
              { field: '__proto__' },
              null,
            ])
          : ok(v),
    })
    await open(parent.name)
    type(B.description, ' 保留说明 ')
    submit()
    await panel().findByText(L.invalidForm)
    await waitFor(() => expect(document.activeElement).toBe(input(B.name)))
    expect(panel().getAllByText(L.hostIndex.replace('{n}', '2'))).toHaveLength(1)
    expect(input(B.name).value).toBe('  新  节点  ')
    expect(input(B.description).value).toBe(' 保留说明 ')
    expect(document.body.textContent).not.toContain(hidden)
    type(B.name, '改名')
    await waitFor(() => expect(panel().getAllByText(L.invalid)).toHaveLength(1))
    expect(reads).toHaveLength(1)
    expect(writes).toHaveLength(1)
    submit()
    await closed()
    expect(writes).toEqual([writes[0], { ...writes[0], name: '改名' }])
  })
}

it('请求去外空白并保留主机编号原顺序、重复和空值', () => {
  const fields = {
    name: ' 项  目 ',
    level: ' cluster ',
    description: ' x\n y ',
    hostIds: [' 2 ', '1', '1'],
  }
  const body = requestBody(fields, parent)
  expect(body).toEqual({
    name: '项  目',
    level: 'cluster',
    description: 'x\n y',
    hostIds: fields.hostIds,
    parentId: parent.id,
  })
  expect(createdId(receipt(body), body, target, initial)).toBe(id)
  for (const hostIds of [['1', ' 2 ', '1'], ['2', '1', '1'], [' 2 ', '1'], null, '1', {}]) {
    expect(createdId({ ...receipt(body), hostIds }, body, target, initial)).toBeUndefined()
  }
  for (const hostIds of [undefined, null, []]) {
    const empty = requestBody({ name: 'x', level: null, description: null, hostIds })
    expect(createdId(receipt(empty), empty, target, [])).toBe(id)
    expect(
      createdId({ ...receipt(empty), hostIds: hostIds ? null : [] }, empty, target, []),
    ).toBeUndefined()
  }
})

const sample = requestBody({ name: 'demo', level: 'cluster' }, parent)
it.each(Object.keys(receipt(sample)))('201 省略 %s 不确认', (key) => {
  const reply: Record<string, unknown> = receipt(sample)
  delete reply[key]
  expect(createdId(reply, sample, target, initial)).toBeUndefined()
})
it.each([
  { id: '' },
  { id: ' ' },
  { id: parent.id },
  { id: child.id },
  { id: 1 },
  { appid: 'app-b' },
  { name: 'other' },
  { parentId: null },
  { parentId: '' },
  { level: 'module' },
  { level: null },
  { description: null },
  { description: 'different' },
  { hostIds: [] },
  { hostIds: 'h1' },
  { updatedBy: '  ' },
  { updatedBy: 'u2' },
  { updatedAt: '7' },
  { updatedAt: '2026-02-30T12:00:00Z' },
  { updatedAt: '2026-02-28T12:00:00+24:10' },
])('201 字段或目标异常 %# 不确认', (patch) => {
  expect(createdId({ ...receipt(sample), ...patch }, sample, target, initial)).toBeUndefined()
})

it.each([{ appId: target.appId }, { extra: null }])(
  '201 额外字段即使无冲突也不确认 %#',
  (extra) => {
    expect(createdId({ ...receipt(sample), ...extra }, sample, target, initial)).toBeUndefined()
  },
)

for (const [path, name] of [
  ['topology', undefined],
  ['hosts', parent.name],
] as const) {
  it.each([
    ['appId', 'app-b'],
    ['envId', 'b'],
    ['environmentId', 'b'],
    ['projectId', 'b'],
  ] as const)(
    path + ' 201 额外字段 %s 冲突时保稿锁写，主动核对仅读当前环境',
    async (key, value) => {
      const { router, calls } = mount({
        path,
        search: '?q=demo',
        respond: (v) => Response.json({ ...receipt(v), [key]: value }, { status: 201 }),
      })
      await open(name)
      type(B.description, ' 保留说明 ')
      const before = calls.length
      const location = router.state.location
      const expectLocked = () => {
        expect(router.state.location).toEqual(location)
        expect(screen.queryByText(B.added)).toBeNull()
        expect(panel().queryByText(B.add)).toBeNull()
        expect(input(B.name).value).toBe('  新  节点  ')
        expect(input(B.name).disabled).toBe(true)
        expect(input(B.description).value).toBe(' 保留说明 ')
      }
      submit()
      await panel().findByText(L.uncertain)
      expectLocked()
      fireEvent.keyDown(input(B.name), { key: 'Enter' })
      expect(calls.slice(before)).toEqual(['POST ' + base('a')])
      fireEvent.click(panel().getByText(msg.common.refresh))
      await panel().findByText(L.refreshed)
      expectLocked()
      expect(calls.slice(before)).toEqual(['POST ' + base('a'), 'GET ' + base('a') + '?limit=200'])
    },
  )
}

it.each([200, 202, 204, 408, 500, 'offline', 'wrong-parent', 'wrong-hosts', 'missing-id'] as const)(
  '结果未确认 %s 锁写保稿，仅主动刷新只读核对',
  async (state) => {
    const { router, calls, writes, reads } = mount({
      respond: (v) => {
        if (state === 'offline') throw new TypeError(hidden)
        if (state === 204) return new Response(null, { status: 204 })
        if (typeof state === 'number')
          return state >= 400 ? error(state) : Response.json(receipt(v), { status: state })
        const patch =
          state === 'wrong-parent'
            ? { parentId: '' }
            : state === 'wrong-hosts'
              ? { hostIds: [] }
              : { id: undefined }
        return Response.json({ ...receipt(v), ...patch }, { status: 201 })
      },
      refresh: (n) =>
        n === 2 ? error(500) : Response.json({ items: initial, total: initial.length }),
    })
    await open(parent.name)
    submit()
    await panel().findByText(L.uncertain)
    expect(screen.queryByText(B.added)).toBeNull()
    expect(panel().queryByText(B.add)).toBeNull()
    expect(input(B.name).value).toBe('  新  节点  ')
    expect(input(B.name).disabled).toBe(true)
    expect(document.body.textContent).not.toContain(hidden)
    fireEvent.keyDown(input(B.name), { key: 'Enter' })
    expect(reads).toHaveLength(1)
    const before = calls.length
    fireEvent.click(panel().getByText(msg.common.refresh))
    await panel().findByText(L.failed)
    fireEvent.click(panel().getByText(msg.common.refresh))
    await panel().findByText(L.refreshed)
    expect(calls.slice(before)).toEqual(Array(2).fill('GET ' + base('a') + '?limit=200'))
    expect(panel().queryByText(B.add)).toBeNull()
    expect(writes).toHaveLength(1)
    expect(router.state.location.search).toBe('')
  },
)

it.each([
  ['parentId', B.facts.parent],
  ['level', B.level],
  ['hostIds[0]', L.hosts],
  ['description', B.description],
] as const)('422 %s 定位对应控件', async (key, label) => {
  const { writes } = mount({ respond: () => error(422, [{ field: key, message: hidden }]) })
  await open(parent.name)
  submit()
  await waitFor(() => expect(document.activeElement).toBe(panel().getByLabelText(label)))
  if (key === 'parentId') {
    expect(panel().queryByText(B.add)).toBeNull()
    expect(input(B.name).disabled).toBe(true)
  }
  expect(input(B.name).value).toBe('  新  节点  ')
  expect(document.body.textContent).not.toContain(hidden)
  expect(writes).toHaveLength(1)
})

it('当前主体 401 保留路径和查询串，登录只跳一次', async () => {
  const search = '?q=demo&from=a%2Fb'
  const { writes, router, expired, reads, path } = mount({ search, respond: () => error(401) })
  await open()
  submit()
  await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
  expect(router.state.historyAction).toBe('REPLACE')
  expect(new URLSearchParams(router.state.location.search).get('returnTo')).toBe(
    page('a', path) + search,
  )
  expect(expired).not.toHaveBeenCalled()
  expect(writes).toHaveLength(1)
  expect(reads).toHaveLength(1)
})
it.each([403, 404, 409])('明确拒绝 %i 后禁止再次提交', async (status) => {
  const { writes, router, reads } = mount({ respond: () => error(status) })
  await open(parent.name)
  submit()
  await panel().findByText(status === 403 ? L.denied : L.changed)
  expect(panel().queryByText(B.add)).toBeNull()
  expect(input(B.name).value).toBe('  新  节点  ')
  expect(writes).toHaveLength(1)
  expect(router.state.location.search).toBe('')
  expect(reads).toHaveLength(1)
})
it('去外空白后缺名称、含空字符或超过 64 KiB 均零写', async () => {
  const { writes } = mount()
  await open()
  type(B.name, '  　 ')
  submit()
  await panel().findByText(L.required)
  type(B.name, 'x')
  type(B.description, 'abc\0')
  submit()
  await panel().findByText(L.zero)
  type(B.description, '甲'.repeat(22000))
  submit()
  await panel().findByText(L.limit)
  expect(writes).toHaveLength(0)
})
it('父节点同号改名后不追加写，不回退成根节点', async () => {
  const { client, writes } = mount()
  await open(parent.name)
  await act(async () => {
    client.setQueryData(assetKeys.topology('a'), { items: [{ ...parent, name: 'changed' }] })
  })
  submit()
  await panel().findByText(L.changed)
  expect(writes).toHaveLength(0)
})
it('未获得资产写权不能新建，模型写权不能替代', async () => {
  const { writes } = mount({ permissions: [read, 'cmdb.model:write'] })
  await screen.findByRole('treeitem', { name: parent.name })
  expect(screen.queryByText(B.add)).toBeNull()
  expect(within(screen.getByRole('tree')).queryByRole('button')).toBeNull()
  expect(writes).toHaveLength(0)
})
it('内置、明确异属和内嵌记录无写入口，模块不能新建子节点', async () => {
  const rows = [
    { ...parent, appid: 'cmdb_system' },
    { ...child, appId: 'app-b' },
    initial[2],
    { id: 'foreign', name: '异属', environmentId: 'b' },
    { id: 'legacy', name: '旧树', child: [{ id: 'nested', name: '内嵌' }] },
  ]
  mount({ rows })
  for (const name of [parent.name, child.name, '异属', '内嵌']) {
    const row = await screen.findByRole('treeitem', { name })
    expect(row.querySelector('button')).toBeNull()
  }
  const leaf = screen.getByRole('treeitem', { name: '模块甲' })
  fireEvent.click(leaf.querySelector('button')!)
  const menu = within(await screen.findByRole('menu'))
  expect(menu.queryByRole('menuitem', { name: B.addChild })).toBeNull()
  expect(menu.getAllByRole('menuitem').map((item) => item.textContent)).toEqual(['重命名', '删除'])
})

function delayed() {
  let release!: (result: Response) => void
  const response = new Promise<Response>((resolve) => {
    release = resolve
  })
  return { response, release }
}
it('连点、回车和 Esc 不重发，成功仅读回一次', async () => {
  const held = delayed()
  const { writes, reads } = mount({ respond: () => held.response })
  await open()
  const button = panel().getByRole('button', { name: B.add })
  act(() => {
    fireEvent.click(button)
    fireEvent.click(button)
    fireEvent.click(button)
  })
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(input(B.name).disabled).toBe(true)
  fireEvent.keyDown(input(B.name), { key: 'Enter' })
  fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
  expect(reads).toHaveLength(1)
  expect(writes).toHaveLength(1)
  await act(async () => held.release(ok(writes[0])))
  await closed()
  expect(writes).toHaveLength(1)
  expect(reads).toHaveLength(2)
})

for (const changeKind of ['换主体编号', '换主体类型', '换应用', '换环境', '撤权后恢复']) {
  it.each([401, 422, 201])(
    '%i ' + changeKind + ' 后旧响应不跳转、不选中、不读写并保留新草稿',
    async (status) => {
      const held = delayed()
      const { client, router, writes, calls, expired, path } = mount({
        respond: () => held.response,
        path: changeKind === '换环境' ? 'hosts' : 'topology',
      })
      await open(parent.name)
      submit()
      await waitFor(() => expect(writes).toHaveLength(1))
      if (changeKind === '换主体编号' || changeKind === '换主体类型') {
        await act(async () => {
          client.setQueryData(
            authKeys.me,
            changeKind === '换主体编号' ? me('u2') : me('u1', 'service_account'),
          )
        })
      } else if (changeKind === '换应用') {
        await act(async () => {
          client.setQueryData(envKeys.list, envs('replacement'))
        })
      } else if (changeKind === '换环境') {
        await act(() => router.navigate(page('b', path)))
      } else {
        await act(async () => {
          client.setQueryData(authKeys.navigation('a'), nav('a', [read]))
        })
        await closed()
        await act(async () => {
          client.setQueryData(authKeys.navigation('a'), nav('a'))
        })
      }
      await closed()
      await open()
      type(B.name, '新草稿')
      const n = calls.length
      const navigated = vi.fn()
      const stop = router.subscribe(navigated)
      await act(async () =>
        held.release(status === 201 ? ok(writes[0]) : error(status, [{ field: 'name' }])),
      )
      stop()
      expect(navigated).not.toHaveBeenCalled()
      expect(expired).not.toHaveBeenCalled()
      expect(calls).toHaveLength(n)
      expect(writes).toHaveLength(1)
      expect(input(B.name).value).toBe('新草稿')
      expect(input(B.name).disabled).toBe(false)
      for (const label of [B.added, L.invalid, L.denied, L.uncertain])
        expect(screen.queryByText(label)).toBeNull()
    },
  )
}
it('主动核对期间换人，旧 GET 的 401 不触发全局退出', async () => {
  const held = delayed()
  const { client, router, calls, reads, writes, expired } = mount({
    respond: () => Response.json({}, { status: 202 }),
    refresh: () => held.response,
  })
  await open()
  submit()
  await panel().findByText(L.uncertain)
  fireEvent.click(panel().getByText(msg.common.refresh))
  await waitFor(() => expect(reads).toHaveLength(2))
  await act(async () => {
    client.setQueryData(authKeys.me, me('another'))
  })
  await closed()
  await open()
  const n = calls.length
  await act(async () => held.release(error(401)))
  expect(input(B.name).value).toBe('  新  节点  ')
  expect(expired).not.toHaveBeenCalled()
  expect(router.state.location.pathname).toBe(page('a', 'topology'))
  expect(calls).toHaveLength(n)
  expect(writes).toHaveLength(1)
})

it('提交同轮撤权零写', async () => {
  const { client, writes } = mount()
  await open()
  const button = panel().getByRole('button', { name: B.add })
  act(() => {
    client.setQueryData(authKeys.navigation('a'), nav('a', [read]))
    fireEvent.click(button)
  })
  await closed()
  expect(writes).toHaveLength(0)
})
