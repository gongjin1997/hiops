import type { StackParameterPreviewRequest } from '@/api/schema'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, it, expect, vi } from 'vitest'

import { TestShell } from '@/testing/shell'
import { fieldEl } from '@/testing/field'
import { msg } from '@/i18n'
import DB from '@/domain/DatabaseSelect/databaseMessages.json'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../../routes'
import { ConfirmProvider } from '@/kit'

const base = '/api/v1/environments/a'
const choices = base + '/config-center/labels'
const endpoint = base + '/deploy/stacks/parameter-preview'
const read = 'deploy.template:read'
const execute = 'deploy.stack:execute'
const labels = 'config.item:read'
const permissions = [read, execute, labels]
const data = {
  id: 't1',
  version: 'v1',
  revision: 'r1',
  name: '测试模板',
  parameters: [
    { key: 'enabled', label: '启用', type: 'bool', defaultValue: 'true' },
    { key: 'region', label: '区域', type: 'string', required: true },
    { key: 'port', label: '端口', type: 'string', defaultValue: '80' },
  ],
  steps: [{ key: 's', name: '测试步骤', type: 'startStep' }],
}
const candidates = [
  { id: 'L1', name: '一组' },
  { id: 'L2', name: '二组' },
]
const sample = {
  templateId: 't1',
  templateVersion: 'v1',
  templateRevision: 'r1',
  configLabelIds: ['L1'],
  manualKeys: ['enabled'],
}
const conflict = '多个配置项匹配，请手填或调整标签'
const snapshot = (r: StackParameterPreviewRequest, value = 'east') => ({
  templateRevision: r.templateRevision,
  parameterSourceRevision: 'opaque',
  items: data.parameters.map((p) => {
    const row = { key: p.key, type: p.type, missing: false }
    if (r.manualKeys?.includes(p.key)) return { ...row, source: 'manual' }
    if (p.key === 'region') {
      if (!r.configLabelIds?.length) return { ...row, source: 'environment', value: 'global-east' }
      if (r.configLabelIds.length > 1)
        return { ...row, source: 'conflict', missing: true, issue: conflict }
      return { ...row, source: 'label', labelId: 'L1', labelName: '一组', value }
    }
    return { ...row, source: 'default', value: p.defaultValue }
  }),
})
const calls: string[] = []
const previews: StackParameterPreviewRequest[] = []
const writes: Record<string, unknown>[] = []
type Stub = {
  sql?: boolean
  emptyDatabase?: boolean
  access?: string[]
  preview?: (r: StackParameterPreviewRequest) => Response | Promise<Response>
  write?: () => Response
  env?: string
}
function mount(stub: Stub = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'a', name: '样例环境', class: 'test' }, { id: 'b' }])
  client.setQueryData(authKeys.me, { user: { id: 'reader' } })
  client.setQueryData(authKeys.navigation('a'), {
    environmentId: stub.env ?? 'a',
    permissions: stub.access ?? permissions,
  })
  client.setQueryData(authKeys.navigation('b'), { environmentId: 'b', permissions: [] })
  let registered = !stub.emptyDatabase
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
      if (path === base + '/database-connections' && init.method === 'POST') {
        registered = true
        return Response.json(
          { id: 'conn', revision: 1, name: JSON.parse(String(init.body)).name },
          { status: 201 },
        )
      }
      if (path.endsWith('/database-connections/candidates'))
        return Response.json({ items: registered ? [{ id: 'conn', name: 'order-db' }] : [] })
      if (path.endsWith('/step-types'))
        return Response.json({
          items: [
            { type: 'startStep', displayName: '开始', available: true, inputFields: [] },
            {
              type: 'sqlTool',
              displayName: '数据库脚本',
              available: registered,
              unavailableReason: registered ? undefined : '尚未登记',
              inputFields: [],
            },
          ],
        })
      if (path === choices)
        return Response.json({ serviceCount: 0, environmentCount: 0, items: candidates })
      if (path.endsWith('/versions'))
        return Response.json({
          templateId: data.id,
          currentVersion: data.version,
          revision: data.revision,
          items: [
            { ...data, current: true },
            { ...data, version: 'v2', revision: 'r2', current: false },
          ],
        })
      if (path.endsWith('/versions/v1'))
        return Response.json(
          stub.sql
            ? {
                ...data,
                steps: [
                  {
                    key: 'sql',
                    name: '初始化',
                    type: 'sqlTool',
                    config: { connectionRef: '${region}' },
                  },
                ],
              }
            : data,
        )
      if (path.endsWith('/versions/v2'))
        return Response.json({ ...data, version: 'v2', revision: 'r2' })
      return Response.json({ items: [] })
    }),
  )
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/apps/*', element: <Component /> },
      { path: '/console/env/a/apps/records/stacks/memory', element: <span>内存回执</span> },
    ],
    { initialEntries: ['/console/env/a/apps/records/new?templateId=t1&templateVersion=v1'] },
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
  const box = await screen.findByRole('combobox', { name: '配置标签' })
  if (box.getAttribute('aria-expanded') !== 'true') fireEvent.mouseDown(box)
  fireEvent.click(await screen.findByRole('option', { name }))
}
async function firstLabel() {
  await screen.findByDisplayValue('global-east')
  fireEvent.click(screen.getByRole('radio', { name: '配置标签' }))
  await select('一组')
  await screen.findByDisplayValue('east')
}

it('关联服务连续输入只预览最终名称，输入期间旧值立即失效且不能提交', async () => {
  mount({ preview: (r) => Response.json(snapshot(r, r.serviceName || 'east')) })
  await firstLabel()
  await ready()
  const field = screen.getByRole('textbox', { name: '关联服务名称' })
  const initial = previews.length
  for (const value of ['o', 'or', 'orders', 'orders-api']) {
    fireEvent.change(field, { target: { value } })
    expect(submit().disabled).toBe(true)
    expect(screen.queryByDisplayValue('east')).toBeNull()
  }
  await ready()
  expect(region().value).toBe('orders-api')
  expect(previews.slice(initial).map((r) => r.serviceName)).toEqual(['orders-api'])
})

it('环境、标签和手工 false 同步，预览不传值，创建只带手动值和核对令牌', async () => {
  mount()
  await firstLabel()
  expect(previews[0].configLabelIds).toEqual([])
  expect(screen.getByText('配置项 · 一组')).toBeTruthy()
  fireEvent.click(screen.getByRole('switch', { name: '启用' }))
  await ready()
  expect(previews.at(-1)).toEqual(sample)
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
  expect(writes[0].parameters).toEqual({ enabled: 'false' })
})

it('配置取值清空后保持可编辑，填入新值时只提交手填值', async () => {
  mount()
  await screen.findByDisplayValue('global-east')
  setRegion('')
  expect(region().value).toBe('')
  await waitFor(() => expect(previews.at(-1)?.manualKeys).toEqual(['region']))
  expect(submit().disabled).toBe(true)
  expect(screen.getByText('请填写新值或取消覆盖')).toBeTruthy()
  const count = previews.length
  setRegion('local')
  await ready()
  expect(previews).toHaveLength(count)
  expect(JSON.stringify(previews)).not.toContain('local')
  fireEvent.click(submit())
  await screen.findByText('内存回执')
  expect(writes[0].parameters).toEqual({ region: 'local' })
})

it('可选参数删空后也不自动取回，取消覆盖才恢复原值', async () => {
  mount()
  await firstLabel()
  const port = screen.getByRole<HTMLInputElement>('textbox', { name: '端口' })
  expect(port.value).toBe('80')
  fireEvent.change(port, { target: { value: '' } })
  fireEvent.blur(port)
  expect(port.value).toBe('')
  await waitFor(() => expect(previews.at(-1)?.manualKeys).toEqual(['port']))
  expect(submit().disabled).toBe(true)
  fireEvent.click(within(screen.getByRole('group', { name: 'port' })).getByText('取消覆盖'))
  await ready()
  expect(port.value).toBe('80')
  expect(previews.at(-1)?.manualKeys).toEqual([])
  expect(writes).toEqual([])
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

it('只选标签也要确认切版，取消保留标签，确认后只按新版预览', async () => {
  mount()
  await firstLabel()
  const switchVersion = async () => {
    fireEvent.mouseDown(await screen.findByRole('combobox', { name: '选择模板版本' }))
    fireEvent.click(await screen.findByRole('option', { name: 'v2' }))
    return within(await screen.findByRole('dialog'))
  }
  fireEvent.click((await switchVersion()).getByRole('button', { name: '取消' }))
  expect(region().value).toBe('east')
  expect(previews.at(-1)?.configLabelIds).toEqual(['L1'])
  fireEvent.click((await switchVersion()).getByRole('button', { name: '更换模板' }))
  await screen.findByDisplayValue('global-east')
  await ready()
  expect(previews.filter((r) => r.templateVersion === 'v2')).toEqual([
    {
      ...sample,
      templateVersion: 'v2',
      templateRevision: 'r2',
      configLabelIds: [],
      manualKeys: [],
    },
  ])
  expect(writes).toHaveLength(0)
})
it.each([{ templateRevision: 'stale' }, { parameterSourceRevision: '' }])(
  '预览与模板修订不符或缺来源令牌时拒绝提交 %o',
  async (bad) => {
    mount({ preview: (r) => Response.json({ ...snapshot(r), ...bad }) })
    await screen.findByText(/参数来源读取失败/)
    expect(screen.queryByDisplayValue('global-east')).toBeNull()
    expect(submit().disabled).toBe(true)
    expect(writes).toHaveLength(0)
  },
)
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
it('无来源读取权限保持原路径，不拉取标签或配置中心参数', async () => {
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

it('SQL 参数在部署时直接选择连接，提交名称不传编号和模板引用', async () => {
  mount({ sql: true, access: [read, execute] })
  const db = await screen.findByRole('combobox', { name: '数据库连接' })
  fireEvent.mouseDown(db)
  fireEvent.click(await screen.findByRole('option', { name: 'order-db' }))
  await ready()
  fireEvent.click(submit())
  await screen.findByText('内存回执')
  expect(writes[0].parameters).toEqual({ region: 'order-db' })
})

it('部署前可在原表单登记第一条连接，重新检查步骤并保留其他输入，不自动部署', async () => {
  mount({
    sql: true,
    emptyDatabase: true,
    access: [read, execute, 'env.settings:read', 'env.settings:write'],
  })
  const add = await screen.findByRole('button', { name: DB.add })
  expect(submit().disabled).toBe(true)
  const name = document.querySelector<HTMLInputElement>('#stack-name')!
  fireEvent.change(name, { target: { value: 'order-service' } })
  fireEvent.click(add)
  const dialog = await screen.findByRole('dialog')
  const fields = {
    name: 'order-db',
    host: 'pg.example.test',
    dbname: 'orders',
    username: 'app',
    password: 'test-input-only',
  }
  for (const [key, value] of Object.entries(fields))
    fireEvent.change(fieldEl(key, dialog)!, { target: { value } })
  fireEvent.click(within(dialog).getByRole('button', { name: msg.common.register }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await ready()
  expect(calls.filter((p) => p.endsWith('/step-types'))).toHaveLength(2)
  expect(writes).toEqual([])
  expect(name.value).toBe('order-service')
  fireEvent.click(submit())
  await screen.findByText('内存回执')
  expect(writes[0].parameters).toEqual({ region: 'order-db' })
  expect(JSON.stringify(writes)).not.toContain(fields.password)
})
