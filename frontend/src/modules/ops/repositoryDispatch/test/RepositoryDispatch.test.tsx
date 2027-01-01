import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { createHash } from 'node:crypto'
import { readSlice } from '@/lib/transfer/digest'
import Transfer from '@/lib/transfer/messages.json'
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
const writes = () => calls.filter((c) => c.url.pathname === endpoint && c.init.method === 'POST')
const uploads = endpoint + '/uploads'
const starts = () => calls.filter((c) => c.url.pathname === uploads)
const puts = () => calls.filter((c) => c.init.method === 'PUT')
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
  let size = 0,
    received = 0,
    id = ''
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://local')
    calls.push({ url, init })
    if (url.pathname.endsWith('/hosts'))
      return Response.json({
        items: [{ id: 'h', hostName: 'node-demo', nodeId: 'n1', nodeOnline: true }],
      })
    if (url.pathname === uploads) {
      size = Number(JSON.parse(String(init.body)).sizeBytes)
      received = 0
      id = String(starts().length).padStart(32, '0')
      return Response.json({ id, ready: size === 0, receivedBytes: '0', chunkBytes: 4 * 1024 ** 2 })
    }
    if (url.pathname.startsWith(uploads + '/') && init.method === 'PUT') {
      const part = init.body as Blob
      const digest = createHash('sha256')
        .update(new Uint8Array(await readSlice(part)))
        .digest('hex')
      if (url.pathname !== [uploads, id, 'parts', received, digest].join('/')) return fail(422)
      received += part.size
      return Response.json({
        id,
        ready: received === size,
        receivedBytes: String(received),
        chunkBytes: 4 * 1024 ** 2,
      })
    }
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
it('本地二进制按原字节上传，任务只传编号，不会把此前的草稿当作正文', async () => {
  mount()
  await ready(false)
  const input = document.querySelector('input[type=file]')!
  const binary = new Uint8Array(4 * 1024 ** 2 + 5)
  binary.set([0, 255, 254, 88])
  fireEvent.change(input, { target: { files: [new File([binary], 'binary.tar')] } })
  await screen.findByText(L.draft)
  expect(screen.queryByDisplayValue('draft-marker')).toBeNull()
  expect(starts()).toHaveLength(0)
  await submit()
  await screen.findByText('内存回执', {}, { timeout: 5000 })
  expect(puts()).toHaveLength(2)
  expect(JSON.parse(String(starts()[0].init.body))).toEqual({
    sizeBytes: String(binary.length),
    sha256: createHash('sha256').update(binary).digest('hex'),
  })
  expect(JSON.parse(String(writes()[0].init.body))).toMatchObject({
    uploadId: '1'.padStart(32, '0'),
  })
  expect(String(writes()[0].init.body)).not.toMatch(/draft-marker|content|binary.tar/)
})

it('本地选择可退回原手写内容，暂停不会发起作业', async () => {
  mount()
  await ready(false)
  fireEvent.change(document.querySelector('input[type=file]')!, {
    target: { files: [new File(['x'], 'note')] },
  })
  await click(L.back)
  expect(screen.getByDisplayValue('draft-marker')).toBeTruthy()
  const get = globalThis.fetch
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    if (path === uploads)
      return new Promise<Response>((_, reject) => {
        init.signal?.addEventListener('abort', () => reject(new DOMException('', 'AbortError')), {
          once: true,
        })
      })
    return get(path, init)
  })
  await submit()
  await click(Transfer.cancel)
  await screen.findAllByText(L.paused)
  expect(writes()).toHaveLength(0)
  vi.stubGlobal('fetch', get)
  await submit()
  await screen.findByText('内存回执')
  expect(writes()).toHaveLength(1)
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
        c.url.pathname.startsWith(uploads) ||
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
  expect(starts()).toHaveLength(2)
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
    uploadId: '2'.padStart(32, '0'),
  })
})

it('超过 1 MiB 的手写文本走文件上传，作业请求大小与文本无关', async () => {
  mount()
  await ready(false)
  const value = '界'.repeat(350000)
  set(D.content, value)
  await submit()
  await screen.findByText('内存回执', {}, { timeout: 5000 })
  expect(starts()).toHaveLength(1)
  expect(JSON.parse(String(starts()[0].init.body)).sizeBytes).toBe('1050000')
  expect(writes()).toHaveLength(1)
  expect(String(writes()[0].init.body).length).toBeLessThan(500)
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
  { sizeBytes: 0 },
  { sizeBytes: -1 },
  { sizeBytes: 0.1 },
])('无效或越界文件拒绝 %#', (patch) => {
  expect(validFile({ ...file, ...patch } as typeof file)).toBe(false)
})
it('1 字节和超过 10 GiB 的文件 均可选，冲突与字段分别定位', () => {
  expect(validFile(first)).toBe(true)
  expect(validFile({ ...file, sizeBytes: 10 * 1024 ** 3 + 1 })).toBe(true)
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
