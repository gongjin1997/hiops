import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ConfirmProvider } from '@/kit'
import { Component } from '../../routes'
import L from '../../topology/messages.json'

// 业务拓扑 › 删除节点（页面设计「业务拓扑」，P6-09）：菜单里给能改名的节点加“删除”，普通确认；能不能删由服务端定，拒绝原因留在确认框里。
const read = 'cmdb.asset:read'
const write = 'cmdb.asset:write'
const row = { id: 'p/+甲', name: '原业务', appid: 'app-a', level: 'business', hostIds: [] }
const other = { id: 'q', name: '乙业务', appid: 'app-a', level: 'business', hostIds: [] }
const system = { id: 's', name: '系统业务', appid: 'cmdb_system', level: 'business', hostIds: [] }
const base = '/api/v1/environments/a/cmdb/topology'
const tree = (items: object[]) => Response.json({ items, total: items.length })

function mount(opts: { permissions?: string[]; respond?: () => Response } = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [{ id: 'a', appId: 'app-a' }])
  client.setQueryData(authKeys.navigation('a'), {
    environmentId: 'a',
    permissions: opts.permissions ?? [read, write],
  })
  const calls: { method: string; url: string; body: unknown }[] = []
  let deleted = false
  vi.stubGlobal('fetch', async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? 'GET'
    calls.push({ method, url, body: init.body })
    if (method === 'DELETE') {
      const reply = opts.respond?.() ?? Response.json({ deleted: true, id: row.id })
      deleted = reply.ok
      return reply
    }
    if (url.startsWith(base)) return tree(deleted ? [other, system] : [row, other, system])
    if (url.endsWith('/hosts')) return tree([])
    return Response.json([])
  })
  const url =
    '/console/env/a/assets/topology?treeEnv=a&node=' +
    encodeURIComponent('biz:' + encodeURIComponent(row.id))
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/assets/*', element: <Component /> }],
    { initialEntries: [url] },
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
  return { calls, router }
}

async function menu(name: string) {
  const item = await screen.findByRole('treeitem', { name })
  const button = item.querySelector('button')
  if (button) fireEvent.click(button)
  return button
}
const ask = async () => {
  const titles = await screen.findAllByText(L.removeTitle.replace('{name}', row.name))
  return within(titles[titles.length - 1].closest<HTMLElement>('[role="dialog"]')!)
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

it('确认后删除选中的节点，不带请求体，树里去掉它并回到全部主机', async () => {
  const { calls, router } = mount()
  await menu(row.name)
  fireEvent.click(await screen.findByRole('menuitem', { name: L.remove }))
  fireEvent.click((await ask()).getByRole('button', { name: L.remove }))
  await screen.findByText(L.removed)
  expect(calls.filter((c) => c.method === 'DELETE')).toEqual([
    { method: 'DELETE', url: base + '/' + encodeURIComponent(row.id), body: undefined },
  ])
  await waitFor(() => expect(screen.queryByRole('treeitem', { name: row.name })).toBeNull())
  expect(new URLSearchParams(router.state.location.search).get('node')).toBeNull()
  expect(screen.getByRole('treeitem', { name: other.name })).toBeTruthy()
})

it('服务端拒绝时确认框不关，写明原因，树不变', async () => {
  const { calls } = mount({
    respond: () =>
      Response.json(
        {
          error: {
            code: 'GATE_UNSATISFIED',
            message: '节点仍有主机或业务引用，不能删除',
            details: {
              violations: [
                {
                  gate: 'topology',
                  code: 'topology_referenced',
                  message: '节点仍有主机或业务引用，不能删除',
                },
              ],
            },
          },
        },
        { status: 409 },
      ),
  })
  await menu(row.name)
  fireEvent.click(await screen.findByRole('menuitem', { name: L.remove }))
  const dialog = await ask()
  fireEvent.click(dialog.getByRole('button', { name: L.remove }))
  expect(await dialog.findByText('节点仍有主机或业务引用，不能删除')).toBeTruthy()
  expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(1)
  expect(screen.queryByText(L.removed)).toBeNull()
  expect(screen.getByRole('treeitem', { name: row.name, hidden: true })).toBeTruthy()
})

it('只读成员没有菜单，系统节点没有删除', async () => {
  mount({ permissions: [read] })
  expect(await menu(row.name)).toBeNull()
  cleanup()

  mount()
  await menu(system.name)
  await new Promise((r) => setTimeout(r, 50))
  expect(screen.queryByRole('menuitem', { name: L.remove })).toBeNull()
})
