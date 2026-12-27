import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { Component } from '../../routes'
import M from '../../stepMessages.json'
import { blocked, receipt } from '../verify'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const record = 'delivery.project:read'
const write = 'deploy.template:write'
const read = 'deploy.template:read'
const C = msg.apps.components
const page = (env = 'a') => '/console/env/' + env + '/apps/templates/t/edit'
const tpl = '/deploy/templates/t'
const endpoint = '/deploy/sql-files/kitting-check'
const row = (relPath: string) => ({
  id: relPath,
  relPath,
  description: '数据库脚本',
  name: relPath,
  disabled: false,
  disabledReason: '',
  sha256: 'b'.repeat(64),
})
const item = row('db/测试 + 1.sql')
const query = { versionId: 'v1', relPath: item.relPath, sha256: item.sha256 }
const ok = { ...query, sizeBytes: 123 }
const replyOk = () => Response.json(ok)
const json = (value: unknown) => Response.json(value)
const list = (...items: unknown[]) => json({ items })
const error = (status: number) =>
  Response.json({ error: { message: 'private-marker' } }, { status })
const source = (key: string) => ({ key, type: 'string', choice: 'source', required: false })
const shared = {
  connectionRef: 'demo',
  replace: [{ key: 'label', value: 'example' }],
  lockTimeoutSeconds: 0,
  statementTimeoutSeconds: 35,
}
const original = { ...shared, kittingFile: 'original.sql', sqlVersion: 'v1', forceExecute: true }
const version = msg.apps.editor.steps.fields.sqlVersion
const access = (environmentId: string, permissions = [read, write, record]) => ({
  environmentId,
  permissions,
})

function mount(
  reply: (u: URL) => Response | Promise<Response>,
  permissions = [read, write, record],
  config: object = original,
  rows: object[] = [item],
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [
    { id: 'a', appId: 'app-a' },
    { id: 'b', appId: 'app-b' },
  ])
  for (const env of ['a', 'b'])
    client.setQueryData(authKeys.navigation(env), access(env, permissions))
  const calls: URL[] = []
  const checks: RequestInit[] = []
  const writes: {
    method: string
    path: string
    body: { steps: { config: object }[]; expectedRevision: string }
  }[] = []
  let head = {
    id: 't',
    name: '模板甲',
    version: 'v1',
    revision: 'rev-1',
    description: '',
    parameters: [],
    steps: [{ key: 's', type: 'sqlTool', name: '数据库脚本', config }],
  }
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const u = new URL(url, 'http://local')
    const path = u.pathname.replace(/^\/api\/v1\/environments\/[ab]/, '')
    if (init.method !== 'GET') {
      const body = JSON.parse(String(init.body))
      writes.push({ method: init.method!, path, body })
      if (path !== tpl || init.method !== 'PUT') return error(405)
      head = { ...head, ...body, revision: 'rev-2' }
      return json(head)
    }
    if (path === '/product-versions/candidates')
      return list(
        { id: 'v1', product: '样例', version: '1', name: '' },
        { id: 'v2', product: '样例', version: '2', name: '' },
      )
    if (path.endsWith('/files')) return list(...rows)
    if (path === endpoint) {
      calls.push(u)
      checks.push(init)
      return reply(u)
    }
    if (path.includes('/content')) throw new Error('不得读取正文')
    if (path === tpl) return json(head)
    if (path === tpl + '/versions')
      return json({
        templateId: 't',
        currentVersion: head.version,
        revision: head.revision,
        items: [
          {
            version: head.version,
            revision: head.revision,
            current: true,
            runGroups: [],
            stepCount: 1,
          },
        ],
      })
    if (path === tpl + '/stack-ops')
      return json({ templateId: 't', templateVersion: 'v1', commands: [], statusChecks: [] })
    if (path === '/deploy/step-types')
      return list({
        type: 'sqlTool',
        displayName: '数据库脚本',
        available: true,
        inputFields: [
          source('sqlContent'),
          source('sqlFile'),
          source('kittingFile'),
          { key: 'sqlVersion', type: 'string', requiredFor: ['sqlFile', 'kittingFile'] },
          { key: 'forceExecute', type: 'boolean' },
        ],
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
  return { calls, writes, router, client, checks }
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
  await click(C.replaceFile)
}
const replace = () => click(C.replace)
const save = async () => {
  await click('保存模板')
  await click('确认保存')
  await screen.findByText('模板已保存')
}

const chooseVersion = async (v = 1) => {
  fireEvent.mouseDown(await screen.findByLabelText(M.kitVersion))
  fireEvent.click(await screen.findByTitle('样例 · ' + v))
  await screen.findByText(item.relPath)
}
const ready = async () => {
  await open()
  await chooseVersion()
}
const checked = () => screen.findByText(new RegExp(L.checked))
const input = () => screen.getByLabelText<HTMLInputElement>(version)

it('点选才核一次，未知大小由服务端确认，版本另填，保存重开不再显示核验结论', async () => {
  const { calls, writes, router, checks } = mount(replyOk)
  await ready()
  expect(calls).toEqual([])
  await click(M.select)
  await checked()
  expect(calls).toHaveLength(1)
  expect(calls[0].pathname).toBe('/api/v1/environments/a' + endpoint)
  expect(Object.fromEntries(calls[0].searchParams)).toEqual(query)
  expect(checks[0].method).toBe('GET')
  expect(checks[0].headers).toMatchObject({ 'Cache-Control': 'no-store' })
  expect(screen.getByText(original.kittingFile)).toBeTruthy()
  await replace()
  expect(input().value).toBe('')
  fireEvent.change(input(), { target: { value: '新版本' } })
  await save()
  expect(writes).toHaveLength(1)
  expect(writes[0].body.steps[0].config).toEqual({
    ...shared,
    kittingFile: item.relPath,
    sqlVersion: '新版本',
    forceExecute: false,
  })
  await act(() => router.navigate('/away'))
  await act(() => router.navigate(page()))
  await steps()
  expect(screen.getByText(item.relPath)).toBeTruthy()
  expect(input().value).toBe('新版本')
  expect(document.body.textContent).not.toContain(item.sha256)
  expect(screen.queryByText(new RegExp(L.checked))).toBeNull()
  expect(calls).toHaveLength(1)
})

it('取消已验选择保留旧路径、强制执行和当前草稿，重选时重新核验', async () => {
  const { calls, writes } = mount(replyOk)
  await steps()
  fireEvent.change(input(), { target: { value: '未保存' } })
  for (let i = 0; i < 2; i++) {
    await click(C.replaceFile)
    await chooseVersion()
    await click(M.select)
    await checked()
    await click(msg.common.cancel)
    expect(input().value).toBe('未保存')
  }
  expect(calls).toHaveLength(2)
  expect(writes).toEqual([])
  await save()
  expect(writes[0].body.steps[0].config).toEqual({ ...original, sqlVersion: '未保存' })
})

it('清单、禁选项、超限、无效摘要和对象地址不能点选', async () => {
  const { calls } = mount(replyOk, undefined, original, [
    { ...row('manifest.yaml'), description: '容器清单' },
    { ...row('old.sql'), disabled: true },
    { ...row('big.sql'), sizeBytes: 4194305 },
    { ...row('broken.sql'), sha256: '' },
    row('s3://delivery/a.sql'),
    item,
  ])
  await ready()
  const actions = screen.getAllByRole<HTMLButtonElement>('button', { name: M.select })
  expect(actions.map((b) => b.disabled)).toEqual([true, true, true, true, true, false])
  for (const action of actions.slice(0, -1)) fireEvent.click(action)
  expect(calls).toEqual([])
})

it.each([
  '../a.sql',
  'a//b.sql',
  'a%2Fb.sql',
  'a%2e%2e.sql',
  'a%5Cb.sql',
  '/a.sql',
  'a\\b.sql',
  'a:ref.sql',
  'a?b.sql',
  'a#b.sql',
  'a.sql ',
  'a/./b.sql',
  'a.txt',
  '文'.repeat(340) + '.sql',
  'x'.repeat(509) + '.sql',
])('不可作为模板齐套 SQL 来源的路径 %#', (path) => expect(blocked(row(path))).toBeTruthy())

it.each([{ id: 'other' }, { sizeBytes: -1 }, { sizeBytes: 0.5 }, { sha256: 'g'.repeat(64) }])(
  '无效登记禁止核验 %#',
  (patch) => expect(blocked({ ...item, ...patch })).toBeTruthy(),
)

it.each([
  { versionId: 'other' },
  { relPath: 'other.sql' },
  { sha256: 'c'.repeat(64) },
  { sizeBytes: undefined },
  { sizeBytes: 0.1 },
  { sizeBytes: -1 },
  { sizeBytes: 4194305 },
  { sizeBytes: '123' },
  { extra: true },
])('回执字段、归属或字节数错误时拒绝确认 %#', (patch) => {
  expect(receipt({ ...ok, ...patch }, { version: 'v1', item })).toBeUndefined()
})

it('已知大小必须逐字节相同，4 MiB 可以选取', () => {
  const sizeBytes = 4194304
  const choice = { version: 'v1', item: { ...item, sizeBytes } }
  expect(receipt(ok, choice)).toBeUndefined()
  expect(receipt({ ...ok, sizeBytes }, choice)).toEqual(choice)
})

it.each([
  [400, L.invalid],
  [403, L.denied],
  [404, L.gone],
  [409, L.changed],
  [500, L.failed],
  [202, L.failed],
] as const)('拒绝和异常状态 %i 不显示原始错误、不可确认且不重试', async (status, hint) => {
  const { calls, writes } = mount(() => error(status))
  await ready()
  await click(M.select)
  await screen.findByText(hint)
  expect(document.body.innerHTML).not.toContain('private-marker')
  await replace()
  await screen.findByText(L.required)
  expect(calls).toHaveLength(1)
  expect(writes).toEqual([])
  expect(screen.getByText(original.kittingFile)).toBeTruthy()
})

it('另一文件失败后不得沿用旧成功', async () => {
  const { calls } = mount(
    (uri) => (uri.searchParams.get('relPath') === item.relPath ? replyOk() : error(409)),
    undefined,
    original,
    [item, row('other.sql')],
  )
  await ready()
  fireEvent.click(screen.getAllByText(M.select)[0])
  await checked()
  fireEvent.click(screen.getAllByRole('button', { name: M.select }).at(-1)!)
  await screen.findByText(L.changed)
  await replace()
  await screen.findByText(L.required)
  expect(calls).toHaveLength(2)
  expect(screen.queryByText(new RegExp(L.checked))).toBeNull()
})

it('无交付权限或只读不核验', async () => {
  const { calls, client } = mount(replyOk, [read, write])
  await open()
  await screen.findByText(L.denied)
  expect(screen.queryByLabelText(M.kitVersion)).toBeNull()
  await click(msg.common.cancel)
  act(() => {
    client.setQueryData(authKeys.navigation('a'), access('a', [read, record]))
  })
  await waitFor(() => expect(screen.queryByText(C.replaceFile)).toBeNull())
  expect(calls).toEqual([])
})

it.each(['取消', '换源', '换版本', '改搜索', '撤权', '换主体', '换环境'])(
  '%s 使在途核验失效',
  async (action) => {
    let finish!: (value: Response) => void
    const pending = new Promise<Response>((resolve) => {
      finish = resolve
    })
    const { calls, checks, writes, client, router } = mount(() => pending)
    await ready()
    await click(M.select)
    await screen.findByText(L.waiting)
    await replace()
    await screen.findByText(L.required)
    if (action === '取消') await click(msg.common.cancel)
    if (action === '换源') fireEvent.click(screen.getByText(M.sqlObject))
    if (action === '换版本') await chooseVersion(2)
    if (action === '改搜索')
      fireEvent.change(screen.getByLabelText(M.kitSearch), { target: { value: '新' } })
    if (action === '撤权')
      act(() => {
        client.setQueryData(authKeys.navigation('a'), access('a', [read, write]))
      })
    if (action === '换主体')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'other' } })
      })
    if (action === '换环境') await act(() => router.navigate(page('b')))
    await waitFor(() => expect(checks[0].signal?.aborted).toBe(true))
    await act(async () => finish(replyOk()))
    expect(calls).toHaveLength(1)
    expect(screen.queryByText(new RegExp(L.checked))).toBeNull()
    expect(writes).toEqual([])
  },
)

it('关闭后迟回 401 不跳转，当前有效会话 401 仍交给外壳', async () => {
  let finish!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const hit = vi.fn()
  setUnauthenticatedHandler(hit)
  const { calls } = mount(() => (calls.length === 1 ? pending : error(401)))
  await ready()
  await click(M.select)
  await click(msg.common.cancel)
  await act(async () => finish(error(401)))
  expect(hit).not.toHaveBeenCalled()
  await click(C.replaceFile)
  await chooseVersion()
  await click(M.select)
  await waitFor(() => expect(hit).toHaveBeenCalledTimes(1))
})

it('已核验后换版本失效，必须重新点选', async () => {
  const { calls } = mount(replyOk)
  await ready()
  await click(M.select)
  await checked()
  await chooseVersion(2)
  await replace()
  await screen.findByText(L.required)
  expect(calls).toHaveLength(1)
  expect(screen.getByText(original.kittingFile)).toBeTruthy()
})

it.each([
  ['versionId', L.version],
  ['relPath', L.path],
  ['sha256', L.digest],
])('400 错误定位 %s', async (field, hint) => {
  const { calls } = mount(() =>
    Response.json(
      { error: { code: 'BAD_REQUEST', message: 'private-marker', details: { field } } },
      { status: 400 },
    ),
  )
  await ready()
  await click(M.select)
  await screen.findByText(hint)
  expect(document.body.textContent).not.toContain('private-marker')
  await replace()
  await screen.findByText(L.required)
  expect(calls).toHaveLength(1)
})

it('另选文件可替换在途核验，旧成功不得覆盖新文件', async () => {
  let finish!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const other = row('second.sql')
  const { calls } = mount(
    (u) =>
      u.searchParams.get('relPath') === item.relPath
        ? pending
        : json({ ...ok, relPath: other.relPath }),
    undefined,
    original,
    [item, other],
  )
  await ready()
  fireEvent.click(screen.getAllByText(M.select)[0])
  await screen.findByText(L.waiting)
  fireEvent.click(screen.getAllByRole('button', { name: M.select }).at(-1)!)
  await checked()
  await act(async () => finish(replyOk()))
  await replace()
  expect(screen.getByText(other.relPath)).toBeTruthy()
  expect(screen.queryByText(item.relPath)).toBeNull()
  expect(calls).toHaveLength(2)
})

it('回执匹配后撤权，即使同一事件中的确认也不能提交', async () => {
  const { client, writes } = mount(replyOk)
  await ready()
  await click(M.select)
  await checked()
  const button = screen.getByRole('button', { name: C.replace })
  act(() => {
    client.setQueryData(authKeys.navigation('a'), access('a', [read, write]))
    fireEvent.click(button)
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.getByText(original.kittingFile)).toBeTruthy()
  expect(input().value).toBe('v1')
  expect(writes).toEqual([])
})
