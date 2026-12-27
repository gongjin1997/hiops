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
import { validFile } from '../candidates'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const record = 'delivery.project:read'
const write = 'deploy.template:write'
const read = 'deploy.template:read'
const C = msg.apps.components
const page = (env = 'a') => '/console/env/' + env + '/apps/templates/t/edit'
const tpl = '/deploy/templates/t'
const candidates = '/deploy/sql-files/candidates'
const cursor = 'files+/%'
const first = {
  path: 'old/test.sql',
  sqlFile: 's3://delivery/old/test.sql',
  sizeBytes: 5,
  sha256: 'a'.repeat(64),
}
const last = {
  path: '中文/测试 + 2.sql',
  sqlFile: 's3://delivery/中文/测试 + 2.sql',
  sizeBytes: 4194304,
  sha256: 'b'.repeat(64),
}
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
const original = { ...shared, sqlFile: 'original.sql', sqlVersion: 'v1', forceExecute: true }
const version = msg.apps.editor.steps.fields.sqlVersion
const access = (environmentId: string, permissions = [read, write, record]) => ({
  environmentId,
  permissions,
})

function mount(
  reply: (u: URL) => Response | Promise<Response>,
  permissions = [read, write, record],
  config: object = original,
  failure?: number,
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
      if (failure) return jsonFailure(failure)
      head = { ...head, ...body, revision: 'rev-2' }
      return json(head)
    }
    if (path === candidates) {
      calls.push(u)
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
  return { calls, writes, router, client }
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
const search = (value: string) =>
  fireEvent.change(screen.getByLabelText(L.search), { target: { value } })
const save = async () => {
  await click('保存模板')
  await click('确认保存')
  await screen.findByText('模板已保存')
}

function jsonFailure(status: number) {
  return Response.json(
    {
      error: {
        code: status === 422 ? 'VALIDATION_FAILED' : 'CONFLICT',
        message: '保存失败',
        details: { fields: [{ field: 'steps[0].config.sqlFile', message: '来源已失效' }] },
      },
    },
    { status },
  )
}

const input = () => screen.getByLabelText<HTMLInputElement>(version)
const setVersion = (value: string) => fireEvent.change(input(), { target: { value } })
const chosen = { ...shared, sqlFile: last.sqlFile, sqlVersion: '用户版本', forceExecute: false }

it('打开才读本环境，按搜索分页选末项，版本手填，保存重开只存原始引用', async () => {
  const { calls, writes, router } = mount((url) =>
    url.searchParams.has('cursor')
      ? list({ ...last, extra: 'private-marker' })
      : json({ items: [first], nextCursor: cursor }),
  )
  await steps()
  expect(calls).toHaveLength(0)
  expect(input().value).toBe('v1')
  await click(C.replaceFile)
  await screen.findByText(first.path)
  expect(calls[0].pathname).toBe('/api/v1/environments/a' + candidates)
  expect(Object.fromEntries(calls[0].searchParams)).toEqual({ limit: '20' })
  await click(M.select)
  search('  中文 +  ')
  await waitFor(() => expect(calls.at(-1)?.searchParams.get('q')).toBe('中文 +'))
  await click(M.more)
  await screen.findByText(last.path)
  expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({
    q: '中文 +',
    limit: '20',
    cursor,
  })
  expect(document.body.innerHTML).not.toContain('private-marker')
  expect(document.body.textContent).toContain(last.sha256)
  fireEvent.click(screen.getAllByRole('button', { name: M.select })[1])
  await replace()
  expect(input().value).toBe('')
  expect(writes).toEqual([])
  setVersion('用户版本')
  await save()
  expect(writes).toHaveLength(1)
  expect(writes[0].body.steps[0].config).toEqual(chosen)
  const n = calls.length
  await act(() => router.navigate('/away'))
  await act(() => router.navigate(page()))
  await steps()
  expect(input().value).toBe('用户版本')
  expect(screen.getByText(last.sqlFile)).toBeTruthy()
  expect(calls).toHaveLength(n)
})

it('改选后取消，旧引用、版本、强制执行和其余草稿原样保留', async () => {
  const { writes } = mount(() => list(last))
  await steps()
  setVersion('草稿')
  await click(C.replaceFile)
  await click(M.select)
  await click(msg.common.cancel)
  expect(screen.getByText(original.sqlFile)).toBeTruthy()
  expect(input().value).toBe('草稿')
  expect(writes).toEqual([])
  await save()
  expect(writes[0].body.steps[0].config).toEqual({ ...original, sqlVersion: '草稿' })
})

it('重选同一文件不重置版本或强制执行', async () => {
  const { writes } = mount(() => list(first), undefined, { ...original, sqlFile: first.sqlFile })
  await open()
  await click(M.select)
  await replace()
  setVersion('v2')
  await save()
  expect(writes[0].body.steps[0].config).toEqual({
    ...original,
    sqlFile: first.sqlFile,
    sqlVersion: 'v2',
  })
})

it('无模板写权只读，拒绝预取', async () => {
  const { calls, writes } = mount(() => list(last), [read, record])
  await steps()
  expect(screen.queryByText(C.replaceFile)).toBeNull()
  expect(input().disabled).toBe(true)
  expect(calls).toEqual([])
  expect(writes).toEqual([])
})

it.each(['无交付读权', '错环境', '应用缺失'])('%s 不读候选或允许手填', async (reason) => {
  const { client, calls, writes } = mount(
    () => list(last),
    reason === '无交付读权' ? [read, write] : undefined,
  )
  if (reason === '错环境') client.setQueryData(authKeys.navigation('a'), access('b'))
  if (reason === '应用缺失') client.setQueryData(envKeys.list, [{ id: 'a' }])
  await steps()
  if (reason === '错环境') expect(screen.queryByText(C.replaceFile)).toBeNull()
  else {
    await click(C.replaceFile)
    await screen.findByText(L.denied)
  }
  expect(screen.queryByLabelText(C.sqlFile)).toBeNull()
  expect(calls).toEqual([])
  expect(writes).toEqual([])
})

it.each([
  [() => list(), L.empty],
  [() => error(400), L.query],
  [() => error(403), L.denied],
  [() => error(404), L.missing],
  [() => error(409), L.unavailable],
  [() => error(422), L.query],
  [() => error(500), L.failed],
  [() => json({}), L.invalid],
  [() => list({ ...first, sqlFile: undefined }), L.invalid],
  [() => list(first, first), L.invalid],
  [() => json({ items: [], nextCursor: 1 }), L.invalid],
] as const)('空列表、不可用、拒绝和畸形结果分别提示，不能替换旧来源 %#', async (reply, hint) => {
  const { calls, writes } = mount(reply)
  await open()
  await screen.findByText(hint)
  if (hint !== L.empty) expect(screen.queryByText(L.empty)).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-marker')
  expect(screen.queryByText(M.select)).toBeNull()
  await replace()
  expect(writes).toEqual([])
  expect(calls).toHaveLength(1)
})

it.each([
  { sizeBytes: -1 },
  { sizeBytes: 4.1 },
  { sizeBytes: 4194305 },
  { path: '/abs' },
  { path: 'a/../b' },
  { path: 'https://host/link' },
  { sqlFile: first.path },
  { sqlFile: 's3://other/old/test.sql' },
  { sqlFile: 's3://delivery/log.txt', path: 'log.txt' },
  { sqlFile: 's3://delivery/different.sql' },
  { sqlFile: 's3://delivery/a:S3File:b.sql', path: 'a:S3File:b.sql' },
  { sqlFile: '/console/env/a' },
  { sqlFile: 'https://host/link' },
  { sqlFile: ' ' },
  { sqlFile: 'x'.repeat(513) },
  { sha256: 'A'.repeat(64) },
  { sha256: 'f' },
])('拒绝无效元数据或引用 %#', (patch) => expect(validFile({ ...first, ...patch })).toBe(false))

it('搜索没有匹配项与空库分开，查询后不能确认上一次选择', async () => {
  const { writes } = mount((u) => (u.searchParams.get('q') ? list() : list(first)))
  await open()
  await click(M.select)
  search('不存在')
  await screen.findByText(L.noMatch)
  await replace()
  await screen.findByText(L.pick)
  expect(writes).toEqual([])
  expect(screen.queryByText(first.path)).toBeNull()
})

it('加载下一页遭拒后，不允许确认之前的选择', async () => {
  const { calls, writes } = mount((u) =>
    u.searchParams.has('cursor') ? error(409) : json({ items: [first], nextCursor: cursor }),
  )
  await open()
  await click(M.select)
  await click(M.more)
  await screen.findByText(L.unavailable)
  expect(screen.queryByText(first.path)).toBeNull()
  await replace()
  await screen.findByText(L.pick)
  expect(calls).toHaveLength(2)
  expect(writes).toEqual([])
})

it.each(['撤权', '换主体', '换应用'])('%s 清除选中项，旧确认不能写入', async (kind) => {
  const { client, writes } = mount(() => list(last))
  await open()
  await click(M.select)
  const confirm = screen.getByRole('button', { name: C.replace })
  act(() => {
    if (kind === '撤权') client.setQueryData(authKeys.navigation('a'), access('a', [read, write]))
    if (kind === '换主体') client.setQueryData(authKeys.me, { user: { id: 'other' } })
    if (kind === '换应用') client.setQueryData(envKeys.list, [{ id: 'a', appId: 'new' }])
    fireEvent.click(confirm)
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  if (kind === '换应用') await steps()
  expect(input().value).toBe('v1')
  expect(screen.getByText(original.sqlFile)).toBeTruthy()
  expect(writes).toEqual([])
})

it.each([200, 401])('换环境后旧 %i 迟回不误选、跳转或显示旧选项', async (status) => {
  const unauth = vi.fn()
  setUnauthenticatedHandler(unauth)
  let finish!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { calls, writes, router } = mount((u) =>
    u.pathname.includes('/a/') ? pending : list(last),
  )
  await open()
  await waitFor(() => expect(calls).toHaveLength(1))
  await act(() => router.navigate(page('b')))
  await open()
  await screen.findByText(last.path)
  await act(async () => finish(status === 200 ? list(first) : error(status)))
  expect(unauth).not.toHaveBeenCalled()
  expect(screen.queryByText(first.path)).toBeNull()
  expect(screen.getByText(last.path)).toBeTruthy()
  expect(calls).toHaveLength(2)
  expect(writes).toEqual([])
})

it('当前 401 仍沿用会话失效处理', async () => {
  const unauth = vi.fn()
  setUnauthenticatedHandler(unauth)
  mount(() => error(401))
  await open()
  await waitFor(() => expect(unauth).toHaveBeenCalledTimes(1))
})

it('保存时 422 仍保留已选引用与版本，未回退、未重放', async () => {
  const { writes } = mount(() => list(last), undefined, original, 422)
  await open()
  await click(M.select)
  await replace()
  setVersion('用户版本')
  await click('保存模板')
  await click('确认保存')
  await screen.findAllByText('来源已失效')
  expect(document.querySelector('[data-field="file-source"]')?.textContent).toContain('来源已失效')
  expect(screen.getByText(last.path)).toBeTruthy()
  expect(input().value).toBe('用户版本')
  expect(writes).toHaveLength(1)
  expect(writes[0].body.steps[0].config).toEqual(chosen)
})

it('按同源样例只传原生引用和手填版本，重开不预读', async () => {
  const item = {
    path: 'migrations/upgrade.sql',
    sqlFile: 's3://delivery/migrations/upgrade.sql',
    sizeBytes: 16,
    sha256: 'dbd2f027782b8fa85ce97e9d61fbcd5f9133d7bf8d9f50311551caa2e53100b2',
  }
  const { calls, router, writes } = mount(
    (u) => (u.searchParams.get('q') === 'upgrade' ? list(item) : list()),
    undefined,
    { connectionRef: 'demo-db' },
  )
  await open()
  await screen.findByText(L.empty)
  search('upgrade')
  await click(M.select)
  await replace()
  expect(input().value).toBe('')
  setVersion('v1')
  await save()
  expect(writes).toHaveLength(1)
  expect(writes[0].body.steps[0].config).toEqual({
    connectionRef: 'demo-db',
    sqlFile: 's3://delivery/migrations/upgrade.sql',
    sqlVersion: 'v1',
    forceExecute: false,
  })
  await act(() => router.navigate('/away'))
  await act(() => router.navigate(page()))
  await steps()
  expect(screen.getByText(item.sqlFile)).toBeTruthy()
  expect(input().value).toBe('v1')
  expect(calls).toHaveLength(2)
})
