import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { Component } from '../routes'
import L from '../versionScriptDiff.json'

const V = msg.delivery.versions
const path = '/api/v1/system/product-versions/'
const list = 'GET /api/v1/environments/a/product-versions?limit=20'
const request = (from = 'one') => 'GET ' + path + 'diff?from=' + from + '&to=two'
const secret = 'private-script-marker'
const items = ['one', 'two', 'three'].map((id) => ({
  id,
  version: id,
  product: 'demo',
  createdAt: '2026-12-01T00:00:00Z',
}))
const reply = (patch: object) =>
  Response.json({
    fromVersionId: 'one',
    toVersionId: 'two',
    services: null,
    artifacts: null,
    parameters: null,
    ...patch,
  })
function mount(
  respond: () => Response | Promise<Response>,
  permissions = ['delivery.project:read'],
  page?: (first: boolean) => Response,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'a' }])
  client.setQueryData(authKeys.navigation('a'), { permissions })
  const calls: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const call = init.method + ' ' + url
    calls.push(call)
    if (call === list) return page?.(true) ?? Response.json({ items, total: items.length })
    if (page && call === list + '&q=one') return page(false)
    if (page && call === list + '&cursor=tail') return page(false)
    if (call === 'GET ' + path + 'two') return Response.json(items[1])
    return respond()
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/delivery/*', element: <Component /> }],
    {
      initialEntries: ['/console/env/a/delivery/versions/two/diff'],
    },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return calls
}
async function select(id = 'one') {
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: V.diffWith }))
  fireEvent.click(await screen.findByText('demo · ' + id))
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

it('选中来源到当前版，仅显示登记脚本增删改与所属服务，其他分区保留', async () => {
  const calls = mount(() =>
    reply({
      services: [{ serviceName: 'service-a', action: 'changed' }],
      artifacts: [{ key: 'pkg', action: 'removed' }],
      parameters: [{ key: 'setting', action: 'added' }],
      scripts: [
        { key: 'start.sh', service: 'web', action: 'added', detail: secret, content: secret },
        { key: 'start.sh', service: 'jobs', action: 'changed', fromDigest: secret },
        { key: 'end.py', action: 'removed', toDigest: secret },
        { key: 'unchanged.sh', service: 'api', action: 'unchanged' },
      ],
    }),
  )
  await screen.findByText(V.diffHint)
  expect(calls).toHaveLength(2)
  await select()
  await screen.findByText('end.py')
  const rows = screen.getAllByText('start.sh').map((el) => within(el.closest('tr')!))
  expect(rows[0].getByText('web')).toBeTruthy()
  expect(rows[0].getByText(L.action.added)).toBeTruthy()
  expect(rows[1].getByText('jobs')).toBeTruthy()
  expect(rows[1].getByText(L.action.changed)).toBeTruthy()
  const removed = within(screen.getByText('end.py').closest('tr')!)
  expect(removed.getByText(L.noService)).toBeTruthy()
  expect(removed.getByText(L.action.removed)).toBeTruthy()
  for (const key of ['service-a', 'pkg', 'setting', L.direction])
    expect(screen.getByText(key)).toBeTruthy()
  for (const key of [secret, 'unchanged.sh']) expect(document.body.innerHTML).not.toContain(key)
  expect(calls).toEqual(['GET ' + path + 'two', list, request()])
})

it.each([
  [{ scripts: [] }, L.empty],
  [{ scripts: null }, L.empty],
  [{}, L.missing],
  [{ scripts: [{ key: 'boot', action: 'unchanged' }] }, L.unchanged],
  [{ scripts: {} }, L.incomplete],
  [{ scripts: [null, { key: secret, action: 'other' }] }, L.incomplete],
  [{ fromVersionId: 'three', scripts: [{ key: secret, action: 'added' }] }, L.mismatch],
  [{ toVersionId: 'one', scripts: [{ key: secret, action: 'removed' }] }, L.mismatch],
] as const)('空切片、未变、缺字段、异常或不同版本不误报 %#', async (patch, text) => {
  const calls = mount(() => reply(patch))
  await select()
  await screen.findByText(text)
  expect(document.body.innerHTML).not.toContain(secret)
  expect(calls.slice(2)).toEqual([request()])
})

it('只读失败可重试，不展示失败正文或报告无变化', async () => {
  const calls = mount(
    vi
      .fn()
      .mockResolvedValueOnce(
        Response.json({ error: { code: 'INTERNAL_ERROR', message: secret } }, { status: 500 }),
      )
      .mockResolvedValueOnce(reply({ scripts: [] })),
  )
  await select()
  await screen.findByText(L.failed)
  expect(document.body.innerHTML).not.toContain(secret)
  fireEvent.click(screen.getByRole('button', { name: msg.common.retry }))
  await screen.findByText(L.empty)
  expect(calls.slice(2)).toEqual([request(), request()])
})

it('拒绝比较不展示内容或触发登记', async () => {
  const calls = mount(() =>
    Response.json({ error: { code: 'FORBIDDEN', message: secret } }, { status: 403 }),
  )
  await select()
  await screen.findByText(msg.shell.states.forbiddenBlockTitle)
  expect(document.body.innerHTML).not.toContain(secret)
  expect(calls.slice(2)).toEqual([request()])
})

it('无读取权限零请求', async () => {
  const calls = mount(() => reply({}), ['ops.script:write'])
  await screen.findByText(msg.shell.states.forbiddenPageTitle)
  expect(calls).toEqual([])
})

it('切换来源后旧响应不覆盖当前结果', async () => {
  let release!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  const calls = mount(
    vi
      .fn()
      .mockReturnValueOnce(pending)
      .mockResolvedValueOnce(reply({ fromVersionId: 'three', scripts: [] })),
  )
  await select()
  await waitFor(() => expect(calls[2]).toBe(request()))
  await select('three')
  await screen.findByText(L.empty)
  await act(async () => release(reply({ scripts: [{ key: 'stale', action: 'added' }] })))
  expect(screen.getByText(L.empty)).toBeTruthy()
  expect(screen.queryByText('stale')).toBeNull()
  expect(calls.slice(2)).toEqual([request(), list, request('three')])
})

it('版本比较按输入远程搜索，能找到首页之外的版本，不全量读取', async () => {
  const firstPage = Array.from({ length: 20 }, (_, i) => ({
    ...items[1],
    id: 'v-' + i,
    version: 'v-' + i,
  }))
  const calls = mount(
    () => reply({}),
    undefined,
    (first) =>
      Response.json(
        first
          ? { items: firstPage, total: 20, nextCursor: 'tail' }
          : { items: [items[0]], total: 1 },
      ),
  )
  const picker = await screen.findByRole('combobox', { name: V.diffWith })
  await waitFor(() => expect(picker.getAttribute('aria-autocomplete')).toBe('list'))
  fireEvent.mouseDown(picker)
  fireEvent.change(picker, { target: { value: 'one' } })
  await waitFor(() => expect(calls).toContain(list + '&q=one'))
  fireEvent.click(await screen.findByRole('option', { name: /demo ·\s*one/ }))
  await waitFor(() => expect(calls).toContain(request()))
  expect(calls).toEqual(['GET ' + path + 'two', list, list + '&q=one', request()])
})

it('第二页失败不把第一页当作完整候选', async () => {
  const calls = mount(
    () => reply({}),
    undefined,
    (first) =>
      first
        ? Response.json({ items, total: items.length, nextCursor: 'tail' })
        : Response.json({ error: { code: 'INTERNAL_ERROR' } }, { status: 500 }),
  )
  const control = await screen.findByRole('combobox', { name: V.diffWith })
  fireEvent.mouseDown(control)
  await screen.findByText('demo · one')
  fireEvent.keyDown(control, { key: 'PageDown' })
  await screen.findByText('读取失败')
  expect(calls).toEqual(['GET ' + path + 'two', list, list + '&cursor=tail'])
})
