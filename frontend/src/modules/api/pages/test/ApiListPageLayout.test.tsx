import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { NARROW_PANE, stubTableWidth } from '@/testing/table'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { ApiListPage } from '../ApiListPage'
import { gatewayKeys } from '../../api'

beforeEach(() => stubTableWidth(NARROW_PANE))
afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function mountList(
  upstreams: object[] = [{ id: 'u1', alias: 'orders-svc', name: '订单上游' }],
  search = '',
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(envKeys.list, [
    { id: 'lab', appId: 'app-lab', name: '实施验证', class: 'staging' },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['gateway.rule:read', 'gateway.rule:write'],
  })
  vi.stubGlobal('fetch', async (url: string) => {
    const path = new URL(url, 'http://local').pathname
    if (path.endsWith('/gateway/rules')) {
      return Response.json({
        total: 1,
        items: [
          {
            id: 'r1',
            revision: 1,
            name: '查询订单状态',
            appId: 'orders-app',
            method: 'GET',
            path: '/orders/status',
            upstreamAlias: 'orders-svc',
            enabled: true,
            default: false,
            isLimit: true,
            perMinute: 60,
            needAuthorize: true,
            tags: ['core'],
            updatedAt: '2026-12-17T08:00:00Z',
          },
        ],
      })
    }
    if (path.endsWith('/gateway/upstreams')) {
      return Response.json({ items: upstreams })
    }
    return Response.json({ items: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/api/apis', element: <ApiListPage /> }],
    {
      initialEntries: ['/console/env/lab/api/apis' + search],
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

describe('ApiListPage 默认列精简与可恢复列（DEF-FE-B2-03）', () => {
  it('默认仅显示核心列适配 1280 分栏右宽，次要列可通过列设置恢复', async () => {
    mountList()

    expect(await screen.findByRole('link', { name: '查询订单状态' })).toBeTruthy()
    // 核心列默认可见
    expect(screen.getByRole('columnheader', { name: msg.api.rules.cols.method })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: msg.api.rules.cols.path })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: msg.api.rules.cols.status })).toBeTruthy()
    // 次要列默认隐藏避免 1280/1920 横溢
    expect(screen.queryByRole('columnheader', { name: msg.api.rules.cols.limit })).toBeNull()
    expect(screen.queryByRole('columnheader', { name: msg.api.rules.cols.auth })).toBeNull()
    expect(screen.queryByRole('columnheader', { name: msg.api.rules.cols.updatedAt })).toBeNull()
    // 列设置可恢复限流列
    fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
    const colList = await screen.findByRole('list', { name: msg.common.columnSettings })
    fireEvent.click(within(colList).getByRole('checkbox', { name: msg.api.rules.cols.limit }))
    expect(await screen.findByRole('columnheader', { name: msg.api.rules.cols.limit })).toBeTruthy()
  })

  it('还没有上游服务时，新建抽屉里给出去登记的链接', async () => {
    mountList([])
    fireEvent.click(await screen.findByRole('button', { name: /新建接口/ }))
    const drawer = await screen.findByRole('dialog')
    const link = await within(drawer).findByRole('link', { name: '去登记上游服务' })
    expect(link.getAttribute('href')).toBe('/console/env/lab/api/upstreams')
  })
})

it('改关键字不会马上查，回车才查；命中、无结果和清空都不丢焦点', async () => {
  const { router } = mountList()
  await screen.findByText('查询订单状态')
  const input = screen.getByRole('searchbox', { name: msg.api.rules.search })
  input.focus()
  const find = (value: string) => {
    fireEvent.change(input, { target: { value } })
    fireEvent.keyDown(input, { key: 'Enter' })
  }
  fireEvent.change(input, { target: { value: 'orders' } })
  expect(router.state.location.search).toBe('')
  find('orders')
  await waitFor(() => expect(router.state.location.search).toContain('q=orders'))
  expect(screen.getByText('查询订单状态')).toBeTruthy()
  expect(document.activeElement).toBe(input)
  find('orders.none')
  await screen.findByText(msg.api.rules.noMatch)
  expect(document.activeElement).toBe(input)
  find('')
  await screen.findByText('查询订单状态')
  expect(document.activeElement).toBe(input)
})

it.each(['', '?tag=core'])(
  '接口刷新 %s 期间保留当前行和输入，禁止批量选择；刷新失权后清空',
  async (search) => {
    const { client } = mountList(undefined, search)
    const name = await screen.findByRole('link', { name: '查询订单状态' })
    const input = screen.getByPlaceholderText(msg.api.rules.search)
    input.focus()
    let finish!: (value: Response) => void
    const pending = new Promise<Response>((resolve) => {
      finish = resolve
    })
    const slow = vi.fn(() => pending)
    vi.stubGlobal('fetch', slow)
    let refresh!: Promise<void>
    act(() => {
      refresh = client.invalidateQueries({ queryKey: gatewayKeys.rules('lab') })
    })
    const row = within(name.closest('tr')!)
    await waitFor(() => expect((row.getByRole('checkbox') as HTMLInputElement).disabled).toBe(true))
    expect(slow).toHaveBeenCalledOnce()
    expect(screen.getByRole('link', { name: '查询订单状态' })).toBe(name)
    expect(document.activeElement).toBe(input)
    expect(screen.queryByText(msg.api.rules.emptyTitle)).toBeNull()
    await act(async () => {
      finish(Response.json({ message: '权限已收回' }, { status: 403 }))
      await refresh
    })
    await screen.findByText(msg.shell.states.forbiddenBlockTitle)
    expect(screen.queryByText('查询订单状态')).toBeNull()
  },
)

it('切换筛选撤下批量删除确认，返回原筛选也不恢复勾选', async () => {
  const { router } = mountList()
  const name = await screen.findByRole('link', { name: '查询订单状态' })
  const fetcher = vi.fn(fetch)
  vi.stubGlobal('fetch', fetcher)
  fireEvent.click(within(name.closest('tr')!).getByRole('checkbox'))
  fireEvent.click(await screen.findByRole('button', { name: '批量删除' }))
  await screen.findByRole('dialog')
  await act(async () => {
    await router.navigate('?q=orders')
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await act(async () => {
    await router.navigate('/console/env/lab/api/apis')
  })
  const updated = await screen.findByRole('link', { name: '查询订单状态' })
  expect((within(updated.closest('tr')!).getByRole('checkbox') as HTMLInputElement).checked).toBe(
    false,
  )
  expect(screen.queryByRole('button', { name: '批量删除' })).toBeNull()
  expect(fetcher).not.toHaveBeenCalled()
})

it('同修订刷新后保留勾选，已选修订变化时不再允许批量删除旧目标', async () => {
  const { client } = mountList()
  const name = await screen.findByRole('link', { name: '查询订单状态' })
  const checkbox = () =>
    within(screen.getByText('查询订单状态').closest('tr')!).getByRole(
      'checkbox',
    ) as HTMLInputElement
  fireEvent.click(within(name.closest('tr')!).getByRole('checkbox'))
  const refresh = async () =>
    act(async () => {
      await client.invalidateQueries({ queryKey: gatewayKeys.rules('lab') })
    })
  await refresh()
  await waitFor(() => expect(checkbox().disabled).toBe(false))
  expect(checkbox().checked).toBe(true)
  const original = fetch
  vi.stubGlobal('fetch', async (input: string) => {
    const res = await original(input)
    const body = await res.json()
    body.items[0].revision++
    return Response.json(body)
  })
  await refresh()
  await waitFor(() => expect(checkbox().checked).toBe(false))
  expect(screen.queryByRole('button', { name: '批量删除' })).toBeNull()
})
