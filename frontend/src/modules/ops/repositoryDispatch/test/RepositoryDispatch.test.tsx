import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ApiError } from '@/lib/request/errors'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { Component } from '../../routes'
import { validFile } from '@/domain/RepositoryFiles/candidates'
import { rejection } from '../useRepository'
import L from '../messages.json'

const rights = ['ops.record:read', 'ops.dispatch:execute']
const endpoint = '/api/v1/environments/main/ops/file-dispatch'
const catalog = endpoint + '/repository-files'
const file = {
  id: 'repo-221',
  name: 'End %_demo.conf',
  software: 'demo-config',
  version: '1.2.0',
  sizeBytes: 11,
  sha256: '3debe225f3a056bc7c87533886dae7e954b290235801ee292bbfca842673b957',
}
const first = { ...file, id: 'repo-001', name: 'first.txt', sizeBytes: 1 }
const cursor = 'token+/%_='
const page = (item = file, nextCursor?: string) => Response.json({ items: [item], nextCursor })
const fail = (status: number, field = 'repositoryFileId') =>
  Response.json(
    {
      error: { message: 'private-marker', details: { field } },
    },
    { status },
  )
const ok = () =>
  Response.json(
    { id: 'run-demo', envId: 'main', kind: 'ops_job', status: 'pending' },
    { status: 202 },
  )
const calls: { url: URL; init: RequestInit }[] = []
const writes = () => calls.filter((c) => c.init.method === 'POST')
const reads = () => calls.filter((c) => c.url.pathname === catalog)
const D = msg.ops.dispatch
const dialog = () => within(screen.getByRole('dialog'))
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const submit = async () => {
  await click(D.submit)
  fireEvent.click(await dialog().findByRole('button', { name: D.submit }))
}
const set = (field: string, value: string) =>
  fireEvent.change(screen.getByLabelText(field), { target: { value } })
function mount(
  get: (q: URLSearchParams) => Response | Promise<Response> = () => page(),
  send: () => Response | Promise<Response> = ok,
  permissions = rights,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'main', class: 'staging', name: '本环境' }])
  client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions })
  client.setQueryData(authKeys.me, { user: { id: 'member', subjectType: 'user' } })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://local')
    calls.push({ url, init })
    if (url.pathname.endsWith('/hosts'))
      return Response.json({
        items: [{ id: 'h', hostName: 'node-demo', nodeId: 'n1', nodeOnline: true }],
      })
    if (url.pathname === catalog) return get(url.searchParams)
    if (url.pathname === endpoint) return send()
    return fail(405)
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/ops/*', element: <Component /> },
      { path: '/console/env/:env/ops/runs/:id', element: <span>内存回执</span> },
    ],
    { initialEntries: ['/console/env/main/ops/dispatch'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return client
}

async function ready(repository = true) {
  await click('选择主机')
  fireEvent.click(await screen.findByRole('checkbox', { name: '选择 node-demo' }))
  await click('确定')
  await screen.findByText('更改')
  set(D.path, '/opt/hiops/files/demo.conf')
  set(D.group, 'ops')
  set(D.content, 'draft-marker')
  if (!repository) return
  await click(L.open)
  fireEvent.click(await screen.findByText(file.name))
  await click(L.apply)
  await screen.findByText(L.replace)
}
it('读本地文件失败后不能误发上次的草稿，手工修改可恢复', async () => {
  mount()
  await ready(false)
  const input = document.querySelector('input[type=file]')!
  fireEvent.change(input, { target: { files: [new File([new Uint8Array([0, 4])], 'broken.txt')] } })
  await screen.findByText(D.localNotText)
  expect(screen.getByDisplayValue('draft-marker')).toBeTruthy()
  expect(screen.getByRole<HTMLButtonElement>('button', { name: D.submit }).disabled).toBe(true)
  expect(writes()).toHaveLength(0)
  set(D.content, 'updated')
  await submit()
  await screen.findByText('内存回执')
  expect(JSON.parse(String(writes()[0].init.body)).content).toBe('updated')
})

beforeEach(() => {
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  setUnauthenticatedHandler(null)
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  expect(
    calls.every(
      (c) =>
        c.url.pathname.endsWith('/hosts') ||
        // 选择主机时可以按动态分组筛
        c.url.pathname.endsWith('/cmdb/dynamic-groups') ||
        c.url.pathname === catalog ||
        c.url.pathname === endpoint,
    ),
  ).toBe(true)
  expect(
    writes().every(
      (c) => c.url.pathname === endpoint && !!new Headers(c.init.headers).get('Idempotency-Key'),
    ),
  ).toBe(true)
})

it('文本回执丢失后重试复用原键，换文本后重新提交', async () => {
  mount(undefined, () => (writes().length <= 2 ? fail(503) : ok()))
  await ready(false)
  await submit()
  await screen.findAllByText(L.unknown)
  await submit()
  await waitFor(() => expect(writes()).toHaveLength(2))
  await screen.findAllByText(L.unknown)
  set(D.content, 'second text')
  await submit()
  await screen.findByText('内存回执')
  const keys = writes().map((c) => new Headers(c.init.headers).get('Idempotency-Key'))
  expect(keys).toHaveLength(3)
  expect(keys[0]).toBe(keys[1])
  expect(keys[2]).not.toBe(keys[1])
  const payloads = writes().map((c) => JSON.parse(String(c.init.body)))
  expect(payloads[1]).toEqual(payloads[0])
  expect(payloads[2]).toEqual({
    hosts: ['node-demo'],
    path: '/opt/hiops/files/demo.conf',
    mode: 420,
    group: 'ops',
    content: 'second text',
  })
})

it('手工输入超出 1 MiB 时留在表单，修正后能提交', async () => {
  mount()
  await ready(false)
  set(D.content, '界'.repeat(350000))
  await click(D.submit)
  await screen.findByText(D.localTooLarge)
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(writes()).toHaveLength(0)
  set(D.content, 'ok')
  await submit()
  await screen.findByText('内存回执')
  expect(writes()).toHaveLength(1)
})

it('文本不接受其他环境的受理回执', async () => {
  mount(undefined, () =>
    Response.json(
      { id: 'run-demo', envId: 'elsewhere', kind: 'ops_job', status: 'pending' },
      { status: 202 },
    ),
  )
  await ready(false)
  await submit()
  await screen.findAllByText(L.unknown)
  expect(screen.queryByText('内存回执')).toBeNull()
})

it('手动选取、换页清选、按名称搜索和取消保稿，仅传原游标和查询', async () => {
  mount((p) => (p.has('cursor') || p.has('q') ? page() : page(first, cursor)))
  expect(reads()).toHaveLength(0)
  set(D.content, 'draft-marker')
  await click(L.open)
  fireEvent.click(await screen.findByText(first.name))
  await click(msg.common.nextPage)
  await screen.findByText(file.name)
  expect(dialog().getByText(/^demo-config 1\.2\.0/)).toBeTruthy()
  expect(dialog().getByRole<HTMLButtonElement>('button', { name: L.apply }).disabled).toBe(true)
  set(L.search, ' End %_demo ')
  await waitFor(() => expect(reads()).toHaveLength(3))
  expect(reads().map((r) => Object.fromEntries(r.url.searchParams))).toEqual([
    { limit: '20' },
    { limit: '20', cursor },
    { limit: '20', q: 'End %_demo' },
  ])
  expect(
    reads().every((c) => new Headers(c.init.headers).get('Cache-Control') === 'no-store'),
  ).toBe(true)
  fireEvent.click(dialog().getByRole('button', { name: msg.common.cancel }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.getByDisplayValue('draft-marker')).toBeTruthy()
  expect(writes()).toHaveLength(0)
})
it.each([
  { items: [{ ...file, sizeBytes: 0 }] },
  { items: [file, file] },
  { items: [], nextCursor: cursor },
  { items: [{ ...file, body: 'private-marker' }] },
])('拒绝无效仓库页，不留可选来源 %#', async (reply) => {
  mount(() => Response.json(reply))
  await click(L.open)
  await screen.findByText(L.invalid)
  expect(screen.queryByText(file.name)).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-marker')
  expect(dialog().getByRole<HTMLButtonElement>('button', { name: L.apply }).disabled).toBe(true)
  expect(writes()).toEqual([])
})
it('显式二次确认，只传来源编号和摘要，绝不发送草稿或默认作业名', async () => {
  mount()
  await ready()
  expect(writes()).toHaveLength(0)
  expect(screen.queryByDisplayValue('draft-marker')).toBeNull()
  await submit()
  await screen.findByText('内存回执', {}, { timeout: 5_000 })
  expect(writes()).toHaveLength(1)
  expect(JSON.parse(String(writes()[0].init.body))).toEqual({
    hosts: ['node-demo'],
    path: '/opt/hiops/files/demo.conf',
    mode: 420,
    group: 'ops',
    repositoryFileId: file.id,
    repositoryFileSha256: file.sha256,
  })
})
it('勾选备份才传 backup，确认框同时换说明', async () => {
  mount()
  await ready()
  expect(screen.getByText(D.overwriteNote)).toBeTruthy()
  fireEvent.click(screen.getByRole('checkbox', { name: D.backup }))
  expect(screen.queryByText(D.overwriteNote)).toBeNull()
  await submit()
  await screen.findByText('内存回执', {}, { timeout: 5_000 })
  expect(JSON.parse(String(writes()[0].init.body)).backup).toBe(true)
})
it.each([400, 403, 404, 409, 422, 500, 200])(
  '仓库提交 %i 不泄漏错误，不降级或自动重发',
  async (status) => {
    mount(undefined, () => fail(status))
    await ready()
    await submit()
    await waitFor(() => expect(writes()).toHaveLength(1))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    const hint =
      status === 403 || status === 404
        ? L.denied
        : status === 409
          ? L.changed
          : status === 500 || status === 200
            ? L.unknown
            : L.invalid
    await waitFor(() =>
      expect(screen.getAllByRole('alert').some((el) => el.textContent === hint)).toBe(true),
    )
    expect(writes()).toHaveLength(1)
    expect(document.body.innerHTML).not.toContain('private-marker')
    expect(screen.getByDisplayValue('/opt/hiops/files/demo.conf')).toBeTruthy()
    expect(screen.getByDisplayValue('ops')).toBeTruthy()
    if ([403, 404, 409, 422].includes(status))
      expect(screen.getByRole<HTMLButtonElement>('button', { name: D.submit }).disabled).toBe(true)
  },
)
it.each(['主体', '权限', '移除环境', '取消', '查询'])(
  '%s 改变后取消在途请求，迟回 401 不跳转',
  async (action) => {
    let finish!: (response: Response) => void
    const pending = new Promise<Response>((resolve) => {
      finish = resolve
    })
    const client = mount((q) => (q.has('cursor') ? pending : page(first, cursor)))
    const login = vi.fn()
    setUnauthenticatedHandler(login)
    await click(L.open)
    await click(msg.common.nextPage)
    await waitFor(() => expect(reads()).toHaveLength(2))
    if (action === '权限')
      act(() => {
        client.setQueryData(authKeys.navigation('main'), {
          environmentId: 'main',
          permissions: [rights[1]],
        })
      })
    if (action === '主体')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'next' } })
      })
    if (action === '移除环境')
      act(() => {
        client.setQueryData(envKeys.list, [{ id: 'other' }])
      })
    if (action === '取消')
      fireEvent.click(dialog().getByRole('button', { name: msg.common.cancel }))
    if (action === '查询') set(L.search, 'other')
    await waitFor(() => expect(reads()[1].init.signal?.aborted).toBe(true))
    await act(async () => {
      finish(fail(401))
      await pending
    })
    expect(login).not.toHaveBeenCalled()
    expect(writes()).toHaveLength(0)
  },
)
it('撤权取消提交，晚到的 202 不进入详情', async () => {
  let finish!: (response: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const client = mount(undefined, () => pending)
  await ready()
  await submit()
  await waitFor(() => expect(writes()).toHaveLength(1))
  act(() => {
    client.setQueryData(authKeys.navigation('main'), {
      environmentId: 'main',
      permissions: [rights[1]],
    })
  })
  await waitFor(() => expect(writes()[0].init.signal?.aborted).toBe(true))
  await act(async () => {
    finish(ok())
    await pending
  })
  expect(screen.queryByText('内存回执')).toBeNull()
  expect(screen.queryByText(file.name)).toBeNull()
  expect(screen.queryByText(L.open)).toBeNull()
})
it.each([
  { software: undefined },
  { version: undefined },
  { name: '../demo' },
  { id: '.' },
  { name: 'x\\a' },
  { id: '' },
  { sha256: 'A'.repeat(64) },
  { sizeBytes: 33554433 },
  { sizeBytes: 0 },
  { sizeBytes: -1 },
  { sizeBytes: 0.1 },
])('无效或越界文件拒绝 %#', (patch) => {
  expect(validFile({ ...file, ...patch } as typeof file)).toBe(false)
})
it('1 字节和 32 MiB 均可选，冲突与字段分别定位', () => {
  expect(validFile(first)).toBe(true)
  expect(validFile({ ...file, sizeBytes: 33554432 })).toBe(true)
  expect(rejection(new ApiError(409, 'private', 'IDEMPOTENCY_CONFLICT'))).toEqual({
    source: L.mismatch,
  })
  const fields = ['path', 'hosts', 'group', 'executeUser', 'mode', 'repositoryFileSha256'].map(
    (field) => ({ field, message: 'private' }),
  )
  const issues = rejection(new ApiError(422, 'private', 'VALIDATION_FAILED', { fields }))
  expect(Object.keys(issues).sort()).toEqual([
    'executeUser',
    'group',
    'hosts',
    'mode',
    'path',
    'source',
  ])
  expect(JSON.stringify(issues)).not.toContain('private')
})
