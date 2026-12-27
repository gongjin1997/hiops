import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { AccountsPage } from '../pages/AccountsPage'
import { ConfirmProvider } from '@/kit'

const home = '/console/env/main/ops/accounts'
const path = '/api/v1/environments/main/ops/accounts'
const read = ['ops.record:read']
const write = [...read, 'ops.account:write']
const row = (n: number) => ({
  id: 'record-' + n,
  envId: 'main',
  name: n === 1 ? '边界_100%' : '账号 ' + n,
  username: n <= 2 ? 'shared' : 'runner-' + n,
  hasSecret: n === 1,
  authKind: 'os_user',
  updatedAt: '2026-12-02T00:00:00Z',
})
const all = Array.from({ length: 201 }, (_, i) => row(201 - i))
const page = (items: object[], p = 1, total = items.length, size = 20) =>
  Response.json({ items, page: p, total, pageSize: size })
const failure = (status: number) =>
  Response.json(
    {
      error: {
        message: 'unsafe-marker',
        details: { field: 'page' },
      },
    },
    { status },
  )
const ids = () =>
  Array.from(document.querySelectorAll('tr[data-row-key]'), (e) => e.getAttribute('data-row-key'))
const view = (name: string) => screen.findByText(name)
const refresh = () => fireEvent.click(screen.getByRole('button', { name: '刷新' }))
const search = (q: string) => {
  const box = screen.getByPlaceholderText('搜索账号名称或系统用户名')
  fireEvent.change(box, { target: { value: q } })
  fireEvent.keyDown(box, { key: 'Enter', keyCode: 13 })
}
const calls: URL[] = []
const writes: string[] = []
const nav = (permissions: string[], environmentId = 'main') => ({ permissions, environmentId })
function mount(
  reply: (url: URL, signal: AbortSignal) => Response | Promise<Response>,
  suffix = '',
  permissions = read,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'alice', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('main'), nav(permissions))
  client.setQueryData(authKeys.navigation('lab'), nav(read, 'lab'))
  client.setQueryData(envKeys.list, [
    { id: 'main', appId: 'one' },
    { id: 'lab', appId: 'two' },
  ])
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://local')
    if (init.method !== 'GET') {
      writes.push(url.pathname)
      throw new Error('unexpected write')
    }
    calls.push(url)
    return reply(url, init.signal!)
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/ops/accounts', element: <AccountsPage /> }],
    { initialEntries: [home + suffix] },
  )
  render(
    <QueryClientProvider client={client}>
      <TestShell>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </TestShell>
    </QueryClientProvider>,
  )
  return { client, router }
}
beforeEach(() => {
  calls.length = writes.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  expect(writes).toEqual([])
  expect(
    calls.every(
      (u) =>
        u.pathname === path ||
        u.pathname === path.replace('/main/', '/lab/') ||
        u.pathname === path + '/record-1' ||
        u.pathname === path + '/record-2',
    ),
  ).toBe(true)
})

it('第 200、201 条用记录号区分，刷新和同用户名查询均按页重新读取', async () => {
  const { router } = mount((url) => {
    const p = Number(url.searchParams.get('page'))
    if (url.searchParams.has('q')) return page(all.slice(-2))
    return page(all.slice((p - 1) * 20, p * 20), p, 201)
  }, '?page=10')
  await view('账号 2')
  expect(ids().at(-1)).toBe('record-2')
  await act(async () => {
    await router.navigate(home + '?page=11')
  })
  await view('边界_100%')
  expect(ids()).toEqual(['record-1'])
  refresh()
  await waitFor(() => expect(calls).toHaveLength(3))
  await view('边界_100%')
  search('  SHARED  ')
  await view('共 2 条')
  expect(ids()).toEqual(['record-2', 'record-1'])
  expect(screen.getAllByText('shared')).toHaveLength(2)
  expect(calls.map((u) => Object.fromEntries(u.searchParams))).toEqual([
    { page: '10', pageSize: '20' },
    { page: '11', pageSize: '20' },
    { page: '11', pageSize: '20' },
    { page: '1', pageSize: '20', q: 'SHARED' },
  ])
  expect(screen.queryByText('新建执行账号')).toBeNull()
})

it.each([10, 20, 50, 100])('链接按每页 %i 项和字面检索请求，不发送其他条件', async (n) => {
  mount(() => page([row(1)], 1, 1, n), '?q=_%25&pageSize=' + n + '&limit=200&sort=name')
  await view('边界_100%')
  expect(Object.fromEntries(calls[0].searchParams)).toEqual({
    q: '_%',
    page: '1',
    pageSize: String(n),
  })
})

it('越界不误报空表，保留检索词回到实际末页', async () => {
  const { router } = mount(
    () => (calls.length === 1 ? page([], 12, 201) : page([row(1)], 11, 201)),
    '?page=12&q=abc',
  )
  await view('边界_100%')
  expect(calls).toHaveLength(2)
  expect(router.state.location.search).toContain('page=11')
  expect(calls[1].searchParams.get('q')).toBe('abc')
})

it.each([400, 403, 404, 500])('读取失败 %i 收起原行和写入口，恢复后只显示新行', async (status) => {
  mount(
    () =>
      calls.length === 1 ? page([row(2)]) : calls.length === 2 ? failure(status) : page([row(1)]),
    '?q=shared',
    write,
  )
  await view('账号 2')
  refresh()
  await view(
    status === 404
      ? '此环境已不可访问'
      : status === 403
        ? '没有读取本环境执行账号的权限'
        : status === 400
          ? '翻页已失效'
          : '读取失败',
  )
  expect(ids()).toEqual([])
  expect(screen.queryByText('新建执行账号')).toBeNull()
  expect(document.body.textContent).not.toContain('unsafe-marker')
  if (status === 400) fireEvent.click(screen.getByText('重置'))
  else refresh()
  await view('边界_100%')
  expect(calls).toHaveLength(3)
  expect(calls[2].searchParams.has('q')).toBe(status !== 400)
})

it.each(['换搜索', '换人', '换环境', '撤写权', '撤读权', '换应用'])(
  '%s 后取消旧页并丢弃迟回',
  async (kind) => {
    let resolve!: (value: Response) => void
    const pending = new Promise<Response>((done) => {
      resolve = done
    })
    let first!: AbortSignal
    const { router, client } = mount(
      (url, signal) => {
        if (calls.length === 1) {
          first = signal
          return pending
        }
        return page([{ ...row(1), envId: url.pathname.includes('/lab/') ? 'lab' : 'main' }])
      },
      '',
      write,
    )
    await waitFor(() => expect(calls.length).toBe(1))
    await act(async () => {
      if (kind === '换搜索') search('边界')
      if (kind === '换人') client.setQueryData(authKeys.me, { user: { id: 'bob' } })
      if (kind === '换环境') await router.navigate(home.replace('/main/', '/lab/'))
      if (kind === '撤写权') client.setQueryData(authKeys.navigation('main'), nav(read))
      if (kind === '撤读权')
        client.setQueryData(authKeys.navigation('main'), nav(['ops.account:write']))
      if (kind === '换应用') client.setQueryData(envKeys.list, [{ id: 'main', appId: 'other' }])
    })
    await waitFor(() => expect(first.aborted).toBe(true))
    if (kind !== '撤读权') await view('边界_100%')
    await act(async () => {
      resolve(page([row(2)]))
      await pending
    })
    expect(ids()).toEqual(kind === '撤读权' ? [] : ['record-1'])
    if (kind.includes('权')) expect(screen.queryByText('新建执行账号')).toBeNull()
    expect(calls).toHaveLength(kind === '撤读权' ? 1 : 2)
  },
)

it.each(['环境', '页码', '总数', '同号', '标记', '附加凭据', '旧列表'])(
  '拒绝无效响应 %s，原值不进缓存',
  async (kind) => {
    const { client } = mount(() => {
      if (kind === '页码') return page([row(1)], 2, 21)
      if (kind === '总数') return page([row(1)], 1, 2)
      if (kind === '同号') return page([row(1), row(1)])
      if (kind === '旧列表') return Response.json({ items: all.slice(0, 200) })
      return page([
        {
          ...row(1),
          ...{
            环境: { envId: 'lab' },
            标记: { hasSecret: 'unsafe-marker' },
            附加凭据: { secret: 'unsafe-marker' },
          }[kind],
        },
      ])
    })
    await view('无法读取执行账号，请重试')
    expect(ids()).toEqual([])
    expect(
      JSON.stringify(
        client
          .getQueryCache()
          .getAll()
          .map((q) => q.state),
      ),
    ).not.toContain('unsafe-marker')
  },
)

it('只读成员点击同用户名记录时按原号重读，展示服务端详情', async () => {
  mount((url) =>
    url.pathname === path
      ? page([row(1), row(2)])
      : Response.json({ ...row(2), description: '按原号读取的说明' }),
  )
  fireEvent.click(await view('账号 2'))
  await view('按原号读取的说明')
  expect(calls.at(-1)?.pathname).toBe(path + '/record-2')
  expect(screen.queryByText('删除')).toBeNull()
  expect(screen.queryByText('新建执行账号')).toBeNull()
})

it.each(['异环境', '异号', '包含凭据'])('拒绝账号详情 %s，异常字段不进入缓存', async (kind) => {
  const { client } = mount((url) =>
    url.pathname === path
      ? page([row(1)])
      : Response.json({
          ...row(1),
          description: 'unsafe-marker',
          ...{
            异环境: { envId: 'lab' },
            异号: { id: 'record-2' },
            包含凭据: { secret: 'unsafe-marker' },
          }[kind],
        }),
  )
  fireEvent.click(await view('边界_100%'))
  await view('无法读取执行账号，请重试')
  expect(
    JSON.stringify(
      client
        .getQueryCache()
        .getAll()
        .map((q) => q.state),
    ),
  ).not.toContain('unsafe-marker')
})

it.each([403, 404])('账号详情 %i 清除旧行，按当前权限重取', async (status) => {
  mount((url) =>
    url.pathname !== path ? failure(status) : calls.length === 1 ? page([row(1)]) : page([]),
  )
  fireEvent.click(await view('边界_100%'))
  await waitFor(() => expect(calls).toHaveLength(3))
  await waitFor(() => expect(ids()).toEqual([]))
  expect(document.body.textContent).not.toContain('unsafe-marker')
})

it('详情未返回时撤销读权，迟回不显示', async () => {
  let finish!: (data: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  let signal!: AbortSignal
  const { client } = mount((url, s) => {
    if (url.pathname === path) return page([row(1)])
    signal = s
    return pending
  })
  fireEvent.click(await view('边界_100%'))
  await waitFor(() => expect(calls).toHaveLength(2))
  await act(async () => {
    client.setQueryData(authKeys.navigation('main'), nav([]))
  })
  await waitFor(() => expect(signal.aborted).toBe(true))
  await act(async () => {
    finish(Response.json({ ...row(1), description: 'unsafe-marker' }))
    await pending
  })
  expect(screen.queryByText('执行账号详情')).toBeNull()
  expect(document.body.textContent).not.toContain('unsafe-marker')
})

it('账号等待刷新时保留旧行但不可操作，失权后立即隐藏且重试不回显', async () => {
  let finish!: (r: Response) => void
  mount(
    () =>
      calls.length === 1
        ? page([row(2)])
        : new Promise<Response>((resolve) => {
            finish = resolve
          }),
    '',
    write,
  )
  const previous = await view('账号 2')
  refresh()
  await waitFor(() => expect(calls).toHaveLength(2))
  expect(screen.getByText('账号 2')).toBe(previous)
  expect(previous.closest('button')?.disabled).toBe(true)
  expect((screen.getByRole('button', { name: '删除' }) as HTMLButtonElement).disabled).toBe(true)
  expect(screen.queryByText('新建执行账号')).toBeNull()
  finish(failure(403))
  await view('没有读取本环境执行账号的权限')
  expect(ids()).toEqual([])
  refresh()
  await waitFor(() => expect(calls).toHaveLength(3))
  expect(ids()).toEqual([])
  finish(page([row(1)]))
  await view('边界_100%')
  expect(writes).toEqual([])
})
