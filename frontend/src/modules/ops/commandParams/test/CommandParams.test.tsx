import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { Component } from '../../routes'
import { scriptRegistryKey } from '@/domain/Scripts/registry'
import type { OpsScript } from '../../api'
import { declaration } from '@/domain/Scripts/binding'
import { parameters, textIssue } from '../model'
import D from '@/domain/Scripts/messages.json'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

vi.mock('@/domain/Code/Code', () => ({ CodeViewer: () => null }))
const grants = ['ops.command:execute', 'ops.record:read']
const original: OpsScript = {
  id: 'script-300',
  envId: 'main',
  revision: 1,
  sizeBytes: 10,
  scriptName: 'demo-300',
  scriptDesc: '',
  type: 'shell',
  grade: 'ordinary',
  status: 'approved',
  statusLabel: '',
  executeUser: 'runner',
  sha256: '03d711dc10d15aa8ff5f5de1c47ec2e69a73a518b816df6258b6ac9779cea09d',
  platformParams: ['HIOPS_HOST', 'HIOPS_PORT', 'HIOPS_PRODUCT'],
  paramRules: {
    zone: 'east|west',
    enabled: 'true|false',
    HIOPS_HOST: '.+',
    HIOPS_PORT: '[0-9]{0,5}',
    HIOPS_PRODUCT: '.*',
  },
}
const alternate = {
  ...original,
  id: 's2',
  scriptName: 'other',
  executeUser: '',
  paramRules: { zone: '(?i)west' },
}
const commandURL = '/api/v1/environments/main/ops/commands'
const calls: string[] = []
const requests: { url: string; body: Record<string, unknown>; key: string; signal: AbortSignal }[] =
  []
const ok = () =>
  Response.json(
    { id: 'run-demo', envId: 'main', kind: 'ops_job', status: 'pending' },
    { status: 202 },
  )
const fail = (status: number, field = 'params.zone') =>
  Response.json(
    {
      error: {
        message: 'private-marker',
        details: {
          fields: [{ field, message: 'private-marker' }],
        },
      },
    },
    { status },
  )
const input = (name: string) => screen.getByRole<HTMLTextAreaElement>('textbox', { name })
const fill = (name: string, value: string) => fireEvent.change(input(name), { target: { value } })
const click = (name: string) => fireEvent.click(screen.getByText(name))
const run = () => click(msg.ops.commands.submit)
const nav = (permissions = grants) => ({ environmentId: 'main', permissions })
function mount(
  send: () => Response | Promise<Response> = ok,
  scripts: OpsScript[] = [original, alternate],
  rights = grants,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'main', class: 'staging', name: '区域' }])
  client.setQueryData(authKeys.navigation('main'), nav(rights))
  client.setQueryData(authKeys.me, { user: { id: 'member', subjectType: 'user' } })
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const url = new URL(path, 'http://local')
    calls.push(url.pathname)
    if (url.pathname.endsWith('/ops/scripts')) return Response.json({ items: scripts })
    if (url.pathname.endsWith('/hosts'))
      return Response.json({
        items: [{ id: 'h', hostName: 'node-demo', nodeId: 'n1', nodeOnline: true }],
      })
    if (init.method !== 'POST') return fail(404)
    requests.push({
      url: url.pathname,
      key: new Headers(init.headers).get('Idempotency-Key')!,
      body: JSON.parse(String(init.body)),
      signal: init.signal!,
    })
    return send()
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/ops/*', element: <Component /> },
      { path: '/console/env/:env/ops/runs/:id', element: <span>内存回执</span> },
    ],
    { initialEntries: ['/console/env/main/ops/commands?scriptId=script-300'] },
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
  return client
}
async function ready() {
  await screen.findByRole('textbox', { name: 'zone' })
  click('选择主机')
  fireEvent.click(await screen.findByRole('checkbox', { name: '选择 node-demo' }))
  click('确定')
  await screen.findByText('更改')
  fill('作业名称', '参数核对')
  fill('zone', 'east')
  fill('enabled', 'false')
}
beforeEach(() => {
  calls.length = requests.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  expect(calls.some((path) => path.endsWith('/precheck'))).toBe(false)
  expect(requests.every((item) => item.url === commandURL && !!item.key)).toBe(true)
})

it('逐项提交登记文本和绑定用户，双击只受理一次，参数不进入查询和回执缓存', async () => {
  const client = mount()
  await ready()
  for (const name of ['HIOPS_HOST', 'HIOPS_PORT', 'HIOPS_PRODUCT'])
    expect(screen.queryByLabelText(name)).toBeNull()
  expect(input('执行账号').readOnly).toBe(true)
  run()
  run()
  await screen.findByText('内存回执')
  expect(requests).toHaveLength(1)
  expect(requests[0].body).toEqual({
    name: '参数核对',
    hosts: ['node-demo'],
    scriptId: 'script-300',
    scriptName: 'demo-300',
    scriptDigest: original.sha256,
    scriptType: 'shell',
    executeUser: 'runner',
    timeout: 300,
    params: { zone: 'east', enabled: 'false' },
  })
  expect(client.getMutationCache().getAll()).toHaveLength(0)
  expect(
    JSON.stringify(
      client
        .getQueryCache()
        .getAll()
        .map((q) => q.state),
    ),
  ).not.toContain('"params":{"zone"')
})

it('整组及字段 422 定位不丢稿，同文重试复用键，修正后换键', async () => {
  mount(() =>
    requests.length > 2 ? ok() : fail(422, requests.length === 1 ? 'params' : 'params.zone'),
  )
  await ready()
  run()
  await screen.findByText(L.group)
  const waitForSubmit = () =>
    waitFor(() => {
      const button = screen.getByRole<HTMLButtonElement>('button', {
        name: msg.ops.commands.submit,
      })
      expect(button.disabled || button.classList.contains('ant-btn-loading')).toBe(false)
    })
  await waitForSubmit()
  run()
  await screen.findByText(L.field)
  expect(input('zone').getAttribute('aria-invalid')).toBe('true')
  expect(input('enabled').value).toBe('false')
  expect(document.body.innerHTML).not.toContain('private-marker')
  fill('zone', 'west')
  await waitForSubmit()
  run()
  await screen.findByText('内存回执')
  expect(requests[0].key).toBe(requests[1].key)
  expect(requests[2].key).not.toBe(requests[0].key)
})

it.each(['scriptId', 'hosts'])('有参数时也能定位 %s 字段，保留本次输入', async (field) => {
  mount(() => fail(422, field))
  await ready()
  run()
  await screen.findByText(field === 'hosts' ? L.hostsIssue : L.scriptIssue)
  const control =
    field === 'hosts'
      ? screen.getByRole('button', { name: '更改' })
      : screen.getByRole('combobox', { name: msg.ops.commands.script })
  await waitFor(() => expect(document.activeElement).toBe(control))
  expect(input('zone').value).toBe('east')
  expect(screen.queryByText(L.group)).toBeNull()
})

it.each([400, 401, 403, 404, 405, 409, 500, 200])(
  '拒绝或错误状态 %i 不重发或跳转，不暴露服务端错误',
  async (status) => {
    mount(() => fail(status))
    await ready()
    run()
    const expected =
      status === 400
        ? L.group
        : status === 401 || status === 403
          ? L.denied
          : status === 404 || status === 405
            ? L.rejected
            : status === 409
              ? L.stale
              : L.unknown
    await screen.findByText(expected)
    expect(document.body.innerHTML).not.toContain('private-marker')
    expect(screen.queryByText('内存回执')).toBeNull()
    expect(requests).toHaveLength(1)
  },
)

it.each(['换登记', '撤权', '换主体', '登记变化', '移除环境'])(
  '%s 丢弃在途回执与输入',
  async (kind) => {
    let finish!: (response: Response) => void
    const slow = new Promise<Response>((resolve) => {
      finish = resolve
    })
    const client = mount(() => slow)
    await ready()
    run()
    await waitFor(() => expect(requests).toHaveLength(1))
    if (kind === '换登记') {
      fireEvent.mouseDown(screen.getByRole('combobox', { name: msg.ops.commands.script }))
      fireEvent.click(await screen.findByText('other (shell)'))
    }
    if (kind === '撤权')
      act(() => {
        client.setQueryData(authKeys.navigation('main'), nav([grants[0]]))
      })
    if (kind === '换主体')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'other' } })
      })
    if (kind === '移除环境')
      act(() => {
        client.setQueryData(envKeys.list, [{ id: 'other' }])
      })
    if (kind === '登记变化')
      act(() => {
        client.setQueryData(scriptRegistryKey({ env: 'main', actor: 'member', subject: 'user' }), [
          { ...original, sha256: 'b'.repeat(64) },
        ])
      })
    await waitFor(() => expect(requests[0].signal.aborted).toBe(true))
    await act(async () => {
      finish(ok())
      await slow
    })
    expect(screen.queryByText('内存回执')).toBeNull()
    expect(screen.queryByDisplayValue('east')).toBeNull()
    if (kind === '换登记') expect(input('zone').value).toBe('')
  },
)

it('缺脚本读取权限不读取登记或提交', async () => {
  mount(ok, [original], [grants[0]])
  await screen.findByText(L.denied)
  expect(calls).toHaveLength(0)
})

it('声明和字节边界、空串、原型名、0 与空白原样保留，页面不执行正则', () => {
  const keys = [
    '__proto__',
    'constructor',
    'x',
    'y',
    ...Array.from({ length: 60 }, (_, n) => 'k' + n),
  ]
  const paramRules = Object.fromEntries(keys.map((name) => [name, '(?i)abc']))
  const { fields } = declaration({ ...original, paramRules }, 'main')
  expect(fields).toHaveLength(64)
  const values = new Map([
    ['x', ' 0 '],
    ['__proto__', 'false'],
    ['constructor', '0'],
  ])
  const result = parameters(fields, values)!
  expect(Object.keys(result)).toEqual(keys)
  expect(result.__proto__).toBe('false')
  expect(result.constructor).toBe('0')
  expect(result.x).toBe(' 0 ')
  expect(result.y).toBe('')
  expect(parameters(fields, new Map([['extra', '']]))).toBeUndefined()
  expect(parameters([...fields, fields[0]], values)).toBeUndefined()
  expect(declaration({ ...original, paramRules: { ...paramRules, more: '.' } }, 'main').error).toBe(
    D.invalid,
  )
  expect(textIssue('字'.repeat(682) + 'ab')).toBeUndefined()
  expect(textIssue('字'.repeat(683))).toBe(L.limit)
  expect(textIssue('a\0')).toBe(L.text)
  expect(textIssue('Bearer synthetic-example')).toBe(L.privateText)
  expect(textIssue(false as unknown as string)).toBe(L.text)
})

it.each([
  { paramRules: null },
  { paramRules: undefined },
  { paramRules: [] },
  { paramRules: { k: 1 } },
  { paramRules: { PATH: '.' } },
  { paramRules: { PYTHONHOME: '.' } },
  { paramRules: { LD_TEST: '.' } },
  { paramRules: { password: '.*' } },
  { paramRules: { authToken: '.+' } },
  { executeUser: ' runner ' },
  { digestMismatch: true },
  { sha256: 'invalid' },
  { envId: undefined },
  { status: 'revoked' },
  { envId: 'other' },
])('错误声明或错属一律不能转无参路径 %#', (patch) => {
  expect(declaration({ ...original, ...patch } as OpsScript, 'main').error).toBeTruthy()
})
