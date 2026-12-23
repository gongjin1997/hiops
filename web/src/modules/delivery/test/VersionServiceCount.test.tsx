import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../routes'

const page = (env: string) => `/console/env/${env}/delivery/versions`
const list = (env: string) => `GET /api/v1/environments/${env}/product-versions?limit=200`
const detail = 'GET /api/v1/system/product-versions/two'
const read = 'delivery.project:read'
const item = (id: string, fields: object = {}) => ({
  id,
  product: 'demo',
  name: '',
  version: id,
  scope: 'platform',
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

it('使用列表服务数，真零与非零均优先于明细，过滤和清除不读取详情', async () => {
  const { requests, router } = mount(() =>
    result(
      item('two', { serviceCount: 2 }),
      item('zero', { serviceCount: 0, services }),
      item('many', { serviceCount: 1234, services: [], name: '例子' }),
    ),
  )
  await screen.findByText('two')
  expect([count('two'), count('zero'), count('many')]).toEqual(['2', '0', '1,234'])
  expect(screen.queryByText('引入版本')).toBeNull()
  await act(() => router.navigate(page('a') + '?q=例子'))
  expect(count('many')).toBe('1,234')
  expect(screen.queryByText('two')).toBeNull()
  await act(() => router.navigate(page('a')))
  expect(count('two')).toBe('2')
  expect(requests).toEqual([list('a')])
})

it('旧版仅按实际服务数组计数，缺失、不完整或异常值显示一字线', async () => {
  const broken = [
    {},
    { services: null },
    { services: { length: 0 } },
    { services: 'ab' },
    { services: [null] },
    { services: [{ name: ' ' }] },
    { services: [{}, ...services] },
    { services: [services[0], services[0]] },
    ...[null, -1, 0.5, '', '0', false, [], {}, Number.MAX_SAFE_INTEGER + 1].map((serviceCount) => ({
      serviceCount,
      services: [],
    })),
  ]
  const { requests } = mount(() =>
    result(
      item('old', { services }),
      item('none', { services: [] }),
      ...broken.map((fields, i) => item('bad-' + i, fields)),
    ),
  )
  await screen.findByText('old')
  expect(count('old')).toBe('2')
  expect(count('none')).toBe('0')
  broken.forEach((_, i) => expect(count('bad-' + i)).toBe('—'))
  expect(requests).toEqual([list('a')])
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

it('空页 items 为 null 时仍是成功空态', async () => {
  const { requests } = mount(() => Response.json({ items: null, total: 0 }))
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
