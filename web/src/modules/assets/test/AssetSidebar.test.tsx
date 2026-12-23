import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { beforeEach, afterEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../routes'
import { ConfirmProvider } from '@/kit'

const business = [
  { id: 'p', name: 'Alpha业务', level: 'business' },
  { id: 'c', name: '集群', parentId: 'p', level: 'cluster' },
  { id: 'l', name: '模块', parentId: 'c', level: 'module', hostIds: ['two'] },
  { id: 'b', name: 'Beta业务', level: 'business' },
]
const master = [
  { id: 't', sourceName: '企业甲', sourceType: 'enterprise' },
  { id: 'r', sourceName: '区域甲', parentId: 't', code: 'NORTH', sourceType: 'region' },
]
const hosts = [
  {
    id: 'one',
    hostName: 'host-one',
    address: '192.0.2.1',
    businessGroup: '模块',
    regionId: 'r',
    channelType: 'none',
    lifecycleStatus: 'active',
  },
  {
    id: 'two',
    hostName: 'host-two',
    address: '192.0.2.2',
    channelType: 'none',
    lifecycleStatus: 'planned',
  },
  {
    id: 'free',
    hostName: 'host-free',
    address: '192.0.2.3',
    channelType: 'none',
    lifecycleStatus: 'planned',
  },
]
const requests: string[] = []
const item = (name: string) => screen.getByRole('treeitem', { name })
const selected = (name: string) => screen.getByRole('treeitem', { name, selected: true })
const type = (value: string) => {
  const input = screen.getByRole('searchbox', { name: /搜索业务|搜索企业/ })
  fireEvent.change(input, { target: { value } })
  fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
}
function mount(
  page: string,
  permissions = ['config.item:read'],
  fail = false,
  records: unknown[] = business,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'a' }, { id: 'b' }])
  for (const id of ['a', 'b'])
    client.setQueryData(authKeys.navigation(id), {
      permissions: ['cmdb.asset:read', ...permissions],
    })
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const path = new URL(url, 'http://local').pathname
    requests.push((init.method || 'GET') + ' ' + path)
    const second = path.includes('/b/')
    if (path.endsWith('/cmdb/topology')) {
      if (fail) {
        fail = false
        return new Response(null, { status: 503 })
      }
      return Response.json({
        items: second ? [{ id: 'p', name: '乙区同编号' }] : records,
        total: second ? 1 : records.length,
      })
    }
    if (path.endsWith('/master-data')) return Response.json({ items: master, total: master.length })
    if (path.endsWith('/hosts'))
      return Response.json({ items: second ? [{ ...hosts[0], hostName: 'host-other' }] : hosts })
    if (path.endsWith('/incidents')) return Response.json([])
    return Response.json({ items: [] })
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/assets/*', element: <Component /> },
      { path: '/console/env/:env/config/master-data', element: <span>管理入口</span> },
    ],
    { initialEntries: ['/console/env/a/assets/' + page] },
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
  return router
}
beforeEach(() => {
  requests.length = 0
  const get = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => get(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('方向键与首字只移动焦点，回车和空格选中，左右键展开收起', async () => {
  mount('topology/business')
  await screen.findByRole('treeitem', { name: '模块' })
  const key = (from: string, k: string, to: string) => {
    fireEvent.keyDown(item(from), { key: k })
    expect(document.activeElement).toBe(item(to))
  }
  act(() => item('全部主机').focus())
  key('全部主机', 'ArrowDown', '未归入')
  key('未归入', 'ArrowDown', 'Alpha业务')
  key('Alpha业务', 'ArrowRight', '集群')
  key('集群', 'ArrowLeft', '集群')
  expect(item('集群').getAttribute('aria-expanded')).toBe('false')
  key('集群', 'ArrowRight', '集群')
  key('集群', 'ArrowRight', '模块')
  key('模块', 'ArrowLeft', '集群')
  key('集群', 'b', 'Beta业务')
  key('Beta业务', 'Home', '全部主机')
  key('全部主机', 'End', 'Beta业务')
  key('Beta业务', 'ArrowUp', '模块')
  expect(selected('全部主机')).toBeTruthy()
  key('模块', 'Enter', '模块')
  expect(selected('模块').getAttribute('aria-level')).toBe('4')
  key('模块', 'Home', '全部主机')
  key('全部主机', ' ', '全部主机')
  expect(selected('全部主机')).toBeTruthy()
})

it('搜索只保留命中路径，搜索清除恢复折叠，不改变选择与主机范围', async () => {
  mount('topology/business')
  await screen.findByRole('treeitem', { name: '模块' })
  fireEvent.click(item('Alpha业务'))
  fireEvent.keyDown(item('Alpha业务'), { key: 'ArrowLeft' })
  expect(screen.queryByRole('treeitem', { name: '模块' })).toBeNull()
  type('模块')
  expect(screen.getAllByRole('treeitem').map((n) => n.getAttribute('aria-label'))).toEqual([
    '全部主机',
    'Alpha业务',
    '集群',
    '模块',
  ])
  expect(selected('Alpha业务')).toBeTruthy()
  type('未找到')
  expect(await screen.findByText('没有匹配的节点')).toBeTruthy()
  type('')
  expect(item('Alpha业务').getAttribute('aria-expanded')).toBe('false')
  expect(screen.getByText('host-two')).toBeTruthy()
})

it('按地址选中并保留主机查询、排序、通道和页长，切节点回第一页', async () => {
  const router = mount(
    'hosts?treeEnv=a&node=biz%3Al&channel=none&q=two&sort=-createdAt&page=4&pageSize=50',
  )
  await screen.findByText('host-two')
  expect(selected('模块')).toBeTruthy()
  expect(screen.queryByText('host-one')).toBeNull()
  fireEvent.click(item('Alpha业务'))
  expect(Object.fromEntries(new URLSearchParams(router.state.location.search))).toEqual({
    treeEnv: 'a',
    node: 'biz:p',
    channel: 'none',
    q: 'two',
    sort: '-createdAt',
    pageSize: '50',
  })
  fireEvent.click(item('全部主机'))
  expect(new URLSearchParams(router.state.location.search).has('node')).toBe(false)
  expect(screen.getByText('host-two')).toBeTruthy()
})

it('资源分组按编码查找并恢复选中，未归入按实际关系计算', async () => {
  mount('hosts?tree=resource&treeEnv=a&node=res%3At')
  await screen.findByText('host-one')
  expect(selected('企业甲')).toBeTruthy()
  expect(screen.queryByText('host-two')).toBeNull()
  type('north')
  expect(item('区域甲').getAttribute('aria-level')).toBe('3')
  type('')
  fireEvent.click(item('未归入'))
  await screen.findByText('host-two')
  expect(screen.getByText('host-free')).toBeTruthy()
  expect(screen.queryByText('host-one')).toBeNull()
})

it('只读成员两树不显示操作，缺资源读取权限不请求基础数据', async () => {
  mount('hosts', [])
  await screen.findByRole('treeitem', { name: '模块' })
  expect(within(screen.getByRole('tree')).queryByRole('button')).toBeNull()
  expect(screen.queryByText('新建节点')).toBeNull()
  fireEvent.click(screen.getByText('资源分组'))
  await screen.findByText('没有读取基础数据的权限。')
  expect(requests.some((u) => u.includes('master-data'))).toBe(false)
  expect(requests.every((u) => u.startsWith('GET '))).toBe(true)
})

it('写入成员可以新建子节点，已知父节点不提供删除菜单', async () => {
  mount('topology/business', ['config.item:read', 'cmdb.asset:write'])
  const parent = await screen.findByRole('treeitem', { name: 'Alpha业务' })
  fireEvent.click(parent.querySelector('button')!)
  const menu = within(await screen.findByRole('menu'))
  expect(menu.queryByRole('menuitem', { name: /删除节点/, hidden: true })).toBeNull()
  expect(menu.getAllByRole('menuitem')).toHaveLength(1)
  expect(menu.getByRole('menuitem', { name: /新建子节点/ })).toBeTruthy()
  expect(menu.queryByText('移动到')).toBeNull()
  expect(menu.queryByText('重命名')).toBeNull()
})

it('切换环境清搜索、选择与旧展开状态，即使第二环境出现同 ID', async () => {
  const router = mount('topology/business?node=biz%3Ap&treeEnv=a')
  await screen.findByText('host-two')
  type('Alpha')
  await act(() =>
    router.navigate('/console/env/b/assets/topology/business' + router.state.location.search),
  )
  await screen.findByText('host-other')
  expect(item('乙区同编号')).toBeTruthy()
  expect(selected('全部主机')).toBeTruthy()
  expect(router.state.location.search).toBe('')
  expect(screen.queryByText('host-two')).toBeNull()
  expect(screen.getByDisplayValue('')).toBeTruthy()
})

it('接口失败能重试，不把尚未读取或缺失的节点悄悄扩大为全部主机', async () => {
  mount('topology/business?treeEnv=a&node=biz%3Amissing', undefined, true)
  fireEvent.click(await screen.findByText('重试'))
  await screen.findByText(/所选节点不在当前结果中/)
  expect(screen.queryByText('host-one')).toBeNull()
  fireEvent.click(item('全部主机'))
  await waitFor(() => expect(screen.getByText('host-one')).toBeTruthy())
})

it('资源管理授权只跳转到当前环境的基础数据，不覆写资源记录', async () => {
  const router = mount('topology/resource', ['config.item:read', 'config.masterdata:write'])
  const item = await screen.findByRole('treeitem', { name: '区域甲' })
  fireEvent.click(item.querySelector('button')!)
  fireEvent.click(await screen.findByText('在基础数据中维护'))
  await waitFor(() =>
    expect(router.state.location.pathname).toBe('/console/env/a/config/master-data'),
  )
  expect(new URLSearchParams(router.state.location.search).get('q')).toBe('区域甲')
  expect(requests.every((x) => x.startsWith('GET '))).toBe(true)
})

it.each(['hosts', 'topology/business'])(
  '%s 对旧嵌套、引用、无可见子项的节点均无删除，键盘也不能触发',
  async (page) => {
    mount(page, ['cmdb.asset:write'], false, [
      ...business,
      { id: 'old', name: '旧版', level: 'business', child: [{ instId: 'embedded', name: '内嵌' }] },
    ])
    await screen.findByRole('treeitem', { name: '内嵌' })
    expect(within(item('内嵌')).queryByRole('button', { hidden: true })).toBeNull()
    expect(within(item('模块')).queryByRole('button', { hidden: true })).toBeNull()
    for (const name of ['内嵌', '模块', 'Beta业务', '旧版'])
      fireEvent.keyDown(item(name), { key: 'Delete' })
    fireEvent.keyDown(item('Beta业务'), { key: 'F10', shiftKey: true })
    const menu = within(await screen.findByRole('menu'))
    expect(item('Beta业务').querySelector('button')?.getAttribute('aria-expanded')).toBe('true')
    expect(menu.getAllByRole('menuitem').map((e) => e.textContent)).toEqual(['新建子节点'])
    expect(screen.queryByText('删除节点')).toBeNull()
    expect(requests.every((r) => r.startsWith('GET '))).toBe(true)
  },
)

it('列表已满时搜索到单行不代表无子项，操作菜单不包含删除', async () => {
  const records = Array.from({ length: 200 }, (_, i) => ({
    id: String(i),
    name: '区域' + i,
    level: 'business',
  }))
  mount('hosts', ['cmdb.asset:write'], false, records)
  await screen.findByText('区域199')
  expect(screen.queryByText(/最多返回 200 条/)).toBeNull()
  type('区域199')
  fireEvent.click(item('区域199').querySelector('button')!)
  const menu = within(await screen.findByRole('menu'))
  expect(menu.getAllByRole('menuitem').map((e) => e.textContent)).toEqual(['新建子节点'])
  expect(screen.queryByText('删除节点')).toBeNull()
  expect(requests.every((r) => r.startsWith('GET '))).toBe(true)
})
