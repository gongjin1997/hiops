import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ConfirmProvider } from '@/kit'
import { Component } from '../../routes'

// path 接在 assets/ 后面：本页是 "topology"，子页是 "topology/rules"，旧页签地址也能传进来看转向
function mount(path: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '测试', appId: 'app-a' }])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['cmdb.asset:read', 'cmdb.asset:write', 'cmdb.region:write', 'config.item:read'],
  })
  vi.stubGlobal('fetch', async (url: string) => {
    const path = new URL(url, 'http://local').pathname
    if (path.endsWith('/cmdb/topology')) {
      return Response.json({
        items: [{ id: 'n1', name: '核心业务', level: 'business', hostIds: ['h1'], appid: 'app-a' }],
        total: 1,
      })
    }
    if (path.endsWith('/master-data')) {
      return Response.json({
        items: [{ id: 'r1', sourceName: '华东区', sourceType: 'region', code: 'EAST' }],
        total: 1,
      })
    }
    if (path.endsWith('/hosts')) {
      return Response.json({
        items: [
          {
            id: 'h1',
            hostName: 'app-01',
            address: '192.0.2.10',
            channelType: 'agent',
            lifecycleStatus: 'active',
          },
        ],
        total: 1,
      })
    }
    if (path.endsWith('/region-rules')) {
      return Response.json({
        items: [
          {
            id: 'rule-1',
            name: '华东规则',
            priority: 10,
            enabled: true,
            cidrs: ['192.0.2.0/24'],
            targetRegion: '华东区',
            projectId: 'lab',
          },
        ],
      })
    }
    return Response.json({ items: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/assets/*', element: <Component /> }],
    {
      initialEntries: [`/console/env/lab/assets/${path}`],
    },
  )
  const res = render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { ...res, router }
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

describe('TopologyPage 布局与去框套框（DEF-FE-B2-01、D55）', () => {
  it('不分页签：一张 SplitPanel 卡片，侧栏切换业务树和资源分组，主机表使用 bare 变体不负边距裁切', async () => {
    const { container, router } = mount('topology')
    await screen.findByText('app-01')
    expect(screen.queryAllByRole('tab')).toHaveLength(0)
    expect(container.querySelectorAll('[data-panel=card]')).toHaveLength(1)
    expect(container.querySelector('[data-panel=card] [data-panel=card]')).toBeNull()
    expect(
      container.querySelector('[data-table-frame=panel], [data-table-frame=bare]'),
    ).toBeTruthy()
    expect(container.querySelector('[data-table-frame=inset]')).toBeNull()
    expect(screen.getByRole('button', { name: '新建节点' })).toBeTruthy()
    // 侧栏的切换换成资源分组：地址只多 tree=resource，不换页
    fireEvent.click(screen.getByText('资源分组'))
    await screen.findByText('华东区')
    expect(router.state.location.pathname).toBe('/console/env/lab/assets/topology')
    expect(new URLSearchParams(router.state.location.search).get('tree')).toBe('resource')
  })

  it('旧页签地址转到对应的树：business 回本页，resource 带上 tree=resource', async () => {
    const { router } = mount('topology/resource?q=x')
    await screen.findByText('华东区')
    expect(router.state.location.pathname).toBe('/console/env/lab/assets/topology')
    const params = new URLSearchParams(router.state.location.search)
    expect(params.get('tree')).toBe('resource')
    expect(params.get('q')).toBe('x')
    cleanup()
    const again = mount('topology/business')
    await screen.findByText('app-01')
    expect(again.router.state.location.pathname).toBe('/console/env/lab/assets/topology')
    expect(again.router.state.location.search).toBe('')
  })

  it('右侧标题的“区域规则”进入子页，子页不另画页签', async () => {
    const { router } = mount('topology')
    await screen.findByText('app-01')
    // 按钮在右侧分区标题的操作组里，和刷新同一组
    const rules = screen.getByRole('button', { name: '区域规则' })
    expect(
      within(rules.parentElement as HTMLElement).getByRole('button', { name: '刷新' }),
    ).toBeTruthy()
    fireEvent.click(rules)
    await waitFor(() =>
      expect(router.state.location.pathname).toBe('/console/env/lab/assets/topology/rules'),
    )
    await screen.findByText('华东规则')
    expect(screen.queryAllByRole('tab')).toHaveLength(0)
  })

  it('区域规则子页直接单卡片渲染，表格使用 bare 变体不负边距', async () => {
    const { container } = mount('topology/rules')
    await screen.findByText('华东规则')
    expect(container.querySelectorAll('[data-panel=card]')).toHaveLength(1)
    expect(container.querySelector('[data-panel=card] [data-panel=card]')).toBeNull()
    expect(
      container.querySelector('[data-table-frame=panel], [data-table-frame=bare]'),
    ).toBeTruthy()
    expect(container.querySelector('[data-table-frame=inset]')).toBeNull()
  })
})
