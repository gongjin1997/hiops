import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { DeliveryFileEntry } from '@/api/schema'
import transfer from '@/lib/transfer/messages.json'
import L from '../messages.json'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { validKey } from '../model'
import { Component } from '../../routes'
import { ConfirmProvider } from '@/kit'

const read = 'env.settings:read',
  write = 'env.settings:write'
const nav = (environmentId: string, permissions = [read, write]) => ({
  environmentId,
  permissions,
  envPermissions: permissions,
  platformPermissions: [],
  items: [],
})
const actor = (id = 'first') => ({ user: { id, subjectType: 'user', isAdmin: false } })
const route = (id: string) => '/console/admin/environments/' + id + '/files'
const target = (id: string) => '/api/v1/system/environments/' + id + '/delivery-files'
const file = (key: string, hex = 'a') => ({
  key,
  folder: false,
  size: 3,
  sha256: hex.repeat(64),
  modified: '2026-12-01T00:00:00Z',
})
const view = (entries: DeliveryFileEntry[], page = 1, hasMore = false) => ({
  entries,
  prefix: '',
  page,
  hasMore,
  canWrite: true,
})
const fail = (status: number) => Response.json({ error: { message: 'private-error' } }, { status })
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
type Call = {
  path: string
  method: string
  signal?: AbortSignal | null
  env?: string | null
  query: URLSearchParams
  headers: Headers
}
const calls: Call[] = []
const reads = () => calls.filter((c) => c.path.endsWith('/delivery-files'))
const writes = () => calls.filter((c) => c.method !== 'GET')
function pending() {
  let reply!: (v: Response) => void
  const promise = new Promise<Response>((resolve) => {
    reply = resolve
  })
  return { promise, reply }
}

function mount(
  respond?: (c: Call) => Response | Promise<Response> | undefined,
  start = route('b'),
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, actor())
  client.setQueryData(envKeys.list, [
    { id: 'a', name: '甲区' },
    { id: 'b', name: '乙区' },
  ])
  client.setQueryData(authKeys.navigation('a'), nav('a'))
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const u = new URL(path, 'http://localhost')
    const call = {
      path: u.pathname,
      method: init.method!,
      signal: init.signal,
      env: u.searchParams.get('environment'),
      query: u.searchParams,
      headers: new Headers(init.headers),
    }
    calls.push(call)
    if (call.path === target('b') + '/uploads')
      return Response.json({ id: 'u', ready: false, receivedBytes: '0', chunkBytes: 4194304 })
    if (call.path.startsWith(target('b') + '/uploads/u/parts/0/'))
      return (
        respond?.(call) ??
        Response.json({ id: 'u', ready: true, receivedBytes: '3', chunkBytes: 4194304 })
      )
    const custom = respond?.(call)
    if (custom) return custom
    if (u.pathname === '/api/v1/me/navigation') return Response.json(nav(call.env!))
    if (call.method === 'GET' && [target('a'), target('b')].includes(u.pathname))
      return Response.json(view([file(call.path === target('b') ? 'app.txt' : 'other')]))
    return fail(404)
  })
  const router = createMemoryRouter([{ path: '/console/admin/*', element: <Component /> }], {
    initialEntries: [start],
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
  return { client, router }
}

beforeEach(() => {
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  setUnauthenticatedHandler(null)
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  for (const c of calls) {
    expect([
      '/api/v1/me/navigation',
      target('a'),
      target('b'),
      target('b') + '/content',
      target('b') + '/uploads',
      target('b') +
        '/uploads/u/parts/0/ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad',
    ]).toContain(c.path)
    expect(['GET', 'PUT', 'POST']).toContain(c.method)
  }
  expect(document.body.textContent).not.toContain('private-error')
})

it.each([
  '',
  '.',
  '..',
  'a/..',
  'a//b',
  '/absolute',
  'a/',
  'bad\\key',
  'a\nname',
  ' a',
  'a /b',
  'a\u202eb',
  '名'.repeat(1400),
])('拒绝无效文件键 %#', (k) => {
  expect(validKey(k)).toBe(false)
})
it.each(['env.member:write', 'delivery.project:write', 'env.settings:read'])(
  '仅有 %s 不取文件和平台详情',
  async (permission) => {
    mount(() => Response.json(nav('b', [permission])))
    await screen.findByText(L.denied)
    expect(calls).toHaveLength(1)
    expect(calls[0].env).toBe('b')
  },
)
it('独立核地址目标，降权后的迟回不得恢复授权', async () => {
  const delayed = pending()
  const { client } = mount(() => delayed.promise)
  await waitFor(() => expect(calls).toHaveLength(1))
  await act(async () => {
    client.setQueryData(authKeys.navigation('b'), nav('b', []))
    delayed.reply(Response.json(nav('b')))
    await delayed.promise
  })
  await screen.findByText(L.denied)
  expect(reads()).toEqual([])
})

it('后页迟回不进入新环境，旧文件和上传先收起', async () => {
  const delayed = pending()
  const { router } = mount((c) =>
    c.path !== target('b')
      ? undefined
      : c.query.get('page') === '2'
        ? delayed.promise
        : Response.json(view([file('app.txt')], 1, true)),
  )
  await screen.findByText('app.txt')
  await click('下一页')
  await waitFor(() => expect(reads()).toHaveLength(2))
  expect(screen.queryByText('app.txt')).toBeNull()
  expect(screen.queryByText('上传文件')).toBeNull()
  await act(async () => {
    await router.navigate(route('a'))
  })
  await screen.findByText('other')
  expect(reads()[1].signal?.aborted).toBe(true)
  await act(async () => {
    delayed.reply(Response.json(view([file('late')], 2)))
    await delayed.promise
  })
  expect(screen.queryByText('late')).toBeNull()
  expect(writes()).toEqual([])
})

async function replace() {
  await click('替换')
  fireEvent.change(await screen.findByLabelText('选择本地文件'), {
    target: { files: [new File(['abc'], 'picked.dat')] },
  })
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: '替换' }))
  const input = await waitFor(() => {
    const el = document.getElementById('type-to-confirm') as HTMLInputElement
    expect(el).toBeTruthy()
    return el
  })
  const submit = within(
    input.closest<HTMLElement>('[role="dialog"]')!,
  ).getByRole<HTMLButtonElement>('button', { name: '替换' })
  fireEvent.change(input, { target: { value: 'app' } })
  expect(submit.disabled).toBe(true)
  fireEvent.change(input, { target: { value: 'app.txt' } })
  return submit
}

it.each(['撤权', '换人'])('等待确认期间%s不得复用旧确认', async (kind) => {
  const { client } = mount()
  const submit = await replace()
  act(() => {
    if (kind === '撤权') client.setQueryData(authKeys.navigation('b'), nav('b', []))
    else client.setQueryData(authKeys.me, actor('other'))
    fireEvent.click(submit)
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes()).toEqual([])
})
it('桶空间不足时保留本地文件并提示续传，不提交新版本', async () => {
  mount((c) => (c.path.includes('/parts/') ? fail(507) : undefined))
  fireEvent.click(await replace())
  await screen.findByText(transfer.capacity)
  expect(screen.getByText('picked.dat')).toBeTruthy()
  expect(writes()).toHaveLength(2)
})

it.each([412, 428])('替换遇到 %i 保留原文件，仅查看差异不重发', async (status) => {
  const newer = file('app.txt', 'b')
  mount((c) =>
    c.path.endsWith('/content')
      ? fail(status)
      : c.path === target('b') && writes().length
        ? Response.json(view([newer]))
        : undefined,
  )
  fireEvent.click(await replace())
  await screen.findByText(L.conflict)
  expect(screen.getByText('picked.dat')).toBeTruthy()
  await click('查看差异')
  await screen.findByText(newer.sha256)
  expect(writes()).toHaveLength(3)
  expect(writes()[2].headers.get('if-match')).toBe('"' + file('app.txt').sha256 + '"')
  expect(writes()[1].headers.get('content-type')).toBe('application/octet-stream')
  expect(writes()[2].query.get('key')).toBe('app.txt')
  expect(document.body.textContent).not.toContain('private-error')
})
it('发出后失权再迟回不刷新旧页、不提示成功或重试', async () => {
  const delayed = pending()
  const { client } = mount((c) => (c.path.endsWith('/content') ? delayed.promise : undefined))
  fireEvent.click(await replace())
  await waitFor(() => expect(writes()).toHaveLength(3))
  act(() => {
    client.setQueryData(authKeys.navigation('b'), nav('b', []))
  })
  await screen.findByText(L.denied)
  await act(async () => {
    delayed.reply(new Response(null, { status: 204 }))
    await delayed.promise
  })
  expect(reads()).toHaveLength(1)
  expect(writes()).toHaveLength(3)
  expect(screen.queryByText('交付文件已替换')).toBeNull()
})
