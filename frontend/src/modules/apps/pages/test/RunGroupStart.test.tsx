import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import * as sizing from '@/lib/compat/useElementWidth'
import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../../routes'
import { ConfirmProvider } from '@/kit'

const access = ['deploy.template:read', 'deploy.record:read', 'deploy.stack:execute']
const members = [
  { key: 'one', templateId: 'a', templateVersion: 'v1' },
  { key: 'two', templateId: 'b', templateVersion: 'v2', dependsOn: ['one'] },
]
const deployment = {
  revision: 'compiled',
  members: members.map((m) => ({
    ...m,
    templateName: m.templateId,
    templateRevision: 'r' + m.templateId,
  })),
  steps: [
    { key: 'one:one', type: 'startStep', name: '甲启动', disable: false },
    { key: 'two:two', type: 'startStep', name: '乙启动', dependsOn: ['one:one'], disable: false },
  ],
  parameters: [
    { key: 'mode', label: '模式', type: 'string', defaultValue: 'blue' },
    { key: 'flag', label: '开关', type: 'bool', defaultValue: 'false' },
    { key: 'port', label: '端口', type: 'string', defaultValue: '80' },
    { key: 'token', label: '令牌', type: 'string', required: true, sensitive: true },
  ],
  parameterMembers: { mode: ['one', 'two'], flag: ['one'], port: ['one'], token: ['two'] },
}
const group = { id: 'g', name: '组合发布', revision: 'gr1', version: 'g1', members, deployment }
const target = {
  templateKind: 'group',
  templateId: 'g',
  templateVersion: 'g1',
  templateRevision: 'compiled',
}
type Request = { method: string; search: string; path: string; body: Record<string, unknown> }
const calls: Request[] = []
const writes = () => calls.filter((r) => r.method !== 'GET')
const json = (body: unknown, status = 200) => Response.json(body, { status })

function mount(reply?: (r: Request) => Response | undefined, config = false) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  qc.setQueryData(authKeys.me, { user: { id: 'tester', subjectType: 'user' } })
  qc.setQueryData(envKeys.list, [{ id: 'e', name: '测试区', class: 'staging' }])
  qc.setQueryData(authKeys.navigation('e'), {
    environmentId: 'e',
    permissions: config ? [...access, 'config.item:read'] : access,
  })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    const path = url.pathname.replace('/api/v1/environments/e/deploy', '')
    const request = {
      method: init.method ?? 'GET',
      path,
      search: url.search,
      body: JSON.parse(String(init.body ?? '{}')),
    }
    calls.push(request)
    const handled = reply?.(request)
    if (handled) return handled
    if (request.method !== 'GET') return json({ error: { message: '未预期的写入' } }, 500)
    if (path === '/run-groups') {
      const { id, name, version, revision } = group
      return json({ items: [{ id, name, version, revision, memberCount: group.members.length }] })
    }
    if (path === '/run-groups/g') return json(group)
    if (path === '/run-groups/g/versions')
      return json({
        currentVersion: 'g1',
        items: [
          { version: 'g1', current: true },
          { version: 'g0', current: false },
        ],
      })
    if (path === '/step-types')
      return json({
        items: [{ type: 'startStep', displayName: '开始', available: true, inputFields: [] }],
      })
    return json({ items: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    { initialEntries: ['/console/env/e/apps/templates/groups'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={qc}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { router }
}

async function openStart() {
  fireEvent.click(await screen.findByRole('button', { name: '部署' }))
  await screen.findByRole('group', { name: 'mode' })
  return within(document.body)
}
const submit = (d: ReturnType<typeof within>) =>
  fireEvent.click(d.getByRole('button', { name: '开始部署' }))
const row = (d: ReturnType<typeof within>, key: string) =>
  within(d.getByRole('group', { name: key }))

beforeEach(() => {
  calls.length = 0
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('同名参数只填一次并注明来源，只提交手动填写的值，成功后进入堆栈', async () => {
  const { router } = mount((r) => (r.method === 'POST' ? json({ id: 'st1' }, 202) : undefined))
  const d = await openStart()
  expect(d.getAllByRole('group', { name: 'mode' })).toHaveLength(1)
  expect(row(d, 'mode').getByText('来自 one、two')).toBeTruthy()
  expect(row(d, 'token').getByText('来自 two')).toBeTruthy()
  expect(row(d, 'mode').getByDisplayValue('blue')).toBeTruthy()
  fireEvent.change(row(d, 'token').getByLabelText('令牌'), { target: { value: 's3cret' } })
  submit(d)
  await waitFor(() =>
    expect(router.state.location.pathname).toBe('/console/env/e/apps/records/stacks/st1'),
  )
  expect(writes()).toHaveLength(1)
  expect(writes()[0].path).toBe('/stacks')
  expect(calls.some((r) => r.path.startsWith('/templates/'))).toBe(false)
  expect(writes()[0].body).toEqual({
    ...target,
    name: expect.any(String),
    parameters: { token: 's3cret' },
  })
})

it('部署名称和服务名称去掉首尾空白后随请求提交', async () => {
  mount((r) => (r.method === 'POST' ? json({ id: 'st1' }, 202) : undefined))
  const d = await openStart()
  fireEvent.change(d.getByLabelText('部署名称'), { target: { value: ' 十二月发布 ' } })
  fireEvent.change(d.getByLabelText('关联服务名称'), { target: { value: 'trade' } })
  fireEvent.change(row(d, 'token').getByLabelText('令牌'), { target: { value: 's3cret' } })
  submit(d)
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0].body).toEqual({
    ...target,
    name: '十二月发布',
    serviceName: 'trade',
    parameters: { token: 's3cret' },
  })
})

it('必填参数没填不提交；服务端字段错误挂到对应参数，已填内容保留', async () => {
  mount((r) =>
    r.method === 'POST'
      ? json(
          {
            error: {
              message: '参数校验失败',
              details: { fields: [{ field: 'parameters.token', message: '令牌格式不对' }] },
            },
          },
          422,
        )
      : undefined,
  )
  const d = await openStart()
  submit(d)
  expect(await row(d, 'token').findByText('请为此必填参数设置值')).toBeTruthy()
  expect(writes()).toHaveLength(0)
  await waitFor(() => expect(document.activeElement).toBe(row(d, 'token').getByLabelText('令牌')))
  fireEvent.change(row(d, 'token').getByLabelText('令牌'), { target: { value: 'bad' } })
  fireEvent.change(row(d, 'mode').getByDisplayValue('blue'), { target: { value: 'green' } })
  submit(d)
  expect(await row(d, 'token').findByText('令牌格式不对')).toBeTruthy()
  await waitFor(() => expect(document.activeElement).toBe(row(d, 'token').getByLabelText('令牌')))
  expect(writes()).toHaveLength(1)
  expect(writes()[0].body).toEqual({
    ...target,
    name: expect.any(String),
    parameters: { token: 'bad', mode: 'green' },
  })
  expect(row(d, 'mode').getByDisplayValue('green')).toBeTruthy()
})

it('用服务端解析的冲突阻止启动，不再逐个拉取模板自行推断', async () => {
  const issues = ['成员对参数 port 的类型声明不一致']
  mount((r) =>
    r.path === '/run-groups/g'
      ? json({ ...group, deployment: { ...deployment, issues } })
      : undefined,
  )
  const d = await openStart()
  expect(d.getByText(issues[0])).toBeTruthy()
  expect((d.getByRole('button', { name: '开始部署' }) as HTMLButtonElement).disabled).toBe(true)
  expect(writes()).toEqual([])
})

it('历史版本使用该版成员、参数和部署修订', async () => {
  const old = {
    ...group,
    version: 'g0',
    members: members.slice(0, 1),
    deployment: {
      ...deployment,
      revision: 'earlier',
      steps: deployment.steps.slice(0, 1),
      members: deployment.members.slice(0, 1),
      parameters: deployment.parameters.slice(0, 1),
      parameterMembers: { mode: ['one'] },
    },
  }
  mount((r) =>
    r.method === 'POST'
      ? json({ id: 'st1' }, 202)
      : r.path === '/run-groups/g' && r.search === '?version=g0'
        ? json(old)
        : undefined,
  )
  const d = await openStart()
  expect(row(d, 'token')).toBeTruthy()
  fireEvent.mouseDown(d.getByRole('combobox', { name: '选择模板版本' }))
  fireEvent.click(await screen.findByText('g0', { selector: "[role='option'] *" }))
  expect(await d.findByText('来自 one')).toBeTruthy()
  expect(d.queryByRole('group', { name: 'token' })).toBeNull()
  submit(d)
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0]).toMatchObject({
    method: 'POST',
    path: '/stacks',
    body: { ...target, templateVersion: 'g0', templateRevision: 'earlier' },
  })
})

it.each([undefined, { ...deployment, members: deployment.members.slice(0, 1) }])(
  '未读到完整执行计划时禁止启动 %#',
  async (incomplete) => {
    mount((r) =>
      r.path === '/run-groups/g' ? json({ ...group, deployment: incomplete }) : undefined,
    )
    fireEvent.click(await screen.findByRole('button', { name: '部署' }))
    expect(await screen.findByText(/没有读到这个组合模板的完整成员/)).toBeTruthy()
    expect((screen.getByRole('button', { name: '开始部署' }) as HTMLButtonElement).disabled).toBe(
      true,
    )
    expect(writes()).toEqual([])
  },
)

it('同一份声明可选环境参数，预览只传手填键，提交仅传手填值和来源修订', async () => {
  mount((r) => {
    if (r.path === '/stacks/parameter-preview')
      return json({
        templateRevision: 'compiled',
        parameterSourceRevision: 'source-r',
        items: deployment.parameters.map((p) => ({
          key: p.key,
          type: p.type,
          source: p.key === 'token' ? 'manual' : p.key === 'mode' ? 'environment' : 'default',
          value: p.key === 'mode' ? 'green' : p.defaultValue,
          missing: p.key === 'token' && !(r.body.manualKeys as string[]).includes('token'),
        })),
      })
    if (r.path === '/stacks' && r.method === 'POST') return json({ id: 'st1' }, 202)
  }, true)
  const d = await openStart()
  expect(await row(d, 'mode').findByDisplayValue('green')).toBeTruthy()
  fireEvent.change(row(d, 'token').getByLabelText('令牌'), { target: { value: 'test-manual' } })
  await waitFor(() =>
    expect((d.getByRole('button', { name: '开始部署' }) as HTMLButtonElement).disabled).toBe(false),
  )
  const last = writes()[writes().length - 1]
  expect(last).toMatchObject({
    path: '/stacks/parameter-preview',
    body: { ...target, manualKeys: ['token'] },
  })
  expect(JSON.stringify(writes())).not.toContain('test-manual')
  submit(d)
  await waitFor(() =>
    expect(writes()[writes().length - 1]).toMatchObject({
      path: '/stacks',
      body: {
        ...target,
        parameterSourceRevision: 'source-r',
        parameters: { token: 'test-manual' },
      },
    }),
  )
})

it('窄屏默认并排显示两个组合模板成员，手动放大仍可用', async () => {
  vi.spyOn(sizing, 'useElementWidth').mockReturnValue(340)
  mount()
  const d = await openStart()
  const graph = d.getByRole('img', { name: /组合模板编排图/ })
  const size = () => parseFloat(graph.style.width)
  expect(size()).toBeLessThanOrEqual(338)
  expect(size()).toBeGreaterThanOrEqual(288)
  expect(d.getByText('100%')).toBeTruthy()
  const before = size()
  fireEvent.click(d.getByRole('button', { name: '放大' }))
  expect(size()).toBeGreaterThan(before)
  expect(d.getByText('110%')).toBeTruthy()
})

it('成员原版本发生变化时先刷新，保留相同定义上的输入再确认启动', async () => {
  let current = group
  mount((r) => {
    if (r.path === '/run-groups/g') return json(current)
    if (r.path === '/stacks' && r.method === 'POST') {
      if (r.body.templateRevision === 'new') return json({ id: 'new-id' }, 202)
      current = { ...group, deployment: { ...deployment, revision: 'new' } }
      return json({ error: { message: '模板已变更' } }, 409)
    }
  })
  const d = await openStart()
  fireEvent.change(row(d, 'token').getByLabelText('令牌'), { target: { value: 'manual' } })
  submit(d)
  expect(await d.findByText(/配置或模板已经变化/)).toBeTruthy()
  expect((d.getByRole('button', { name: '开始部署' }) as HTMLButtonElement).disabled).toBe(true)
  fireEvent.click(d.getByRole('button', { name: '刷新参数' }))
  await waitFor(() =>
    expect((d.getByRole('button', { name: '开始部署' }) as HTMLButtonElement).disabled).toBe(false),
  )
  submit(d)
  await waitFor(() =>
    expect(writes()[1]).toMatchObject({
      path: '/stacks',
      body: { ...target, templateRevision: 'new', parameters: { token: 'manual' } },
    }),
  )
})
