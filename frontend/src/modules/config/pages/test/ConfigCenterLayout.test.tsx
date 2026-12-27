import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { ConfigCenterPage } from '../ConfigCenterPage'

afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function mount(search = '', get?: (url: string) => Promise<Response>) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(envKeys.list, [
    { id: 'lab', appId: 'app-lab', name: '实施验证', class: 'staging' },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['config.item:read', 'config.item:write'],
  })
  vi.stubGlobal(
    'fetch',
    get ??
      (async (url: string) => {
        const path = new URL(url, 'http://local').pathname
        if (path.endsWith('/config-center/items')) {
          return Response.json({
            items: [
              {
                id: 'c1',
                key: 'db.pool.max',
                value: '32',
                labelId: 'default',
                description: '连接池上限',
                sensitive: false,
                hasValue: true,
                updatedBy: 'initial-admin',
                updatedAt: '2026-12-17T08:00:00Z',
              },
            ],
          })
        }
        return Response.json({ items: [] })
      }),
  )
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/config/items', element: <ConfigCenterPage /> }],
    {
      initialEntries: ['/console/env/lab/config/items' + search],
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

  return router
}

describe('ConfigCenterPage 分栏列宽精简与次要列恢复（DEF-FE-B2-08）', () => {
  it('默认仅展示键、值与操作列避免双视口横溢，分组/说明/修改人/更新时间可恢复', async () => {
    mount()

    expect(await screen.findByRole('link', { name: 'db.pool.max' })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: msg.config.items.cols.value })).toBeTruthy()
    expect(screen.queryByRole('columnheader', { name: msg.config.items.cols.updatedBy })).toBeNull()
    expect(screen.queryByRole('columnheader', { name: msg.config.items.cols.updatedAt })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
    const colList = await screen.findByRole('list', { name: msg.common.columnSettings })
    fireEvent.click(
      within(colList).getByRole('checkbox', { name: msg.config.items.cols.updatedBy }),
    )
    expect(
      await screen.findByRole('columnheader', { name: msg.config.items.cols.updatedBy }),
    ).toBeTruthy()
    expect(screen.getByText(msg.audit.initialAdmin)).toBeTruthy()
  })
})

it('分享地址从服务端加载第 21 页，分组计数不随当前页变化，筛选回到第一页', async () => {
  const queries: URLSearchParams[] = []
  const router = mount('?label=L1&q=db&pageSize=10&page=21', async (url) => {
    const { pathname, searchParams } = new URL(url, 'http://localhost')
    if (pathname.endsWith('/labels'))
      return Response.json({
        items: [{ id: 'L1', name: '订单', count: 230 }],
        total: 1,
        itemCount: 250,
        defaultCount: 20,
      })
    queries.push(searchParams)
    const page = Number(searchParams.get('page'))
    const key = searchParams.get('q') + '.' + searchParams.get('labelId') + '.' + page
    return Response.json({
      page,
      pageSize: 10,
      total: 211,
      items: [
        {
          id: key,
          key,
          labelId: searchParams.get('labelId'),
          value: '32',
          sensitive: false,
          hasValue: true,
          revision: 1,
        },
      ],
    })
  })
  await screen.findByRole('link', { name: 'db.L1.21' })
  expect(Object.fromEntries(queries[0])).toEqual({
    page: '21',
    pageSize: '10',
    q: 'db',
    labelId: 'L1',
  })
  for (const [name, n] of [
    ['订单', 230],
    [msg.config.items.defaultGroup, 20],
    [msg.config.items.allGroups, 250],
  ] as const) {
    expect(screen.getByText(name).closest('button')?.textContent).toContain(String(n))
  }
  fireEvent.click(screen.getByRole('button', { name: msg.common.nextPage }))
  await screen.findByRole('link', { name: 'db.L1.22' })
  fireEvent.click(screen.getByText(msg.config.items.defaultGroup))
  await screen.findByRole('link', { name: 'db.default.1' })
  expect(router.state.location.search).not.toContain('page=')
  const input = screen.getByPlaceholderText(msg.config.items.search)
  input.focus()
  fireEvent.change(input, { target: { value: '新_%' } })
  await waitFor(() => expect(queries.at(-1)?.get('q')).toBe('新_%'))
  await screen.findByRole('link', { name: '新_%.default.1' })
  expect(document.activeElement).toBe(input)
  expect(screen.getByText('订单').closest('button')?.textContent).toContain('230')
})
