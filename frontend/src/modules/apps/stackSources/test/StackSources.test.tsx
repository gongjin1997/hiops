import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, it, expect, vi } from 'vitest'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../../routes'
import { readPreview, type PreviewRequest } from '../model'
import { ConfirmProvider } from '@/kit'
import { findOption } from '@/testing/select'
import type { TemplateParam } from '../../api'

const base = '/api/v1/environments/a'
const choices = base + '/config-center/labels/candidates'
const endpoint = base + '/deploy/stacks/parameter-preview'
const read = 'deploy.template:read'
const execute = 'deploy.stack:execute'
const labels = 'config.item:read'
const global = 'delivery.param:read'
const permissions = [read, execute, labels, global]
const data = {
  id: 't1',
  version: 'v1',
  revision: 'r1',
  name: '测试模板',
  parameters: [
    { key: 'enabled', label: '启用', type: 'bool', defaultValue: 'true' },
    { key: 'region', label: '区域', type: 'string', required: true },
    { key: 'port', label: '端口', type: 'string', defaultValue: '80' },
  ] satisfies TemplateParam[],
  steps: [{ key: 's', name: '测试步骤', type: 'startStep' }],
}
const candidates = [
  { id: 'L1', name: '一组', disabled: false },
  { id: 'L2', name: '二组', disabled: false },
]
const sample = {
  templateId: 't1',
  templateVersion: 'v1',
  templateRevision: 'r1',
  configLabelIds: ['L1'],
  manualKeys: ['enabled'],
}
const conflict = '多个配置项匹配，请手填或调整标签'
const snapshot = (r: PreviewRequest, value = 'east') => ({
  templateRevision: 'r1',
  parameterSourceRevision: 'opaque',
  items: data.parameters.map((p) => {
    const row = { key: p.key, type: p.type, missing: false }
    if (r.manualKeys.includes(p.key)) return { ...row, source: 'manual' }
    if (p.key === 'region') {
      if (!r.configLabelIds.length) return { ...row, source: 'global', value: 'global-east' }
      if (r.configLabelIds.length > 1)
        return { ...row, source: 'conflict', missing: true, issue: conflict }
      return { ...row, source: 'label', labelId: 'L1', labelName: '一组', value }
    }
    return { ...row, source: 'default', value: p.defaultValue }
  }),
})
const calls: string[] = []
const previews: PreviewRequest[] = []
const writes: Record<string, unknown>[] = []
type Stub = {
  access?: string[]
  preview?: (r: PreviewRequest) => Response | Promise<Response>
  write?: () => Response
  env?: string
}
function mount(stub: Stub = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'a', appId: 'one', class: 'test' },
    { id: 'b', appId: 'two' },
  ])
  client.setQueryData(authKeys.me, { user: { id: 'reader' } })
  client.setQueryData(authKeys.navigation('a'), {
    environmentId: stub.env ?? 'a',
    permissions: stub.access ?? permissions,
  })
  client.setQueryData(authKeys.navigation('b'), { environmentId: 'b', permissions: [] })
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init: RequestInit) => {
      const path = new URL(input, 'http://local').pathname
      calls.push(path)
      if (path === endpoint && init.method === 'POST') {
        const request = JSON.parse(String(init.body))
        previews.push(request)
        return stub.preview?.(request) ?? Response.json(snapshot(request))
      }
      if (path === base + '/deploy/stacks' && init.method === 'POST') {
        writes.push(JSON.parse(String(init.body)))
        return stub.write?.() ?? Response.json({ id: 'memory' }, { status: 202 })
      }
      if (path.endsWith('/step-types'))
        return Response.json({
          items: [{ type: 'startStep', displayName: '开始', available: true, inputFields: [] }],
        })
      if (path === choices) return Response.json({ items: candidates })
      if (path.endsWith('/versions'))
        return Response.json({
          templateId: data.id,
          currentVersion: data.version,
          revision: data.revision,
          items: [{ ...data, current: true }],
        })
      if (path.endsWith('/versions/v1')) return Response.json(data)
      return Response.json({ items: [] })
    }),
  )
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/apps/*', element: <Component /> },
      { path: '/console/env/a/apps/stacks/memory', element: <span>内存回执</span> },
    ],
    { initialEntries: ['/console/env/a/apps/stacks/new?templateId=t1&templateVersion=v1'] },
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
  return { client, router }
}

beforeEach(() => {
  calls.length = previews.length = writes.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  expect(calls.some((c) => c.includes('/reveal') || c.includes('/config-center/items'))).toBe(false)
})
const submit = () => screen.getByRole<HTMLButtonElement>('button', { name: '开始部署' })
const ready = () => waitFor(() => expect(submit().disabled).toBe(false))
const region = () => screen.getByRole<HTMLInputElement>('textbox', { name: '区域' })
const setRegion = (value: string) => fireEvent.change(region(), { target: { value } })
async function select(name: string) {
  const box = await screen.findByRole('combobox', { name: '搜索配置标签' })
  if (box.getAttribute('aria-expanded') !== 'true') fireEvent.mouseDown(box)
  fireEvent.click(await findOption(name))
}
async function firstLabel() {
  await screen.findByDisplayValue('global-east')
  fireEvent.click(screen.getByRole('radio', { name: '配置标签' }))
  await select('一组')
  await screen.findByDisplayValue('east')
}

it('全局、标签和手工 false 同步，预览不传值，创建只带手动值和核对令牌', async () => {
  mount()
  await firstLabel()
  expect(previews[0].configLabelIds).toEqual([])
  expect(screen.getByText('配置项 · 一组')).toBeTruthy()
  fireEvent.click(screen.getByRole('switch', { name: '启用' }))
  await ready()
  expect(previews.at(-1)).toEqual(sample)
  fireEvent.click(submit())
  fireEvent.click(submit())
  await screen.findByText('内存回执')
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({
    templateId: 't1',
    templateVersion: 'v1',
    templateRevision: 'r1',
    configLabelIds: ['L1'],
    parameterSourceRevision: 'opaque',
  })
  expect(writes[0].parameters).toEqual({ enabled: false })
})

it('多标签冲突不覆盖，手动纠正后清除覆盖重新核对', async () => {
  mount()
  await firstLabel()
  await select('二组')
  await screen.findByText(conflict)
  expect(submit().disabled).toBe(true)
  setRegion('手动区域')
  await ready()
  const count = previews.length
  setRegion('手动区域二')
  expect(previews).toHaveLength(count)
  expect(JSON.stringify(previews)).not.toContain('手动区域')
  fireEvent.click(within(screen.getByRole('group', { name: 'region' })).getByText('取消覆盖'))
  await screen.findByText(conflict)
  expect(previews.at(-1)?.manualKeys).toEqual([])
  expect(writes).toEqual([])
})

it('受理 409 后不自动重试，刷新保留覆盖并使用新令牌', async () => {
  let token = 'before'
  mount({
    preview: (r) => Response.json({ ...snapshot(r), parameterSourceRevision: token }),
    write: () =>
      writes.length === 1
        ? Response.json({ error: { message: '已过期' } }, { status: 409 })
        : Response.json({ id: 'memory' }, { status: 202 }),
  })
  await firstLabel()
  setRegion('手动')
  await ready()
  fireEvent.click(submit())
  await screen.findByText(/配置或模板已经变化/)
  expect(submit().disabled).toBe(true)
  expect(region().value).toBe('手动')
  token = 'after'
  fireEvent.click(screen.getByRole('button', { name: '刷新参数' }))
  await ready()
  expect(region().value).toBe('手动')
  fireEvent.click(submit())
  await screen.findByText('内存回执')
  expect(writes.map((r) => r.parameterSourceRevision)).toEqual(['before', 'after'])
})

it('权限不足和环境不符不请求任何受保护来源', async () => {
  mount({ access: [read] })
  await screen.findByRole('button', { name: '回到运维总览' })
  expect(calls).toEqual([])
})
it('无来源读取权限保持原路径，不拉取标签或全局配置', async () => {
  mount({ access: [read, execute] })
  await screen.findByDisplayValue('80')
  expect(screen.queryByRole('radio')).toBeNull()
  expect(previews).toEqual([])
  expect(calls).not.toContain(choices)
})

it('已发预览在撤权后迟回也不可显示或提交', async () => {
  let done!: (r: Response) => void
  const slow = new Promise<Response>((resolve) => (done = resolve))
  const { client } = mount({ preview: () => slow })
  await waitFor(() => expect(previews).toHaveLength(1))
  await act(async () => {
    client.setQueryData(authKeys.navigation('a'), {
      environmentId: 'a',
      permissions: [read, execute],
    })
  })
  await act(async () => {
    done(Response.json(snapshot(previews[0])))
    await slow
  })
  await screen.findByText(/当前无权读取/)
  expect(screen.queryByDisplayValue('global-east')).toBeNull()
  expect(submit().disabled).toBe(true)
  expect(writes).toEqual([])
})

it('422 定位到参数，不用未核来源提交', async () => {
  mount({
    preview: () =>
      Response.json(
        {
          error: {
            message: '值无效',
            details: {
              fields: [{ field: 'parameters.region', message: '值无效' }],
            },
          },
        },
        { status: 422 },
      ),
  })
  await screen.findByText(/该参数无法从当前来源取值/)
  expect(submit().disabled).toBe(true)
})

it.each([
  { templateRevision: 'other' },
  { parameterSourceRevision: '' },
  { items: [] },
  { envId: 'b' },
  { appId: 'two' },
])('拒绝错误来源回执 %j', (extra) => {
  expect(() =>
    readPreview({ ...snapshot(sample), ...extra }, sample, data.parameters, candidates, 'a', 'one'),
  ).toThrow()
})
it.each([
  { key: 'other' },
  { value: 3 },
  { source: 'global' },
  { labelId: 'other' },
  { type: 'bool' },
  { encrypted: true },
  { sensitive: true },
  { issue: '不可读取' },
  { source: 'manual' },
])('异常或受保护的候选值不能成为参数 %j', (extra) => {
  const raw = snapshot(sample)
  Object.assign(raw.items[1], extra)
  expect(() => readPreview(raw, sample, data.parameters, candidates, 'a', 'one')).toThrow()
})
it('模板声明为敏感时拒绝展示值', () => {
  expect(() =>
    readPreview(
      snapshot(sample),
      sample,
      data.parameters.map((p) => (p.key === 'region' ? { ...p, sensitive: true } : p)),
      candidates,
      'a',
      'one',
    ),
  ).toThrow()
})
