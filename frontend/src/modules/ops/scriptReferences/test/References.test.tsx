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
import { parsePage } from '../references'
import L from '../messages.json'

import registryMessages from '../../scriptParams/messages.json'
const env = 'main'
const rights = ['ops.record:read', 'deploy.template:read']
const path = '/api/v1/environments/main/ops/scripts'
const endpoint = path + '/id%20%2B%201/template-references'
const script = { id: 'id + 1', sha256: 'a'.repeat(64), revision: 7, name: '同名脚本' }
const row = { ...script, scriptName: script.name, envId: env, status: 'approved', type: 'shell' }
const cursor = 'opaque+/=%'
const hit = { templateId: 't1', templateName: '同名模板', templateVersion: 'v1', kinds: ['step'] }
const response = { scriptId: script.id, items: [hit] }
const firstPage = () => Response.json({ ...response, nextCursor: cursor })
const fail = (status: number, field = 'cursor') =>
  Response.json({ error: { message: 'private-marker', details: { field } } }, { status })
const calls: { url: URL; init: RequestInit }[] = []
const pages = () => calls.filter((c) => c.url.pathname === endpoint)
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const search = (value: string) =>
  fireEvent.change(screen.getByLabelText(L.search), { target: { value } })
const nav = (permissions = rights) => ({ environmentId: env, permissions })

// 搜索防抖按虚拟时钟校验。请求与结果渲染仍由真实的查询组件处理。
function searchAfterPause(value: string) {
  const before = pages().length
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  try {
    search(value)
    act(() => {
      vi.advanceTimersByTime(299)
    })
    expect(pages()).toHaveLength(before)
    act(() => {
      vi.advanceTimersByTime(1)
    })
    expect(pages()).toHaveLength(before + 1)
  } finally {
    vi.useRealTimers()
  }
}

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

it('显式打开才按编号读取，游标原样续传，改查询回首页', async () => {
  mount((q) =>
    q.has('cursor')
      ? Response.json({ ...response, items: [{ ...hit, templateId: 't2' }] })
      : firstPage(),
  )
  await screen.findByText(row.scriptName)
  expect(pages()).toHaveLength(0)
  await click(L.action)
  await screen.findByText('t1')
  await click(msg.common.nextPage)
  await screen.findByText('t2')
  searchAfterPause('  End %_Template  ')
  await screen.findByText('t1')
  expect(pages().map((c) => Object.fromEntries(c.url.searchParams))).toEqual([
    { limit: '20' },
    { limit: '20', cursor },
    { limit: '20', q: 'End %_Template' },
  ])
  expect(
    pages().every((c) => new Headers(c.init.headers).get('cache-control') === 'no-store'),
  ).toBe(true)
})

it('输入期间先撤旧结果，选词后回车只查最终值', async () => {
  mount()
  await click(L.action)
  await screen.findByText(hit.templateId)
  const field = screen.getByLabelText(L.search)
  fireEvent.compositionStart(field)
  search('mo')
  fireEvent.keyDown(field, { key: 'Enter', code: 'Enter', keyCode: 13 })
  expect(screen.queryByText(hit.templateId)).toBeNull()
  expect(pages()).toHaveLength(1)
  search('模板')
  fireEvent.compositionEnd(field)
  fireEvent.keyDown(field, { key: 'Enter', code: 'Enter', keyCode: 13 })
  await screen.findByText(hit.templateId)
  expect(pages().map((c) => c.url.searchParams.get('q'))).toEqual([null, '模板'])
})

it('旧版本空名称仍按编号分辨，不从同名其他版本取名', () => {
  const old = { ...hit, templateName: '' }
  expect(parsePage({ ...response, items: [old] }, script.id, []).items).toEqual([old])
})

it('已停用脚本仍可看绑定，同编号分版、同名分行，各版只列自己的引用位置', async () => {
  mount(
    () =>
      Response.json({
        ...response,
        items: [
          hit,
          { ...hit, templateVersion: 'v2', kinds: ['step', 'command', 'check'] },
          { ...hit, templateId: 't2', kinds: ['check'] },
        ],
      }),
    rights,
    { status: 'revoked' },
  )
  await click(L.action)
  await screen.findByText('v2')
  const rows = screen.getAllByText(hit.templateName).map((el) => within(el.closest('tr')!))
  expect(rows).toHaveLength(3)
  expect(rows[0].getByText('v1')).toBeTruthy()
  expect(rows[0].queryByText(L.command)).toBeNull()
  expect(rows[1].getByText('t1')).toBeTruthy()
  for (const kind of [L.step, L.command, L.check]) expect(rows[1].getByText(kind)).toBeTruthy()
  expect(rows[2].getByText('t2')).toBeTruthy()
  expect(rows[2].queryByText(L.step)).toBeNull()
  expect(screen.getByText(L.hint)).toBeTruthy()
})

it.each([
  { id: '..' },
  { id: 'bad/id' },
  { id: 's'.repeat(129) },
  { envId: 'other' },
  { envId: undefined },
])('错属或异常编号不提供引用入口 %#', async (patch) => {
  mount(firstPage, rights, patch)
  await screen.findByText('envId' in patch ? registryMessages.missing : row.scriptName)
  expect(screen.queryByText(L.action)).toBeNull()
  expect(pages()).toHaveLength(0)
})

it.each(rights)('缺少 %s 不查引用', async (missing) => {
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

it('续页 409 先重新读取脚本登记', async () => {
  mount((q) => (q.has('cursor') ? fail(409) : firstPage()))
  await click(L.action)
  await click(msg.common.nextPage)
  await screen.findByText(L.changed)
  expect(screen.queryByText(hit.templateId)).toBeNull()
  await click(L.reload)
  await waitFor(() => expect(calls.filter((c) => c.url.pathname === path)).toHaveLength(2))
  expect(screen.queryByRole('dialog')).toBeNull()
})

it.each([
  [400, 'scriptId', L.changed],
  [400, 'limit', L.limit],
  [400, 'q', L.query],
  [400, 'cursor', L.cursor],
  [401, '', L.denied],
  [403, '', L.denied],
  [404, '', L.denied],
  [500, '', L.failed],
] as const)('续页 %i %s 隐藏旧行与内部错误', async (status, field, message) => {
  mount((q) => (q.has('cursor') ? fail(status, field) : firstPage()))
  await click(L.action)
  await click(msg.common.nextPage)
  await screen.findByText(message)
  expect(screen.queryByText(hit.templateId)).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-marker')
  if (field === 'cursor') {
    await click(L.restart)
    await screen.findByText(hit.templateId)
    expect(pages().at(-1)?.url.searchParams.has('cursor')).toBe(false)
  }
})

it.each(['撤权', '主体', '主体类型', '环境', '修订', '状态', '搜索', '关闭'])(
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
    if (change === '主体类型')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'member', subjectType: 'another' } })
      })
    if (change === '环境') await act(() => router.navigate('/console/env/other/ops/scripts'))
    if (change === '修订')
      act(() => {
        client.setQueryData(
          [...opsKeys.scripts(env), 'registry', 'member', 'user'],
          [{ ...row, revision: 8 }],
        )
      })
    if (change === '状态')
      act(() => {
        client.setQueryData(
          [...opsKeys.scripts(env), 'registry', 'member', 'user'],
          [{ ...row, status: 'revoked' }],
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
it('查询换回后不接受旧搜索的迟回', async () => {
  let finish!: (res: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  mount((q) => (q.get('q') === 'old' ? pending : firstPage()))
  await click(L.action)
  await screen.findByText(hit.templateId)
  searchAfterPause('old')
  search('')
  // 清空搜索立即回到第一页，不等下一次防抖。
  expect(pages()).toHaveLength(3)
  await screen.findByText(hit.templateId)
  await act(async () => {
    finish(Response.json({ ...response, items: [{ ...hit, templateName: '迟回' }] }))
    await pending
  })
  expect(screen.queryByText('迟回')).toBeNull()
  expect(screen.getByText(hit.templateId)).toBeTruthy()
})

it.each([
  { scriptId: 'other' },
  { envId: 'other' },
  { items: [hit, hit] },
  { items: Array(21).fill(hit) },
  { items: [{ ...hit, command: 'private-marker' }] },
  { items: [], nextCursor: 'next' },
  { nextCursor: '' },
  { nextCursor: cursor },
])('拒绝错属、重复、额外字段、异常游标 %#', (patch) => {
  expect(() => parsePage({ ...response, ...patch }, script.id, [cursor])).toThrow()
})
it.each([
  { templateId: ' ' },
  { templateVersion: '' },
  { templateVersion: '../v2' },
  { templateVersion: 'v'.repeat(65) },
  { templateName: null },
  { kinds: [] },
  { kinds: ['step', 'step'] },
  { kinds: ['check', 'step'] },
  { kinds: ['other'] },
  { kinds: 'command' },
])('不能推断不完整模板版本或异常引用位置 %#', (patch) => {
  expect(() => parsePage({ ...response, items: [{ ...hit, ...patch }] }, script.id, [])).toThrow(
    L.invalid,
  )
})
