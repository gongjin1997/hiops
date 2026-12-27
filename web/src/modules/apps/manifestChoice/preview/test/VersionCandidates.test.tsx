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
import { InvalidSource, versionPage } from '@/domain/ManifestCandidates/catalog'
import L from '@/domain/ManifestCandidates/messages.json'
import X from '@/domain/ManifestCandidates/candidateMessages.json'

const target = { env: 'main', service: '服务 + web', revisionId: 'rev-old', namespace: 'demo' }
const root = '/api/v1/environments/main/k8s/manifests/' + encodeURIComponent(target.service)
const url = root + '/preview/versions'
const source = {
  id: 'v-001',
  product: 'sample',
  version: 'Build.Tail',
  name: 'End %_Note',
  scope: 'platform',
  envId: '',
}
const local = {
  id: 'v-221',
  product: 'sample',
  version: 'release-221',
  name: '',
  scope: 'env_local',
  envId: 'main',
}
const request = { current: () => true, signal: new AbortController().signal }
const permissions = [
  'deploy.template:read',
  'config.file:read',
  'delivery.project:read',
  'delivery.param:read',
]
const token = 'opaque/+%_ ='
const fail = (status: number, field = 'cursor') =>
  Response.json({ error: { message: 'private-error', details: { field } } }, { status })
const first = () => Response.json({ items: [local], nextCursor: token })
const box = () => screen.getByRole('combobox', { name: M.kitVersion })
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const search = (text: string) => fireEvent.change(box(), { target: { value: text } })
const calls: { uri: URL; init: RequestInit }[] = []
const pages = () => calls.filter((c) => c.uri.pathname === url)

function mount(reply: (query: URLSearchParams) => Response | Promise<Response>) {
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
            serviceName: target.service,
            id: target.revisionId,
            status: 'superseded',
            sourceVersionId: source.id,
          },
        ],
      })
    if (uri.pathname === url) return reply(uri.searchParams)
    if (uri.pathname === '/api/v1/environments/main/delivery/projects')
      return Response.json({ items: [] })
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
  expect(calls.every(({ init }) => init.method === 'GET')).toBe(true)
})
async function open() {
  await click(L.open)
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: M.kitVersion }))
  await screen.findByTitle('sample · release-221')
}

it('旧修订的来源不在首屏，版本与名称字面搜索和加载更多使用同修订、独立游标', async () => {
  mount((q) => (q.has('cursor') || q.has('q') ? Response.json({ items: [source] }) : first()))
  await open()
  await click(msg.common.select.more)
  await screen.findByTitle('sample · Build.Tail · End %_Note')
  // 下一页接在首屏后面，读完不再给加载更多
  expect(screen.getByTitle('sample · release-221')).toBeTruthy()
  expect(screen.queryByRole('button', { name: msg.common.select.more })).toBeNull()
  search(' End %_Note ')
  // 翻到的旧页与新搜索结果同名。先确认过滤后的列表，再清空并等无游标的首页请求。
  await waitFor(() => expect(pages()).toHaveLength(3), { timeout: 3000 })
  await screen.findByTitle('sample · Build.Tail · End %_Note')
  expect(screen.queryByTitle('sample · release-221')).toBeNull()
  search('')
  await waitFor(() => expect(pages()).toHaveLength(4), { timeout: 3000 })
  await screen.findByTitle('sample · release-221')
  expect(screen.queryByTitle('sample · Build.Tail · End %_Note')).toBeNull()
  expect(screen.getByRole('button', { name: msg.common.select.more })).toBeTruthy()
  const base = { revisionId: target.revisionId, limit: '20' }
  expect(pages().map(({ uri }) => Object.fromEntries(uri.searchParams))).toEqual([
    base,
    { ...base, cursor: token },
    { ...base, q: source.name },
    base,
  ])
  expect(
    pages().every(
      (p) => (p.init.headers as Record<string, string>)['Cache-Control'] === 'no-store',
    ),
  ).toBe(true)
  expect(calls.some((c) => c.uri.pathname.includes('product-versions'))).toBe(false)
})

it.each(['repeated', 'expired'])('游标 %s 不再翻页，可重回第一页', async (kind) => {
  mount((q) => (q.has('cursor') && kind === 'expired' ? fail(400) : first()))
  await open()
  await click(msg.common.select.more)
  await screen.findByText(X.cursor)
  expect(screen.queryByTitle('sample · release-221')).toBeNull()
  await click(X.restart)
  await screen.findByTitle('sample · release-221')
  expect(pages().map((c) => c.uri.searchParams.get('cursor'))).toEqual([null, token, null])
})

it.each(['关闭', '撤权', '主体', '修订', '搜索'])(
  '%s 取消旧候选，迟回 401 不影响当前页面',
  async (kind) => {
    let done!: (response: Response) => void
    const pending = new Promise<Response>((resolve) => {
      done = resolve
    })
    const login = vi.fn()
    setUnauthenticatedHandler(login)
    const { change, client } = mount((q) => (q.has('cursor') ? pending : first()))
    await open()
    await click(msg.common.select.more)
    await waitFor(() => expect(pages()).toHaveLength(2))
    if (kind === '关闭')
      fireEvent.click(screen.getAllByRole('button', { name: msg.common.close }).at(-1)!)
    if (kind === '主体')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'other' } })
      })
    if (kind === '撤权')
      act(() => {
        client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions: [] })
      })
    if (kind === '修订') change()
    if (kind === '搜索') search('sample')
    await waitFor(() => expect(pages()[1].init.signal?.aborted).toBe(true))
    await act(async () => {
      done(fail(401))
      await pending
    })
    expect(login).not.toHaveBeenCalled()
    expect(document.body.innerHTML).not.toContain('private-error')
  },
)

it.each([403, 404])('续页拒绝 %i 清空候选并隐藏原错误', async (status) => {
  mount((q) => (q.has('cursor') ? fail(status) : first()))
  await open()
  await click(msg.common.select.more)
  await screen.findByText(status === 404 ? L.product : L.denied)
  expect(screen.queryByRole('combobox', { name: M.kitVersion })).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-error')
  expect(pages()).toHaveLength(2)
})

it.each([
  { items: [local, local] },
  { items: [{ ...local, envId: 'lab' }] },
  { items: [{ ...source, envId: 'main' }] },
  { items: [{ ...source, status: 'draft' }] },
  { items: [{ ...local, content: 'private' }] },
  { items: [local, { ...local, id: 'v-220', product: 'other' }] },
  { items: [local], nextCursor: 1 },
  { items: [], nextCursor: 'bad' },
  { items: [], envId: 'lab' },
])('异常候选与同名错属不可用 %#', async (response) => {
  vi.stubGlobal('fetch', async () => Response.json(response))
  await expect(versionPage(target, source.id, '', '', request)).rejects.toBeInstanceOf(
    InvalidSource,
  )
})
