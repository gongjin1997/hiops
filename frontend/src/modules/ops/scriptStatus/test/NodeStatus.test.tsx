import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { opsKeys } from '../../api'
import { ScriptsPage } from '../../pages/ScriptsPage'
import { parsePage } from '../records'
import L from '../messages.json'

import registryMessages from '../../scriptParams/messages.json'
const env = 'main'
const rights = ['ops.record:read', 'node.agent:read']
const path = '/api/v1/environments/main/ops/scripts'
const endpoint = path + '/id%20%2B%201/node-status'
const script = { id: 'id + 1', sha256: 'a'.repeat(64), revision: 7, name: '同名脚本' }
const row = { ...script, scriptName: script.name, envId: env, status: 'approved', type: 'shell' }
const cursor = 'opaque+/=%'
const hit = {
  nodeId: 'n1',
  nodeName: '同名节点',
  state: 'included',
  syncedRevision: 7,
  syncedAt: '2026-10-02T03:04:05Z',
}
const response = {
  scriptId: script.id,
  sha256: script.sha256,
  revision: script.revision,
  items: [hit],
}
const firstPage = () => Response.json({ ...response, nextCursor: cursor })
const fail = (status: number) =>
  Response.json({ error: { message: 'private-marker', details: { field: 'cursor' } } }, { status })
const calls: { url: URL; init: RequestInit }[] = []
const pages = () => calls.filter((c) => c.url.pathname === endpoint)
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const search = (value: string) =>
  fireEvent.change(screen.getByLabelText(L.search), { target: { value } })
const nav = (permissions = rights) => ({ environmentId: env, permissions })

function mount(
  reply: (q: URLSearchParams) => Response | Promise<Response> = firstPage,
  permissions = rights,
  patch = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: env }, { id: 'other' }])
  client.setQueryData(authKeys.me, { user: { id: 'member', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation(env), nav(permissions))
  client.setQueryData(authKeys.navigation('other'), { environmentId: 'other', permissions: [] })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    calls.push({ url, init })
    if (url.pathname === path) return Response.json({ items: [{ ...row, ...patch }] })
    if (url.pathname === endpoint) return reply(url.searchParams)
    return fail(404)
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/ops/scripts', element: <ScriptsPage /> }],
    { initialEntries: ['/console/env/main/ops/scripts'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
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
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  setUnauthenticatedHandler(null)
  expect(
    calls.every((c) => c.init.method === 'GET' && [path, endpoint].includes(c.url.pathname)),
  ).toBe(true)
})
it('显式打开才读取节点，原样续传游标，切检索回首页', async () => {
  mount((q) =>
    q.has('cursor')
      ? Response.json({ ...response, items: [{ ...hit, nodeId: 'n2' }] })
      : firstPage(),
  )
  await screen.findByText(row.scriptName)
  expect(pages()).toHaveLength(0)
  await click(L.action)
  await screen.findByText('n1')
  await click(msg.common.nextPage)
  await screen.findByText('n2')
  search('  Set %_ ')
  await screen.findByText('n1')
  expect(pages().map((c) => Object.fromEntries(c.url.searchParams))).toEqual([
    { limit: '20' },
    { limit: '20', cursor },
    { q: 'Set %_', limit: '20' },
  ])
  expect(
    pages().every((c) => new Headers(c.init.headers).get('cache-control') === 'no-store'),
  ).toBe(true)
})

it('节点搜索输入期间先撤旧结果，选词后回车只查最终值', async () => {
  mount()
  await click(L.action)
  await screen.findByText(hit.nodeId)
  const field = screen.getByLabelText(L.search)
  fireEvent.compositionStart(field)
  search('jie')
  fireEvent.keyDown(field, { key: 'Enter', code: 'Enter', keyCode: 13 })
  expect(screen.queryByText(hit.nodeId)).toBeNull()
  expect(pages()).toHaveLength(1)
  search('节点')
  fireEvent.compositionEnd(field)
  fireEvent.keyDown(field, { key: 'Enter', code: 'Enter', keyCode: 13 })
  await screen.findByText(hit.nodeId)
  expect(pages().map((c) => c.url.searchParams.get('q'))).toEqual([null, '节点'])
})

it('同名异编号各自展示四态，缺回执不借用其他行', async () => {
  mount(() =>
    Response.json({
      ...response,
      items: [
        hit,
        { ...hit, nodeId: 'n2', state: 'missing' },
        { ...hit, nodeId: 'n3', state: 'stale' },
        { nodeId: 'n4', nodeName: hit.nodeName, state: 'unknown' },
      ],
    }),
  )
  await click(L.action)
  await screen.findByText('n4')
  for (const [i, state] of [L.included, L.missing, L.stale, L.unknown].entries()) {
    const tr = screen.getByText('n' + (i + 1)).closest('tr')!
    expect(within(tr).getByText(state)).toBeTruthy()
  }
})

it.each([
  { status: 'revoked' },
  { digestMismatch: true },
  { revision: undefined },
  { sha256: 'wrong' },
  { envId: 'other' },
  { approvedSha256: 'b'.repeat(64) },
])('异常登记没有入口 %#', async (patch) => {
  mount(firstPage, rights, patch)
  await screen.findByText('envId' in patch ? registryMessages.missing : row.scriptName)
  expect(screen.queryByText(L.action)).toBeNull()
  expect(pages()).toHaveLength(0)
})

it.each(rights)('缺少 %s 不发状态查询', async (missing) => {
  mount(
    firstPage,
    rights.filter((k) => k !== missing),
  )
  await waitFor(() =>
    expect(screen.queryByText(row.scriptName) || screen.queryByRole('status')).toBeTruthy(),
  )
  expect(screen.queryByText(L.action)).toBeNull()
  expect(pages()).toHaveLength(0)
})

it('修订变化要求重新读取，不能继续展示旧页', async () => {
  mount((q) => (q.has('cursor') ? fail(409) : firstPage()))
  await click(L.action)
  await click(msg.common.nextPage)
  await screen.findByText(L.changed)
  expect(screen.queryByText(L.included)).toBeNull()
  await click(L.reload)
  await waitFor(() => expect(calls.filter((c) => c.url.pathname === path)).toHaveLength(2))
  expect(screen.queryByRole('dialog')).toBeNull()
})

it.each(['撤权', '主体', '环境', '修订', '搜索', '关闭'])(
  '%s 取消续页，迟回 401 不跳转',
  async (change) => {
    let finish!: (res: Response) => void
    const pending = new Promise<Response>((resolve) => {
      finish = resolve
    })
    const { client, router } = mount((q) => (q.has('cursor') ? pending : firstPage()))
    const redirect = vi.fn()
    setUnauthenticatedHandler(redirect)
    await click(L.action)
    await click(msg.common.nextPage)
    await waitFor(() => expect(pages()).toHaveLength(2))
    if (change === '撤权')
      act(() => {
        client.setQueryData(authKeys.navigation(env), nav(rights.slice(0, 1)))
      })
    if (change === '主体')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'other' } })
      })
    if (change === '环境') await act(() => router.navigate('/console/env/other/ops/scripts'))
    if (change === '修订')
      act(() => {
        client.setQueryData(
          [...opsKeys.scripts(env), 'registry', 'member', 'user'],
          [{ ...row, revision: 8 }],
        )
      })
    if (change === '搜索') search('name')
    if (change === '关闭')
      fireEvent.click(screen.getAllByRole('button', { name: msg.common.close }).at(-1)!)
    await waitFor(() => expect(pages()[1].init.signal?.aborted).toBe(true))
    await act(async () => {
      finish(fail(401))
      await pending
    })
    expect(redirect).not.toHaveBeenCalled()
    if (change !== '搜索') expect(screen.queryByRole('dialog')).toBeNull()
    expect(document.body.innerHTML).not.toContain('private-marker')
  },
)

it.each([
  { scriptId: 'other' },
  { revision: 6 },
  { sha256: 'b'.repeat(64) },
  { envId: 'other' },
  { items: [hit, hit] },
  { items: [{ ...hit, address: 'hidden' }] },
  { nextCursor: cursor },
])('拒绝错属、重复、额外字段或游标循环 %#', (patch) => {
  expect(() => parsePage({ ...response, ...patch }, script, [cursor])).toThrow()
})
it.each([
  { syncedAt: undefined },
  { syncedAt: 'invalid' },
  { syncedAt: '2026-02-29T03:04:05Z' },
  { syncedAt: '2026-01-01T24:00:00Z' },
  { syncedRevision: null },
  { syncedRevision: 0 },
  { syncedRevision: 7.1 },
  { state: 'other' },
])('不能将无效回执列为已确认 %#', (patch) => {
  const item = parsePage({ ...response, items: [{ ...hit, ...patch }] }, script, []).items[0]
  expect(item).toEqual({ nodeId: hit.nodeId, nodeName: hit.nodeName, state: 'unknown' })
})
it('较高登记包修订可用，低修订或早于脚本登记的回执按过期处理', () => {
  const read = (n: number, approvedAt?: string) =>
    parsePage(
      { ...response, items: [{ ...hit, syncedRevision: n }] },
      { ...script, approvedAt },
      [],
    ).items[0].state
  expect(read(8)).toBe('included')
  expect(read(6)).toBe('stale')
  expect(read(8, '2026-10-03T01:00:00Z')).toBe('stale')
})
