// 配置项的新建和编辑是盖在来处页面上的对话框（DESIGN.md「弹出层」盖在页面上的地址，页面设计「配置中心」）：
// 在列表上打开，下面还是列表；关闭、保存都回到来处。直接打开地址时，新建下面是列表，编辑下面是详情。
// 同时核对详情页结构：操作在“当前内容”的标题行，修订历史铺满右栏；只读成员看不到操作。
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { fieldEl } from '@/testing/field'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component as ConfigRoutes } from '../routes'
import { configKeys } from '../api'

vi.mock('@/domain/Code/Code', () => ({
  CodeEditor: () => null,
  CodeViewer: () => null,
  DiffViewer: () => null,
}))

const T = msg.config
const D = T.itemDetail
const base = '/api/v1/environments/lab/config-center/'
const item = {
  id: 'c1',
  revision: 2,
  key: 'order.pool.max',
  value: '64',
  labelId: 'L1',
  description: '连接池上限',
  sensitive: false,
  hasValue: true,
  updatedBy: 'admin',
  updatedAt: '2026-12-17T08:00:00Z',
  appId: 'app-lab',
}
const history = [
  {
    revision: 2,
    body: { value: '64', sensitive: false, labelId: 'L1', labelName: '订单服务' },
    actor: 'admin',
    createdAt: '2026-12-17T08:00:00Z',
  },
  {
    revision: 1,
    body: { value: '32', sensitive: false, labelId: 'deleted', labelName: '原库存服务' },
    actor: 'admin',
    createdAt: '2026-12-16T08:00:00Z',
  },
]

afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function mount(entry: string, write = true, revisions?: (query: URLSearchParams) => Response) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [{ id: 'lab', appId: 'app-lab', name: '实施验证' }])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['config.item:read', ...(write ? ['config.item:write'] : [])],
  })
  const writes: { method: string; path: string; body: Record<string, unknown> }[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const path = new URL(url, 'http://fixture.invalid').pathname
    const method = init.method ?? 'GET'
    if (method === 'GET') {
      if (path === base + 'labels')
        return Response.json({ items: [{ id: 'L1', name: '订单服务', description: '' }] })
      if (path === base + 'items') {
        const query = new URL(url, 'http://fixture.invalid').searchParams
        if (query.get('id') !== item.id && !query.has('page'))
          throw new Error('未指定配置编号或页码')
        return Response.json({ items: [item], total: 1 })
      }
      if (path === base + 'items/c1/history')
        return (
          revisions?.(new URL(url, 'http://fixture.invalid').searchParams) ??
          Response.json({ items: history })
        )
      return Response.json({ items: [] })
    }
    if (method === 'PUT' && path === base + 'items/c1') {
      const body = JSON.parse(String(init.body)) as Record<string, unknown>
      writes.push({ method, path, body })
      return Response.json({
        id: 'c1',
        paramsId: 'c1',
        labelId: 'L1',
        confId: 'L1',
        key: body.key,
        name: body.key,
        sensitive: false,
        value: body.value,
        hasValue: body.value !== '',
        type: 'string',
        description: body.description,
        appId: 'app-lab',
        updatedBy: 'admin',
        updatedAt: '2026-12-18T08:00:00Z',
      })
    }
    return Response.json({}, { status: 400 })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/config/*', element: <ConfigRoutes /> }],
    { initialEntries: [entry] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { router, writes, client }
}

const formDialog = () =>
  waitFor(() => {
    const dialog = screen.getAllByRole('dialog').find((d) => d.querySelector('form'))
    expect(dialog).toBeTruthy()
    return dialog!
  })

it('列表上点新建：对话框盖在列表上，所选标签带进表单；取消回到列表，筛选不丢', async () => {
  const { router } = mount('/console/env/lab/config/items?label=L1')
  fireEvent.click(await screen.findByRole('button', { name: T.items.create }))
  await waitFor(() =>
    expect(router.state.location.pathname).toBe('/console/env/lab/config/items/new'),
  )
  expect(router.state.location.search).toBe('?label=L1')
  const dialog = await formDialog()
  // 盖层下面仍是列表
  expect(screen.getByRole('link', { name: item.key, hidden: true })).toBeTruthy()
  expect(await within(dialog).findByTitle('订单服务')).toBeTruthy()
  fireEvent.click(within(dialog).getByRole('button', { name: msg.common.cancel }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/lab/config/items'))
  expect(router.state.location.search).toBe('?label=L1')
  await waitFor(() =>
    expect(screen.queryAllByRole('dialog').filter((d) => d.querySelector('form'))).toHaveLength(0),
  )
})

it('列表上点编辑：对话框盖在列表上，不换成详情；保存成功回到列表', async () => {
  const { router, writes } = mount('/console/env/lab/config/items')
  const row = (await screen.findByRole('link', { name: item.key })).closest('tr')!
  // 行内只有编辑和“更多”（删除），修订历史在详情里
  expect(
    within(row)
      .getAllByRole('button')
      .map((b) => b.getAttribute('aria-label') ?? b.textContent),
  ).toEqual([T.common.edit, msg.common.more])
  fireEvent.click(within(row).getByRole('button', { name: T.common.edit }))
  await waitFor(() =>
    expect(router.state.location.pathname).toBe('/console/env/lab/config/items/c1/edit'),
  )
  const dialog = await formDialog()
  expect(screen.getByRole('link', { name: item.key, hidden: true })).toBeTruthy()
  expect(screen.queryByRole('heading', { name: D.value })).toBeNull()
  await waitFor(() => expect((fieldEl('value') as HTMLInputElement).value).toBe('64'))
  // 必填的键在最前（DESIGN.md「表单」字段顺序），表单读完后焦点落在键上（DESIGN.md「弹出层」），不停在关闭按钮上
  const F = T.itemForm
  expect(
    [...dialog.querySelectorAll('[data-form-item] label[for]')].map((l) => l.textContent),
  ).toEqual([F.key, F.group, F.sensitive, F.value, F.description])
  await waitFor(() => expect(document.activeElement).toBe(fieldEl('key')))
  fireEvent.change(fieldEl('value')!, { target: { value: '96' } })
  fireEvent.click(within(dialog).getByRole('button', { name: T.itemForm.save }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/lab/config/items'))
  expect(writes.map((w) => w.body.value)).toEqual(['96'])
})

it('直接打开编辑地址：下面是详情；取消后把地址换成详情', async () => {
  const { router } = mount('/console/env/lab/config/items/c1/edit')
  const dialog = await formDialog()
  expect(await screen.findByRole('heading', { name: D.value, hidden: true })).toBeTruthy()
  fireEvent.click(within(dialog).getByRole('button', { name: msg.common.cancel }))
  await waitFor(() =>
    expect(router.state.location.pathname).toBe('/console/env/lab/config/items/c1'),
  )
  expect(router.state.historyAction).toBe('REPLACE')
})

it('详情：编辑和删除在“当前内容”的标题行，左栏只有对象摘要；修订历史铺满右栏，首列是“修订”', async () => {
  const { router } = mount('/console/env/lab/config/items/c1')
  const heading = await screen.findByRole('heading', { name: D.value })
  const head = heading.parentElement!
  expect(within(head).getByRole('button', { name: D.edit })).toBeTruthy()
  expect(within(head).getByRole('button', { name: D.delete })).toBeTruthy()
  // 值和说明是“当前内容”段落里的描述列表，不再用代码框或提示条；左栏不再有无意义的“应用”
  const section = within(heading.closest('section') as HTMLElement)
  expect(section.getByText(item.value, { selector: 'dd *' })).toBeTruthy()
  expect(section.getByText(item.description)).toBeTruthy()
  expect(screen.queryByText('应用')).toBeNull()
  const tables = await screen.findAllByRole('table', { name: D.revisions })
  expect(within(tables[0]).getAllByRole('columnheader')[0].textContent).toBe(D.revisionCol)
  // 最新的修订就是当前内容：标“当前”，不能和自己对比；旧修订可以对比
  const [current, older] = within(tables.at(-1)!)
    .getAllByRole('row')
    .filter((r) => within(r).queryAllByRole('cell').length > 0)
  expect(within(current).getAllByRole('cell')[0].textContent).toBe(D.revision(2) + D.current)
  expect(within(current).queryByRole('button', { name: D.compare })).toBeNull()
  expect(within(older).getByRole('button', { name: D.compare })).toBeTruthy()
  expect(within(older).getByText('原库存服务')).toBeTruthy()
  // 修订表格直接接在右栏里（bare），不在带内边距的段落里
  expect(tables.at(-1)!.closest('section')!.hasAttribute('data-panel')).toBe(true)
  fireEvent.click(within(head).getByRole('button', { name: D.edit }))
  await waitFor(() =>
    expect(router.state.location.pathname).toBe('/console/env/lab/config/items/c1/edit'),
  )
  expect(await formDialog()).toBeTruthy()
  // 盖层下面还是详情
  expect(screen.getByRole('heading', { name: D.value, hidden: true })).toBeTruthy()
})

it('只读成员：列表没有操作列，详情没有编辑和删除', async () => {
  mount('/console/env/lab/config/items', false)
  await screen.findByRole('link', { name: item.key })
  expect(screen.queryByRole('columnheader', { name: T.items.cols.actions })).toBeNull()
  expect(screen.queryByRole('button', { name: T.items.create })).toBeNull()
  cleanup()
  mount('/console/env/lab/config/items/c1', false)
  await screen.findByRole('heading', { name: D.value })
  expect(screen.queryByRole('button', { name: D.edit })).toBeNull()
  expect(screen.queryByRole('button', { name: D.delete })).toBeNull()
})

it('按修订号前后翻页，旧页显示当时的分组，不能把旧页第一行当成当前版本', async () => {
  const pages: Record<string, string>[] = []
  const { router } = mount('/console/env/lab/config/items/c1', false, (query) => {
    pages.push(Object.fromEntries(query))
    return Response.json(
      query.has('before') ? { items: [history[1]] } : { items: [history[0]], nextCursor: '2' },
    )
  })
  fireEvent.click(await screen.findByRole('button', { name: msg.common.nextPage }))
  await screen.findByText('原库存服务')
  expect(pages).toEqual([{ limit: '20' }, { limit: '20', before: '2' }])
  expect(new URLSearchParams(router.state.location.search).get('before')).toBe('2')
  expect(screen.queryByText(D.current)).toBeNull()
  expect(screen.getByRole('button', { name: D.compare })).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: msg.common.prevPage }))
  await screen.findByText(D.current)
  expect(screen.queryByText('原库存服务')).toBeNull()
  expect(pages.at(-1)).toEqual({ limit: '20' })
})

it('标签被删除后新修订归入默认组，当前配置改为敏感项时关闭已打开的旧值对比', async () => {
  const { client } = mount('/console/env/lab/config/items/c1', false, () =>
    Response.json({
      items: [
        { ...history[0], body: { ...history[0].body, labelId: 'default', labelName: '' } },
        history[1],
      ],
    }),
  )
  expect(await screen.findByText(T.items.defaultGroup)).toBeTruthy()
  fireEvent.click(await screen.findByRole('button', { name: D.compare }))
  await screen.findByRole('dialog')
  await act(async () => {
    client.setQueryData(configKeys.item('lab', 'c1'), {
      ...item,
      revision: 3,
      value: '',
      sensitive: true,
    })
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText('32')).toBeNull()
  expect(screen.queryByText('64')).toBeNull()
})
