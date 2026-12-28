import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../../routes'
import { appsKeys } from '../../api'
import { memberPayload } from '../draft'
import { ConfirmProvider } from '@/kit'

const read = 'deploy.template:read'
const write = 'deploy.template:write'
const root = '/console/env/a/apps/run-groups'
const row = (n: number, version = n === 1 ? 'Build.Tail' : 'v2') => ({
  id: 't-' + n,
  name: '应用' + n,
  version,
  revision: 'revision-' + n + '-' + version,
  parameters: [],
  steps: [{ key: 'prep', name: '准备 ' + n + ' ' + version, type: 'startStep' }],
})
const all = Array.from({ length: 221 }, (_, i) => row(221 - i))
const calls: URL[] = []
const candidates = () =>
  calls.filter((u) => u.pathname.endsWith('/templates') && u.searchParams.get('pageSize') !== '1')
const reply = (u: URL) => {
  const page = Number(u.searchParams.get('page'))
  const pageSize = Number(u.searchParams.get('pageSize'))
  const q = u.searchParams.get('q')?.toLowerCase() ?? ''
  if (u.pathname.endsWith('/run-groups'))
    return Response.json({ items: [], page, pageSize, total: 0, tabTotal: 0 })
  if (u.pathname.endsWith('/templates')) {
    const matches = all.filter((t) => t.name.includes(q) || t.version.toLowerCase().includes(q))
    const items = matches.slice((page - 1) * pageSize, page * pageSize)
    return Response.json({ items, page, pageSize, total: matches.length, tabTotal: all.length })
  }
  const match = u.pathname.match(/templates\/t-(\d+)\/versions(?:\/(.+))?$/)
  if (!match) return Response.json({}, { status: 404 })
  const n = Number(match[1])
  if (match[2]) return Response.json(row(n, match[2]))
  const current = row(n)
  return Response.json({
    templateId: current.id,
    currentVersion: current.version,
    revision: current.revision,
    items: [
      { ...current, current: true },
      { ...row(n, 'v1'), current: false },
    ],
  })
}

let mounted: QueryClient
function mount(
  intercept?: (u: URL) => Response | Promise<Response> | undefined,
  permissions = [read, write],
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  mounted = client
  client.setQueryData(envKeys.list, [
    { id: 'a', appId: 'app-a' },
    { id: 'b', appId: 'app-b' },
  ])
  client.setQueryData(authKeys.navigation('a'), { environmentId: 'a', permissions })
  client.setQueryData(authKeys.navigation('b'), { environmentId: 'b', permissions: [read] })
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string) => {
      const url = new URL(input, 'http://local')
      calls.push(url)
      return intercept?.(url) ?? reply(url)
    }),
  )
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    {
      initialEntries: [root],
    },
  )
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

const scrollTo = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'scrollTo')
beforeEach(() => {
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  Object.defineProperty(HTMLElement.prototype, 'scrollTo', { configurable: true, value: vi.fn() })
})
afterEach(() => {
  cleanup()
  if (scrollTo) Object.defineProperty(HTMLElement.prototype, 'scrollTo', scrollTo)
  else Reflect.deleteProperty(HTMLElement.prototype, 'scrollTo')
  const methods = vi.mocked(fetch).mock?.calls.map(([, init]) => init?.method) ?? []
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  expect(methods.every((m) => m === 'GET')).toBe(true)
})
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
// 新成员默认用模板候选的第一项：等候选读完再新建
async function open() {
  await waitFor(() =>
    expect(
      mounted
        .getQueryCache()
        .findAll({ queryKey: appsKeys.templates('a') })
        .some((q) => q.state.status === 'success'),
    ).toBe(true),
  )
  await click('新建运行组')
  await screen.findByText('准备 221 v2')
  await click('更换模板')
  const title = await screen.findByText('选择成员模板')
  return within(title.closest<HTMLElement>('[role="dialog"]')!)
}
const search = (q: string) => {
  const input = screen.getByPlaceholderText('搜索模板名称或当前版本')
  fireEvent.change(input, { target: { value: q } })
  fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
}
const ok = () => screen.getByRole<HTMLButtonElement>('button', { name: '确认选择' })
const tail = async () => {
  search(' build.tail ')
  await screen.findByText('应用1')
  await click('选择')
}

it('第十二页可选，指定历史版经搜索和翻页仍核同一修订，外部地址与列表不变', async () => {
  const { router } = mount()
  const modal = await open()
  fireEvent.click(await modal.findByRole('button', { name: /^第 12 页/ }))
  await modal.findByText('应用1')
  await click('选择')
  await modal.findByText('已核对版本与修订')
  fireEvent.mouseDown(modal.getByRole('combobox', { name: '使用版本' }))
  fireEvent.click(await screen.findByText('v1', { selector: "[role='option'] *" }))
  await waitFor(() =>
    expect(
      calls.some(
        (u) =>
          u.pathname.endsWith('/t-1/versions/v1') &&
          u.searchParams.get('revision') === 'revision-1-v1',
      ),
    ).toBe(true),
  )
  search('应用221')
  await modal.findByText('共 1 条')
  expect(candidates().at(-1)?.searchParams.get('page')).toBe('1')
  await waitFor(() => expect(ok().disabled).toBe(false))
  fireEvent.click(ok())
  await screen.findByText('准备 1 v1')
  expect(router.state.location.pathname + router.state.location.search).toBe(root)
  expect(calls.filter((u) => u.pathname.endsWith('/run-groups'))).toHaveLength(1)
  expect(calls.some((u) => u.searchParams.has('limit'))).toBe(false)
  expect(calls.filter((u) => u.searchParams.get('pageSize') === '1')).toHaveLength(1)
})

it('搜索 Build.Tail 仅加载所选模板的版本与修订，取消不替换成员', async () => {
  mount()
  const modal = await open()
  await modal.findByText('应用220')
  expect(calls.filter((u) => u.pathname.endsWith('/versions'))).toHaveLength(1)
  await tail()
  await modal.findByText('已核对版本与修订')
  expect(candidates().at(-1)?.searchParams.get('q')).toBe('build.tail')
  expect(
    calls.some(
      (u) =>
        u.pathname.endsWith('/t-1/versions/Build.Tail') &&
        u.searchParams.get('revision') === 'revision-1-Build.Tail',
    ),
  ).toBe(true)
  fireEvent.click(modal.getByRole('button', { name: '取消' }))
  expect(await screen.findByText('准备 221 v2')).toBeTruthy()
  expect(screen.queryByText('准备 1 Build.Tail')).toBeNull()
})

it('缺少分页信息时保留原成员并禁止选取', async () => {
  mount((u) =>
    u.pathname.endsWith('/templates') && u.searchParams.get('pageSize') !== '1'
      ? Response.json({ items: all.slice(0, 2) })
      : undefined,
  )
  const modal = await open()
  await modal.findByText(/未能核对列表/)
  expect(modal.queryByText(/^共 .* 条$/)).toBeNull()
  expect(ok().disabled).toBe(true)
  expect(screen.getByText('准备 221 v2')).toBeTruthy()
})

it.each(['templateId', 'version', 'revision'])('错属详情 %s 不可确认', async (field) => {
  mount((u) =>
    u.searchParams.has('revision')
      ? Response.json({
          ...row(1),
          [field === 'templateId' ? 'id' : field]: 'other',
        })
      : undefined,
  )
  const modal = await open()
  await tail()
  await modal.findByText('模板版本或修订已变化，请重新选择。')
  expect(ok().disabled).toBe(true)
  expect(screen.getByText('准备 221 v2')).toBeTruthy()
})

it('核过的修订与版本最新详情已不一致，预览不换版且禁止保存', async () => {
  mount((u) =>
    u.pathname.endsWith('/t-1/versions/Build.Tail') && !u.searchParams.has('revision')
      ? Response.json({ ...row(1), revision: 'replaced' })
      : undefined,
  )
  const modal = await open()
  await tail()
  await modal.findByText('已核对版本与修订')
  fireEvent.click(ok())
  await screen.findByText('模板版本或修订已变化，请重新选择。')
  expect(screen.queryByText('准备 1 Build.Tail')).toBeNull()
  fireEvent.change(screen.getByRole('textbox', { name: '运行组名称' }), {
    target: { value: '编排' },
  })
  // 成员版本还在重读时先提示“正在加载”，读完再保存才给出原因
  await waitFor(() => {
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(screen.getAllByText('无法加载成员版本，请核对版本和读取权限。').length).toBeGreaterThan(
      0,
    )
  })
})

it('撤销写权后旧详情迟回不能复开选择器', async () => {
  let release!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => (release = resolve))
  const { client } = mount((u) => (u.searchParams.has('revision') ? pending : undefined))
  await open()
  await tail()
  await waitFor(() => expect(calls.some((u) => u.searchParams.has('revision'))).toBe(true))
  expect(ok().disabled).toBe(true)
  await act(async () => {
    client.setQueryData(authKeys.navigation('a'), { environmentId: 'a', permissions: [read] })
    release(Response.json(row(1)))
    await pending
  })
  await waitFor(() => expect(screen.queryByText('确认选择')).toBeNull())
  expect(screen.queryByText('新建运行组')).toBeNull()
})

it.each([{ envId: 'b' }, { appId: 'app-b' }])('拒绝错属候选 %j，原成员不变', async (other) => {
  mount((u) =>
    u.pathname.endsWith('/templates') && u.searchParams.get('pageSize') !== '1'
      ? Response.json({
          items: [{ ...row(1), ...other }],
          page: 1,
          pageSize: 20,
          total: 1,
          tabTotal: 1,
        })
      : undefined,
  )
  const modal = await open()
  await modal.findByText(/未能核对列表/)
  expect(ok().disabled).toBe(true)
  expect(modal.queryByText('应用1')).toBeNull()
  expect(screen.getByText('准备 221 v2')).toBeTruthy()
})

it('仅有读权没有候选入口，也不读模板候选', async () => {
  mount(undefined, [read])
  await screen.findByText('还没有运行组')
  expect(screen.queryByText('新建运行组')).toBeNull()
  expect(calls.map((u) => u.pathname.split('/').pop())).toEqual(['run-groups'])
})

it('提交只传原契约，别名、依赖和指定版不丢失', () => {
  expect(
    memberPayload({
      templateId: 't-1',
      templateVersion: 'v1',
      revision: 'revision-1-v1',
      key: 'beta',
      dependsOn: ['alpha'],
      label: '名称',
      unavailable: false,
    }),
  ).toEqual({ templateId: 't-1', templateVersion: 'v1', key: 'beta', dependsOn: ['alpha'] })
})
