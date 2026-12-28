import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { NARROW_TABLE, stubTableWidth } from '@/testing/table'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { adminKeys, useAdminTokens } from '../../api'
import { TokensPage } from '../TokensPage'
import { UserDetailPage } from '../UserDetailPage'
import { UsersPage } from '../UsersPage'

beforeEach(() => stubTableWidth(NARROW_TABLE))
afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('管理列表页默认列精简与统一状态字典（DEF-FE-B2-08 / W08）', () => {
  it('只有锁定的账号才有“解锁”', async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
    client.setQueryData(authKeys.navigation(''), {
      permissions: ['system.user:read', 'system.user:write'],
      platformPermissions: ['system.user:read', 'system.user:write'],
    })
    const account = { credentialType: 'local', isAdmin: false, status: 'active' }
    client.setQueryData(adminKeys.accounts, [
      { ...account, id: 'u2', name: '正常账号', username: 'normal' },
      {
        ...account,
        id: 'u3',
        name: '锁定账号',
        username: 'locked',
        lockedUntil: '2099-01-01T00:00:00Z',
      },
    ])
    vi.stubGlobal('fetch', async () => Response.json([]))
    const router = createMemoryRouter([{ path: '/console/admin/users', element: <UsersPage /> }], {
      initialEntries: ['/console/admin/users'],
    })
    render(
      <TestShell>
        <QueryClientProvider client={client}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </TestShell>,
    )
    for (const [name, count] of [
      ['正常账号', 0],
      ['锁定账号', 1],
    ] as const) {
      const row = (await screen.findByText(name)).closest('tr')!
      const more = within(row).getByRole('button', { name: msg.common.more })
      fireEvent.click(more)
      const menu = await screen.findByRole('menu')
      expect(
        within(menu).queryAllByRole('menuitem', { name: msg.admin.users.unlock }),
      ).toHaveLength(count)
      fireEvent.click(more)
      await waitFor(() => expect(more.getAttribute('aria-expanded')).toBe('false'))
    }
  })

  it('访问令牌页默认隐藏创建与到期时间避免 1280 横溢，支持按列设置恢复', async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
    client.setQueryData(authKeys.navigation(''), {
      permissions: ['system.user:read', 'system.user:write'],
      platformPermissions: ['system.user:read', 'system.user:write'],
    })
    vi.stubGlobal('fetch', async (url: string) => {
      const path = new URL(url, 'http://local').pathname
      if (path.endsWith('/system/tokens')) {
        return Response.json({
          items: [
            {
              id: 'tk-1',
              name: '平台只读令牌',
              ownerId: 'u1',
              tokenPrefix: 'hiops_9999',
              createdAt: '2026-12-01T00:00:00Z',
              expiresAt: '2099-01-01T00:00:00Z',
              lastUsedAt: '2026-12-17T08:00:00Z',
              lastUsedIp: '127.0.0.1',
            },
          ],
        })
      }
      if (path.endsWith('/accounts')) {
        return Response.json([{ id: 'u1', name: '平台管理员', username: 'admin' }])
      }
      return Response.json([])
    })
    const router = createMemoryRouter(
      [{ path: '/console/admin/tokens', element: <TokensPage /> }],
      {
        initialEntries: ['/console/admin/tokens'],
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

    expect(await screen.findByText('平台只读令牌')).toBeTruthy()
    expect(screen.getByText(msg.status.tokenHealth.active)).toBeTruthy()
    expect(screen.queryByRole('columnheader', { name: msg.admin.tokens.cols.createdAt })).toBeNull()
    expect(screen.queryByRole('columnheader', { name: msg.admin.tokens.cols.expiresAt })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
    const colList = await screen.findByRole('list', { name: msg.common.columnSettings })
    fireEvent.click(
      within(colList).getByRole('checkbox', { name: msg.admin.tokens.cols.expiresAt }),
    )
    expect(
      await screen.findByRole('columnheader', { name: msg.admin.tokens.cols.expiresAt }),
    ).toBeTruthy()
  })
})

describe('令牌治理与用户详情（P7-09）', () => {
  it.each(['/console/admin/tokens', '/console/admin/users/u1/tokens'])(
    '%s 只读不显示写操作，刷新失权清除旧行并显示无权限',
    async (path) => {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
      client.setQueryData(authKeys.navigation(''), { permissions: ['system.user:read'] })
      let denied = false
      vi.stubGlobal('fetch', async (url: string) => {
        if (new URL(url, 'http://local').pathname.endsWith('/accounts')) {
          return Response.json([
            { id: 'u1', name: '测试成员', username: 'member', credentialType: 'local' },
          ])
        }
        if (denied)
          return Response.json(
            { error: { code: 'forbidden', message: '权限已收回' } },
            { status: 403 },
          )
        return Response.json({
          items: [
            {
              id: 'tk-1',
              name: '只读样例',
              ownerId: 'u1',
              tokenPrefix: 'sample',
              expiresAt: '2099-01-01T00:00:00Z',
            },
          ],
        })
      })
      const router = createMemoryRouter(
        [
          { path: '/console/admin/tokens', element: <TokensPage /> },
          { path: '/console/admin/users/:id/:section', element: <UserDetailPage /> },
        ],
        { initialEntries: [path] },
      )
      render(
        <TestShell>
          <QueryClientProvider client={client}>
            <RouterProvider router={router} />
          </QueryClientProvider>
        </TestShell>,
      )
      const name = await screen.findByText('只读样例')
      expect(name.closest('tr')?.querySelector('button')).toBeNull()
      expect(screen.queryByText(msg.account.newToken)).toBeNull()
      denied = true
      await act(() =>
        client.invalidateQueries({
          queryKey: adminKeys.tokens(path.includes('users') ? 'u1' : undefined),
        }),
      )
      expect(await screen.findByText(msg.shell.states.forbiddenBlockTitle)).toBeTruthy()
      expect(screen.queryByText('只读样例')).toBeNull()
      expect(screen.queryByText(msg.admin.tokens.emptyTitle)).toBeNull()
    },
  )

  it('切换所有者不沿用上一人的行，吊销后立即重开按所有者重新读取', async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 15_000 } },
    })
    let revoked = false
    const revokedAt = '2026-12-21T00:00:00Z'
    vi.stubGlobal('fetch', async (url: string) => {
      const ownerId = new URL(url, 'http://local').searchParams.get('ownerId')
      return Response.json({
        items: [{ id: 'tk-' + ownerId, ownerId, revokedAt: revoked ? revokedAt : undefined }],
      })
    })
    const { result, rerender } = renderHook((id: string) => useAdminTokens(id), {
      initialProps: 'u1',
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    })
    await waitFor(() => expect(result.current.data?.items[0].ownerId).toBe('u1'))
    rerender('u2')
    expect(result.current.data).toBeUndefined()
    await waitFor(() => expect(result.current.data?.items[0].ownerId).toBe('u2'))
    revoked = true
    rerender('u1')
    await waitFor(() => expect(result.current.data?.items[0].revokedAt).toBe(revokedAt))
  })
})
