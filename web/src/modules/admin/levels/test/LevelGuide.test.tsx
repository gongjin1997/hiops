import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { EnvMembersSection } from '../../sections/EnvMembersSection'
import L from '../messages.json'

const M = msg.admin.env.members
const member = {
  id: 'other',
  username: 'other',
  name: '甲成员',
  role: 'viewer',
  level: 'read',
  status: 'active',
}
const catalog = {
  items: [
    {
      code: 'system.user:read',
      domain: '平台',
      label: '查看用户与令牌',
      scopeType: 'platform',
      level: 'platform',
    },
    {
      code: 'env.member:write',
      domain: '环境',
      label: '管理环境成员与绑定',
      scopeType: 'environment',
      level: 'manage',
    },
    {
      code: 'delivery.project:execute',
      domain: '交付',
      label: '执行交付工程',
      scopeType: 'environment',
      level: 'operate',
    },
    {
      code: 'delivery.project:read',
      domain: '交付',
      label: '查看交付工程',
      scopeType: 'environment',
      level: 'read',
    },
    {
      code: 'release:execute',
      domain: '发布',
      label: '执行发布',
      scopeType: 'environment',
      level: 'operate',
    },
  ],
}

const platformNav = (extra: string[]) => {
  const platformPermissions = ['system.environment:read', 'system.environment:write', ...extra]
  return {
    environmentId: 'a',
    permissions: platformPermissions,
    platformPermissions,
    envPermissions: [],
  }
}
const managerNav = () => {
  const permissions = ['env.member:read', 'env.member:write']
  return { environmentId: 'a', permissions, envPermissions: permissions, platformPermissions: [] }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function mount(nav: object, isAdmin = true) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'me', subjectType: 'user', isAdmin } })
  client.setQueryData(envKeys.list, [{ id: 'a', name: '甲区' }])
  client.setQueryData(authKeys.navigation('a'), nav)
  const paths: string[] = []
  vi.stubGlobal('fetch', async (input: string) => {
    const path = new URL(input, 'http://localhost').pathname
    paths.push(path)
    if (path === '/api/v1/system/environments/a/members') return Response.json([member])
    if (path === '/api/v1/system/permissions') return Response.json(catalog)
    return Response.json({ error: { message: 'not found' } }, { status: 404 })
  })
  const router = createMemoryRouter(
    [{ path: '/console/admin/environments/:id/members', element: <EnvMembersSection envId="a" /> }],
    { initialEntries: ['/console/admin/environments/a/members'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { catalogReads: () => paths.filter((p) => p === '/api/v1/system/permissions').length }
}

describe('成员分区的级别说明（P6-15）', () => {
  it('有 system.role:read 的平台管理员：只读抽屉按级别从低到高列出权限项，可按级别看', async () => {
    const { catalogReads } = mount(platformNav(['system.role:read']))
    expect(await screen.findByText(member.name)).toBeTruthy()
    expect(screen.getByRole('button', { name: M.add })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: L.action }))

    const drawer = await screen.findByRole('dialog')
    expect(within(drawer).getByText(L.rule)).toBeTruthy()
    const table = await within(drawer).findByRole('table', { name: L.title })
    await within(table).findByText('查看交付工程')
    const labels = within(table)
      .getAllByRole('row')
      .slice(1)
      .map((row) => row.querySelector('td')?.textContent)
    expect(labels).toEqual([
      '查看交付工程',
      '执行交付工程',
      '执行发布',
      '管理环境成员与绑定',
      '查看用户与令牌',
    ])
    const operate = within(table).getByText('执行交付工程').closest('tr') as HTMLElement
    expect(within(operate).getByText(L.levels.operate)).toBeTruthy()
    expect(within(operate).getByText('delivery.project:execute')).toBeTruthy()

    fireEvent.click(within(drawer).getByText(`${L.levels.operate} 2`))
    await waitFor(() => expect(within(table).queryByText('查看交付工程')).toBeNull())
    expect(within(table).getByText('执行发布')).toBeTruthy()
    expect(within(drawer).getByText(`${L.all} 5`)).toBeTruthy()
    expect(within(drawer).getByText(`${L.levels.platform} 1`)).toBeTruthy()
    expect(catalogReads()).toBe(1)
  })

  it('没有 system.role:read 的平台管理员和只有成员权限的环境管理员：不显示级别说明，也不读目录', async () => {
    const platform = mount(platformNav([]))
    expect(await screen.findByText(member.name)).toBeTruthy()
    expect(screen.getByRole('button', { name: M.add })).toBeTruthy()
    expect(screen.queryByRole('button', { name: L.action })).toBeNull()
    expect(platform.catalogReads()).toBe(0)
    cleanup()
    vi.unstubAllGlobals()

    const manager = mount(managerNav(), false)
    expect(await screen.findByText(member.name)).toBeTruthy()
    expect(screen.getByRole('button', { name: M.add })).toBeTruthy()
    expect(screen.queryByRole('button', { name: L.action })).toBeNull()
    expect(manager.catalogReads()).toBe(0)
  })
})
