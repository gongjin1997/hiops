import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../routes'
import { FormNavigation } from '@/kit'

const endpoint = '/ops/accounts/candidates'
const original = { id: 'appsvc', name: '应用维护', description: '值班', disabled: false }
const alias = { ...original, name: '应用维护备用' }
const list = (items: object[], nextCursor?: string) => Response.json({ items, nextCursor })
const fail = (status: number) => Response.json({ error: { message: 'private-marker' } }, { status })
const account = () => screen.getByRole('combobox', { name: '执行账号' })
const open = () => fireEvent.mouseDown(account())
const search = (value: string) => fireEvent.change(account(), { target: { value } })
const click = (text: string) => fireEvent.click(screen.getByText(text))
const run = () => click('执行脚本')
const writes: { path: string; body: Record<string, unknown> }[] = []
const calls: URL[] = []

function mount(
  read: (url: URL, signal: AbortSignal) => Response | Promise<Response>,
  path = 'commands?scriptId=free',
  permissions = ['ops.record:read', 'ops.command:execute', 'ops.dispatch:execute'],
  production = false,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'a', class: production ? 'production' : 'staging', name: '甲区' },
    { id: 'b' },
  ])
  client.setQueryData(authKeys.me, { user: { id: 'member' } })
  for (const env of ['a', 'b'])
    client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const u = new URL(input, 'http://localhost')
    if (u.pathname.endsWith('/ops/file-dispatch/uploads')) {
      expect(JSON.parse(String(init.body)).sizeBytes).toBe('0')
      return Response.json({
        id: 'f'.repeat(32),
        chunkBytes: 4 * 1024 ** 2,
        receivedBytes: '0',
        ready: true,
      })
    }
    if (u.pathname.endsWith(endpoint)) {
      calls.push(u)
      return read(u, init.signal!)
    }
    if (u.pathname.endsWith('/hosts'))
      return list([{ id: 'h', hostName: 'local', nodeId: 'n1', nodeOnline: true }])
    if (u.pathname.endsWith('/ops/scripts'))
      return list(
        [
          {
            id: 'free',
            scriptName: '自由选择',
            type: 'shell',
            sha256: 'a'.repeat(64),
            status: 'approved',
          },
          {
            id: 'fixed',
            scriptName: '指定账号',
            type: 'shell',
            sha256: 'b'.repeat(64),
            status: 'approved',
            executeUser: 'bound',
          },
        ].map((row) => ({
          ...row,
          envId: u.pathname.includes('/a/') ? 'a' : 'b',
          scriptDesc: '',
          content: '# sample',
          grade: 'ordinary',
          paramRules: {},
        })),
      )
    if (init.method === 'POST') {
      writes.push({ path: u.pathname, body: JSON.parse(String(init.body)) })
      return Response.json(
        {
          id: 'job-1',
          kind: 'ops_job',
          status: 'pending',
          envId: u.pathname.includes('/a/') ? 'a' : 'b',
        },
        { status: 202 },
      )
    }
    throw new Error(u.pathname)
  })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env/ops/*',
        element: (
          <FormNavigation>
            <Component />
          </FormNavigation>
        ),
      },
      { path: '/console/env/:env/ops/runs/:id', element: <span>执行详情</span> },
    ],
    { initialEntries: ['/console/env/a/ops/' + path] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return router
}

async function host() {
  click('选择主机')
  fireEvent.click(await screen.findByRole('checkbox', { name: '选择 local' }))
  click('确定')
  await screen.findByText('更改')
}

async function selectAccount() {
  open()
  fireEvent.click(await screen.findByText('应用维护 (appsvc)'))
}

beforeEach(() => {
  writes.length = 0
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('加载更多使用原游标，同用户名只保留一个选项，改词重置且保留选择', async () => {
  mount((u) =>
    u.searchParams.has('q')
      ? list([])
      : u.searchParams.has('cursor')
        ? list([alias])
        : list([original], 'a+b/='),
  )
  expect(calls).toHaveLength(0)
  open()
  fireEvent.click(await screen.findByText('加载更多'))
  await screen.findByText('已显示全部 1 项')
  expect(calls.map((u) => Object.fromEntries(u.searchParams))).toEqual([
    { limit: '20' },
    { limit: '20', cursor: 'a+b/=' },
  ])
  click('应用维护备用 (appsvc)')
  open()
  search('  NO_%  ')
  await screen.findByText('未找到匹配的账号')
  expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({ q: 'NO_%', limit: '20' })
  click('清除搜索')
  await screen.findByText('加载更多')
  fireEvent.keyDown(account(), { key: 'Escape', keyCode: 27 })
  expect(screen.getByText('appsvc', { selector: 'dd, dd *' })).toBeTruthy()
})

it('命令复核遍历模糊匹配项，别名变化后提交用户名，受理后进入同环境详情', async () => {
  const router = mount((u) =>
    !u.searchParams.has('q')
      ? list([original])
      : u.searchParams.has('cursor')
        ? list([alias])
        : list([{ ...original, id: 'appsvc2' }], 'p2'),
  )
  await host()
  await selectAccount()
  run()
  await screen.findByText('执行详情')
  expect(router.state.location.pathname).toBe('/console/env/a/ops/runs/job-1')
  expect(calls.slice(-2).map((u) => u.searchParams.get('q'))).toEqual(['appsvc', 'appsvc'])
  expect(writes).toEqual([
    {
      path: '/api/v1/environments/a/ops/commands',
      body: {
        hosts: ['local'],
        scriptName: '自由选择',
        scriptId: 'free',
        scriptDigest: 'a'.repeat(64),
        scriptType: 'shell',
        executeUser: 'appsvc',
        timeout: 300,
      },
    },
  ])
})

it('已登记脚本绑定优先，切换后原选择不覆盖登记用户', async () => {
  mount(() => list([original]))
  await host()
  await selectAccount()
  fireEvent.mouseDown(screen.getAllByRole('combobox')[0])
  fireEvent.click(await screen.findByText('指定账号 (shell)'))
  expect(screen.getByDisplayValue('bound').hasAttribute('readonly')).toBe(true)
  expect(screen.queryByText('appsvc')).toBeNull()
  run()
  await screen.findByText('执行详情')
  expect(calls).toHaveLength(1)
  expect(writes[0].body).toMatchObject({ scriptName: '指定账号', executeUser: 'bound' })
})

it('已删除账号阻断写入，明确恢复默认后省略 executeUser', async () => {
  mount((u) => list(u.searchParams.has('q') ? [] : [original]))
  await host()
  await selectAccount()
  run()
  await screen.findByText('恢复默认')
  expect(writes).toHaveLength(0)
  expect(screen.getByRole('button', { name: '执行脚本' }).hasAttribute('disabled')).toBe(true)
  click('恢复默认')
  run()
  await screen.findByText('执行详情')
  expect(writes[0].body).not.toHaveProperty('executeUser')
})

it('分发明确确认属主，属组和权限独立，生产环境确认后只写一次', async () => {
  mount(() => list([original]), 'dispatch', undefined, true)
  await host()
  await selectAccount()
  fireEvent.change(screen.getByPlaceholderText('/etc/app/config.ini'), {
    target: { value: '/opt/hiops/files/example' },
  })
  click('发起分发')
  const dialog = within(await screen.findByRole('dialog'))
  expect(dialog.getByText('appsvc')).toBeTruthy()
  expect(dialog.getByRole('button', { name: '发起分发' }).hasAttribute('disabled')).toBe(true)
  const input = dialog.getByRole('textbox')
  fireEvent.change(input, { target: { value: '甲区' } })
  act(() => {
    fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
    fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
  })
  await screen.findByText('执行详情')
  expect(writes).toEqual([
    {
      path: '/api/v1/environments/a/ops/file-dispatch',
      body: {
        hosts: ['local'],
        path: '/opt/hiops/files/example',
        uploadId: 'f'.repeat(32),
        mode: 420,
        executeUser: 'appsvc',
        confirmEnvironment: '甲区',
      },
    },
  ])
})

it('切换环境清空选择及脚本，取消未完成的复核，迟回不提交', async () => {
  let release!: (res: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  let signal: AbortSignal | undefined
  const router = mount((u, s) => {
    if (!u.searchParams.has('q')) return list([original])
    signal = s
    return pending
  })
  await host()
  await selectAccount()
  run()
  await waitFor(() => expect(signal).toBeDefined())
  await act(() => router.navigate('/console/env/b/ops/commands'))
  fireEvent.click(await screen.findByText('离开'))
  await waitFor(() => expect(signal?.aborted).toBe(true))
  await act(async () => release(list([original])))
  expect(writes).toHaveLength(0)
  expect(screen.queryByText('appsvc')).toBeNull()
  expect(screen.queryByText('更改')).toBeNull()
  expect(screen.getByText('还没有选择脚本。')).toBeTruthy()
  open()
  await screen.findByText('应用维护 (appsvc)')
  expect(calls.at(-1)?.pathname).toBe('/api/v1/environments/b' + endpoint)
  expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({ limit: '20' })
})

it('游标失效后重读首屏，拒绝后隐藏旧候选和服务端详情', async () => {
  mount(
    () => [list([original], 'bad'), fail(400), list([original], 'ok'), fail(403)][calls.length - 1],
  )
  open()
  fireEvent.click(await screen.findByText('加载更多'))
  fireEvent.click(await screen.findByText('从头读取'))
  fireEvent.click(await screen.findByText('加载更多'))
  await screen.findByText('没有读取本环境执行账号的权限')
  expect(calls[2].searchParams.has('cursor')).toBe(false)
  expect(screen.queryByText('应用维护 (appsvc)')).toBeNull()
  expect(screen.queryByText('private-marker')).toBeNull()
})

it('重试及禁选提示，键入搜索内容不能直接成为执行用户名', async () => {
  mount(() =>
    calls.length === 1
      ? fail(503)
      : list([{ ...original, disabled: true, disabledReason: '已停用' }]),
  )
  open()
  fireEvent.click(await screen.findByText('重试'))
  fireEvent.click(await screen.findByText('已停用'))
  expect(account().getAttribute('aria-expanded')).toBe('true')
  search('custom')
  fireEvent.keyDown(account(), { key: 'Enter', keyCode: 13 })
  expect(screen.queryByText('custom')).toBeNull()
  expect(writes).toHaveLength(0)
})

it.each(['commands', 'dispatch'])('只读直接进入 %s 时无执行或候选入口', async (path) => {
  mount(() => list([]), path, ['ops.record:read'])
  await screen.findByText('没有权限访问此页面')
  expect(screen.queryByLabelText('执行账号')).toBeNull()
  expect(calls).toHaveLength(0)
})

it.each([true, false])('空态根据本环境维护权限展示登记入口或联系提示 %s', async (write) => {
  mount(() => list([]), 'dispatch', [
    'ops.record:read',
    'ops.dispatch:execute',
    ...(write ? ['ops.account:write'] : []),
  ])
  open()
  await screen.findByText('本环境还没有执行账号')
  if (write)
    expect(screen.getByText('去登记').getAttribute('href')).toBe('/console/env/a/ops/accounts')
  else expect(screen.getByText('请联系管理成员登记')).toBeTruthy()
})

it('新关键词取消旧请求，旧响应迟到不能覆盖结果，缺用户名不生成选项', async () => {
  let release!: (res: Response) => void
  const late = new Promise<Response>((resolve) => {
    release = resolve
  })
  let old: AbortSignal | undefined
  mount((u, signal) => {
    if (u.searchParams.get('q') === '旧') {
      old = signal
      return late
    }
    return u.searchParams.has('q')
      ? list([alias, { ...original, id: '', name: '无效选项' }])
      : list([original])
  })
  open()
  await screen.findByText('应用维护 (appsvc)')
  search('旧')
  await waitFor(() => expect(old).toBeDefined())
  search('备用')
  await screen.findByText('备用', { selector: 'strong' })
  expect(old?.aborted).toBe(true)
  await act(async () => release(list([{ ...original, name: '迟回' }])))
  expect(screen.queryByText(/迟回|无效选项/)).toBeNull()
  expect(screen.getByText('已显示全部 1 项')).toBeTruthy()
})

it('复核中断保留手选，重试仍核对原用户名', async () => {
  mount(() => (calls.length === 2 ? fail(503) : list([original])))
  await host()
  await selectAccount()
  run()
  await screen.findByText('无法读取执行账号，请重试')
  expect(writes).toHaveLength(0)
  run()
  await screen.findByText('执行详情')
  expect(writes[0].body.executeUser).toBe(original.id)
})
