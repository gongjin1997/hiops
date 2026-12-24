import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { ConfirmProvider } from '@/kit'
import { NodesPage } from '../NodesPage'

// 执行节点 › 轮换脚本密钥（页面设计「执行节点」，P6-09）：管理员对启用的节点轮换脚本签名密钥，先确认，结果写明新版本。
const nodes = [
  {
    id: 'src',
    projectId: 'lab',
    name: '源节点',
    address: '10.0.0.1',
    environment: 'z',
    status: 'online',
  },
  {
    id: 'off',
    projectId: 'lab',
    name: '停用节点',
    address: '10.0.0.2',
    environment: 'z',
    status: 'offline',
    disabledAt: '2026-01-01T00:00:00Z',
  },
]
type Call = { method: string; path: string; body: unknown }
let calls: Call[] = []

function mount(perms: string[]) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: perms,
    envPermissions: perms,
  })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
    const path = new URL(input, 'http://localhost').pathname.replace('/api/v1/environments/lab', '')
    calls.push({ method: init.method ?? 'GET', path, body: init.body })
    if (path === '/nodes') return Response.json({ items: nodes })
    if (path === '/ops/scripts/nodes/src/rotate-key' && init.method === 'POST')
      return Response.json({ nodeId: 'src', keyVersion: 3, rotatedAt: '2026-12-19T02:00:00Z' })
    throw new Error((init.method ?? 'GET') + ' ' + path)
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <MemoryRouter initialEntries={['/console/env/lab/assets/nodes']}>
            <Routes>
              <Route path="/console/env/:env/assets/nodes" element={<NodesPage />} />
            </Routes>
          </MemoryRouter>
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
}

async function menuOf(name: string) {
  const row = (await screen.findByText(name)).closest('tr')!
  const more = within(row).queryByRole('button', { name: /更多/ })
  if (more) fireEvent.click(more)
  return row
}
const ask = async () => {
  const titles = await screen.findAllByText('轮换 源节点 的脚本签名密钥？')
  return within(titles[titles.length - 1].closest<HTMLElement>('[role="dialog"]')!)
}

beforeEach(() => {
  calls = []
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('管理员确认后轮换，不带请求体，提示新密钥版本；取消时不提交', async () => {
  mount(['node.agent:read', 'node.agent:write'])
  await menuOf('源节点')
  fireEvent.click(await screen.findByRole('menuitem', { name: '轮换脚本密钥' }))
  fireEvent.click((await ask()).getByRole('button', { name: '取消' }))
  await new Promise((r) => setTimeout(r, 50))
  expect(calls.some((c) => c.method === 'POST')).toBe(false)

  await menuOf('源节点')
  fireEvent.click(await screen.findByRole('menuitem', { name: '轮换脚本密钥' }))
  fireEvent.click((await ask()).getByRole('button', { name: '轮换' }))
  await waitFor(() =>
    expect(calls.find((c) => c.method === 'POST')).toEqual({
      method: 'POST',
      path: '/ops/scripts/nodes/src/rotate-key',
      body: undefined,
    }),
  )
  expect(await screen.findByText('已轮换，脚本签名密钥版本 3，等节点下次同步时领取')).toBeTruthy()
})

it('只读成员和停用的节点没有这个操作', async () => {
  mount(['node.agent:read'])
  const row = await menuOf('源节点')
  expect(within(row).queryByRole('button', { name: '轮换脚本密钥' })).toBeNull()
  expect(screen.queryByRole('menuitem', { name: '轮换脚本密钥' })).toBeNull()
  cleanup()

  mount(['node.agent:read', 'node.agent:write'])
  await menuOf('停用节点')
  expect(screen.queryByRole('menuitem', { name: '轮换脚本密钥' })).toBeNull()
})
