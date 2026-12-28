import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { CheckDefinition } from '../api'
import { ChecksPage } from '../pages/ChecksPage'
import { ConfirmProvider } from '@/kit'

const root = '/api/v1/environments/a'
const checks = root + '/checks'
const url = 'http://127.0.0.1/health'

function mount(
  scope: Pick<CheckDefinition, 'scopeType' | 'scopeId' | 'stage'>,
  catalogProduct?: string,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(envKeys.list, [{ id: 'a' }])
  client.setQueryData(authKeys.navigation('a'), {
    permissions: [
      'observe.metric:read',
      'observe.check:write',
      ...(catalogProduct ? ['delivery.project:read'] : []),
    ],
  })
  const original = {
    ...scope,
    id: 'rule/1',
    envId: 'a',
    name: '已有检查',
    checkType: 'http',
    executor: 'platform',
    status: 'active',
    config: { method: 'GET', url },
    startupDelaySeconds: 7,
    consecutiveFailures: 1,
  }
  const items = [original]
  const writes: { method?: string; path: string; body: Record<string, unknown> }[] = []
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    if (init.method === 'GET') {
      if (catalogProduct) {
        const version = { id: 'v-1', name: '测试版本', product: 'demo', version: 'v1' }
        if (path.startsWith(root + '/product-versions/candidates?'))
          return Response.json({ items: [version] })
        if (path === '/api/v1/system/product-versions/v-1')
          return Response.json({
            ...version,
            product: catalogProduct,
            services: [
              {
                name: 'api-service',
                checks: [{ kind: 'http', execution: 'node', name: '启动就绪', target: '/health' }],
              },
            ],
          })
      }
      if (path === checks) return Response.json({ items })
      if (path === root + '/notification-options?purpose=alert') {
        return Response.json({
          items: [{ id: 'duty', name: '值班组', kind: 'webhook', enabled: true, available: true }],
        })
      }
      throw new Error(path)
    }
    const body = JSON.parse(String(init.body))
    writes.push({ method: init.method, path, body })
    if (init.method === 'POST') items.push({ ...body, envId: 'a', id: 'new' })
    else items[0] = { ...body, envId: 'a', id: original.id }
    return Response.json(items.at(-1), { status: init.method === 'POST' ? 201 : 200 })
  })
  const router = createMemoryRouter([{ path: '/:env', element: <ChecksPage /> }], {
    initialEntries: ['/a'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return writes
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('独立新建按周期检查提交，列表已有服务归属不会带入', async () => {
  const writes = mount({ scopeType: 'service', scopeId: 'orders', stage: 'start' })
  await screen.findByText('已有检查')
  expect(screen.queryByText('交付检查')).toBeNull()
  fireEvent.click(screen.getByText('新建检查'))
  const drawer = within(await screen.findByRole('dialog'))
  fireEvent.change(drawer.getByLabelText(/检查名称/), { target: { value: '独立检查' } })
  fireEvent.change(drawer.getByLabelText(/请求地址/), { target: { value: url } })
  fireEvent.click(drawer.getByText('创建'))
  await screen.findByText('独立检查')
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({
    method: 'POST',
    path: checks,
    body: { scopeType: 'periodic', name: '独立检查' },
  })
  expect(writes[0].body).not.toHaveProperty('scopeId')
  expect(writes[0].body).not.toHaveProperty('stage')
})

it.each([
  { scopeType: 'service', scopeId: 'orders', stage: 'start' },
  { scopeType: 'stack', scopeId: 'blue', stage: 'test' },
  { scopeType: 'periodic', scopeId: 'probe', stage: 'daily' },
  { scopeType: 'periodic' },
] as const)('编辑 $scopeType 检查保留归属和阶段，不写通知绑定', async (scope) => {
  const writes = mount(scope)
  fireEvent.click(await screen.findByRole('button', { name: '更多' }))
  fireEvent.click(await screen.findByText('编辑'))
  const drawer = within(await screen.findByRole('dialog'))
  fireEvent.change(drawer.getByLabelText(/检查名称/), { target: { value: '变更名称' } })
  fireEvent.click(drawer.getByText('保存'))
  await screen.findByText('变更名称')
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({
    method: 'PUT',
    path: checks + '/rule%2F1',
    body: { ...scope, name: '变更名称', startupDelaySeconds: 7 },
  })
  for (const key of [
    'scopeId',
    'stage',
    'id',
    'consecutiveFailures',
    'channelIds',
    'events',
    'revision',
  ]) {
    if (!(key in scope)) expect(writes[0].body).not.toHaveProperty(key)
  }
})

it.each(['demo', 'other'])('服务目录只读，详情产品为 %s 时与所选版本核对', async (product) => {
  const writes = mount({ scopeType: 'periodic' }, product)
  fireEvent.click(await screen.findByText('交付检查'))
  const drawer = within(await screen.findByRole('dialog'))
  fireEvent.mouseDown(drawer.getByLabelText('产品版本'))
  fireEvent.click(await screen.findByText('demo · v1 (测试版本)'))
  if (product === 'demo') {
    expect(await drawer.findByText('启动就绪')).toBeTruthy()
    expect(drawer.getByText('api-service')).toBeTruthy()
  } else {
    expect(await drawer.findByText(/产品版本已变化/)).toBeTruthy()
    expect(drawer.queryByText('启动就绪')).toBeNull()
  }
  expect(drawer.getByRole('link').getAttribute('href')).toBe(
    '/console/env/a/delivery/service-catalog',
  )
  expect(drawer.queryByText(/试运行|编辑|删除/)).toBeNull()
  expect(writes).toHaveLength(0)
})
