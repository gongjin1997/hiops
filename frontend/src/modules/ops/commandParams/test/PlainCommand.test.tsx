import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { Component } from '../../routes'
import L from '../messages.json'

vi.mock('@/domain/Code/Code', () => ({ CodeViewer: () => null }))
const grants = ['ops.record:read', 'ops.command:execute']
const root = '/api/v1/environments/main'
const scripts = ['a', 'b'].map((id) => ({
  id,
  envId: 'main',
  scriptName: 'demo-' + id,
  type: 'shell',
  grade: 'ordinary',
  executeUser: 'runner',
  scriptDesc: '',
  content: '#',
  status: 'approved',
  paramRules: {},
  sha256: id.repeat(64),
}))
const record = {
  id: 'run-demo',
  envId: 'main',
  kind: 'ops_job',
  status: 'succeeded',
  name: '同号结果',
  steps: [],
}
const receipt = { ...record, status: 'pending' }
const accepted = () => Response.json(receipt, { status: 202 })
const invalid = (...fields: string[]) =>
  Response.json(
    {
      error: {
        code: 'VALIDATION_FAILED',
        message: 'unsafe-marker',
        details: { fields: fields.map((field) => ({ field, message: 'unsafe-marker' })) },
      },
    },
    { status: 422 },
  )
const posts: Record<string, unknown>[] = []
const keys: string[] = []
const reads: string[] = []
const click = (name: string) => fireEvent.click(screen.getByText(name))
const run = () => click(msg.ops.commands.submit)
const script = () => screen.getByRole('combobox', { name: msg.ops.commands.script })

function mount(
  reply: () => Response | Promise<Response>,
  check?: (body: unknown) => Response | Promise<Response>,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'main', class: 'staging', name: '区域' }])
  client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions: grants })
  client.setQueryData(authKeys.me, { user: { id: 'member' } })
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const url = new URL(path, 'http://local')
    if (check && init.method === 'POST' && url.pathname === root + '/ops/scripts/precheck')
      return check(JSON.parse(String(init.body)))
    if (init.method === 'POST' && url.pathname === root + '/ops/commands') {
      keys.push(new Headers(init.headers).get('Idempotency-Key') ?? '')
      posts.push(JSON.parse(String(init.body)))
      return reply()
    }
    reads.push(url.pathname)
    if (url.pathname === root + '/ops/scripts') return Response.json({ items: scripts })
    if (url.pathname === root + '/hosts')
      return Response.json({
        items: ['one', 'two'].map((id) => ({
          id,
          hostName: id,
          nodeId: id,
          nodeOnline: true,
        })),
      })
    if (url.pathname === root + '/cmdb/dynamic-groups') return Response.json({ items: [] })
    if (url.pathname === root + '/executions/' + record.id) return Response.json(record)
    throw Error('unexpected request')
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/ops/*', element: <Component /> }], {
    initialEntries: ['/console/env/main/ops/commands?scriptId=a'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return client
}
async function selectHost() {
  await screen.findByText('demo-a (shell)')
  fireEvent.change(screen.getByLabelText('作业名称'), { target: { value: '草稿' } })
  click('选择主机')
  fireEvent.click(await screen.findByRole('checkbox', { name: '选择 one' }))
  click('确定')
  await screen.findByText('更改')
}
async function ready() {
  await selectHost()
  run()
}

beforeEach(() => {
  posts.length = reads.length = keys.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  expect(keys.every(Boolean)).toBe(true)
  expect(document.body.textContent).not.toContain('unsafe-marker')
  expect(
    reads.every((path) =>
      ['/ops/scripts', '/hosts', '/cmdb/dynamic-groups', '/executions/run-demo'].includes(
        path.slice(root.length),
      ),
    ),
  ).toBe(true)
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('预检只发登记编号和主机，换脚本后不显示原预检的迟到结果', async () => {
  let finish!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const check = vi.fn(() => pending)
  mount(accepted, check)
  await selectHost()
  click(msg.ops.commands.precheckRun)
  await waitFor(() => expect(check).toHaveBeenCalledWith({ scriptId: 'a', targetHosts: ['one'] }))
  fireEvent.mouseDown(script())
  fireEvent.click(await screen.findByText('demo-b (shell)'))
  await act(async () => {
    finish(
      Response.json({
        ready: true,
        scriptId: 'a',
        sha256: scripts[0].sha256,
        nodes: [{ hostName: 'one', registered: true }],
      }),
    )
    await pending
  })
  expect(screen.queryByText(msg.ops.commands.precheckReady)).toBeNull()
  expect(screen.getByText(msg.ops.commands.precheckIdle)).toBeTruthy()
  expect(posts).toHaveLength(0)
})

it.each(['正常', '摘要变更', '目标变更'])('预检核对选中的版本和节点 %s', async (mode) => {
  mount(accepted, () =>
    Response.json({
      ready: true,
      scriptId: 'a',
      sha256: mode === '摘要变更' ? scripts[1].sha256 : scripts[0].sha256,
      nodes: [{ hostName: mode === '目标变更' ? 'two' : 'one', registered: true }],
    }),
  )
  await selectHost()
  click(msg.ops.commands.precheckRun)
  await screen.findByText(mode === '正常' ? msg.ops.commands.precheckReady : L.stale)
  expect(posts).toHaveLength(0)
})

it.each([['hosts'], ['scriptId'], ['scriptDigest'], ['unknown']])(
  '仅收到 %s 时只提示对应项，安全处理未映射字段',
  async (key) => {
    mount(() => invalid(key))
    await ready()
    await screen.findByText(
      key === 'hosts' ? L.hostsIssue : key.startsWith('script') ? L.scriptIssue : L.rejected,
    )
    expect(screen.getAllByRole('alert')).toHaveLength(1)
    if (key !== 'unknown')
      expect(document.activeElement).toBe(
        key === 'hosts' ? screen.getByRole('button', { name: '更改' }) : script(),
      )
    expect(screen.getByDisplayValue('草稿')).toBeTruthy()
    expect(posts).toHaveLength(1)
  },
)

it.each([false, true])(
  '双错按页面顺序定位，换脚本保留主机提示，修正后明确重提并读原号，混合未知字段 %s',
  async (mixed) => {
    mount(() =>
      posts.length === 1
        ? invalid('hosts', 'scriptDigest', ...(mixed ? ['unknown'] : []))
        : accepted(),
    )
    await ready()
    await screen.findByText(L.scriptIssue)
    expect(document.activeElement).toBe(script())
    expect(!!screen.queryByText(L.rejected)).toBe(mixed)
    fireEvent.mouseDown(script())
    fireEvent.click(await screen.findByText('demo-b (shell)'))
    expect(screen.queryByText(L.scriptIssue)).toBeNull()
    expect(screen.getByText(L.hostsIssue)).toBeTruthy()
    click('更改')
    for (const host of ['one', 'two'])
      fireEvent.click(await screen.findByRole('checkbox', { name: '选择 ' + host }))
    click('确定')
    expect(screen.queryByText(L.hostsIssue)).toBeNull()
    expect(posts).toHaveLength(1)
    run()
    run()
    await screen.findAllByText(record.name)
    expect(posts).toHaveLength(2)
    expect(posts[1]).toEqual({
      name: '草稿',
      hosts: ['two'],
      scriptId: 'b',
      scriptName: 'demo-b',
      scriptType: 'shell',
      scriptDigest: scripts[1].sha256,
      timeout: 300,
      executeUser: 'runner',
    })
    expect(keys[1]).not.toBe(keys[0])
    expect(reads.filter((path) => path.endsWith(record.id))).toHaveLength(1)
  },
)

it.each([{ envId: 'other' }, { kind: 'template' }, { id: '' }, { status: 'succeeded' }])(
  '普通命令拒绝不匹配的回执 %j，同一请求重试不重复建单',
  async (patch) => {
    mount(() =>
      posts.length === 1 ? Response.json({ ...receipt, ...patch }, { status: 202 }) : accepted(),
    )
    await ready()
    await screen.findByText(L.unknown)
    expect(reads.some((path) => path.endsWith(record.id))).toBe(false)
    run()
    await screen.findAllByText(record.name)
    expect(posts).toHaveLength(2)
    expect(keys[1]).toBe(keys[0])
  },
)

it.each(['撤权', '换人', '移除环境', '迟回拒绝'])('%s 后丢弃旧选择与在途回执', async (kind) => {
  let finish!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const client = mount(() => pending)
  await ready()
  await waitFor(() => expect(posts).toHaveLength(1))
  act(() => {
    if (kind === '撤权')
      client.setQueryData(authKeys.navigation('main'), {
        environmentId: 'main',
        permissions: [grants[1]],
      })
    else if (kind === '移除环境') client.setQueryData(envKeys.list, [{ id: 'other' }])
    else client.setQueryData(authKeys.me, { user: { id: 'new' } })
  })
  await waitFor(() => expect(screen.queryByDisplayValue('草稿')).toBeNull())
  await act(async () => {
    finish(kind === '迟回拒绝' ? invalid('hosts') : accepted())
    await pending
  })
  expect(screen.queryByText('更改')).toBeNull()
  expect(screen.queryByText(L.hostsIssue)).toBeNull()
  expect(reads.some((p) => p.endsWith(record.id))).toBe(false)
  expect(posts).toHaveLength(1)
})

it('服务端拒权收起选择，原提交不能复用', async () => {
  mount(() => Response.json({ error: { message: 'unsafe-marker' } }, { status: 403 }))
  await ready()
  await screen.findByText(L.denied)
  expect(screen.queryByText(msg.ops.commands.submit)).toBeNull()
  expect(screen.queryByText('更改')).toBeNull()
  expect(posts).toHaveLength(1)
})
