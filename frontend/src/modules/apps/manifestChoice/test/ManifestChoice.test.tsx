import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { msg } from '@/i18n'
import { Component } from '../../routes'
import M from '../../stepMessages.json'
import { revisions, services } from '../catalog'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const read = 'deploy.template:read',
  write = 'deploy.template:write',
  catalog = 'config.file:read'
const rights = [read, write, catalog]
const service = '订单 + API'
const revision = (id: string, n: number, status: string, envId = 'a', serviceName = service) => ({
  id,
  revision: n,
  status,
  envId,
  serviceName,
})
const active = revision('active-id', 4, 'active')
const history = revision('old-id', 2, 'superseded')
const pending = revision('proposal', 7, 'pending')
const other = revision('new-id', 5, 'active', 'a', 'other')
const rows = (...items: object[]) => ({ items })
const list = (...items: object[]) => Response.json(rows(...items))
const summary = {
  serviceName: service,
  activeRevision: active,
  latestPending: pending,
  totalRevisions: 4,
}
const head = {
  name: service,
  active: { id: active.id, revision: active.revision, status: 'active' as const },
}
const revisionsFor = () => list(pending, active, history, revision('ignored', 3, 'ignored'))
const api = '/k8s/manifests'
const tpl = '/deploy/templates/t'
const page = (env = 'a') => '/console/env/' + env + '/apps/templates/t/edit'
const base = {
  namespace: 'demo',
  replicas: 0,
  registryHost: 'example.invalid',
  rolloutTimeoutSeconds: 180,
  spec: { cpu: '500m' },
}
const existing = { ...base, serviceName: service, manifestRevisionId: history.id }
const legacy = { ...base, serviceName: 'prior', manifestRevisionId: 'original' }
const error = (status: number) =>
  Response.json({ error: { message: 'private-marker' } }, { status })
const access = (permissions = rights, environmentId = 'a') => ({ environmentId, permissions })

function mount(
  answer: (path: string, env: string) => Response | Promise<Response>,
  { config = legacy as object, permissions = rights, available = true, reject = false } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  for (const env of ['a', 'b'])
    client.setQueryData(authKeys.navigation(env), access(permissions, env))
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [
    { id: 'a', appId: 'app-a' },
    { id: 'b', appId: 'app-b' },
  ])
  const calls: string[] = []
  const writes: { method: string; path: string; body: { steps: { config: object }[] } }[] = []
  let template = {
    id: 't',
    name: '模板甲',
    version: 'v1',
    revision: 'rev-1',
    description: '',
    parameters: [],
    steps: [{ key: 's', type: 'containerDeploy', name: '容器部署', config }],
  }
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const u = new URL(url, 'http://local')
    const path = u.pathname.replace(/^\/api\/v1\/environments\/[ab]/, '')
    if (init.method !== 'GET') {
      const body = JSON.parse(String(init.body))
      writes.push({ method: init.method!, path, body })
      if (path !== tpl || init.method !== 'PUT') return error(405)
      if (reject)
        return Response.json(
          {
            error: {
              code: 'VALIDATION_FAILED',
              message: '保存失败',
              details: {
                fields: [{ field: 'steps[0].config.manifestRevisionId', message: '请核对修订' }],
              },
            },
          },
          { status: 422 },
        )
      template = { ...template, ...body, revision: 'rev-2' }
      return Response.json(template)
    }
    if (path.startsWith('/k8s/')) {
      calls.push(u.pathname + u.search)
      return answer(path, u.pathname.split('/')[4])
    }
    if (path === tpl) return Response.json(template)
    if (path === tpl + '/versions')
      return Response.json({
        templateId: 't',
        currentVersion: 'v1',
        revision: template.revision,
        items: [
          {
            version: 'v1',
            revision: template.revision,
            current: true,
            runGroups: [],
            stepCount: 1,
          },
        ],
      })
    if (path === tpl + '/stack-ops')
      return Response.json({
        templateId: 't',
        templateVersion: 'v1',
        commands: [],
        statusChecks: [],
      })
    if (path === '/deploy/step-types')
      return list({
        type: 'containerDeploy',
        displayName: '容器部署',
        available,
        inputFields: [
          'serviceName',
          'manifestRevisionId',
          'namespace',
          'replicas',
          'registryHost',
          'rolloutTimeoutSeconds',
        ].map((key) => ({
          key,
          type: ['replicas', 'rolloutTimeoutSeconds'].includes(key) ? 'integer' : 'string',
          required: key === 'serviceName' || key === 'manifestRevisionId',
        })),
      })
    return list()
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/apps/*', element: <Component /> },
      { path: '/away', element: <div /> },
    ],
    { initialEntries: [page()] },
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
  return { calls, writes, client, router }
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  setUnauthenticatedHandler(null)
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const steps = async () => {
  await screen.findByDisplayValue('模板甲')
  fireEvent.click(await screen.findByRole('tab', { name: /部署步骤/ }))
}
const open = async () => {
  await steps()
  await click(L.choose)
}
const select = async (label: string, option: string) => {
  const input = await screen.findByRole('combobox', { name: label })
  await waitFor(() => expect(input.hasAttribute('disabled')).toBe(false))
  fireEvent.mouseDown(input)
  fireEvent.click(await screen.findByText(option, { selector: "[role='option'] *" }))
}
const pick = (name = service) => select(M.serviceName, name)
const title = (label: string, v: typeof active) =>
  [label, v.revision, v.id].join(msg.common.titleSep)
const save = async () => {
  await click('保存模板')
  await click('确认保存')
}
const answer = (path: string) => (path === api ? list(summary) : revisionsFor())

it('先选服务再取修订，以明确当前修订为默认值，确认前不改稿，保存和重开只用编号', async () => {
  const { calls, writes, router } = mount(answer)
  await steps()
  expect(calls).toEqual([])
  await click(L.choose)
  await waitFor(() => expect(calls).toEqual(['/api/v1/environments/a' + api]))
  await pick()
  await screen.findByText(title(L.active, active))
  expect(screen.getByText(legacy.manifestRevisionId)).toBeTruthy()
  expect(calls[1]).toBe(
    '/api/v1/environments/a' + api + '/' + encodeURIComponent(service) + '/revisions',
  )
  expect(writes).toEqual([])
  await click(L.confirm)
  await screen.findByText(active.id)
  await save()
  await screen.findByText('模板已保存')
  expect(writes).toHaveLength(1)
  expect(writes[0].body.steps[0].config).toEqual({
    ...base,
    serviceName: service,
    manifestRevisionId: active.id,
  })
  await act(() => router.navigate('/away'))
  await act(() => router.navigate(page()))
  await steps()
  await screen.findByText(active.id)
  expect(calls).toHaveLength(2)
})

it('没有当前修订时仅可主动选择已被替代的历史修订', async () => {
  const { writes } = mount((path) =>
    path === api ? list({ serviceName: service }) : list(pending, history),
  )
  await open()
  await pick()
  await screen.findByText(L.noActive)
  await click(L.confirm)
  await screen.findByText(L.required)
  await select(M.manifestRevisionId, title(L.history, history))
  await click(L.confirm)
  await save()
  await screen.findByText('模板已保存')
  expect(writes[0].body.steps[0].config).toEqual(existing)
})

it('原历史修订不被当前版覆盖，取消不改变原有草稿', async () => {
  const { writes } = mount(answer, { config: existing })
  await steps()
  fireEvent.change(screen.getByLabelText(M.namespace), { target: { value: 'new' } })
  await click(L.choose)
  await pick()
  await screen.findByText(title(L.history, history))
  await select(M.manifestRevisionId, title(L.active, active))
  await click(msg.common.cancel)
  await save()
  await screen.findByText('模板已保存')
  expect(writes[0].body.steps[0].config).toEqual({ ...existing, namespace: 'new' })
})

it('旧编号已失效时不自动替换', async () => {
  const { writes } = mount(answer, { config: { ...existing, manifestRevisionId: 'gone' } })
  await open()
  await pick()
  await screen.findByText(L.missing)
  await click(L.confirm)
  await screen.findByText(L.required)
  await click(msg.common.cancel)
  expect(screen.getByText('gone')).toBeTruthy()
  expect(writes).toEqual([])
})

it.each([
  { permissions: [read, write] },
  { permissions: [read, catalog] },
  { available: false },
  { config: { ...legacy, envId: 'b' } },
])('缺权、只读、能力门禁或旧环境错属均不读清单 %#', async (options) => {
  const { calls, writes } = mount(answer, options)
  await steps()
  await screen.findByText(legacy.manifestRevisionId)
  expect(screen.queryByRole('button', { name: L.choose })).toBeNull()
  expect(calls).toEqual([])
  expect(writes).toEqual([])
})

it.each([
  [403, L.denied],
  [404, L.unavailable],
  [500, L.failed],
  [202, L.failed],
] as const)('服务读取失败 %i 不展示原始错误或清除旧选择', async (status, label) => {
  const { calls, writes } = mount(() => error(status))
  await open()
  await screen.findByText(label)
  expect(document.body.innerHTML).not.toContain('private-marker')
  await click(L.confirm)
  expect(calls).toHaveLength(1)
  expect(writes).toEqual([])
  expect(screen.getByText(legacy.manifestRevisionId)).toBeTruthy()
})

it.each([
  { serviceName: 'other' },
  { envId: 'b' },
  { id: '' },
  { id: 4 },
  { revision: 7 },
  { status: 'ignored' },
])('清单修订错属、错号或状态已变化，拒绝确认 %#', async (patch) => {
  const { writes } = mount((path) => (path === api ? list(summary) : list({ ...active, ...patch })))
  await open()
  await pick()
  await screen.findByText(L.inconsistent)
  await click(L.confirm)
  expect(writes).toEqual([])
  expect(screen.getByText(legacy.manifestRevisionId)).toBeTruthy()
})

it('另选服务立即清除原修订，旧响应不能覆盖新服务', async () => {
  let release!: (r: Response) => void
  const pendingRead = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { writes, calls } = mount((path) =>
    path === api
      ? list(summary, { serviceName: 'other', activeRevision: other })
      : path.includes('/other/')
        ? list(other)
        : pendingRead,
  )
  await open()
  await pick()
  await waitFor(() => expect(calls).toHaveLength(2))
  await pick('other')
  await screen.findByText(title(L.active, other))
  await act(async () => release(revisionsFor()))
  await click(L.confirm)
  await save()
  await screen.findByText('模板已保存')
  expect(writes[0].body.steps[0].config).toEqual({
    ...base,
    serviceName: 'other',
    manifestRevisionId: other.id,
  })
})

it.each(['撤权', '换主体', '切环境', '取消'])('%s 后的迟回 401 不跳转', async (kind) => {
  let release!: (r: Response) => void
  const pendingRead = new Promise<Response>((resolve) => {
    release = resolve
  })
  const handler = vi.fn()
  setUnauthenticatedHandler(handler)
  const { client, router, writes, calls } = mount((path) =>
    path === api ? list(summary) : pendingRead,
  )
  await open()
  await pick()
  await waitFor(() => expect(calls).toHaveLength(2))
  if (kind === '撤权')
    act(() => {
      client.setQueryData(authKeys.navigation('a'), access([read, write]))
    })
  if (kind === '换主体')
    act(() => {
      client.setQueryData(authKeys.me, { user: { id: 'other' } })
    })
  if (kind === '切环境') await act(() => router.navigate(page('b')))
  if (kind === '取消') await click(msg.common.cancel)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await act(async () => release(error(401)))
  expect(handler).not.toHaveBeenCalled()
  expect(writes).toEqual([])
})

it('当前 401 保留会话失效行为', async () => {
  const handler = vi.fn()
  setUnauthenticatedHandler(handler)
  mount(() => error(401))
  await open()
  await waitFor(() => expect(handler).toHaveBeenCalledTimes(1))
})

it('确认的同时撤权也不写入步骤', async () => {
  const { client, writes } = mount(answer)
  await open()
  await pick()
  await screen.findByText(title(L.active, active))
  const ok = screen.getByRole('button', { name: L.confirm })
  act(() => {
    client.setQueryData(authKeys.navigation('a'), access([read, write]))
    fireEvent.click(ok)
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.getByText(legacy.manifestRevisionId)).toBeTruthy()
  expect(writes).toEqual([])
})

it('422 定位修订并保留成对选择，不自动重放', async () => {
  const { writes } = mount(answer, { reject: true })
  await open()
  await pick()
  await screen.findByText(title(L.active, active))
  await click(L.confirm)
  await save()
  await screen.findAllByText('请核对修订')
  const field = document.querySelector('[data-field="manifestRevisionId"]')
  expect(field?.textContent).toContain('请核对修订')
  expect(field?.textContent).toContain(active.id)
  expect(writes).toHaveLength(1)
})

it('读取仅投影所需字段，不保留正文、摘要说明或待确认版本', () => {
  const item = { ...active, content: 'private-marker', summary: 'private-marker' }
  expect(services(rows({ ...summary, activeRevision: item }), 'a')).toEqual([head])
  expect(
    revisions(rows(pending, item, revision('future', 8, 'unknown'), history), 'a', head),
  ).toEqual([head.active, { id: history.id, revision: history.revision, status: history.status }])
})

it.each([
  { ...summary, envId: 'b' },
  { ...summary, activeRevision: { ...active, envId: 'b' } },
  { ...summary, activeRevision: pending },
  { ...summary, serviceName: '..' },
  { serviceName: 'a/b' },
])('不接收错环境、错服务或不可用的服务摘要 %#', (row) =>
  expect(() => services(rows(row), 'a')).toThrow(L.inconsistent),
)

it('重复服务名、重复编号、未明确的当前修订均不可猜测', () => {
  expect(() => services(rows(summary, summary), 'a')).toThrow(L.inconsistent)
  expect(() => revisions(rows(active, active), 'a', head)).toThrow(L.inconsistent)
  expect(() => revisions(rows(active), 'a', { name: service })).toThrow(L.inconsistent)
})

it('外层声明冲突、同一当前编号跨服务复用时不接受该组', () => {
  expect(() => services({ envId: 'b', items: [summary] }, 'a')).toThrow(L.inconsistent)
  expect(() =>
    services(
      rows(summary, { serviceName: 'other', activeRevision: { ...other, id: active.id } }),
      'a',
    ),
  ).toThrow(L.inconsistent)
  expect(() => revisions({ serviceName: 'other', items: [active] }, 'a', head)).toThrow(
    L.inconsistent,
  )
})

it('切换环境重新选择同名服务，原环境迟回不覆盖新结果', async () => {
  let release!: (r: Response) => void
  const pendingRead = new Promise<Response>((resolve) => {
    release = resolve
  })
  const currentB = revision('b-active', 5, 'active', 'b')
  const { router, calls, writes } = mount((path, env) => {
    if (env === 'a') return path === api ? list(summary) : pendingRead
    return path === api ? list({ serviceName: service, activeRevision: currentB }) : list(currentB)
  })
  await open()
  await pick()
  await waitFor(() => expect(calls).toHaveLength(2))
  await act(() => router.navigate(page('b')))
  await open()
  await pick()
  await screen.findByText(title(L.active, currentB))
  await act(async () => release(revisionsFor()))
  await click(L.confirm)
  await save()
  await screen.findByText('模板已保存')
  expect(writes[0].body.steps[0].config).toEqual({
    ...base,
    serviceName: service,
    manifestRevisionId: currentB.id,
  })
  expect(calls.map((s) => s.split('/')[4])).toEqual(['a', 'a', 'b', 'b'])
})
