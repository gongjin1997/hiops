import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../routes'

const page = (env: string) => `/console/env/${env}/delivery/versions`
const list = (env: string) => `GET /api/v1/environments/${env}/product-versions?limit=20`
const detail = 'GET /api/v1/system/product-versions/two'
const read = 'delivery.project:read'
const item = (id: string, fields: object = {}) => ({
  id,
  product: 'demo',
  name: '',
  version: id,
  createdBy: 'test',
  createdAt: '2026-12-01T00:00:00Z',
  ...fields,
})
const services = [{ name: 'service-a' }, { name: 'service-b' }]
const result = (...items: object[]) => Response.json({ items, total: items.length })

function mount(reply: (request: string) => Response | Promise<Response>, permissions = [read]) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'a' }, { id: 'b' }])
  for (const env of ['a', 'b']) client.setQueryData(authKeys.navigation(env), { permissions })
  const requests: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const request = init.method + ' ' + url
    requests.push(request)
    return reply(request)
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/delivery/*', element: <Component /> }],
    {
      initialEntries: [page('a')],
    },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { router, requests }
}

function count(id: string) {
  const row = screen.getByText(id).closest('tr')!
  const header = screen.getByRole('columnheader', { name: '服务数' }) as HTMLTableCellElement
  return row.cells[header.cellIndex].textContent
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('使用列表服务数，过滤和清除不读取详情', async () => {
  const found = item('many', { serviceCount: 1234, services: [], name: '例子' })
  const search = list('a') + '&q=' + encodeURIComponent('例子')
  const { requests, router } = mount((req) =>
    req === search
      ? result(found)
      : result(
          item('two', { serviceCount: 2 }),
          item('zero', { serviceCount: 0, services }),
          found,
        ),
  )
  await screen.findByText('two')
  expect([count('two'), count('zero'), count('many')]).toEqual(['2', '0', '1,234'])
  expect(screen.queryByText('引入版本')).toBeNull()
  await act(() => router.navigate(page('a') + '?q=例子'))
  await screen.findByText('many')
  expect(count('many')).toBe('1,234')
  expect(screen.queryByText('two')).toBeNull()
  await act(() => router.navigate(page('a')))
  expect(count('two')).toBe('2')
  expect(requests).toEqual([list('a'), search])
})

it('按游标读取下一页，换搜索词清除旧游标，跨页检索早期版本', async () => {
  const first = list('a')
  const { requests, router } = mount((req) => {
    if (req === first) return Response.json({ items: [item('head')], total: 1, nextCursor: 'next' })
    if (req === first + '&cursor=next') return result(item('older'))
    if (req === first + '&q=build.tail') return result(item('Build.Tail', { serviceCount: 12 }))
    throw new Error(req)
  })
  await screen.findByText('head')
  fireEvent.click(screen.getByRole('button', { name: '下一页' }))
  await screen.findByText('older')
  expect(router.state.location.search).toContain('before=next')
  await act(() => router.navigate(page('a') + '?q=build.tail'))
  await screen.findByText('Build.Tail')
  expect(count('Build.Tail')).toBe('12')
  expect(requests).toEqual([first, first + '&cursor=next', first + '&q=build.tail'])
})

it('只在点击版本后读取该详情，服务行数与列表一致', async () => {
  const { requests } = mount((request) =>
    request === detail
      ? Response.json(item('two', { services }))
      : result(item('two', { serviceCount: 2 })),
  )
  const link = await screen.findByRole('link', { name: 'two' })
  expect(count('two')).toBe('2')
  expect(requests).toEqual([list('a')])
  fireEvent.click(link)
  await screen.findByText('service-b')
  expect(screen.getByText('service-a')).toBeTruthy()
  expect(requests).toEqual([list('a'), detail])
})

it('旧环境迟回不改新列表，刷新只读取当前环境', async () => {
  let release!: (value: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  let b = 0
  const { router, requests } = mount((request) =>
    request === list('a') ? pending : result(item('local', { serviceCount: ++b })),
  )
  await waitFor(() => expect(requests).toEqual([list('a')]))
  await act(() => router.navigate(page('b')))
  await screen.findByText('local')
  await act(async () => {
    release(result(item('other', { serviceCount: 7 })))
  })
  expect(screen.queryByText('other')).toBeNull()
  expect(count('local')).toBe('1')
  fireEvent.click(screen.getByRole('button', { name: '刷新' }))
  await waitFor(() => expect(count('local')).toBe('2'))
  expect(requests).toEqual([list('a'), list('b'), list('b')])
})

it('无读取权限不访问列表，也不提供引入入口', async () => {
  const { requests } = mount(() => result(), ['system.integration:write'])
  await screen.findByText('没有权限访问此页面')
  expect(screen.queryByText('引入版本')).toBeNull()
  expect(requests).toEqual([])
})

it('版本列表返回空数组时展示成功空态', async () => {
  const { requests } = mount(() => result())
  await screen.findByText('版本库里还没有产品版本')
  expect(requests).toEqual([list('a')])
})

it('环境不可见的 404 不误当作成功空页', async () => {
  const { requests } = mount(() =>
    Response.json({ error: { code: 'NOT_FOUND', message: '不存在' } }, { status: 404 }),
  )
  await screen.findByText('读取失败')
  expect(screen.queryByText('版本库里还没有产品版本')).toBeNull()
  expect(requests).toEqual([list('a')])
})

it('列表拒绝访问时不能显示为版本库为空', async () => {
  const { requests } = mount(() =>
    Response.json({ error: { code: 'FORBIDDEN', message: '拒绝访问' } }, { status: 403 }),
  )
  await screen.findByText('没有权限查看')
  expect(screen.queryByText('版本库里还没有产品版本')).toBeNull()
  expect(requests).toEqual([list('a')])
})

it('刷新失败不残留旧计数，重试只读一次列表', async () => {
  const reply = vi
    .fn(() => result(item('demo-v', { serviceCount: 0 })))
    .mockImplementationOnce(() => result(item('demo-v', { serviceCount: 3 })))
    .mockImplementationOnce(() =>
      Response.json({ error: { message: '读取异常' } }, { status: 500 }),
    )
  const { requests } = mount(reply)
  await screen.findByText('demo-v')
  expect(count('demo-v')).toBe('3')
  fireEvent.click(screen.getByRole('button', { name: '刷新' }))
  await screen.findByText('读取失败')
  expect(screen.queryByText('demo-v')).toBeNull()
  fireEvent.click(screen.getByText('重试'))
  await screen.findByText('demo-v')
  expect(count('demo-v')).toBe('0')
  expect(requests).toEqual([list('a'), list('a'), list('a')])
})
