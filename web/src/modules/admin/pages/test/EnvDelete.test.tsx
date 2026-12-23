// 删除环境（P6-15，docs/design/页面设计.md 7.7）：L3 输入环境名称确认；安装时创建的环境禁用并写明原因；失败留在确认框；没有写权限时没有这一项。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { EnvironmentsPage } from '../EnvironmentsPage'

const E = msg.admin.env

afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const base = { description: '', role: 'admin', localDeploymentParameters: false }
const initial = [
  {
    ...base,
    id: 'main',
    name: '默认环境',
    class: 'development',
    selected: true,
    builtin: true,
    revision: 1,
  },
  {
    ...base,
    id: 'joint',
    name: '研发联调',
    class: 'staging',
    selected: false,
    builtin: false,
    revision: 3,
  },
  {
    ...base,
    id: 'east',
    name: '华东生产',
    class: 'production',
    selected: false,
    builtin: false,
    revision: 7,
  },
]

function mount(permissions: string[], refuse = { value: false }) {
  let envs = [...initial]
  const deletes: string[] = []
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', name: '平台管理员', isAdmin: true } })
  client.setQueryData(authKeys.navigation(''), { permissions, platformPermissions: permissions })
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const u = new URL(url, 'http://local')
    if ((init?.method ?? 'GET') === 'DELETE') {
      deletes.push(u.pathname.replace(/^.*\/system\/environments/, '') + u.search)
      if (refuse.value)
        return Response.json(
          { error: { message: '环境里还有 1 个执行没有结束，等执行结束或终止后再删除' } },
          { status: 409 },
        )
      const id = decodeURIComponent(u.pathname.split('/').pop() ?? '')
      envs = envs.filter((e) => e.id !== id)
      return Response.json({ deleted: true, id })
    }
    if (u.pathname.endsWith('/system/environments')) return Response.json(envs)
    return Response.json([])
  })
  const router = createMemoryRouter(
    [{ path: '/console/admin/environments', element: <EnvironmentsPage /> }],
    {
      initialEntries: ['/console/admin/environments'],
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
  return deletes
}

const rowOf = async (name: string) =>
  within((await screen.findByText(name)).closest('tr') as HTMLElement)
const openMore = async (name: string) =>
  fireEvent.click((await rowOf(name)).getByRole('button', { name: /更多/ }))
const deleteItem = async () =>
  (await screen.findAllByRole('menuitem')).find((i) => i.textContent?.startsWith(E.deleteAction))

describe('删除环境（P6-15）', () => {
  it('安装时创建的环境不能删；其他环境输入名称后带修订删除，失败留在确认框', async () => {
    const refuse = { value: true }
    const deletes = mount(['system.environment:read', 'system.environment:write'], refuse)
    await openMore('默认环境')
    const builtin = await deleteItem()
    expect(builtin?.textContent).toContain(E.builtinNoDelete)
    expect(builtin?.getAttribute('aria-disabled')).toBe('true')

    await openMore('研发联调')
    // 第一行的菜单可能还开着：按完整名称找，禁用项的名称里带着原因
    const item = await screen.findByRole('menuitem', { name: E.deleteAction })
    expect(item.getAttribute('aria-disabled')).not.toBe('true')
    fireEvent.click(item)
    const ask = within(await screen.findByRole('dialog'))
    expect(ask.getByText(E.deleteTitle('研发联调'))).toBeTruthy()
    expect(ask.getByText(E.deleteBody)).toBeTruthy()
    expect(ask.getByText(msg.common.typeEnvToConfirmBefore, { exact: false })).toBeTruthy()
    const ok = ask.getByRole<HTMLButtonElement>('button', { name: E.deleteOk })
    expect(ok.disabled).toBe(true)
    fireEvent.change(ask.getByRole('textbox'), { target: { value: '研发' } })
    expect(ok.disabled).toBe(true)
    fireEvent.change(ask.getByRole('textbox'), { target: { value: '研发联调' } })
    expect(ok.disabled).toBe(false)
    fireEvent.click(ok)
    expect(
      await ask.findByText('环境里还有 1 个执行没有结束，等执行结束或终止后再删除'),
    ).toBeTruthy()

    refuse.value = false
    fireEvent.click(ok)
    expect(await screen.findByText(E.deleted('研发联调'))).toBeTruthy()
    await waitFor(() =>
      expect(screen.getAllByRole('row').some((r) => r.textContent?.includes('研发联调'))).toBe(
        false,
      ),
    )
    expect(deletes).toEqual(['/joint?revision=3', '/joint?revision=3'])
  })

  it('删除生产环境时确认框顶部有红色的环境标签', async () => {
    const deletes = mount(['system.environment:read', 'system.environment:write'])
    await openMore('华东生产')
    fireEvent.click((await deleteItem()) as HTMLElement)
    const ask = within(await screen.findByRole('dialog'))
    expect(ask.getByText(msg.common.productionTarget('华东生产'))).toBeTruthy()
    fireEvent.change(ask.getByRole('textbox'), { target: { value: '华东生产' } })
    fireEvent.click(ask.getByRole('button', { name: E.deleteOk }))
    await waitFor(() => expect(deletes).toEqual(['/east?revision=7']))
  })

  it('没有环境写权限时没有删除', async () => {
    mount(['system.environment:read'])
    const row = await rowOf('研发联调')
    const more = row.queryByRole('button', { name: /更多/ })
    if (more) {
      fireEvent.click(more)
      expect(
        (await screen.findAllByRole('menuitem')).some((i) =>
          i.textContent?.startsWith(E.deleteAction),
        ),
      ).toBe(false)
    }
    expect(row.queryByRole('button', { name: E.deleteAction })).toBeNull()
  })
})
