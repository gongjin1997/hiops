import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../../../routes'
import { parseTemplate } from '../parse'
import L from '../messages.json'
import V from '../../messages.json'
import { ConfirmProvider } from '@/kit'

const tpl = '/deploy/templates/t'
const page = '/console/env/a/apps/templates/t'
const path = '/api/v1/environments/a' + tpl
const read = 'deploy.template:read'
const write = 'deploy.template:write'
const steps = [
  { key: 'prep', type: 'startStep', name: '第一步' },
  { key: 'later', type: 'startStep', name: '第二步', dependsOn: ['prep'] },
]
const parameters = [
  { key: 'flag', type: 'bool', defaultValue: 'false' },
  { key: 'nodes', type: 'host', required: true },
]
const source = {
  formatVersion: 2,
  template: {
    id: 'source',
    name: '不同名称',
    revision: 'source-rev',
    createdBy: 'foreign',
    sourceVersionId: 'other',
    readOnly: false,
    version: 'v2',
    steps,
    parameters,
    description: '新内容',
  },
}
const target = {
  id: 't',
  version: 'v1',
  name: '模板甲',
  description: '原内容',
  steps: steps.slice(0, 1),
  parameters: [{ key: 'first', type: 'string', defaultValue: 'old' }],
  revision: 'rev-old',
  readOnly: false,
}
const saved = {
  ...target,
  version: 'v2',
  revision: 'rev-new',
  description: '新内容',
  steps,
  parameters,
}
const json = (v: unknown, status = 200) => Response.json(v, { status })
const nav = (permissions = [read, write]) => ({ environmentId: 'a', permissions })
const deny = (status: number, message = 'private-marker') => json({ error: { message } }, status)

function mount(
  opts: {
    permissions?: string[]
    record?: object
    post?: (n: number) => Response | Promise<Response>
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(envKeys.list, [{ id: 'a', appId: 'app' }])
  client.setQueryData(authKeys.navigation('a'), nav(opts.permissions))
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  const calls: string[] = []
  const writes: { path: string; body: unknown; intent: string | null }[] = []
  const original = { ...target, ...opts.record }
  let created = false
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const u = new URL(url, 'http://local')
    const call = init.method + ' ' + u.pathname
    calls.push(call)
    if (init.method !== 'GET') {
      writes.push({
        path: call,
        body: JSON.parse(String(init.body)),
        intent: new Headers(init.headers).get('Idempotency-Key'),
      })
      if (init.method !== 'POST' || u.pathname !== path + '/versions') return deny(405)
      if (opts.post) return opts.post(writes.length)
      created = true
      return json(saved, 201)
    }
    const head = created ? saved : original
    if (u.pathname === path + '/versions')
      return json({
        templateId: 't',
        currentVersion: head.version,
        revision: head.revision,
        items: (created ? [saved, original] : [original]).map((r) => ({
          ...r,
          runGroups: [],
          current: r.version === head.version,
        })),
      })
    if (u.pathname === path + '/versions/v2' && created) return json(saved)
    if (u.pathname === path + '/versions/v1') return json(original)
    if (u.pathname === path) return json(head)
    if (u.pathname === path + '/stack-ops')
      return json({
        templateId: 't',
        templateVersion: u.searchParams.get('version'),
        commands: [],
        statusChecks: [],
      })
    if (u.pathname.endsWith('/step-types'))
      return json({ items: [{ type: 'startStep', inputFields: [], available: true }] })
    return json({ items: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    { initialEntries: [page + '/edit'] },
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
  return { client, router, calls, writes }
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
const versionTab = async () => {
  // 冷启动时先等编辑器读取详情和版本列表。判断没有导入按钮前也要确认表格已呈现。
  await screen.findByDisplayValue(target.name, {}, { timeout: 5_000 })
  fireEvent.click(await screen.findByRole('tab', { name: /^版本/ }))
  await within(await screen.findByRole('table')).findByText(target.version)
}
const panel = () => within(screen.getByRole('dialog'))
const submit = () => fireEvent.click(panel().getByRole('button', { name: L.submit }))
async function open() {
  await versionTab()
  fireEvent.click(await screen.findByRole('button', { name: L.title }))
  await screen.findByRole('dialog')
}
function upload(value = source as unknown) {
  fireEvent.change(panel().getByLabelText(L.file), {
    target: { files: [{ text: async () => JSON.stringify(value) }] },
  })
}
async function choose() {
  await open()
  upload()
  await panel().findByDisplayValue('v2')
}

it('用目标名称、版本与修订创建一次同号新版本，原版和新版均能重开', async () => {
  const { router, calls, writes } = mount()
  await choose()
  expect(writes).toHaveLength(0)
  // 两次点击仍在同一轮。先等写入和路由替换，再检查新版详情加载后的表单。
  await act(async () => {
    submit()
    submit()
  })
  await waitFor(() => expect(router.state.location.pathname).toBe(page + '/versions/v2'))
  expect(writes).toHaveLength(1)
  expect(writes[0].intent).toBeTruthy()
  expect(writes[0].path).toBe('POST ' + path + '/versions')
  expect(writes[0].body).toEqual({
    name: target.name,
    version: 'v2',
    baseVersion: 'v1',
    expectedRevision: target.revision,
    steps,
    parameters,
    description: '新内容',
  })
  await screen.findByDisplayValue('新内容')
  await act(() => router.navigate(page + '/versions/v1'))
  expect((await screen.findByDisplayValue<HTMLInputElement>('原内容')).disabled).toBe(true)
  await versionTab()
  expect(screen.queryByRole('button', { name: L.title })).toBeNull()
  expect(calls).toContain('GET ' + path + '/versions/v1')
  await act(() => router.navigate(page + '/versions/v2'))
  await screen.findByDisplayValue('新内容')
  expect(calls).toContain('GET ' + path + '/versions/v2')
  expect(writes).toHaveLength(1)
})

it('将等待步骤导入新版本时保留策略和配置', async () => {
  const { writes } = mount()
  await open()
  const wait = [
    {
      key: 'wait',
      type: 'sleepStep',
      name: '等待',
      config: { seconds: 1, millis: 250 },
      policy: { timeoutSeconds: 4 },
    },
  ]
  upload({ formatVersion: 2, template: { name: '组件流程', version: 'v2', steps: wait } })
  await panel().findByDisplayValue('v2')
  submit()
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(writes[0].body).toMatchObject({ steps: wait })
})

it('本地读取后取消不写，已用版本号不能提交', async () => {
  const { writes } = mount()
  await choose()
  fireEvent.change(panel().getByLabelText(V.branchName), { target: { value: 'v1' } })
  submit()
  await panel().findByText(V.duplicate)
  fireEvent.click(panel().getByRole('button', { name: '取消' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes).toEqual([])
})

it.each([
  { permissions: [read] },
  { record: { readOnly: true } },
  { record: { sourceVersionId: 'from-product' } },
  { record: { steps: [{ key: 'old', name: '旧步骤', type: 'common' }] } },
  { record: { steps: [{ key: 'off', name: '禁用步骤', type: 'unknownType', disable: true }] } },
])('禁止在受限目标导入 %#', async (opts) => {
  const { writes } = mount(opts)
  await versionTab()
  expect(screen.queryByRole('button', { name: L.title })).toBeNull()
  expect(writes).toEqual([])
})
it('已有草稿不能被导入操作覆盖', async () => {
  const { writes } = mount()
  fireEvent.change(await screen.findByDisplayValue('原内容'), { target: { value: '本地草稿' } })
  await versionTab()
  expect(screen.getByRole<HTMLButtonElement>('button', { name: L.title }).disabled).toBe(true)
  expect(writes).toEqual([])
})
it.each([
  [() => deny(409), V.stale],
  [() => deny(403), L.denied],
  [() => deny(404), L.denied],
  [() => json(saved, 200), L.failed],
  [() => json({ ...saved, id: 'other' }, 201), L.failed],
  [() => json({ ...saved, version: 'other' }, 201), L.failed],
  [() => json({ ...saved, name: 'other' }, 201), L.failed],
  [() => json({ ...saved, revision: target.revision }, 201), L.failed],
  [() => deny(500), L.failed],
] as const)('冲突、拒绝或回执不明保留导入内容，不换目标不重放 %#', async (post, reason) => {
  const { writes, router } = mount({ post })
  await choose()
  submit()
  await panel().findByText(reason)
  expect(panel().getByDisplayValue('v2')).toBeTruthy()
  expect(panel().queryByText(L.submit)).toBeNull()
  expect(router.state.location.pathname).toBe(page + '/edit')
  expect(document.body.innerHTML).not.toContain('private-marker')
  expect(writes).toHaveLength(1)
})
it('重复版本允许明确改号，非法步骤拒绝不泄漏参数或丢失草稿', async () => {
  const { writes } = mount({
    post: (n) => (n === 1 ? deny(409, '该模板版本号已存在，请使用新版本号') : deny(422)),
  })
  await choose()
  submit()
  await panel().findByText(V.duplicate)
  fireEvent.change(panel().getByLabelText(V.branchName), { target: { value: 'v3' } })
  submit()
  await panel().findByText(L.reject)
  expect(panel().getByDisplayValue('v3')).toBeTruthy()
  expect(writes).toHaveLength(2)
  expect(writes[0].intent).not.toBe(writes[1].intent)
  expect(document.body.innerHTML).not.toContain('private-marker')
})
it('确认同轮失去权限不提交', async () => {
  const { client, writes } = mount()
  await choose()
  act(() => {
    client.setQueryData(authKeys.navigation('a'), nav([read]))
    submit()
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes).toEqual([])
})
it('旧主体的迟回不切换目标', async () => {
  let release!: (v: Response) => void
  const result = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { client, router, writes } = mount({ post: () => result })
  await choose()
  submit()
  await waitFor(() => expect(writes).toHaveLength(1))
  await act(async () => {
    client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'personal_token' } })
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await act(async () => {
    release(deny(401))
  })
  expect(router.state.location.pathname).toBe(page + '/edit')
  expect(writes).toHaveLength(1)
})
it('只读当前模板文件，保留布尔否、未设置以及显式空说明', () => {
  const tpl = {
    steps,
    parameters: [
      { key: 'flag', type: 'bool', defaultValue: false },
      { key: 'skip', type: 'bool' },
    ],
  }
  expect(parseTemplate(JSON.stringify({ formatVersion: 2, template: tpl }))).toEqual({
    steps,
    version: '',
    description: '',
    parameters: [
      { key: 'flag', type: 'bool', defaultValue: 'false' },
      { key: 'skip', type: 'bool' },
    ],
  })
  expect(() => parseTemplate(JSON.stringify(tpl))).toThrow()
  expect(() => parseTemplate(JSON.stringify({ formatVersion: 1, template: tpl }))).toThrow()
})
it.each([
  {},
  { steps: null },
  { steps: [] },
  { steps: [{ type: 'unknownType', disable: true }] },
  { steps: [{ type: 'common' }] },
  { steps: [{ stepType: 'startStep', stepName: '入口' }] },
  { steps: [{ type: 'startStep', timeOut: 60 }] },
  { steps: [{ type: 'sleepStep', seconds: 2 }] },
  { steps, stepParams: [] },
  { steps, declaredVars: [] },
  { steps, amName: 'old' },
  { steps, parameters: [{}] },
  { steps, parameters: [{ key: 'active', type: 'boolean' }] },
  { steps, parameters: [{ key: 'active', type: 'bool', defaultBool: false }] },
])('不完整或无法安全映射的输入拒绝导入 %#', (data) => {
  expect(() => parseTemplate(JSON.stringify({ formatVersion: 2, template: data }))).toThrow()
})

it.each(['9007199254740993', '-9007199254740993', '9007199254740992', '1e100', '1e400'])(
  '超过安全范围的数字 %s 在本地拒绝，清除上次预览且零提交',
  async (value) => {
    const { writes, calls } = mount()
    await choose()
    const count = calls.length
    const raw =
      '{"formatVersion":2,"template":{"version":"v2","steps":[{"type":"startStep","sourceComponent":{"id":"c","name":"组件","revision":' +
      value +
      '}}]}}'
    fireEvent.change(panel().getByLabelText(L.file), {
      target: { files: [{ text: async () => raw }] },
    })
    await panel().findByText(/安全整数范围/)
    expect(panel().getByLabelText<HTMLInputElement>(V.branchName).disabled).toBe(true)
    submit()
    expect(calls).toHaveLength(count)
    expect(writes).toEqual([])
    expect(panel().getByText(/安全整数范围/)).toBeTruthy()
  },
)

it('边界整数、字符串编号和普通小数原样保留，深层配置也检查', () => {
  const config = {
    id: '9007199254740993',
    big: Number.MAX_SAFE_INTEGER,
    small: Number.MIN_SAFE_INTEGER,
    ratio: 0.25,
  }
  const data = JSON.stringify({ formatVersion: 2, template: { steps: [{ ...steps[0], config }] } })
  expect(parseTemplate(data).steps[0].config).toEqual(config)
  expect(() => parseTemplate(data.replace('"9007199254740993"', '9007199254740993'))).toThrow(
    /安全整数范围/,
  )
})
