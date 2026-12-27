import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { authKeys } from '@/lib/auth'
import { EnrollDrawer } from '../sections/EnrollDrawer'

const prefill = { name: 'sample', address: '192.0.2.50', nodeId: 'sample-node' }
const posts: unknown[] = []

function mount() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.navigation('lab'), {
    permissions: ['node.agent:write'],
  })
  const view = () => (
    <TestShell>
      <QueryClientProvider client={client}>
        <EnrollDrawer env="lab" open prefill={{ ...prefill }} onClose={vi.fn()} />
      </QueryClientProvider>
    </TestShell>
  )
  const { rerender } = render(view())
  return () => rerender(view())
}

beforeEach(() => {
  posts.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.stubGlobal(
    'fetch',
    vi.fn(async (_path: string, init: RequestInit) => {
      if (init.method === 'POST') {
        posts.push(JSON.parse(String(init.body)))
        return Response.json({ error: { message: '登记冲突' } }, { status: 409 })
      }
      return Response.json({ items: [] })
    }),
  )
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('保留预填节点，刷新和提交失败后仍保留编辑内容', async () => {
  const refresh = mount()
  fireEvent.change(screen.getByDisplayValue(prefill.name), { target: { value: 'sample-new' } })
  refresh()
  fireEvent.click(screen.getByText('生成接入凭证'))
  await screen.findByText('登记冲突')
  await waitFor(() => expect(posts).toEqual([{ ...prefill, name: 'sample-new', arch: 'amd64' }]))
  expect(screen.getByDisplayValue('sample-new')).toBeTruthy()
})
