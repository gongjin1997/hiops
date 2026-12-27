import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfigCenterPage } from '../ConfigCenterPage'
import { readBatchItems } from '../../itemForm'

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

async function preview(
  value: string,
  mode: 'drift' | 'new' | 'duplicate' | 'truncated' | 'unknown' | 'ordinary' | 'stable' = 'stable',
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'demo' } })
  client.setQueryData(envKeys.list, [{ id: 'test', appId: 'sample' }])
  client.setQueryData(authKeys.navigation('test'), {
    environmentId: 'test',
    permissions: ['config.item:read', 'config.item:write', 'config.item:reveal'],
  })
  const reads: URLSearchParams[] = []
  const writes: string[] = []
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (url.endsWith('/labels'))
      return Response.json({ items: [], itemCount: 240, defaultCount: 240 })
    if (init.method === 'GET') {
      const params = new URL(url, 'http://localhost').searchParams
      if (!params.has('key')) {
        return Response.json({
          total: 240,
          items: [
            {
              id: 'recent',
              key: 'first.page',
              labelId: 'default',
              sensitive: false,
              value: 'x',
              hasValue: true,
              revision: 1,
            },
          ],
        })
      }
      reads.push(params)
      const item = {
        id: 'old',
        key: 'secret.key',
        labelId: 'default',
        sensitive: mode !== 'ordinary',
        hasValue: true,
        value: mode === 'ordinary' ? 'before' : '',
        revision: mode === 'drift' && reads.length > 1 ? 4 : 3,
      }
      const items =
        mode === 'new'
          ? []
          : mode === 'duplicate'
            ? [item, { ...item, id: 'also' }]
            : mode === 'unknown'
              ? [{ ...item, sensitive: undefined }]
              : [item]
      return Response.json({ items, total: mode === 'truncated' ? items.length + 1 : items.length })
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
  await screen.findByText('first.page')
  expect(screen.queryByLabelText('显示明文')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: T.action }))
  const modal = within(await screen.findByRole('dialog'))
  fireEvent.change(modal.getByRole('textbox'), { target: { value: 'secret.key=' + value } })
  fireEvent.click(modal.getByRole('button', { name: T.preview }))
  await modal.findByText(
    ['duplicate', 'truncated', 'unknown'].includes(mode) ? T.incomplete : T.backEdit,
  )
  if (modal.queryByText(T.backEdit)) expect(document.body.textContent).not.toContain(marker)
  else expect((modal.getByRole('textbox') as HTMLTextAreaElement).value).toBe('secret.key=' + value)
  return { modal, writes, reads }
}

it('批量粘贴敏感空值不增加修订', async () => {
  const { modal, writes } = await preview('')
  expect(modal.getByText(/保留原值不变/)).toBeTruthy()
  expect(writes).toHaveLength(0)
})
it('敏感替换隐藏原文，取消不提交，二次确认后若修订变化也不写入', async () => {
  const { modal, writes } = await preview(marker, 'drift')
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

it.each(['duplicate', 'truncated', 'unknown'] as const)(
  '批量预览遇到重复键、不完整回执或敏感状态不明时不能继续 %s',
  async (mode) => {
    const { modal, writes } = await preview(marker, mode)
    expect(modal.queryByText(T.backEdit)).toBeNull()
    expect(writes).toHaveLength(0)
  },
)

it.each([
  ['new', 'POST'],
  ['ordinary', 'PUT'],
] as const)('超过 200 条后预览和确认都只查当前分组的目标键 %s', async (mode, method) => {
  const { modal, reads, writes } = await preview('after', mode)
  expect(modal.getByText(mode === 'new' ? T.summary(1, 0) : T.summary(0, 1))).toBeTruthy()
  fireEvent.click(modal.getByRole('button', { name: T.confirm(1) }))
  await screen.findByText(T.conflict)
  expect(writes).toEqual([method])
  expect(reads).toHaveLength(2)
  for (const params of reads) {
    expect(params.get('labelId')).toBe('default')
    expect(params.getAll('key')).toEqual(['secret.key'])
    expect(params.toString()).not.toContain('after')
  }
})

it('大批量和长中文键按地址长度分批，保留特殊字符且不遗漏', async () => {
  const keys = [
    ...Array.from({ length: 221 }, (_, i) => 'db.' + i),
    ...Array.from({ length: 5 }, (_, i) => '参'.repeat(250) + i + '+&='),
  ]
  const seen: string[] = []
  let calls = 0
  vi.stubGlobal('fetch', async (url: string) => {
    calls++
    const params = new URL(url, 'http://local').searchParams
    const batch = params.getAll('key')
    expect(url.length).toBeLessThan(8192)
    expect(batch.length).toBeGreaterThan(0)
    expect(Number(params.get('pageSize'))).toBe(batch.length)
    expect(params.get('labelId')).toBe('L+A')
    seen.push(...batch)
    return Response.json({ total: 0, items: [] })
  })
  const result = await readBatchItems('test', 'L+A', keys, new AbortController().signal)
  expect(calls).toBeGreaterThan(3)
  expect(result.size).toBe(0)
  expect(seen).toEqual(keys)
})
