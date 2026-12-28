import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { NARROW_PANE, stubTableWidth } from '@/testing/table'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { AccountPage } from '../AccountPage'

beforeEach(() => stubTableWidth(NARROW_PANE))
afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function renderAccount(path: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '平台管理员', username: 'admin', isAdmin: true },
    security: {},
  })
  client.setQueryData(envKeys.list, [
    { id: 'lab', appId: 'app-lab', name: '实施验证', role: 'admin' },
  ])
  const router = createMemoryRouter([{ path: '/account/:section', element: <AccountPage /> }], {
    initialEntries: [path],
  })
  return render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
}

describe('AccountPage 分栏列宽精简与统一状态字典（DEF-FE-B2-04 / P6-03）', () => {
  it('令牌页默认展示名称、有效期至、最后使用与状态（tokenHealth），前缀与创建时间可按列设置恢复', async () => {
    vi.stubGlobal('fetch', async (url: string) => {
      const path = new URL(url, 'http://local').pathname
      if (path.endsWith('/me/tokens')) {
        return Response.json({
          items: [
            {
              id: 'tk-1',
              name: '巡检只读令牌',
              ownerType: 'user',
              ownerId: 'u1',
              tokenPrefix: 'hiops_pat_12345678',
              createdAt: '2026-12-01T00:00:00Z',
              expiresAt: '2099-01-01T00:00:00Z',
              lastUsedAt: '2026-12-17T08:00:00Z',
              lastUsedIp: '127.0.0.1',
            },
          ],
        })
      }
      return Response.json({ items: [] })
    })

    renderAccount('/account/tokens')
    expect(await screen.findByText('巡检只读令牌')).toBeTruthy()
    // 关键列默认可见（窄屏同样直接显示有效期至与状态）
    expect(screen.getByRole('columnheader', { name: msg.account.cols.tokenExpires })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: msg.account.cols.lastUsed })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: msg.account.cols.status })).toBeTruthy()
    expect(screen.getByText(msg.status.tokenHealth.active)).toBeTruthy()
    // 次要列默认隐藏
    expect(screen.queryByRole('columnheader', { name: msg.account.cols.prefix })).toBeNull()
    expect(screen.queryByRole('columnheader', { name: msg.account.cols.tokenCreated })).toBeNull()
    // 可通过列设置恢复完整前缀与创建时间
    fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
    const colList = await screen.findByRole('list', { name: msg.common.columnSettings })
    fireEvent.click(within(colList).getByRole('checkbox', { name: msg.account.cols.prefix }))
    fireEvent.click(within(colList).getByRole('checkbox', { name: msg.account.cols.tokenCreated }))
    expect(await screen.findByRole('columnheader', { name: msg.account.cols.prefix })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: msg.account.cols.tokenCreated })).toBeTruthy()
    expect(screen.getByText('hiops_pat_12345678')).toBeTruthy()
  })

  it('登录设备页默认隐藏登录时间与有效期，可通过列设置恢复', async () => {
    vi.stubGlobal('fetch', async (url: string) => {
      const path = new URL(url, 'http://local').pathname
      if (path.endsWith('/me/sessions')) {
        return Response.json({
          items: [
            {
              id: 's-1',
              userAgent: 'Chrome/120 Linux',
              ipAddress: '127.0.0.1',
              createdAt: '2026-12-17T01:00:00Z',
              lastSeenAt: '2026-12-17T08:00:00Z',
              expiresAt: '2026-12-24T01:00:00Z',
              current: true,
            },
          ],
        })
      }
      return Response.json({ items: [] })
    })

    renderAccount('/account/sessions')
    expect(await screen.findByText('127.0.0.1')).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: msg.account.cols.lastSeenAt })).toBeTruthy()
    expect(screen.queryByRole('columnheader', { name: msg.account.cols.createdAt })).toBeNull()
    expect(screen.queryByRole('columnheader', { name: msg.account.cols.expiresAt })).toBeNull()
  })
})
