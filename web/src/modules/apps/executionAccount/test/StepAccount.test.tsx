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
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'
import { findOption } from '@/testing/select'

const record = 'ops.record:read'
const write = 'deploy.template:write'
const read = 'deploy.template:read'
const label = msg.apps.editor.steps.fields.execUser
const T = msg.ops.accountChoice
const page = (env = 'a') => '/console/env/' + env + '/apps/templates/t/edit'
const tpl = '/deploy/templates/t'
const candidates = '/ops/accounts/candidates'
const cursor = 'files+/%'
const digest = 'b'.repeat(64)
const account = (id = 'svc', disabled = false) => ({
  id,
  name: '名称-' + id,
  disabled,
  recordId: 'db-private',
  password: 'secret-marker',
})
const library = {
  id: 'registered',
  scriptName: '登记脚本甲',
  name: '登记脚本甲',
  type: 'shell',
  status: 'approved',
  sha256: digest,
  executeUser: 'fixed',
}
const inline = {
  scriptContent: 'echo sample',
  scriptType: 'shell',
  hosts: ['alpha'],
  executeUser: 'legacy',
}
const scriptInputs = [
  sourceField('scriptId'),
  sourceField('scriptContent'),
  { key: 'scriptType', type: 'string' },
]
function sourceField(key: string) {
  return { key, type: 'string', choice: 'source', required: false }
}
const json = (value: unknown) => Response.json(value)
const list = (...items: unknown[]) => json({ items })
const error = (status: number) =>
  Response.json({ error: { message: 'private-marker' } }, { status })
const source = (key: string) => ({ key, type: 'string', choice: 'source', required: false })
const original = {
  repositoryFileId: 'old',
  repositoryFileSha256: 'a'.repeat(64),
  targetPath: '/srv/demo.txt',
  hosts: ['alpha'],
  execUser: 'svc',
  mode: 416,
}
const access = (environmentId: string, permissions = [read, write, record]) => ({
  environmentId,
  permissions,
})

function mount(
  reply: (u: URL) => Response | Promise<Response>,
  permissions = [read, write, record],
  config: object = original,
  type = 'sendFile',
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
    steps: [{ key: 's', type, name: '样例', config }],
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
    if (path === '/ops/scripts') return list(library)
    if (path === candidates) {
      calls.push(u)
      return reply(u)
    }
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
        type,
        displayName: '样例',
        available: true,
        inputFields: [
          ...(type === 'script'
            ? scriptInputs
            : [
                source('repositoryFileId'),
                source('repositoryFileSha256'),
                { key: 'targetPath', type: 'string' },
              ]),
          { key: 'execUser', type: 'string', required: true },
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
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const steps = async () => {
  await screen.findByDisplayValue('模板甲')
  fireEvent.click(await screen.findByRole('tab', { name: /部署步骤/ }))
}
const box = () => screen.getByRole<HTMLInputElement>('combobox', { name: label })
const open = () => fireEvent.mouseDown(box())
const pick = async (id: string) => fireEvent.click(await findOption('名称-' + id + ' (' + id + ')'))
const save = async () => {
  await click('保存模板')
  await click('确认保存')
  await screen.findByText('模板已保存')
}

for (const type of ['script', 'sendFile']) {
  it(type + ' 选用、搜索翻页改选只存用户名，重开保留目标与步骤原值', async () => {
    const initial = type === 'script' ? inline : original
    const { calls, writes, router } = mount(
      (u) =>
        u.searchParams.has('cursor')
          ? list(account('runner'))
          : json({
              items: [account('first'), account('bad', true), account('bad user')],
              nextCursor: cursor,
            }),
      undefined,
      initial,
      type,
    )
    await steps()
    await screen.findByText(type === 'script' ? 'legacy' : 'svc')
    expect(calls).toHaveLength(0)
    open()
    await pick('first')
    expect(writes).toEqual([])
    open()
    fireEvent.change(box(), { target: { value: ' runner ' } })
    await waitFor(() => expect(calls.at(-1)?.searchParams.get('q')).toBe('runner'))
    await click(M.more)
    await pick('runner')
    expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({
      q: 'runner',
      cursor,
      limit: '20',
    })
    expect(document.body.innerHTML).not.toContain('secret-marker')
    expect(document.body.innerHTML).not.toContain('db-private')
    await save()
    expect(writes).toHaveLength(1)
    expect(writes[0]).toMatchObject({
      method: 'PUT',
      path: tpl,
      body: { expectedRevision: 'rev-1' },
    })
    expect(writes[0].body.steps[0].config).toEqual(
      type === 'script'
        ? {
            hosts: inline.hosts,
            scriptType: inline.scriptType,
            scriptContent: inline.scriptContent,
            execUser: 'runner',
          }
        : { ...original, execUser: 'runner' },
    )
    const n = calls.length
    await act(() => router.navigate('/away'))
    await act(() => router.navigate(page()))
    await steps()
    await screen.findByText('runner')
    expect(calls).toHaveLength(n)
  })
}

it('禁用、非法用户名和退出搜索不改旧稿，未选择时保留旧别名', async () => {
  const { writes } = mount(
    () => list(account('disabled', true), account('invalid name')),
    undefined,
    inline,
    'script',
  )
  await steps()
  open()
  await pick('disabled')
  await pick('invalid name')
  fireEvent.keyDown(box(), { key: 'Escape', keyCode: 27 })
  await screen.findByText('legacy')
  fireEvent.change(screen.getByLabelText('步骤名称'), { target: { value: '已修改' } })
  await save()
  expect(writes[0].body.steps[0].config).toEqual(inline)
})

it.each([
  [read, write],
  [read, record],
])('缺读取或模板维护权限不请求账号 %#', async (...permissions) => {
  const { calls } = mount(() => list(account()), permissions)
  await steps()
  await screen.findByText('svc')
  expect(box().disabled).toBe(true)
  open()
  expect(calls).toEqual([])
})
it.each([
  [() => list(), T.empty],
  [() => error(403), T.denied],
  [() => error(404), T.missing],
  [() => error(500), T.failed],
] as const)('空候选或读取失败保留既有用户名 %#', async (reply, tip) => {
  const { writes } = mount(reply)
  await steps()
  open()
  await screen.findByText(tip)
  expect(screen.getByText('svc')).toBeTruthy()
  expect(writes).toEqual([])
})

it('登记脚本已绑定的账号只读，不能改成其他用户名', async () => {
  const { calls } = mount(
    () => list(account('other')),
    undefined,
    { scriptId: library.id, scriptDigest: digest, execUser: 'fixed' },
    'script',
  )
  await steps()
  await screen.findByText(T.bound)
  expect(box().disabled).toBe(true)
  expect(screen.getByText('fixed')).toBeTruthy()
  expect(calls).toEqual([])
})
it('登记账号不一致时只允许选择已绑定的候选', async () => {
  const { writes } = mount(
    () => list(account('other'), account('fixed')),
    undefined,
    { scriptId: library.id, scriptDigest: digest, execUser: 'old' },
    'script',
  )
  await steps()
  await screen.findByText(L.mismatch + ' fixed')
  open()
  await pick('other')
  await pick('fixed')
  await screen.findByText(T.bound)
  await save()
  expect(writes[0].body.steps[0].config).toEqual({
    scriptId: library.id,
    scriptDigest: digest,
    execUser: 'fixed',
  })
})
it('环境切换和权限收回后丢弃原候选', async () => {
  let release!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { calls, client, router } = mount((u) =>
    u.pathname.includes('/a/') ? pending : list(account('new')),
  )
  await steps()
  open()
  await waitFor(() => expect(calls).toHaveLength(1))
  await act(() => router.navigate(page('b')))
  await steps()
  open()
  await screen.findByText('名称-new (new)')
  await act(async () => release(list(account('stale'))))
  expect(screen.queryByText('名称-stale (stale)')).toBeNull()
  await act(async () => {
    client.setQueryData(authKeys.navigation('b'), access('b', [read, write]))
  })
  await waitFor(() => expect(box().disabled).toBe(true))
  expect(screen.getByText('svc')).toBeTruthy()
  expect(calls.map((u) => u.pathname)).toEqual(
    ['a', 'b'].map((x) => '/api/v1/environments/' + x + candidates),
  )
})
