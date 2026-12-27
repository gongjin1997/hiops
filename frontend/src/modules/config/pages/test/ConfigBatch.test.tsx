import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfigCenterPage } from '../ConfigCenterPage'

vi.mock('@/domain/Code/Code', () => ({
  DiffViewer: ({ before, after }: { before: string; after: string }) => (
    <pre>
      {before} {after}
    </pre>
  ),
}))
const T = msg.config.paste
const marker = 'synthetic-protected-input'
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

async function preview(value: string, drift = false) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'demo' } })
  client.setQueryData(envKeys.list, [{ id: 'test', appId: 'sample' }])
  client.setQueryData(authKeys.navigation('test'), {
    environmentId: 'test',
    permissions: ['config.item:read', 'config.item:write', 'config.item:reveal'],
  })
  let reads = 0
  const writes: string[] = []
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (url.endsWith('/labels')) return Response.json({ items: [] })
    if (init.method === 'GET') {
      reads++
      return Response.json({
        items: [
          {
            id: 'secret',
            key: 'secret.key',
            sensitive: true,
            hasValue: true,
            value: '',
            labelId: 'default',
            revision: drift && reads > 1 ? 4 : 3,
          },
        ],
      })
    }
    writes.push(init.method ?? '')
    return Response.json({ error: { message: '版本已变化' } }, { status: 409 })
  })
  const router = createMemoryRouter([{ path: '/:env', element: <ConfigCenterPage /> }], {
    initialEntries: ['/test'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  await screen.findByText('secret.key')
  expect(screen.queryByLabelText('显示明文')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: T.action }))
  const modal = within(await screen.findByRole('dialog'))
  fireEvent.change(modal.getByRole('textbox'), { target: { value: 'secret.key=' + value } })
  fireEvent.click(modal.getByRole('button', { name: T.preview }))
  await modal.findByText(T.backEdit)
  expect(document.body.textContent).not.toContain(marker)
  return { modal, writes }
}

it('批量粘贴敏感空值不增加修订', async () => {
  const { modal, writes } = await preview('')
  expect(modal.getByText(/保留原值不变/)).toBeTruthy()
  expect(writes).toHaveLength(0)
})
it('敏感替换隐藏原文，取消不提交，二次确认后若修订变化也不写入', async () => {
  const { modal, writes } = await preview(marker, true)
  fireEvent.click(modal.getByRole('button', { name: T.confirm(1) }))
  const dialog = (await screen.findByText(T.sensitiveConfirmTitle(1))).closest<HTMLElement>(
    '[role="dialog"]',
  )!
  expect(dialog.textContent).not.toContain(marker)
  fireEvent.click(within(dialog).getByRole('button', { name: msg.common.cancel }))
  expect(writes).toHaveLength(0)
  fireEvent.click(modal.getByRole('button', { name: T.confirm(1) }))
  fireEvent.click(await screen.findByRole('button', { name: T.sensitiveConfirmOk }))
  expect(await screen.findByText(T.conflict)).toBeTruthy()
  expect(writes).toHaveLength(0)
})
