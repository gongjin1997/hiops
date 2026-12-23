import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { MemoryRouter } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import M from '../../../stepMessages.json'
import { RenderPreview } from '../RenderPreview'
import { InvalidSource, snapshotPage } from '@/domain/ManifestCandidates/catalog'
import L from '@/domain/ManifestCandidates/messages.json'

const target = { env: 'main', service: 'web', revisionId: 'rev-old', namespace: 'sample' }
const root = '/api/v1/environments/main/k8s/manifests/web'
const url = root + '/preview/snapshots'
const version = {
  id: 'v-001',
  product: 'sample',
  version: 'Build.Tail',
  name: 'End %_Note',
  scope: 'platform',
  envId: '',
}
const first = {
  envId: 'main',
  projectId: 'p-221',
  product: 'sample',
  name: '工程',
  paramSnapshotId: 'snap-221',
}
const last = { ...first, projectId: 'p-001', name: 'End %_Project', paramSnapshotId: 'snap-001' }
const request = { current: () => true, signal: new AbortController().signal }
const permissions = [
  'deploy.template:read',
  'config.file:read',
  'delivery.project:read',
  'delivery.param:read',
]
const cursor = 'opaque/+=%'
const fail = (status: number) => Response.json({ error: { message: 'private-error' } }, { status })
const initial = () => Response.json({ items: [first], nextCursor: cursor })
const source = () => screen.getByRole('combobox', { name: L.source })
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const calls: { uri: URL; init: RequestInit }[] = []
const snapshots = () => calls.filter((c) => c.uri.pathname === url)
const posts = () => calls.filter((c) => c.init.method === 'POST')
const detail = '/api/v1/system/product-versions/v-001'

function mount(reply: (q: URLSearchParams) => Response | Promise<Response>, service = 'web') {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'reader' } })
  client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions })
  client.setQueryData(envKeys.list, [{ id: 'main', appId: 'app' }])
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const uri = new URL(input, 'http://localhost')
    calls.push({ uri, init })
    if (uri.pathname === root + '/revisions')
      return Response.json({
        items: [
          {
            envId: 'main',
            serviceName: 'web',
            id: target.revisionId,
            status: 'superseded',
            sourceVersionId: version.id,
          },
        ],
      })
    if (uri.pathname === root + '/preview/versions') return Response.json({ items: [version] })
    if (uri.pathname === detail)
      return Response.json({ ...version, services: [{ name: service, deployMode: 'container' }] })
    if (uri.pathname === url) return reply(uri.searchParams)
    if (uri.pathname === root + '/preview')
      return Response.json({ renderDigest: 'a'.repeat(64), objects: [], warnings: [] })
    return fail(500)
  })
  const view = (revisionId: string) => (
    <MemoryRouter initialEntries={['/console/env/main/apps/templates/demo/edit']}>
      <QueryClientProvider client={client}>
        <RenderPreview {...target} revisionId={revisionId} />
      </QueryClientProvider>
    </MemoryRouter>
  )
  const { rerender } = render(view(target.revisionId))
  return { client, change: () => rerender(view('new-revision')) }
}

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
      ({ uri, init }) =>
        init.method === 'GET' || (init.method === 'POST' && uri.pathname === root + '/preview'),
    ),
  ).toBe(true)
  expect(calls.some((c) => c.uri.pathname.includes('/delivery/projects'))).toBe(false)
})

async function open() {
  await click(L.open)
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: M.kitVersion }))
  expect(snapshots()).toHaveLength(0)
  fireEvent.click(await screen.findByTitle('sample · Build.Tail · End %_Note'))
}
async function search() {
  await open()
  await waitFor(() => expect(snapshots()).toHaveLength(1))
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: L.source }))
  await screen.findByTitle('工程快照 · 工程 · snap-221')
}

it('核对版本详情后才读取工程快照，检索保留修订与版本，显式生成只用快照编号', async () => {
  mount((q) => (q.has('cursor') || q.has('q') ? Response.json({ items: [last] }) : initial()))
  await search()
  expect(calls.map((c) => c.uri.pathname)).toEqual([
    root + '/revisions',
    root + '/preview/versions',
    detail,
    url,
  ])
  await click(msg.common.select.more)
  const title = '工程快照 · End %_Project · snap-001'
  await screen.findByTitle(title)
  fireEvent.change(source(), { target: { value: ' End %_Project ' } })
  const base = { revisionId: target.revisionId, versionId: version.id, limit: '20' }
  await waitFor(() =>
    expect(snapshots().map((c) => Object.fromEntries(c.uri.searchParams))).toEqual([
      base,
      { ...base, cursor },
      { ...base, q: last.name },
    ]),
  )
  expect(
    snapshots().every(
      (c) => (c.init.headers as Record<string, string>)['Cache-Control'] === 'no-store',
    ),
  ).toBe(true)
  fireEvent.click(await screen.findByTitle(title))
  expect(posts()).toHaveLength(0)
  await click(L.render)
  await screen.findByText('a'.repeat(64))
  expect(posts()).toHaveLength(1)
  expect(JSON.parse(String(posts()[0].init.body))).toEqual({
    revisionId: 'rev-old',
    versionId: 'v-001',
    paramsRef: 'snap-001',
    namespace: 'sample',
  })
})

it('同产品但版本详情不含当前服务，不读取任何快照', async () => {
  mount(initial, 'other')
  await open()
  await screen.findByText(L.version)
  expect(snapshots()).toHaveLength(0)
  expect(posts()).toHaveLength(0)
})

it.each(['关闭', '撤权', '主体', '修订', '搜索'])(
  '%s 清除旧快照请求，迟回 401 不跳转',
  async (action) => {
    let finish!: (response: Response) => void
    const pending = new Promise<Response>((resolve) => {
      finish = resolve
    })
    const login = vi.fn()
    setUnauthenticatedHandler(login)
    const { change, client } = mount((q) => (q.has('cursor') ? pending : initial()))
    await search()
    await click(msg.common.select.more)
    await waitFor(() => expect(snapshots()).toHaveLength(2))
    if (action === '关闭')
      fireEvent.click(screen.getAllByRole('button', { name: msg.common.close }).at(-1)!)
    if (action === '撤权')
      act(() => {
        client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions: [] })
      })
    if (action === '主体')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'other' } })
      })
    if (action === '修订') change()
    if (action === '搜索') fireEvent.change(source(), { target: { value: 'snap' } })
    await waitFor(() => expect(snapshots()[1].init.signal?.aborted).toBe(true))
    await act(async () => {
      finish(fail(401))
      await pending
    })
    expect(login).not.toHaveBeenCalled()
    expect(posts()).toHaveLength(0)
  },
)

it.each([403, 404])('快照 %i 拒绝时清空选择，不能生成', async (status) => {
  mount((q) => (q.has('cursor') ? fail(status) : initial()))
  await search()
  await click(msg.common.select.more)
  await screen.findByText(status === 403 ? L.denied : L.unavailable)
  expect(screen.queryByRole('combobox', { name: L.source })).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-error')
  expect(posts()).toHaveLength(0)
})

it.each([
  { paramSnapshotId: 'current' },
  { paramSnapshotId: ' current ' },
  { paramSnapshotId: '' },
  { paramSnapshotId: null },
  { projectId: '' },
  { envId: 'wrong' },
  { product: 'other' },
  { name: 123 },
  { value: 'private-error' },
])('不接受无效、错属或伪当前来源 %#', async (patch) => {
  vi.stubGlobal('fetch', async () => Response.json({ items: [{ ...first, ...patch }] }))
  const page = await snapshotPage(target, version, '', '', request)
  expect(page.items).toEqual([])
})

it.each([
  { ...last, projectId: first.projectId },
  { ...last, paramSnapshotId: first.paramSnapshotId },
])('重复编号不静默覆盖 %#', async (other) => {
  vi.stubGlobal('fetch', async () => Response.json({ items: [first, other] }))
  await expect(snapshotPage(target, version, '', '', request)).rejects.toBeInstanceOf(InvalidSource)
})
