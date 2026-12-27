import { useState } from 'react'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { readFileSync } from 'node:fs'
import { envKeys } from '@/lib/env'
import { SessionEnvironmentSelection } from '@/lib/env/selection'
import { FormNavigation, useUnsavedGuard } from '@/kit'
import { EnvSwitcher } from '../shell/EnvSwitcher'

const current = { id: 'a', name: '甲环境', class: 'development', role: 'viewer' }
const other = { id: 'b', name: '乙环境', class: 'staging', role: 'viewer' }

function TestPage({ dirty }: { dirty: boolean }) {
  const [edited, setEdited] = useState(dirty)
  useUnsavedGuard(edited, () => setEdited(false))
  return (
    <>
      <SessionEnvironmentSelection />
      <EnvSwitcher env="a" platform={false} canManage={false} />
    </>
  )
}

function mount(environments = [current, other], dirty = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(envKeys.list, environments)
  const writes: unknown[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method !== 'GET') writes.push([init.method, url, JSON.parse(String(init.body))])
    return Response.json(environments)
  })
  const router = createMemoryRouter(
    [
      {
        path: '*',
        element: (
          <FormNavigation>
            <TestPage dirty={dirty} />
          </FormNavigation>
        ),
      },
    ],
    { initialEntries: ['/console/env/a/assets/hosts?q=demo'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { router, writes, trigger: screen.getByRole('button', { name: /甲环境/ }) }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('系统要求减弱动画时，全站的过渡和动画都关掉', () => {
  const css = readFileSync('src/styles/globals.css', 'utf8')
  const reduced = css.split('@media (prefers-reduced-motion: reduce)')[1]
  expect(reduced).toMatch(/transition-duration:\s*[\d.]+m?s\s*!important/)
  expect(reduced).toMatch(/animation-duration:\s*[\d.]+m?s\s*!important/)
})

it('方向键打开并定位当前项，Esc 回焦，重新打开后回车只切一次并保留页面', async () => {
  const { router, writes, trigger } = mount()
  fireEvent.keyDown(trigger, { key: 'ArrowDown' })
  const box = await screen.findByRole('listbox', { name: '切换环境' })
  await waitFor(() => expect(document.activeElement).toBe(box))
  expect(trigger.getAttribute('aria-controls')).toBe(box.id)
  const [first, second] = within(box).getAllByRole('option')
  expect(second.getAttribute('aria-selected')).toBe('true')
  expect(box.getAttribute('aria-activedescendant')).toBe(second.id)
  fireEvent.keyDown(box, { key: 'ArrowUp' })
  expect(box.getAttribute('aria-activedescendant')).toBe(first.id)
  fireEvent.keyDown(box, { key: 'Escape' })
  expect(trigger.getAttribute('aria-expanded')).toBe('false')
  expect(document.activeElement).toBe(trigger)
  expect(writes).toEqual([])
  fireEvent.click(trigger)
  const again = await screen.findByRole('listbox', { name: '切换环境' })
  await waitFor(() => expect(document.activeElement).toBe(again))
  expect(again.getAttribute('aria-activedescendant')).toBe(
    within(again).getAllByRole('option')[1].id,
  )
  fireEvent.keyDown(again, { key: 'ArrowUp' })
  fireEvent.keyDown(again, { key: 'Enter' })
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/b/assets/hosts'))
  expect(router.state.location.search).toBe('?q=demo')
  expect(writes).toEqual([['POST', '/api/v1/session/environment', { environmentId: 'b' }]])
  expect(document.activeElement).toBe(trigger)
})

it('继续编辑不写会话，确认离开后才写一次，前进后退不重写', async () => {
  const { router, writes, trigger } = mount([current, other], true)
  const choose = async () => {
    fireEvent.click(trigger)
    fireEvent.click(await screen.findByRole('option', { name: /乙环境/ }))
  }
  await choose()
  fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }))
  await waitFor(() => expect(screen.queryByRole('button', { name: '继续编辑' })).toBeNull())
  expect(writes).toEqual([])
  expect(router.state.location.pathname).toBe('/console/env/a/assets/hosts')
  await choose()
  const leave = await screen.findByRole('button', { name: '离开' })
  expect(writes).toEqual([])
  fireEvent.click(leave)
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/b/assets/hosts'))
  await waitFor(() => expect(writes).toHaveLength(1))
  for (const delta of [-1, 1]) {
    await act(() => router.navigate(delta))
    await waitFor(() => expect(router.state.location.pathname).toContain(delta < 0 ? '/a/' : '/b/'))
  }
  expect(writes).toEqual([['POST', '/api/v1/session/environment', { environmentId: 'b' }]])
})

it('连续切换按落地先后写入，首个请求未结束时后一个不抢跑', async () => {
  const c = { ...other, id: 'c', name: '丙环境' }
  const { router, trigger } = mount([current, other, c])
  let finish!: (response: Response) => void
  const first = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const writes: string[] = []
  vi.stubGlobal('fetch', async (_url: string, init: RequestInit) => {
    if (init.method === 'GET') return Response.json([current, other, c])
    writes.push(JSON.parse(String(init.body)).environmentId)
    return writes.length === 1 ? first : Response.json({})
  })
  for (const item of [other, c]) {
    fireEvent.click(trigger)
    fireEvent.click(await screen.findByRole('option', { name: new RegExp(item.name) }))
    await waitFor(() =>
      expect(router.state.location.pathname).toBe('/console/env/' + item.id + '/assets/hosts'),
    )
  }
  expect(writes).toEqual(['b'])
  await act(async () => finish(Response.json({})))
  await waitFor(() => expect(writes).toEqual(['b', 'c']))
})

it('一个环境只显示当前项，选择自己不写会话', async () => {
  const { trigger, writes } = mount([current])
  fireEvent.click(trigger)
  await screen.findByText('目前只有这一个环境。')
  expect(screen.queryByRole('link')).toBeNull()
  fireEvent.click(screen.getByRole('option'))
  expect(writes).toEqual([])
})

it('多环境搜索时空结果与输入法回车不跳转，关闭后清空检索', async () => {
  const extra = Array.from({ length: 7 }, (_, i) => ({
    ...current,
    id: 'extra' + i,
    name: '其他' + i,
  }))
  const { trigger, writes } = mount([current, other, ...extra])
  fireEvent.click(trigger)
  const search = await screen.findByRole('combobox', { name: '搜索环境' })
  await waitFor(() => expect(document.activeElement).toBe(search))
  fireEvent.change(search, { target: { value: '不存在' } })
  fireEvent.keyDown(search, { key: 'Enter' })
  expect(screen.getByText('未找到匹配的环境')).toBeTruthy()
  fireEvent.change(search, { target: { value: '乙' } })
  expect(search.getAttribute('aria-activedescendant')).toBe(screen.getByRole('option').id)
  fireEvent.keyDown(search, { key: 'Enter', isComposing: true })
  fireEvent.keyDown(search, { key: 'Escape' })
  expect(document.activeElement).toBe(trigger)
  fireEvent.click(trigger)
  expect(screen.getByDisplayValue('')).toBeTruthy()
  expect(screen.getAllByRole('option')).toHaveLength(9)
  expect(writes).toEqual([])
})

it('加载中、失权或未知深链接环境不回显原始 32 位环境编号，展示可读“切换环境”且可合法切换', async () => {
  const rawId = 'f89aa9209cd60b70bdb773d0bd1c116c'
  const prod = { id: 'main', name: '华东生产', class: 'production', role: 'viewer' }

  // 1. 环境列表加载中：不回显 rawId，也不误标生产
  const pendingClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  vi.stubGlobal(
    'fetch',
    vi.fn(() => new Promise(() => {})),
  )
  const pendingRouter = createMemoryRouter(
    [
      {
        path: '*',
        element: (
          <>
            <SessionEnvironmentSelection />
            <EnvSwitcher env={rawId} platform={false} canManage={false} />
          </>
        ),
      },
    ],
    { initialEntries: [`/console/env/${rawId}/home`] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={pendingClient}>
        <RouterProvider router={pendingRouter} />
      </QueryClientProvider>
    </TestShell>,
  )
  const loadingBtn = screen.getByRole('button', { name: '切换环境' })
  expect(loadingBtn.textContent).toBe('切换环境')
  expect(loadingBtn.textContent).not.toContain(rawId)
  cleanup()

  // 2. 已移出环境 / 未知深链接：不回显 rawId，打开弹层仍可合法切换到可访问环境
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(envKeys.list, [prod])
  const writes: unknown[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method !== 'GET') writes.push([init.method, url, JSON.parse(String(init.body))])
    return Response.json([prod])
  })
  const router = createMemoryRouter(
    [
      {
        path: '*',
        element: (
          <>
            <SessionEnvironmentSelection />
            <EnvSwitcher env={rawId} platform={false} canManage={false} />
          </>
        ),
      },
    ],
    { initialEntries: [`/console/env/${rawId}/assets/hosts`] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  const btn = screen.getByRole('button', { name: '切换环境' })
  expect(btn.textContent).toBe('切换环境')
  expect(btn.textContent).not.toContain(rawId)
  expect(btn.textContent).not.toContain('生产')
  fireEvent.click(btn)
  fireEvent.click(await screen.findByRole('option', { name: /华东生产/ }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/main/assets/hosts'))
  expect(writes).toEqual([['POST', '/api/v1/session/environment', { environmentId: 'main' }]])
})
