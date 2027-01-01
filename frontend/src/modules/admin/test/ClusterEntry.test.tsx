import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import KC from '@/domain/Cluster/messages.json'
import { Component } from '../routes'
import { ConfirmProvider } from '@/kit'
import { WithCrumbs } from '@/testing/crumbs'

const K = msg.admin.env.k8s
const C = msg.admin.common
const read = 'env.settings:read',
  write = 'env.settings:write'
const nav = (environmentId: string, permissions = [read, write]) => ({
  environmentId,
  permissions,
  envPermissions: permissions,
  platformPermissions: [],
  items: [],
})
const actor = (id = 'first') => ({ user: { id, subjectType: 'user', isAdmin: false } })
const route = (id: string) => '/console/admin/environments/' + id + '/k8s'
const target = (id: string) => '/api/v1/environments/' + id + '/integrations/k8s_cluster'
const view = (scope: string, namespace = 'draft-' + scope) => ({
  scope,
  kind: 'k8s_cluster',
  source: 'environment',
  status: 'configured_untested',
  enabled: true,
  configured: true,
  hasCredentials: true,
  updatedAt: '2026-12-16T09:00:00Z',
  config: { namespace },
})
const fail = (status: number) => Response.json({ error: { message: 'private-error' } }, { status })
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
type Call = {
  path: string
  method: string
  condition?: string | null
  signal?: AbortSignal | null
  env?: string | null
  body?: unknown
}
const calls: Call[] = []
const clusters = () => calls.filter((c) => c.path.endsWith('/k8s_cluster'))
const writes = () => calls.filter((c) => c.method !== 'GET')
function pending() {
  let reply!: (v: Response) => void
  const promise = new Promise<Response>((resolve) => {
    reply = resolve
  })
  return { promise, reply }
}

function mount(
  respond?: (c: Call) => Response | Promise<Response> | undefined,
  start = route('b'),
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, actor())
  client.setQueryData(envKeys.list, [
    { id: 'a', name: '甲区' },
    { id: 'b', name: '乙区' },
  ])
  client.setQueryData(authKeys.navigation('a'), nav('a'))
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const u = new URL(path, 'http://localhost')
    const call = {
      path: u.pathname,
      method: init.method!,
      condition: new Headers(init.headers).get('If-None-Match'),
      signal: init.signal,
      env: u.searchParams.get('environment'),
      body: init.body && JSON.parse(String(init.body)),
    }
    calls.push(call)
    const custom = respond?.(call)
    if (custom) return custom
    if (u.pathname === '/api/v1/me/navigation') return Response.json(nav(call.env!))
    if (call.method === 'GET' && [target('a'), target('b')].includes(u.pathname))
      return Response.json(view(u.pathname.split('/')[4]))
    return fail(404)
  })
  const router = createMemoryRouter([{ path: '/console/admin/*', element: <Component /> }], {
    initialEntries: [start],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <WithCrumbs>
            <RouterProvider router={router} />
          </WithCrumbs>
        </ConfirmProvider>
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
  setUnauthenticatedHandler(null)
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  for (const c of calls) {
    expect(['/api/v1/me/navigation', target('a'), target('b')]).toContain(c.path)
    expect(['GET', 'PUT']).toContain(c.method)
  }
  expect(document.body.textContent).not.toContain('private-error')
})

it('首次登记不能覆盖他人已保存的集群，冲突后重新读取', async () => {
  mount((c) => {
    if (c.method === 'PUT') return fail(412)
    if (c.path === target('b') && !writes().length)
      return Response.json({
        ...view('b'),
        source: 'unconfigured',
        configured: false,
        hasCredentials: false,
        config: {},
        enabled: false,
      })
  })
  fireEvent.change(await screen.findByLabelText(K.kubeconfigLabel), {
    target: { value: 'cluster-draft' },
  })
  await click(C.save)
  await screen.findByText(KC.exists)
  expect(writes()).toHaveLength(1)
  expect(writes()[0].condition).toBe('*')
  await click(msg.common.retry)
  await screen.findByDisplayValue('draft-b')
  expect(writes()).toHaveLength(1)
  expect(screen.queryByDisplayValue('cluster-draft')).toBeNull()
})

it('从第二环境直达，只读目标配置，取消无请求，保存后按原环境重读', async () => {
  mount((c) => {
    if (c.method === 'PUT' || writes().length) return Response.json(view('b', 'next'))
  })
  const field = await screen.findByDisplayValue('draft-b')
  expect(screen.getByText('乙区')).toBeTruthy()
  expect(calls[0].env).toBe('b')
  fireEvent.change(field, { target: { value: 'discard' } })
  await click(KC.cancel)
  expect(writes()).toHaveLength(0)
  fireEvent.change(await screen.findByDisplayValue('draft-b'), { target: { value: 'next' } })
  expect(
    screen.getByText('从提交清单后开始计时。服务或模板步骤的等待时间更短时，以较短的为准。'),
  ).toBeTruthy()
  const limit = screen.getByDisplayValue('600')
  fireEvent.change(limit, { target: { value: '15' } })
  fireEvent.blur(limit)
  await click(C.save)
  await screen.findByText(K.saved)
  await screen.findByDisplayValue('next')
  expect(clusters().map((c) => [c.path, c.method])).toEqual([
    [target('b'), 'GET'],
    [target('b'), 'PUT'],
    [target('b'), 'GET'],
  ])
  expect(writes()[0].body).toMatchObject({
    config: { namespace: 'next', rolloutTimeoutSeconds: 15 },
  })
  expect(writes()[0].body).not.toHaveProperty('credentials')
  expect(writes()[0].condition).toBeNull()
})

it.each([nav('a'), nav('b', []), nav('b', [write]), { ...nav('b'), envPermissions: [] }])(
  '错属或未获目标读取权限时，即使首环境能写也不读集群 %#',
  async (permissions) => {
    mount(() => Response.json(permissions))
    await screen.findByText(KC.denied)
    expect(clusters()).toHaveLength(0)
  },
)

it('有读权但缺写权时只看摘要，不从环境名称、首环境或平台权限推断写权', async () => {
  mount((c) => (c.env ? Response.json({ ...nav('b'), envPermissions: [read] }) : undefined))
  await screen.findByText('已配置未测试')
  expect(document.querySelector('form')).toBeNull()
  expect(screen.queryByDisplayValue('draft-b')).toBeNull()
  expect(clusters()).toHaveLength(1)
})

it('相邻分区仍按平台权限拦截', async () => {
  mount(undefined, '/console/admin/environments/b/registry')
  await screen.findByText(msg.shell.states.forbiddenPageTitle)
  expect(calls).toHaveLength(0)
})

it.each(['主体', '环境', '降权', '撤权'])('配置迟回时切换%s，不能恢复旧表单', async (change) => {
  const slow = pending()
  const { client, router } = mount((c) =>
    c.path === target('b') && clusters().length === 1
      ? slow.promise
      : c.path === target('b')
        ? Response.json(view('b', 'new-owner'))
        : undefined,
  )
  await waitFor(() => expect(clusters()).toHaveLength(1))
  const first = clusters()[0]
  if (change === '主体')
    act(() => {
      client.setQueryData(authKeys.me, actor('other'))
    })
  else if (change === '环境') await act(() => router.navigate(route('a')))
  else
    act(() => {
      client.setQueryData(authKeys.navigation('b'), nav('b', change === '降权' ? [read] : []))
    })
  await waitFor(() => expect(first.signal?.aborted).toBe(true))
  await act(async () => {
    slow.reply(Response.json(view('b')))
    await slow.promise
  })
  expect(screen.queryByDisplayValue('draft-b')).toBeNull()
  if (change === '环境' || change === '主体')
    await screen.findByDisplayValue(change === '环境' ? 'draft-a' : 'new-owner')
  else {
    await screen.findByText(change === '降权' ? '已配置未测试' : KC.denied)
    expect(document.querySelector('form')).toBeNull()
  }
  expect(writes()).toHaveLength(0)
})

it.each(['换人', '降权', '离开'])(
  '保存中%s，不重发、不显示旧成功、不因迟到的 401 跳转',
  async (change) => {
    const slow = pending()
    const redirect = vi.fn()
    const { client, router } = mount((c) => (c.method === 'PUT' ? slow.promise : undefined))
    setUnauthenticatedHandler(redirect)
    await screen.findByDisplayValue('draft-b')
    await click(C.save)
    await waitFor(() => expect(writes()).toHaveLength(1))
    if (change === '换人')
      act(() => {
        client.setQueryData(authKeys.me, actor('other'))
      })
    else if (change === '离开') await act(() => router.navigate(route('a')))
    else
      act(() => {
        client.setQueryData(authKeys.navigation('b'), nav('b', [read]))
      })
    await waitFor(() => expect(writes()[0].signal?.aborted).toBe(true))
    await act(async () => {
      slow.reply(change === '离开' ? fail(401) : Response.json(view('b')))
      await slow.promise
    })
    expect(redirect).not.toHaveBeenCalled()
    expect(screen.queryByText(K.saved)).toBeNull()
    expect(writes()).toHaveLength(1)
    // 换人、降权、离开后重新读取配置是异步的，等它发出再数，不按渲染时机碰运气
    await waitFor(() => expect(clusters()).toHaveLength(3))
  },
)

it.each(['scope', 'kind', 'source'])('读取 %s 错属时不显示内容，重试只查原目标', async (key) => {
  mount((c) =>
    c.path === target('b') && clusters().length === 1
      ? Response.json({ ...view('b'), [key]: 'wrong' })
      : undefined,
  )
  await screen.findByRole('alert')
  expect(document.querySelector('form')).toBeNull()
  await click(msg.common.retry)
  await screen.findByDisplayValue('draft-b')
  expect(writes()).toHaveLength(0)
})

it.each(['错属', '重读错属', '撤权', '读回已变'])('保存%s时不报成功', async (reason) => {
  mount((c) => {
    if (c.method === 'PUT')
      return reason === '撤权' ? fail(403) : Response.json(view(reason === '错属' ? 'a' : 'b'))
    if (writes().length)
      return Response.json(reason === '重读错属' ? view('a') : view('b', 'replaced'))
  })
  await screen.findByDisplayValue('draft-b')
  await click(C.save)
  await screen.findByText(reason === '撤权' ? KC.denied : KC.unconfirmed)
  expect(document.querySelector('form')).toBeNull()
  expect(screen.queryByText(K.saved)).toBeNull()
  expect(writes()).toHaveLength(1)
  expect(clusters()).toHaveLength(reason === '重读错属' || reason === '读回已变' ? 3 : 2)
})

it('校验失败不回显服务端内容，保留草稿可修正后再保存', async () => {
  mount((c) =>
    c.method === 'PUT' && writes().length === 1
      ? fail(422)
      : writes().length
        ? Response.json(view('b', 'fixed'))
        : undefined,
  )
  const field = await screen.findByDisplayValue('draft-b')
  fireEvent.change(field, { target: { value: 'invalid' } })
  await click(C.save)
  await screen.findByText(KC.operationFailed)
  expect(document.body.innerHTML).not.toContain('private-error')
  fireEvent.change(await screen.findByDisplayValue('invalid'), { target: { value: 'fixed' } })
  await click(C.save)
  await screen.findByText(K.saved)
  expect(writes()).toHaveLength(2)
})

it('入口尚在核权时撤权，先发后回的管理级声明不能重开表单', async () => {
  const slow = pending()
  const { client } = mount((c) => (c.env ? slow.promise : undefined))
  await waitFor(() => expect(calls[0]?.env).toBe('b'))
  act(() => {
    client.setQueryData(authKeys.navigation('b'), nav('b', []))
  })
  await act(async () => {
    slow.reply(Response.json(nav('b')))
    await slow.promise
  })
  await screen.findByText(KC.denied)
  expect(clusters()).toHaveLength(0)
})
