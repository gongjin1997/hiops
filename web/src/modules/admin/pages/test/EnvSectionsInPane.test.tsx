import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ConfirmProvider } from '@/kit'
import { adminKeys } from '../../api'
import { EnvApiCallSection } from '../../sections/EnvApiK8sFilesSection'
import { EnvMembersSection } from '../../sections/EnvMembersSection'
import { EnvAppsSection, EnvTargetsSection } from '../../sections/EnvTargetsAppsSection'

// 环境详情页（页面设计「环境管理」）的表格分区放在分栏的右栏里，栏没有内边距（DESIGN.md「内容区与卡片」）：
// 表格用 bare，首末列外侧留 24；不能用 inset（左右各伸出 12，给有内边距的卡片内容用），
// 否则工具栏和首列贴着分隔线、表格压到分隔线下面。
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function mount(client: QueryClient, path: string, element: React.ReactElement) {
  const router = createMemoryRouter([{ path, element }], {
    initialEntries: [path.replace(':id', 'a')],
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
}

function expectPaneTable() {
  expect(document.querySelector('[data-table-frame=bare]')).not.toBeNull()
  expect(document.querySelector('[data-table-frame=inset]')).toBeNull()
}

describe('环境详情页的表格分区在分栏里用 bare', () => {
  it('部署目标、应用', async () => {
    for (const [section, text] of [
      [EnvTargetsSection, '预发布'],
      [EnvAppsSection, '订单中心'],
    ] as const) {
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Infinity } },
      })
      const perms = ['env.settings:read', 'env.settings:write']
      client.setQueryData(authKeys.navigation('a'), {
        environmentId: 'a',
        permissions: perms,
        platformPermissions: [],
        envPermissions: perms,
      })
      client.setQueryData(adminKeys.envSettings('a'), {
        environments: [{ slug: 'staging', name: '预发布', version: 1 }],
        applications: [{ slug: 'order', name: '订单中心', version: 1 }],
      })
      const Section = section
      mount(client, '/console/admin/environments/:id/targets', <Section envId="a" />)
      expect(await screen.findByText(text)).toBeTruthy()
      expectPaneTable()
      cleanup()
    }
  })

  it('接口调用', async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    const perms = ['env.settings:read', 'env.settings:write']
    client.setQueryData(authKeys.navigation('a'), {
      environmentId: 'a',
      permissions: perms,
      platformPermissions: [],
      envPermissions: perms,
    })
    client.setQueryData(adminKeys.envApiCallRules('a'), {
      items: [
        {
          id: 'r1',
          appId: 'a',
          name: '订单回调',
          httpsPrefix: 'https://order.example/api/',
          authType: 'none',
          hasCredentials: false,
        },
      ],
    })
    mount(client, '/console/admin/environments/:id/apicall', <EnvApiCallSection envId="a" />)
    expect(await screen.findByText('订单回调')).toBeTruthy()
    expectPaneTable()
  })

  it('成员', async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    const perms = ['system.environment:read', 'system.environment:write']
    client.setQueryData(authKeys.me, { user: { id: 'me', subjectType: 'user', isAdmin: true } })
    client.setQueryData(envKeys.list, [{ id: 'a', name: '甲区' }])
    client.setQueryData(authKeys.navigation('a'), {
      environmentId: 'a',
      permissions: perms,
      platformPermissions: perms,
      envPermissions: [],
    })
    vi.stubGlobal('fetch', async (input: string) => {
      const path = new URL(input, 'http://localhost').pathname
      if (path === '/api/v1/system/environments/a/members') {
        return Response.json([
          {
            id: 'other',
            username: 'other',
            name: '甲成员',
            role: 'viewer',
            level: 'read',
            status: 'active',
          },
        ])
      }
      return Response.json({ error: { message: 'not found' } }, { status: 404 })
    })
    mount(client, '/console/admin/environments/:id/members', <EnvMembersSection envId="a" />)
    expect(await screen.findByText('甲成员')).toBeTruthy()
    expectPaneTable()
  })
})
