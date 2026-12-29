import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import L from '../versionDeployment.json'
import { Component } from '../routes'

const page = (env: string) => `/console/env/${env}/delivery/versions`
const list = (env: string) => `GET /api/v1/environments/${env}/product-versions?limit=20`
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
  return { router, requests, client }
}

function deployment(id: string) {
  const row = screen.getByText(id).closest('tr')!
  const header = screen.getByRole('columnheader', { name: L.title }) as HTMLTableCellElement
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

const version = (id: string, deployment: unknown, fields: object = {}) =>
  item(id, { serviceCount: 3, deployment, ...fields })
const live = (deployedServiceCount: number, deploying = false) => ({
  deployedServiceCount,
  deploying,
})

it('从当前页直接读各版部署证据，正在部署优先，服务状态互不串用', async () => {
  const { requests } = mount(() =>
    result(
      version('partial', live(2)),
      version('complete', { deployedServiceCount: 3 }),
      version('none', live(0)),
      version('running', live(0, true)),
      version('only-active', { deploying: true }),
      version('some-active', live(1, true)),
      version('one', live(1)),
      version('big', live(1200), { serviceCount: 1234 }),
    ),
  )
  await screen.findByText('partial')
  expect(deployment('partial')).toBe('2 / 3 个服务')
  expect(deployment('complete')).toBe('3 / 3 个服务')
  expect(deployment('one')).toBe('1 / 3 个服务')
  expect(deployment('none')).toBe(L.none)
  for (const id of ['running', 'only-active', 'some-active']) expect(deployment(id)).toBe(L.active)
  expect(deployment('big')).toBe('1,200 / 1,234 个服务')
  expect(requests).toEqual([list('a')])
})

it('无证据、越界和其他台账都不推断部署情况', async () => {
  const invalid = [
    undefined,
    null,
    [],
    'none',
    {},
    { deploying: false },
    { deployedServiceCount: 0 },
    { deployedServiceCount: 1, deploying: 'true' },
    { deploying: 1 },
    live(-1),
    live(1.2),
    live(4),
    ...[null, false, '0', {}, []].map((deployedServiceCount) => ({
      deployedServiceCount,
      deploying: false,
    })),
  ]
  const rows = [
    ...invalid.map((d, i) => version('invalid-' + i, d)),
    item('unrelated', {
      serviceCount: 3,
      ledger: [{ status: 'success' }],
      instanceCount: 2,
      running: true,
    }),
  ]
  const { requests } = mount(() => result(...rows))
  await screen.findByText('unrelated')
  for (const row of rows) expect(deployment(row.id)).toBe(L.unknown)
  expect(requests).toEqual([list('a')])
})

it('搜索和刷新按当前条件读取，缺字段时不残留原部署数', async () => {
  const search = list('a') + '&q=demo-a'
  let times = 0
  const { requests, router } = mount((req) =>
    req === search
      ? result(version('demo-a', ++times === 1 ? live(1) : undefined))
      : result(version('demo-b', live(2))),
  )
  await screen.findByText('demo-b')
  await act(() => router.navigate(page('a') + '?q=demo-a'))
  await screen.findByText('demo-a')
  expect(deployment('demo-a')).toBe('1 / 3 个服务')
  expect(screen.queryByText('demo-b')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: '刷新' }))
  await waitFor(() => expect(deployment('demo-a')).toBe(L.unknown))
  expect(requests).toEqual([list('a'), search, search])
})

it('同编号跨环境切换，旧环境迟回和失权不显示当前环境部署数', async () => {
  let release!: (reply: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { client, requests, router } = mount((call) =>
    call === list('a') ? pending : result(version('same', live(2))),
  )
  await waitFor(() => expect(requests).toEqual([list('a')]))
  await act(() => router.navigate(page('b')))
  await screen.findByText('same')
  await act(async () => release(result(version('same', live(0)))))
  expect(deployment('same')).toBe('2 / 3 个服务')
  await act(async () => {
    client.setQueryData(authKeys.navigation('b'), { permissions: [] })
  })
  await screen.findByText('没有权限访问此页面')
  expect(screen.queryByText('2 / 3 个服务')).toBeNull()
  expect(requests).toEqual([list('a'), list('b')])
})

it('拒绝刷新后不再显示上次部署情况', async () => {
  const { requests } = mount(
    vi
      .fn()
      .mockReturnValueOnce(result(version('active', live(0, true))))
      .mockReturnValueOnce(
        Response.json({ error: { code: 'FORBIDDEN', message: '无权' } }, { status: 403 }),
      ),
  )
  await screen.findByText(L.active)
  fireEvent.click(screen.getByRole('button', { name: '刷新' }))
  await screen.findByText('没有权限查看')
  expect(screen.queryByText(L.active)).toBeNull()
  expect(requests).toEqual([list('a'), list('a')])
})
