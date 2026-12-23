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
import { declaredFields, fieldError, remainingIssues, replaceSource } from '../../stepInputs'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const record = 'ops.record:read'
const write = 'deploy.template:write'
const read = 'deploy.template:read'
const C = msg.apps.components
const page = (env = 'a') => '/console/env/' + env + '/apps/templates/t/edit'
const tpl = '/deploy/templates/t'
const candidates = '/deploy/software-files/candidates'
const headers = ['repositoryFileId', 'repositoryFileSha256']
const cursor = 'files+/%'
const digest = 'b'.repeat(64)
const file = (id = 'one') => ({ id, name: id + '.txt', sha256: 'a'.repeat(64), sizeBytes: 0 })
const json = (value: unknown) => Response.json(value)
const list = (...items: unknown[]) => json({ items })
const error = (status: number) =>
  Response.json({ error: { message: 'private-marker' } }, { status })
const source = (key: string) => ({ key, type: 'string', choice: 'source', required: false })
const original = {
  filePath: 'old',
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
    steps: [{ key: 's', type: 'sendFile', name: '文件分发', config }],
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
    if (path === '/deploy/template-attachments/candidates') return list(file('attachment'))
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
        type: 'sendFile',
        displayName: '文件分发',
        available: true,
        inputFields: [
          source('filePath'),
          source('kittingFile'),
          ...headers.map(source),
          { key: 'targetPath', type: 'string' },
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
        details: {
          fields: [{ field: 'steps[0].config.repositoryFileSha256', message: '来源已失效' }],
        },
      },
    },
    { status },
  )
}
const chooseSource = async (name = L.title) =>
  fireEvent.click(await screen.findByRole('radio', { name }))
const pair = { repositoryFileId: 'second', repositoryFileSha256: digest }
const choose = async () => {
  await open()
  await chooseSource()
  await click(M.select)
  await replace()
  await screen.findByText('second')
}
const second = { ...file('second'), sha256: digest }

it('两字段只出一个选项。选择后取消不改旧值，翻页改选并保存，重开保留编号与摘要', async () => {
  const { calls, writes, router } = mount((u) =>
    u.searchParams.has('cursor')
      ? list(second)
      : json({
          items: [{ ...file(), body: 'private-marker', location: 'private-marker' }],
          nextCursor: cursor,
        }),
  )
  await open()
  expect(calls).toEqual([])
  await chooseSource()
  await screen.findByText('one.txt')
  expect(screen.getAllByRole('radio', { name: L.title })).toHaveLength(1)
  expect(document.body.innerHTML).not.toContain('private-marker')
  await click(M.select)
  await click(msg.common.cancel)
  await screen.findByText('old')
  expect(writes).toEqual([])
  await click(C.replaceFile)
  await chooseSource()
  await screen.findByText('one.txt')
  search('q+ %')
  await screen.findByText('one.txt')
  await click(M.more)
  await screen.findByText('second.txt')
  expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({ q: 'q+ %', limit: '20', cursor })
  const options = screen.getAllByRole('button', { name: M.select })
  fireEvent.click(options[0])
  fireEvent.click(options[1])
  expect(screen.queryByDisplayValue(digest)).toBeNull()
  await replace()
  await screen.findByText('second')
  expect(screen.getByText(digest)).toBeTruthy()
  expect(writes).toEqual([])
  await save()
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({ method: 'PUT', path: tpl, body: { expectedRevision: 'rev-1' } })
  expect(writes[0].body.steps[0].config).toEqual({
    ...pair,
    targetPath: original.targetPath,
    hosts: original.hosts,
    execUser: original.execUser,
    mode: original.mode,
  })
  const count = calls.length
  await act(() => router.navigate('/away'))
  await act(() => router.navigate(page()))
  await steps()
  await screen.findByText('second')
  expect(screen.getByText(digest)).toBeTruthy()
  expect(calls).toHaveLength(count)
}, 12000)

it('改回模板附件时清除两个仓库字段，不混存齐套、内联和别名', async () => {
  const { writes } = mount(() => list(second), undefined, {
    ...pair,
    targetPath: original.targetPath,
  })
  await open()
  await chooseSource(M.attachment)
  await screen.findByText('attachment.txt')
  await click(M.select)
  await replace()
  await save()
  expect(writes[0].body.steps[0].config).toEqual({
    filePath: 'attachment',
    targetPath: original.targetPath,
  })
  expect(
    replaceSource(
      { ...pair, sourcePath: 'f', content: 'inline', path: '/old' },
      false,
      'kittingFile',
      'kit',
    ),
  ).toEqual({ targetPath: '/old', kittingFile: 'kit' })
})

it('从旧内联切到仓库不残留旧来源', async () => {
  const { writes } = mount(() => list(second), undefined, {
    sourcePath: 'f',
    filePath: 'f',
    content: 'old',
    kittingFile: 'kit',
    path: '/target',
    hostInfos: 'node',
    execUser: 'svc',
  })
  await choose()
  await save()
  expect(writes[0].body.steps[0].config).toEqual({
    ...pair,
    targetPath: '/target',
    hostInfos: 'node',
    execUser: 'svc',
  })
})

it.each([[read], [read, record], [read, write]])('权限不全不读仓库 %#', async (...permissions) => {
  const { calls, writes } = mount(() => list(file()), permissions)
  await steps()
  await screen.findByText('old')
  if (permissions.includes(write)) {
    await click(C.replaceFile)
    await screen.findByText('attachment.txt')
    expect(screen.queryByRole('radio', { name: L.title })).toBeNull()
  } else expect(screen.queryByText(C.replaceFile)).toBeNull()
  expect(calls).toEqual([])
  expect(writes).toEqual([])
})

it.each([
  [() => list(), L.empty],
  [() => error(403), L.denied],
  [() => error(404), L.gone],
  [() => error(500), L.bad],
  [() => list({ ...file(), sha256: '' }), L.bad],
  [() => list({ ...file(), sizeBytes: 33554433 }), L.bad],
] as const)('空页、拒绝或无效候选不能选用 %#', async (reply, notice) => {
  const { calls, writes } = mount(reply)
  await open()
  await chooseSource()
  await screen.findByText(notice)
  expect(screen.queryByText(M.select)).toBeNull()
  expect(document.body.textContent).not.toContain('private-marker')
  await click(msg.common.cancel)
  await screen.findByText('old')
  expect(calls).toHaveLength(1)
  expect(writes).toEqual([])
})

it.each([422, 409, 403])('保存返回 %i 时保留成对字段，不回退不重发', async (status) => {
  const { writes } = mount(() => list(second), undefined, original, status)
  await choose()
  await click('保存模板')
  await click('确认保存')
  await waitFor(() => expect(writes).toHaveLength(1))
  if (status === 422)
    await waitFor(() => expect(screen.getAllByText(/来源已失效/).length).toBeGreaterThan(0))
  expect(screen.getByText('second')).toBeTruthy()
  expect(screen.getByText(digest)).toBeTruthy()
  expect(writes[0].body.steps[0].config).not.toHaveProperty('filePath')
  expect(writes).toHaveLength(1)
})

it('只有两个来源字段均有效时才开放，失效错误跟随成对字段清除', () => {
  const fields = [source('filePath'), ...headers.map(source)]
  const descriptor = {
    type: 'sendFile',
    displayName: '文件分发',
    targetsHosts: true,
    category: 'file',
  }
  for (const f of [fields.slice(0, 2), [...fields.slice(0, 2), { ...fields[2], choice: '' }]]) {
    expect(declaredFields({ ...descriptor, inputFields: f })).toEqual([fields[0]])
  }
  expect(fieldError([{ path: 'config.repositoryFileId', message: '失效' }], 'file-source')).toBe(
    '失效',
  )
  const step = { key: 's', name: '分发', type: 'sendFile', config: pair }
  const errors = headers.map((key) => ({ field: 'steps[0].config.' + key, message: '失效' }))
  expect(
    remainingIssues(
      errors,
      [step],
      [{ ...step, config: { ...pair, repositoryFileSha256: 'c'.repeat(64) } }],
    ),
  ).toEqual([])
})

it('确认同轮撤销仓库权限不回填', async () => {
  const { client, writes } = mount(() => list(second))
  await open()
  await chooseSource()
  await click(M.select)
  const ok = screen.getByRole('button', { name: C.replace })
  act(() => {
    client.setQueryData(authKeys.navigation('a'), access('a', [read, write]))
    fireEvent.click(ok)
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await screen.findByText('old')
  expect(writes).toEqual([])
})

it('切环境后旧搜索迟回不显示，切来源后游标与选择清空', async () => {
  let release!: (value: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { calls, router } = mount((u) => (u.pathname.includes('/a/') ? pending : list(second)))
  await open()
  await chooseSource()
  await waitFor(() => expect(calls).toHaveLength(1))
  await act(() => router.navigate(page('b')))
  await open()
  await chooseSource()
  await screen.findByText('second.txt')
  await act(async () => release(list(file('stale'))))
  expect(screen.queryByText('stale.txt')).toBeNull()
  await click(M.select)
  await chooseSource(M.attachment)
  await screen.findByText('attachment.txt')
  await chooseSource()
  await screen.findByText('second.txt')
  await replace()
  await screen.findByText(L.pick)
  expect(calls.every((u) => !u.searchParams.has('cursor'))).toBe(true)
})
