import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { ConfirmProvider } from '@/kit'
import { NodesPage } from '../NodesPage'

// 执行节点 › 受管文件抽屉：没有文件时抽屉里只放空态（撑满抽屉居中，DESIGN.md「加载、空、出错、无权限」），有文件时是表格。
const nodes = [
  {
    id: 'src',
    projectId: 'lab',
    name: '源节点',
    address: '10.0.0.1',
    environment: 'z',
    status: 'online',
  },
]

function mount(files: unknown) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const perms = ['node.agent:read']
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: perms,
    envPermissions: perms,
  })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
    const path = new URL(input, 'http://localhost').pathname.replace('/api/v1/environments/lab', '')
    if (path === '/nodes') return Response.json({ items: nodes })
    if (path === '/nodes/src/managed-files') return Response.json(files)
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

async function openFiles() {
  const row = (await screen.findByText('源节点')).closest('tr')!
  const direct = within(row).queryByRole('button', { name: '受管文件' })
  if (direct) fireEvent.click(direct)
  else {
    fireEvent.click(within(row).getByRole('button', { name: /更多/ }))
    fireEvent.click(await screen.findByRole('menuitem', { name: '受管文件' }))
  }
  return within(await screen.findByRole('dialog'))
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('没有受管文件时抽屉体里只有空态，不放空表格', async () => {
  mount({ items: [] })
  const drawer = await openFiles()
  await waitFor(() => {
    const state = drawer.getByText('这个节点没有受管文件').closest('[data-block-state]')!
    expect(state.parentElement!.parentElement!.getAttribute('role')).toBe('dialog')
    expect(state.parentElement!.children).toHaveLength(1)
  })
  expect(drawer.queryByRole('table')).toBeNull()
})

it('有受管文件时显示目标路径和摘要前 12 位', async () => {
  mount({ items: [{ destination: '/opt/hiops/files/app.conf', sha256: 'a'.repeat(64) }] })
  const drawer = await openFiles()
  expect(await drawer.findByText('/opt/hiops/files/app.conf')).toBeTruthy()
  expect(drawer.getByText('a'.repeat(12))).toBeTruthy()
  expect(drawer.queryByText('这个节点没有受管文件')).toBeNull()
})
