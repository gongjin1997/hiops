import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import * as sizing from '@/lib/compat/useElementWidth'
import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { mergeGroupParameters } from '../../parameters'
import { Component } from '../../routes'
import { ConfirmProvider } from '@/kit'

// 运行组启动填参数（页面设计「运行分组」“一键部署”）：合并成员模板版本声明的参数，同名只填一次，注明来自哪些成员。
const access = ['deploy.template:read', 'deploy.record:read', 'deploy.stack:execute']
const step = (key: string, name: string) => ({ key, type: 'startStep', name, config: { kept: 0 } })
type Param = {
  key: string
  label?: string
  type: string
  defaultValue?: string
  required?: boolean
  sensitive?: boolean
}
type Template = {
  id: string
  version: string
  revision: string
  name: string
  readOnly: boolean
  steps: unknown[]
  parameters: Param[]
}
const first: Template = {
  id: 'a',
  version: 'v1',
  revision: 'ra',
  name: '甲模板',
  readOnly: false,
  steps: [step('one', '甲启动')],
  parameters: [
    { key: 'mode', label: '模式', type: 'string' },
    { key: 'flag', label: '开关', type: 'bool', defaultValue: 'false' },
    { key: 'port', label: '端口', type: 'string', defaultValue: '80' },
  ],
}
const second: Template = {
  id: 'b',
  version: 'v2',
  revision: 'rb',
  name: '乙模板',
  readOnly: false,
  steps: [step('two', '乙启动')],
  parameters: [
    { key: ' mode ', type: 'string', defaultValue: 'blue' },
    { key: 'token', label: '令牌', type: 'string', required: true, sensitive: true },
  ],
}
const group = {
  version: 'g1',
  revision: 'gr1',
  id: 'g',
  name: '组合发布',
  members: [
    { key: 'one', templateId: 'a', templateVersion: 'v1' },
    { key: 'two', templateId: 'b', templateVersion: 'v2', dependsOn: ['one'] },
  ],
}
type Request = { method: string; path: string; body: Record<string, unknown> }
const calls: Request[] = []
const writes = () => calls.filter((r) => r.method !== 'GET')
const json = (body: unknown, status = 200) => Response.json(body, { status })

function mount(
  templates: Template[] = [first, second],
  reply?: (r: Request) => Response | undefined,
) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  qc.setQueryData(authKeys.me, { user: { id: 'tester', subjectType: 'user' } })
  qc.setQueryData(envKeys.list, [{ id: 'e', name: '测试区', class: 'staging' }])
  qc.setQueryData(authKeys.navigation('e'), { environmentId: 'e', permissions: access })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    const path = url.pathname.replace('/api/v1/environments/e/deploy', '')
    const request = {
      method: init.method ?? 'GET',
      path,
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
    if (path === '/templates') return json({ items: templates })
    const hit = templates.find((t) => path === `/templates/${t.id}/versions/${t.version}`)
    if (hit) return json(hit)
    return json({ items: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    { initialEntries: ['/console/env/e/apps/run-groups'] },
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
  fireEvent.click(await screen.findByRole('button', { name: '启动执行' }))
  return within((await screen.findByText('运行参数')).closest<HTMLElement>('[role=dialog]')!)
}
const submit = (d: ReturnType<typeof within>) =>
  fireEvent.click(d.getByRole('button', { name: '启动执行' }))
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

it('合并规则与服务端相同：键去空白，必填和敏感取并集，默认取第一个有值的，类型不同记冲突', () => {
  const { params, conflicts } = mergeGroupParameters([
    {
      key: 'one',
      template: {
        parameters: [
          { key: 'a', type: 'string' },
          { key: 'b', type: 'bool', defaultValue: ' ' },
          { key: 'c', type: 'string' },
        ],
      },
    },
    {
      key: 'two',
      template: {
        parameters: [
          { key: ' a ', type: 'string', defaultValue: 'x', required: true },
          { key: 'b', type: 'bool', defaultValue: 'true', sensitive: true },
          { key: 'c', type: 'host', defaultValue: 'h1' },
        ],
      },
    },
    {
      key: 'three',
      template: {
        parameters: [
          { key: 'a', type: 'string', defaultValue: 'y' },
          { key: '', type: 'string' },
        ],
      },
    },
  ])
  expect(
    params.map((p) => [p.key, p.defaultValue, !!p.required, !!p.sensitive, p.members.join()]),
  ).toEqual([
    ['a', 'x', true, false, 'one,two,three'],
    ['b', 'true', false, true, 'one,two'],
    ['c', undefined, false, false, 'one,two'],
  ])
  expect([...conflicts]).toEqual([['c', ['string', 'host']]])
})

it('同名参数只填一次并注明来源，只提交手动填写的值，成功后进入堆栈', async () => {
  const { router } = mount(undefined, (r) =>
    r.method === 'POST' ? json({ id: 'st1' }, 202) : undefined,
  )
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
  expect(writes()[0].path).toBe('/run-groups/g/execute')
  expect(writes()[0].body).toEqual({
    version: 'g1',
    expectedRevision: 'gr1',
    parameters: { token: 's3cret' },
  })
})

it('堆栈名称和服务名称去掉首尾空白后随请求提交；抽屉里不放固定说明的提示条', async () => {
  mount(undefined, (r) => (r.method === 'POST' ? json({ id: 'st1' }, 202) : undefined))
  const d = await openStart()
  expect(d.queryByRole('alert')).toBeNull()
  fireEvent.change(d.getByLabelText('堆栈名称'), { target: { value: ' 十二月发布 ' } })
  fireEvent.change(d.getByLabelText('服务名称'), { target: { value: 'trade' } })
  fireEvent.change(row(d, 'token').getByLabelText('令牌'), { target: { value: 's3cret' } })
  submit(d)
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0].body).toEqual({
    version: 'g1',
    expectedRevision: 'gr1',
    name: '十二月发布',
    serviceName: 'trade',
    parameters: { token: 's3cret' },
  })
})

it('必填参数没填不提交；服务端字段错误挂到对应参数，已填内容保留', async () => {
  mount(undefined, (r) =>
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
  // 参数在编排图下面，1280×720 下打开时看不到：提交后滚到漏填的那一项并聚焦（DESIGN.md「表单」）
  await waitFor(() => expect(document.activeElement).toBe(row(d, 'token').getByLabelText('令牌')))
  fireEvent.change(row(d, 'token').getByLabelText('令牌'), { target: { value: 'bad' } })
  fireEvent.change(row(d, 'mode').getByDisplayValue('blue'), { target: { value: 'green' } })
  submit(d)
  expect(await row(d, 'token').findByText('令牌格式不对')).toBeTruthy()
  await waitFor(() => expect(document.activeElement).toBe(row(d, 'token').getByLabelText('令牌')))
  expect(writes()).toHaveLength(1)
  expect(writes()[0].body).toEqual({
    version: 'g1',
    expectedRevision: 'gr1',
    parameters: { token: 'bad', mode: 'green' },
  })
  expect(row(d, 'mode').getByDisplayValue('green')).toBeTruthy()
})

it('成员模板对同名参数声明了不同类型时标出冲突，不能启动', async () => {
  const clash = { ...second, parameters: [...second.parameters, { key: 'port', type: 'bool' }] }
  mount([first, clash])
  const d = await openStart()
  expect(row(d, 'port').getByText(/文本与开关/)).toBeTruthy()
  fireEvent.change(row(d, 'token').getByLabelText('令牌'), { target: { value: 's3cret' } })
  submit(d)
  expect(await screen.findByText('有参数在成员模板里类型不一致，不能启动')).toBeTruthy()
  expect(writes()).toHaveLength(0)
})

it('同一模板版本只加载一次，并给每个实际使用它的成员绑定参数', async () => {
  mount(undefined, (r) =>
    r.path === '/run-groups/g'
      ? json({
          ...group,
          members: [group.members[0], { ...group.members[0], key: 'again', dependsOn: ['one'] }],
        })
      : undefined,
  )
  const d = await openStart()
  expect(row(d, 'port').getByText('来自 one、again')).toBeTruthy()
  expect(calls.filter((r) => r.path.startsWith('/templates/')).map((r) => r.path)).toEqual([
    '/templates/a/versions/v1',
  ])
})

it.each([
  { ...group.members[1], templateVersion: '' },
  { ...group.members[1], dependsOn: ['gone'] },
])('运行组有缺失版本或无效依赖时禁止启动 %#', async (member) => {
  mount(undefined, (r) =>
    r.path === '/run-groups/g'
      ? json({ ...group, members: [group.members[0], member] })
      : undefined,
  )
  fireEvent.click(await screen.findByRole('button', { name: '启动执行' }))
  const notice = await screen.findByText(/不能启动/)
  const d = within(notice.closest<HTMLElement>('[role=dialog]')!)
  expect(d.queryByText('运行参数')).toBeNull()
  expect(d.queryByRole('button', { name: '启动执行' })).toBeNull()
  expect(writes()).toEqual([])
})

it('窄抽屉默认并排显示两个运行组成员，手动放大仍可用', async () => {
  vi.spyOn(sizing, 'useElementWidth').mockReturnValue(340)
  mount()
  const d = await openStart()
  const graph = d.getByRole('img', { name: /运行组编排图/ })
  const size = () => parseFloat(graph.style.width)
  expect(size()).toBeLessThanOrEqual(338)
  expect(size()).toBeGreaterThanOrEqual(288)
  expect(d.getByText('100%')).toBeTruthy()
  const before = size()
  fireEvent.click(d.getByRole('button', { name: '放大' }))
  expect(size()).toBeGreaterThan(before)
  expect(d.getByText('110%')).toBeTruthy()
})
