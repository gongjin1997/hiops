import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { msg } from '@/i18n'
import { adminKeys } from '../api'
import { Component } from '../routes'

const A = '/api/v1/system/environments/a/members'
const B = '/api/v1/system/environments/b/members'
const me = { user: { id: 'me', subjectType: 'user', isAdmin: false } }
const member = {
  id: 'other',
  username: 'other',
  name: '甲成员',
  role: 'viewer',
  level: 'read',
  status: 'active',
}
const peer = { ...member, id: 'next', username: 'next', name: '乙成员' }
const grant = (id: string, write = true) => {
  const permissions = write ? ['env.member:read', 'env.member:write'] : ['env.member:read']
  return {
    environmentId: id,
    permissions,
    envPermissions: permissions,
    platformPermissions: [],
    items: [],
  }
}
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const M = msg.admin.env.members
const C = msg.admin.common
const fail = (status: number) => Response.json({ error: { message: 'private-error' } }, { status })
type Read = { path: string; method: string; signal?: AbortSignal | null }
const calls: Read[] = []

function mount(
  reply?: (call: Read) => Response | Promise<Response> | undefined,
  nav = grant('a'),
  section = 'members',
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, me)
  client.setQueryData(envKeys.list, [
    { id: 'a', name: '甲区' },
    { id: 'b', name: '乙区' },
  ])
  client.setQueryData(authKeys.navigation('a'), nav)
  client.setQueryData(authKeys.navigation('b'), grant('b'))
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const path = new URL(input, 'http://localhost').pathname
    const call = { path, method: init.method!, signal: init.signal }
    calls.push(call)
    const custom = reply?.(call)
    if (custom) return custom
    if (call.method === 'GET' && path === A) return Response.json([member])
    if (call.method === 'GET' && path === B) return Response.json([peer])
    return fail(404)
  })
  const router = createMemoryRouter([{ path: '/console/admin/*', element: <Component /> }], {
    initialEntries: ['/console/admin/environments/a/' + section],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, router }
}

beforeEach(() => {
  calls.length = 0
  const get = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => get(el))
})
afterEach(() => {
  cleanup()
  setUnauthenticatedHandler(null)
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  expect(calls.some((c) => c.path === '/api/v1/accounts' || c.path === A.slice(0, -8))).toBe(false)
})

it.each([grant('b'), grant('a', false), { ...grant('a'), envPermissions: [] }])(
  '错环境、降级或缺少目标授权，成员不挂载 %#',
  async (nav) => {
    mount(undefined, nav)
    await screen.findByText(msg.shell.states.forbiddenBlockTitle)
    expect(calls).toHaveLength(0)
    expect(screen.queryByText(M.add)).toBeNull()
  },
)

it('成员权限不能打开同级平台设置', async () => {
  mount(undefined, grant('a'), 'basic')
  await screen.findByText(msg.shell.states.forbiddenPageTitle)
  expect(calls).toHaveLength(0)
})

it('环境管理只按登录名查找，三级说明可见，变更输入不得沿用旧选择', async () => {
  mount((call) => (call.path.endsWith('/lookup') ? Response.json(peer) : undefined))
  await click(M.add)
  for (const text of Object.values(C.levelHints)) expect(screen.getByText(text)).toBeTruthy()
  const input = screen.getByPlaceholderText(M.lookupPlaceholder)
  fireEvent.change(input, { target: { value: peer.username } })
  await click(M.lookupBtn)
  await screen.findByText(M.lookupFound(peer.name, peer.username))
  fireEvent.change(input, { target: { value: 'another' } })
  await click(C.save)
  expect(calls.map((c) => c.method)).toEqual(['GET', 'GET'])
})

it.each(['list', 'lookup', 'PUT', 'DELETE'])(
  '%s 期间撤权，取消请求，迟到的 401 不得触发重定向',
  async (stage) => {
    let finish!: (v: Response) => void
    const pending = new Promise<Response>((resolve) => {
      finish = resolve
    })
    const match = (c: Read) =>
      stage === 'list'
        ? c.path === A
        : stage === 'lookup'
          ? c.path.endsWith('/lookup')
          : c.method === stage
    const { client } = mount((c) => (match(c) ? pending : undefined))
    const redirect = vi.fn()
    setUnauthenticatedHandler(redirect)
    if (stage === 'lookup') {
      await click(M.add)
      fireEvent.change(screen.getByPlaceholderText(M.lookupPlaceholder), {
        target: { value: peer.username },
      })
      await click(M.lookupBtn)
    }
    if (stage === 'PUT') {
      await click(M.adjustLevel)
      await click(C.save)
    }
    if (stage === 'DELETE') {
      const row = (await screen.findByText(member.name)).closest('tr')!
      fireEvent.click(within(row).getByRole('button', { name: msg.common.more }))
      fireEvent.click(await screen.findByRole('menuitem', { name: C.remove }))
      fireEvent.click(
        within(await screen.findByRole('dialog')).getByRole('button', { name: C.remove }),
      )
    }
    await waitFor(() => expect(calls.some(match)).toBe(true))
    const count = calls.length
    act(() => {
      client.setQueryData(authKeys.navigation('a'), grant('a', false))
    })
    await screen.findByText(msg.shell.states.forbiddenBlockTitle)
    expect(calls.find(match)?.signal?.aborted).toBe(true)
    await act(async () => {
      finish(fail(401))
      await pending
    })
    expect(redirect).not.toHaveBeenCalled()
    expect(screen.queryByText(member.name)).toBeNull()
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(calls).toHaveLength(count)
    await waitFor(() =>
      expect(client.getQueriesData({ queryKey: adminKeys.envMembers('a') })).toEqual([]),
    )
  },
)

it.each(['换环境', '换用户'])('%s 期间中断调整，丢弃迟回，恢复后重读且不重发', async (change) => {
  let finish!: (v: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { client, router } = mount((c) => (c.method === 'PUT' ? pending : undefined))
  await click(M.adjustLevel)
  await click(C.save)
  await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
  if (change === '换环境') {
    await act(() => router.navigate('/console/admin/environments/b/members'))
    await screen.findByText(peer.name)
  } else {
    act(() => {
      client.setQueryData(authKeys.navigation('a'), grant('a', false))
      client.setQueryData(authKeys.me, { user: { ...me.user, id: 'next' } })
    })
    await screen.findByText(msg.shell.states.forbiddenBlockTitle)
  }
  expect(screen.queryByText(member.name)).toBeNull()
  expect(calls.find((c) => c.method === 'PUT')?.signal?.aborted).toBe(true)
  await act(async () => {
    finish(Response.json(member))
    await pending
  })
  expect(screen.queryByText(M.levelUpdated)).toBeNull()
  expect(calls.filter((c) => c.path === A)).toHaveLength(1)
  if (change === '换环境') await act(() => router.navigate('/console/admin/environments/a/members'))
  else
    act(() => {
      client.setQueryData(authKeys.me, me)
      client.setQueryData(authKeys.navigation('a'), grant('a'))
    })
  await screen.findByText(member.name)
  expect(calls.filter((c) => c.path === A)).toHaveLength(2)
  expect(calls.filter((c) => c.method !== 'GET')).toHaveLength(1)
})

it('错属的查找结果不能转为可保存账号', async () => {
  mount((c) => (c.path.endsWith('/lookup') ? Response.json(peer) : undefined))
  await click(M.add)
  fireEvent.change(screen.getByPlaceholderText(M.lookupPlaceholder), {
    target: { value: 'different' },
  })
  await click(M.lookupBtn)
  await screen.findByText(msg.common.errors.internal)
  await click(C.save)
  expect(calls.every((c) => c.method === 'GET')).toBe(true)
})

const settings = (id: string) => `/api/v1/environments/${id}/settings`
const releaseGrant = (id: string) => ({
  ...grant(id),
  permissions: ['env.settings:write'],
  envPermissions: ['env.settings:write'],
})
const data = (env: string) => ({
  environments: [{ slug: 'same', name: env + '目标', revision: 1 }],
  applications: [
    { slug: 'same', name: env + '应用', description: '', revision: 1, archived: false },
  ],
})
const E = msg.admin.env

it.each(['targets', 'apps'])(
  '管理级直达 %s 只请求本环境设置，切换页签时清空抽屉',
  async (section) => {
    const { router } = mount(
      (c) => (c.path === settings('a') ? Response.json(data('甲')) : undefined),
      releaseGrant('a'),
      section,
    )
    const targets = section === 'targets'
    await screen.findByText(targets ? '甲目标' : '甲应用')
    expect(screen.queryByText(E.sections.basic)).toBeNull()
    expect(screen.queryByText(E.sections.members)).toBeNull()
    await click(targets ? E.targets.add : E.apps.add)
    const drawer = await screen.findByRole('dialog')
    fireEvent.change(
      within(drawer).getByLabelText(targets ? E.targets.slugLabel : E.apps.slugLabel),
      { target: { value: 'draft-a' } },
    )
    const next = targets ? 'apps' : 'targets'
    fireEvent.click(screen.getByRole('tab', { name: E.sections[next], hidden: true }))
    await screen.findByText(targets ? '甲应用' : '甲目标')
    expect(router.state.location.pathname).toBe('/console/admin/environments/a/' + next)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.queryByDisplayValue('draft-a')).toBeNull()
    expect(calls.every((c) => c.path === settings('a') && c.method === 'GET')).toBe(true)
  },
)

it.each([
  grant('a'),
  grant('a', false),
  releaseGrant('b'),
  { ...releaseGrant('a'), envPermissions: [] },
  { ...releaseGrant('a'), permissions: [] },
])('管理成员权、只读、其他环境和不完整授权均不能读取发布设置 %#', async (nav) => {
  const { router } = mount(undefined, nav, 'targets')
  await screen.findByText(msg.shell.states.forbiddenBlockTitle)
  await act(() => router.navigate('/console/admin/environments/a/apps'))
  await screen.findByText(msg.shell.states.forbiddenBlockTitle)
  expect(calls).toHaveLength(0)
  expect(screen.queryByText(E.apps.add)).toBeNull()
})

it('有环境设置权仍不能进入平台基本信息', async () => {
  mount(undefined, releaseGrant('a'), 'basic')
  await screen.findByText(msg.shell.states.forbiddenPageTitle)
  expect(calls).toHaveLength(0)
})

it('同标识跨环境切换只显示新环境，旧环境迟回不得覆盖', async () => {
  let finish!: (r: Response) => void
  const slow = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { client, router } = mount(
    (c) =>
      c.path === settings('a')
        ? slow
        : c.path === settings('b')
          ? Response.json(data('乙'))
          : undefined,
    releaseGrant('a'),
    'targets',
  )
  await waitFor(() => expect(calls.some((c) => c.path === settings('a'))).toBe(true))
  act(() => {
    client.setQueryData(authKeys.navigation('b'), releaseGrant('b'))
  })
  await act(() => router.navigate('/console/admin/environments/b/targets'))
  await screen.findByText('乙目标')
  expect(calls.find((c) => c.path === settings('a'))?.signal?.aborted).toBe(true)
  await act(async () => {
    finish(Response.json(data('甲')))
    await slow
  })
  expect(screen.queryByText('甲目标')).toBeNull()
  expect(screen.getByText('乙目标')).toBeTruthy()
  expect(calls.map((c) => c.path)).toEqual([settings('a'), settings('b')])
})

it.each(['降级', '移出环境', '换到无权环境'])('%s 时卸载原应用列表和归档确认', async (change) => {
  const { client, router } = mount(
    (c) => (c.path === settings('a') ? Response.json(data('甲')) : undefined),
    releaseGrant('a'),
    'apps',
  )
  await screen.findByText('甲应用')
  await click(E.apps.archive)
  await screen.findByText(E.apps.archiveConfirm('甲应用'))
  if (change === '降级')
    act(() => {
      client.setQueryData(authKeys.navigation('a'), grant('a', false))
    })
  if (change === '移出环境')
    act(() => {
      client.setQueryData(envKeys.list, [{ id: 'b', name: '乙区' }])
    })
  if (change === '换到无权环境')
    await act(() => router.navigate('/console/admin/environments/b/apps'))
  await screen.findByText(msg.shell.states.forbiddenBlockTitle)
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.queryByText('甲应用')).toBeNull()
  expect(calls.map((c) => c.path)).toEqual([settings('a')])
})

it.each(['targets', 'apps'])(
  '重开 %s 抽屉清除上次失败提示，保存只刷新本环境的候选',
  async (section) => {
    let failed = true
    const { client } = mount(
      (c) => {
        if (c.path === settings('a')) return Response.json(data('甲'))
        if (c.path === settings('a') + '/commands')
          return failed
            ? Response.json({ error: { message: '标识已存在' } }, { status: 409 })
            : Response.json({ id: 'another' })
      },
      releaseGrant('a'),
      section,
    )
    const targets = section === 'targets'
    const field = targets ? 'environment' : 'application'
    const keys = (id: string) => [
      [id, 'config', 'settings'],
      [id, 'candidates', field, ''],
    ]
    for (const key of [...keys('a'), ...keys('b')]) client.setQueryData(key, [])
    const editor = targets ? E.targets : E.apps
    const fill = async () => {
      await click(editor.add)
      const box = within(await screen.findByRole('dialog'))
      const slug = box.getByLabelText(editor.slugLabel)
      expect((slug as HTMLInputElement).value).toBe('')
      expect(box.queryByText('标识已存在')).toBeNull()
      fireEvent.change(slug, { target: { value: 'another' } })
      fireEvent.change(box.getByLabelText(editor.nameLabel), { target: { value: '新名称' } })
      fireEvent.click(box.getByRole('button', { name: C.save }))
    }
    await fill()
    await screen.findByText('标识已存在')
    await click(C.cancel)
    failed = false
    await fill()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls.filter((c) => c.method === 'POST')).toHaveLength(2)
    for (const key of keys('a')) expect(client.getQueryState(key)?.isInvalidated).toBe(true)
    for (const key of keys('b')) expect(client.getQueryState(key)?.isInvalidated).toBe(false)
  },
)

it('平台读权限沿用原详情和分区，读取权限不产生编辑入口', async () => {
  const { client } = mount(undefined, grant('a', false), 'targets')
  await screen.findByText(msg.shell.states.forbiddenBlockTitle)
  act(() => {
    client.setQueryData(adminKeys.env('a'), { id: 'a', name: '甲区', class: 'staging' })
    client.setQueryData(adminKeys.envIntegration('a', 'k8s_cluster'), { enabled: false })
    client.setQueryData(adminKeys.envSettings('a'), data('甲'))
    client.setQueryData(authKeys.me, { user: { ...me.user, isAdmin: true } })
    client.setQueryData(authKeys.navigation('a'), {
      environmentId: 'a',
      permissions: ['system.environment:read'],
      platformPermissions: ['system.environment:read'],
      envPermissions: [],
      items: [],
    })
  })
  await screen.findByText('甲目标')
  expect(screen.getByText(E.sections.basic)).toBeTruthy()
  expect(screen.queryByText(E.targets.add)).toBeNull()
  expect(screen.queryByText(C.edit)).toBeNull()
  expect(calls).toHaveLength(0)
})
