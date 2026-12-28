import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../../routes'
import { appsKeys } from '../../api'
import { ConfirmProvider } from '@/kit'

const read = 'deploy.template:read'
const path = '/console/env/a/apps/templates'
const row = (i: number) => ({
  id: 't' + i,
  name: '模板' + i,
  revision: 'r' + i,
  version: i === 221 ? 'Tail%_+' : 'v1',
})
const templates = Array.from({ length: 221 }, (_, i) => row(i + 1))
const groups = Array.from({ length: 113 }, (_, i) => ({
  id: 'g' + i,
  name: '运行组' + (i + 1),
  members: [],
}))
const calls: URL[] = []
const isTemplate = (u: URL) => u.pathname.endsWith('/templates')
const query = (u: URL, key: string) => u.searchParams.get(key)
function pageOf(u: URL) {
  const rows = isTemplate(u) ? templates : groups
  const page = Number(query(u, 'page'))
  const pageSize = Number(query(u, 'pageSize'))
  const q = query(u, 'q')?.toLowerCase() ?? ''
  const matches = rows.filter(
    (r) => r.name.includes(q) || ('version' in r && r.version.toLowerCase().includes(q)),
  )
  const items = matches.slice((page - 1) * pageSize, page * pageSize)
  return Response.json({ items, total: matches.length, tabTotal: rows.length, page, pageSize })
}

type Reply = (url: URL) => Response | Promise<Response> | undefined
function mount(entry = path, reply?: Reply, permissions = [read]) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'a', appId: 'one' },
    { id: 'b', appId: 'two' },
  ])
  for (const id of ['a', 'b'])
    client.setQueryData(authKeys.navigation(id), { environmentId: id, permissions })
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string) => {
      const url = new URL(input, 'http://local')
      calls.push(url)
      return reply?.(url) ?? pageOf(url)
    }),
  )
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    {
      initialEntries: [entry],
    },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, router }
}
const search = (value: string) => {
  const input = screen.getByRole('searchbox', { name: /搜索/ })
  fireEvent.change(input, { target: { value } })
  fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
}
const scrollTo = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'scrollTo')
beforeEach(() => {
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  Object.defineProperty(HTMLElement.prototype, 'scrollTo', { configurable: true, value: vi.fn() })
})
afterEach(() => {
  cleanup()
  if (scrollTo) Object.defineProperty(HTMLElement.prototype, 'scrollTo', scrollTo)
  else Reflect.deleteProperty(HTMLElement.prototype, 'scrollTo')
  const methods = vi.mocked(fetch).mock.calls.map(([, init]) => init?.method)
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  expect(methods.every((m) => m === 'GET')).toBe(true)
  expect(calls.every((u) => /\/deploy\/(templates|run-groups)$/.test(u.pathname))).toBe(true)
})

it('部署模板页只读模板列表，不分页签；末页、版本字面搜索、清空均走服务端', async () => {
  const { router } = mount()
  await screen.findByText('共 221 条')
  expect(screen.queryAllByRole('tab')).toHaveLength(0)
  expect(calls.map((u) => u.pathname)).toEqual(['/api/v1/environments/a/deploy/templates'])
  fireEvent.click(screen.getByRole('button', { name: /^第 12 页/ }))
  await screen.findByText('模板221')
  expect(router.state.location.search).toBe('?page=12')
  search('  tAil%_+  ')
  await screen.findByText('共 1 条')
  expect(query(calls.at(-1)!, 'q')).toBe('tAil%_+')
  expect(query(calls.at(-1)!, 'page')).toBe('1')
  search('')
  await screen.findByText('模板1')
  expect(router.state.location.search).toBe('')
  expect(calls).toHaveLength(4)
  expect(calls.every(isTemplate)).toBe(true)
})

it('运行组从独立菜单访问，模块首页默认打开部署模板', async () => {
  const { router } = mount('/console/env/a/apps/run-groups')
  await screen.findByText('运行组1')
  expect(router.state.location.pathname).toBe('/console/env/a/apps/run-groups')
  await act(async () => {
    await router.navigate('/console/env/a/apps')
  })
  await screen.findByText('模板1')
  expect(router.state.location.pathname).toBe(path)
})

it('越界运行组自动回到最后一页，筛选零结果能清除；只读成员不读模板候选', async () => {
  const { router } = mount('/console/env/a/apps/run-groups?page=7')
  await screen.findByText('运行组113')
  expect(router.state.location.search).toBe('?page=6')
  expect(screen.getByText('共 113 条')).toBeTruthy()
  search('没有匹配')
  await screen.findByText('未找到匹配的运行组')
  expect(screen.getByText('共 0 条')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: '清除筛选' }))
  await screen.findByText('运行组1')
  expect(calls.filter(isTemplate)).toHaveLength(0)
})

it('分页和刷新修订变化均清空批量选择', async () => {
  let next = false
  mount(path + '?pageSize=10', (u) => {
    if (next && isTemplate(u))
      return Response.json({
        items: templates.slice(10, 20).map((r) => ({ ...r, revision: 'r-new' })),
        page: 2,
        pageSize: 10,
        total: 221,
        tabTotal: 221,
      })
  })
  const select = async (start: number) => {
    await screen.findByText('模板' + start)
    for (const i of [start, start + 1]) {
      fireEvent.click(within(screen.getByText('模板' + i).closest('tr')!).getByRole('checkbox'))
    }
    expect(screen.getByRole('button', { name: '批量导出' })).toBeTruthy()
  }
  await select(1)
  fireEvent.click(screen.getByRole('button', { name: /^第 2 页/ }))
  await screen.findByText('模板11')
  expect(screen.queryByText('批量导出')).toBeNull()
  await select(11)
  next = true
  fireEvent.click(screen.getByRole('button', { name: '刷新' }))
  await waitFor(() => expect(screen.queryByText('批量导出')).toBeNull())
})

it('旧端保留可读行和本地搜索，不按数组长度冒充总数', async () => {
  mount(path, (u) => Response.json({ items: isTemplate(u) ? [row(1), row(221)] : [] }))
  await screen.findByText('模板1')
  expect(screen.queryByText(/^共 .* 条$/)).toBeNull()
  expect(screen.getByText(/无法确认总数/)).toBeTruthy()
  search('tail%_+')
  await screen.findByText(/仅在本次返回的记录中搜索/)
  expect(screen.queryByText('模板1')).toBeNull()
  expect(screen.getByText('模板221')).toBeTruthy()
})

it.each([
  { total: -1, tabTotal: -1 },
  { total: 0, tabTotal: 0 },
  { total: 1, tabTotal: 2 },
  { total: 1, tabTotal: null },
  { total: 1.5, tabTotal: 1.5 },
  { total: '1', tabTotal: '1' },
])('总数无效或与内容冲突不显示假页码 %j', async (bad) => {
  mount(path, () => Response.json({ items: [row(1)], page: 1, pageSize: 20, ...bad }))
  await screen.findByText('模板1')
  expect(screen.queryByText(/^共 .* 条$/)).toBeNull()
})

it('错页回复不允许导出，刷新失败移除旧行和数字', async () => {
  let mode = 0
  mount(path, (u) => {
    if (!isTemplate(u)) return
    if (mode === 1)
      return Response.json({ items: [row(1)], page: 2, pageSize: 20, total: 21, tabTotal: 21 })
    if (mode === 2) return Response.json({ error: { message: '无权读取' } }, { status: 403 })
  })
  await screen.findByText('模板1')
  for (mode = 1; mode <= 2; mode++) {
    fireEvent.click(screen.getByRole('button', { name: '刷新' }))
    await screen.findByText(mode === 1 ? /未能核对列表/ : '没有权限查看')
    expect(screen.queryByText('模板1')).toBeNull()
    expect(screen.queryByText('导出')).toBeNull()
    expect(screen.queryByText(/^共 .* 条$/)).toBeNull()
  }
})

it('同路由切换环境先清页码，慢回复和撤权后都不留旧值', async () => {
  let done!: (response: Response) => void
  const pending = new Promise<Response>((resolve) => (done = resolve))
  const { client, router } = mount(path + '?page=3', (u) => {
    if (u.pathname.includes('/a/')) return isTemplate(u) ? pending : undefined
    return Response.json({ items: [], total: 0, tabTotal: 0, page: 1, pageSize: 20 })
  })
  await waitFor(() => expect(calls.filter(isTemplate)).toHaveLength(1))
  await act(async () => {
    await router.navigate('/console/env/b/apps/templates?page=3')
  })
  await screen.findByText('共 0 条')
  await act(async () => {
    done(pageOf(calls.find(isTemplate)!))
    await pending
  })
  expect(screen.queryByText('模板1')).toBeNull()
  expect(calls.filter((u) => u.pathname.includes('/b/')).map((u) => query(u, 'page'))).toEqual([
    '1',
  ])
  act(() => {
    client.setQueryData(authKeys.navigation('b'), { environmentId: 'b', permissions: [] })
  })
  await screen.findByRole('button', { name: '回到运维总览' })
  expect(screen.queryByRole('table')).toBeNull()
})

it('无权访问时两个列表均不取', async () => {
  mount(path, undefined, [])
  await screen.findByRole('button', { name: '回到运维总览' })
  expect(calls).toEqual([])
})

it.each([
  ['templates', '模板', '221'],
  ['run-groups', '运行组', '113'],
])('%s 连续输入跨过搜索防抖与接口回包，光标仍留在同一输入框', async (menu, name, id) => {
  mount('/console/env/a/apps/' + menu + '?pageSize=10')
  await screen.findByText(name + '1')
  const input = screen.getByRole('searchbox', { name: /搜索/ })
  input.focus()
  fireEvent.change(input, { target: { value: name + id } })
  await screen.findByText('共 1 条')
  expect(screen.getByText(name + id)).toBeTruthy()
  expect(document.activeElement).toBe(input)
  fireEvent.change(input, { target: { value: name + id + '0' } })
  await screen.findByText('共 0 条')
  expect(document.activeElement).toBe(input)
  fireEvent.change(input, { target: { value: '' } })
  await screen.findByText(name + '1')
  expect(document.activeElement).toBe(input)
})

it('部署模板同页刷新时保持已选修订，第二行变更才撤下批量导出', async () => {
  let changed = false
  const { client } = mount(path + '?pageSize=10', async (url) => {
    const body = await pageOf(url).json()
    if (changed) body.items[1].revision = 'r-new'
    return Response.json(body)
  })
  await screen.findByText('模板1')
  for (const i of [1, 2])
    fireEvent.click(within(screen.getByText('模板' + i).closest('tr')!).getByRole('checkbox'))
  const refresh = async () =>
    act(async () => {
      await client.invalidateQueries({ queryKey: appsKeys.templates('a') })
    })
  await refresh()
  await waitFor(() =>
    expect((screen.getByRole('button', { name: '批量导出' }) as HTMLButtonElement).disabled).toBe(
      false,
    ),
  )
  changed = true
  await refresh()
  await waitFor(() => expect(screen.queryByText('批量导出')).toBeNull())
})
