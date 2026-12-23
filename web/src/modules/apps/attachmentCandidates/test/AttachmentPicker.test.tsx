import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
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

const write = 'deploy.template:write'
const read = 'deploy.template:read'
const C = msg.apps.components
const page = (env = 'a') => '/console/env/' + env + '/apps/templates/t/edit'
const tpl = '/deploy/templates/t'
const candidates = '/deploy/template-attachments/candidates'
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
const access = (environmentId: string, permissions = [read, write]) => ({
  environmentId,
  permissions,
})

function mount(
  reply: (u: URL) => Response | Promise<Response>,
  permissions = [read, write],
  config: object = original,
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
      head = { ...head, ...body, revision: 'rev-2' }
      return json(head)
    }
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

it('搜索翻页后改选，保存只写编号，重开保留旧目标和版本保护', async () => {
  const cursor = 'page+/= %'
  const { calls, writes, router } = mount((u) =>
    u.searchParams.has('cursor')
      ? list(file('second'))
      : json({
          items: [{ ...file(), body: 'private-marker', storagePath: 'private-marker' }],
          nextCursor: cursor,
        }),
  )
  await steps()
  expect(calls).toEqual([])
  await click(C.replaceFile)
  await screen.findByText('one.txt')
  expect(document.body.innerHTML).not.toContain('private-marker')
  expect(screen.getByText(/0 字节/)).toBeTruthy()
  await click(M.select)
  await click(msg.common.cancel)
  expect(await screen.findByText('old')).toBeTruthy()
  expect(writes).toEqual([])
  await click(C.replaceFile)
  await screen.findByText('one.txt')
  search('q+ %')
  await screen.findByText('one.txt')
  await click(M.more)
  await screen.findByText('second.txt')
  expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({ q: 'q+ %', limit: '20', cursor })
  const options = screen.getAllByRole('button', { name: M.select })
  fireEvent.click(options[0])
  fireEvent.click(options[1])
  await replace()
  await screen.findByText('second')
  expect(writes).toEqual([])
  await save()
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({ method: 'PUT', path: tpl, body: { expectedRevision: 'rev-1' } })
  expect(writes[0].body.steps[0].config).toEqual({ ...original, filePath: 'second' })
  expect(JSON.stringify(writes)).not.toContain('private-marker')
  await act(() => router.navigate('/away'))
  await act(() => router.navigate(page()))
  await steps()
  await screen.findByText('second')
  expect(calls).toHaveLength(4)
})

it('旧内联、旧目标及附件别名仅在明确更换时迁入标准字段', async () => {
  const { writes } = mount(() => list(file('next')), [read, write], {
    sourcePath: 'old',
    path: '/tmp/target',
    content: 'private-marker',
    execUser: 'svc',
  })
  await open()
  expect(document.body.textContent).not.toContain('private-marker')
  await click(M.select)
  await replace()
  await save()
  expect(writes[0].body.steps[0].config).toEqual({
    filePath: 'next',
    targetPath: '/tmp/target',
    execUser: 'svc',
  })
})

it.each([
  [() => list(), L.empty],
  [() => error(403), L.denied],
  [() => error(404), L.missing],
  [() => error(500), L.bad],
  [() => list({ ...file(), sha256: 'A'.repeat(64) }), L.bad],
  [() => list({ ...file(), sizeBytes: 33554433 }), L.bad],
  [() => list({ ...file(), sha256: '' }), L.bad],
  [() => list({ ...file(), sizeBytes: -1 }), L.bad],
] as const)('空列表、拒绝、异常或无效元数据不可替换 %#', async (reply, notice) => {
  const { calls, writes } = mount(reply)
  await open()
  await screen.findByText(notice)
  expect(screen.queryByText(M.select)).toBeNull()
  expect(document.body.textContent).not.toContain('private-marker')
  await click(msg.common.cancel)
  await screen.findByText('old')
  expect(calls).toHaveLength(1)
  expect(writes).toEqual([])
})

it('附件恰为上限仍可选，切换应用后丢弃原选择', async () => {
  const { client, writes } = mount(() => list({ ...file(), sizeBytes: 33554432 }))
  await open()
  await click(M.select)
  await screen.findByText(L.chosen)
  await act(async () => {
    client.setQueryData(envKeys.list, [{ id: 'a', appId: 'another' }])
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  // 原编辑器按应用重新挂载，回到基础信息。重新进入步骤核对保存值。
  await steps()
  await screen.findByText('old')
  expect(screen.queryByText(L.chosen)).toBeNull()
  expect(writes).toEqual([])
})

it('无模板维护权限不拉候选', async () => {
  const { calls, writes } = mount(() => list(file()), [read])
  await steps()
  await screen.findByText('old')
  expect(screen.queryByText(C.replaceFile)).toBeNull()
  expect(calls).toEqual([])
  expect(writes).toEqual([])
})

it('改搜索或切换到齐套来源不复用附件选择', async () => {
  const { writes } = mount((u) => (u.searchParams.has('q') ? list() : list(file())))
  await open()
  await click(M.select)
  search('missing')
  await screen.findByText(L.noMatch)
  await replace()
  await screen.findByText(L.pick)
  const dialog = within(screen.getByRole('dialog'))
  fireEvent.click(dialog.getByRole('radio', { name: M.kittingFile }))
  await screen.findByText(M.noAccess)
  await click(msg.common.cancel)
  await screen.findByText('old')
  expect(writes).toEqual([])
})

it('确认同轮撤权不回填旧选择', async () => {
  const { client, writes } = mount(() => list(file()))
  await open()
  await click(M.select)
  const confirm = screen.getByRole('button', { name: C.replace })
  act(() => {
    client.setQueryData(authKeys.navigation('a'), access('a', [read]))
    fireEvent.click(confirm)
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await screen.findByText('old')
  expect(writes).toEqual([])
})

it('切环境后旧候选迟回不进入新编辑器', async () => {
  let release!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { router, calls } = mount((u) =>
    u.pathname.includes('/a/') ? pending : list(file('fresh')),
  )
  await open()
  await waitFor(() => expect(calls).toHaveLength(1))
  await act(() => router.navigate(page('b')))
  await open()
  await screen.findByText('fresh.txt')
  await act(async () => release(list(file('stale'))))
  expect(screen.queryByText('stale.txt')).toBeNull()
  expect(calls.map((u) => u.pathname)).toEqual(
    ['a', 'b'].map((env) => '/api/v1/environments/' + env + candidates),
  )
})
