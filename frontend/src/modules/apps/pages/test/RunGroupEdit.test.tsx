import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../../routes'
import { ConfirmProvider } from '@/kit'

// 组合模板改、删、有版本（页面设计「组合模板」，开发清单 P6-08）：编辑覆盖当前版本、另存新版本、删除、按历史版本启动、详情里的版本表。
const access = [
  'deploy.template:read',
  'deploy.template:write',
  'deploy.record:read',
  'deploy.stack:execute',
]
const step = (key: string, name: string) => ({ key, type: 'startStep', name, config: { kept: 0 } })
type Template = {
  id: string
  version: string
  revision: string
  name: string
  readOnly: boolean
  steps: unknown[]
  parameters: unknown[]
}
const first: Template = {
  id: 'a',
  version: 'v1',
  revision: 'ra',
  name: '甲模板',
  readOnly: false,
  steps: [step('one', '甲启动')],
  parameters: [{ key: 'mode', label: '模式', type: 'string', defaultValue: 'blue' }],
}
const second: Template = {
  id: 'b',
  version: 'v2',
  revision: 'rb',
  name: '乙模板',
  readOnly: false,
  steps: [step('two', '乙启动')],
  parameters: [{ key: 'token', label: '令牌', type: 'string', required: true, sensitive: true }],
}
const members = [
  { key: 'one', templateId: 'a', templateVersion: 'v1' },
  { key: 'two', templateId: 'b', templateVersion: 'v2', dependsOn: ['one'] },
]
function preview(chosen = members) {
  return {
    revision: 'compiled',
    members: chosen.map((m, i) => ({
      ...m,
      templateName: [first, second][i].name,
      templateRevision: 'rev',
    })),
    steps: chosen.map((m, i) => ({
      key: m.key + ':s',
      name: i ? '乙启动' : '甲启动',
      type: 'startStep',
      disable: false,
    })),
    parameters: [],
    parameterMembers: {},
  }
}
const group = {
  deployment: preview(),
  id: 'g',
  name: '组合发布',
  description: '两个成员',
  version: 'v2',
  revision: 'r2',
  members,
}
const older = {
  ...group,
  description: '只有甲',
  version: 'v1',
  members: [members[0]],
  deployment: preview([members[0]]),
}
const history = {
  runGroupId: 'g',
  currentVersion: 'v2',
  revision: 'r2',
  items: [
    {
      version: 'v2',
      description: '两个成员',
      memberCount: 2,
      deployCount: 1,
      updatedBy: 'tester',
      updatedAt: '2026-12-01T00:00:00Z',
      current: true,
    },
    {
      version: 'v1',
      description: '只有甲',
      memberCount: 1,
      deployCount: 3,
      updatedBy: 'tester',
      updatedAt: '2026-11-01T00:00:00Z',
      current: false,
    },
  ],
}
const versionsOf = (t: Template) => ({
  templateId: t.id,
  currentVersion: t.version,
  revision: t.revision,
  items: [
    {
      version: t.version,
      revision: t.revision,
      description: '',
      stepCount: 1,
      deployCount: 0,
      runGroups: [],
      updatedBy: 'tester',
      updatedAt: '2026-11-01T00:00:00Z',
      current: true,
      readOnly: false,
    },
  ],
})
type Request = { method: string; path: string; search: string; body: Record<string, unknown> }
const calls: Request[] = []
const writes = () => calls.filter((r) => r.method !== 'GET')
const json = (body: unknown, status = 200) => Response.json(body, { status })

function mount(
  reply?: (r: Request) => Response | Promise<Response> | undefined,
  permissions = access,
) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  qc.setQueryData(authKeys.me, { user: { id: 'tester', subjectType: 'user' } })
  qc.setQueryData(envKeys.list, [{ id: 'e', name: '测试区', class: 'staging' }])
  qc.setQueryData(authKeys.navigation('e'), { environmentId: 'e', permissions })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    const path = url.pathname.replace('/api/v1/environments/e/deploy', '')
    const request = {
      method: init.method ?? 'GET',
      path,
      search: url.search,
      body: JSON.parse(String(init.body ?? '{}')),
    }
    calls.push(request)
    const handled = reply?.(request)
    if (handled) return handled
    if (request.method !== 'GET') return json({ error: { message: '未预期的写入' } }, 500)
    if (path === '/run-groups') {
      const { id, name, version, revision, description } = group
      return json({
        items: [{ id, name, version, revision, description, memberCount: members.length }],
      })
    }
    if (path === '/run-groups/g' && !url.search) return json(group)
    if (path === '/run-groups/g/versions') return json(history)
    if (path === '/run-groups/g' && url.searchParams.get('version') === 'v1') return json(older)
    if (path === '/templates') return json({ items: [first, second] })
    for (const t of [first, second]) {
      if (path === `/templates/${t.id}/versions`) return json(versionsOf(t))
      if (path === `/templates/${t.id}/versions/${t.version}`) return json(t)
    }
    return json({ items: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    { initialEntries: ['/console/env/e/apps/templates/groups'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={qc}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
}

const groupRow = async () => within((await screen.findByText('组合发布')).closest('tr')!)
const dialogOf = async (text: string | RegExp) =>
  within((await screen.findByText(text)).closest<HTMLElement>('[role="dialog"]')!)
// 打开编辑：成员只存了版本号，等成员字段读到模板名（同时记下修订）后才能保存
async function openEdit() {
  fireEvent.click((await groupRow()).getByRole('button', { name: '编辑' }))
  const d = await dialogOf('编辑组合模板“组合发布” · v2')
  await waitFor(() => expect(d.getAllByText('甲模板').length).toBeGreaterThan(0))
  await waitFor(() => expect(d.getAllByText('乙模板').length).toBeGreaterThan(0))
  return d
}
const saved = (rest: Record<string, unknown>) => ({
  name: '组合发布',
  description: '两个成员',
  expectedRevision: 'r2',
  ...rest,
  members,
})

beforeEach(() => {
  calls.length = 0
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('列表显示当前版本；行操作是部署、编辑，删除收在更多里', async () => {
  mount()
  const row = await groupRow()
  expect(row.getByText('v2')).toBeTruthy()
  expect(row.getByRole('button', { name: '部署' })).toBeTruthy()
  expect(row.getByRole('button', { name: '编辑' })).toBeTruthy()
  expect(row.queryByRole('button', { name: '删除' })).toBeNull()
  fireEvent.click(row.getByRole('button', { name: /更多/ }))
  expect((await screen.findAllByRole('menuitem')).map((item) => item.textContent)).toEqual(['删除'])
})

it('编辑带出当前版本，保存前确认覆盖，提交带打开时读到的修订', async () => {
  mount((r) =>
    r.method === 'PUT' ? json({ ...group, name: '组合发布 2', revision: 'r3' }) : undefined,
  )
  const d = await openEdit()
  expect(d.queryByText('模板版本或修订已变化，请重新选择。')).toBeNull()
  fireEvent.change(d.getByDisplayValue('组合发布'), { target: { value: '组合发布 2' } })
  fireEvent.click(d.getByRole('button', { name: '保存' }))
  const ask = await dialogOf('保存组合模板“组合发布”的 v2？')
  expect(ask.getByText(/其他版本不变/)).toBeTruthy()
  fireEvent.click(ask.getByRole('button', { name: '确认保存' }))
  expect(await screen.findByText('组合模板已保存')).toBeTruthy()
  expect(writes()).toEqual([
    { method: 'PUT', path: '/run-groups/g', search: '', body: saved({ name: '组合发布 2' }) },
  ])
})

it('修订已变时保存被拒，草稿留在抽屉里', async () => {
  mount((r) =>
    r.method === 'PUT'
      ? json({ error: { message: '模板或组合模板已更改，请刷新后重试' } }, 409)
      : undefined,
  )
  const d = await openEdit()
  fireEvent.change(d.getByDisplayValue('两个成员'), { target: { value: '改过的说明' } })
  fireEvent.click(d.getByRole('button', { name: '保存' }))
  fireEvent.click(
    (await dialogOf('保存组合模板“组合发布”的 v2？')).getByRole('button', { name: '确认保存' }),
  )
  expect(await d.findByText('模板或组合模板已更改，请刷新后重试')).toBeTruthy()
  expect(d.getByDisplayValue('改过的说明')).toBeTruthy()
  expect(writes()).toHaveLength(1)
})

it('另存为新版本：已有的版本号在对话框里拦下，新版本号带说明和修订提交', async () => {
  mount((r) =>
    r.method === 'POST' && r.path === '/run-groups/g/versions'
      ? json({ ...group, version: 'v3', revision: 'r4' }, 201)
      : undefined,
  )
  const d = await openEdit()
  fireEvent.click(d.getByRole('button', { name: '另存为新版本' }))
  const modal = await dialogOf('新版本保存后切为当前版本，原版本保留，部署时仍可以选它。')
  fireEvent.change(modal.getByLabelText('新版本号'), { target: { value: 'v1' } })
  fireEvent.click(modal.getByRole('button', { name: '保存并切换' }))
  expect(await modal.findByText('版本号已存在，请换一个版本号。')).toBeTruthy()
  expect(writes()).toHaveLength(0)
  fireEvent.change(modal.getByLabelText('新版本号'), { target: { value: 'v3' } })
  fireEvent.change(modal.getByDisplayValue('两个成员'), { target: { value: '加了乙' } })
  fireEvent.click(modal.getByRole('button', { name: '保存并切换' }))
  expect(await screen.findByText('已另存为新版本，并切换为当前版本')).toBeTruthy()
  expect(writes()).toHaveLength(1)
  expect(writes()[0]).toMatchObject({
    method: 'POST',
    path: '/run-groups/g/versions',
    body: saved({ version: 'v3', description: '加了乙' }),
  })
})

it('删除先写明后果，带列表读到的修订；失败原因留在确认框，成功后提示', async () => {
  let refuse = true
  mount((r) =>
    r.method === 'DELETE'
      ? refuse
        ? json({ error: { message: '模板或组合模板已更改，请刷新后重试' } }, 409)
        : json({ deleted: true })
      : undefined,
  )
  fireEvent.click((await groupRow()).getByRole('button', { name: /更多/ }))
  fireEvent.click(await screen.findByRole('menuitem', { name: '删除' }))
  const ask = await dialogOf('删除组合模板“组合发布”？')
  expect(ask.getByText(/已创建的堆栈和执行记录不受影响，组合模板记录保留/)).toBeTruthy()
  fireEvent.click(ask.getByRole('button', { name: '删除' }))
  expect(await ask.findByText('模板或组合模板已更改，请刷新后重试')).toBeTruthy()
  refuse = false
  fireEvent.click(ask.getByRole('button', { name: '删除' }))
  expect(await screen.findByText('组合模板已删除')).toBeTruthy()
  expect(writes().map((w) => [w.method, w.path, w.search])).toEqual([
    ['DELETE', '/run-groups/g', '?revision=r2'],
    ['DELETE', '/run-groups/g', '?revision=r2'],
  ])
})

it('列表按需读取成员，读取失败时不打开编辑表单，重试后使用最新修订', async () => {
  let failed = true
  mount((r) =>
    r.path === '/run-groups/g' && r.method === 'GET'
      ? failed
        ? json({ error: { message: '读取成员失败' } }, 500)
        : json({ ...group, version: 'v3', revision: 'r3' })
      : undefined,
  )
  const row = await groupRow()
  expect(calls.some((c) => c.path === '/run-groups/g')).toBe(false)
  fireEvent.click(row.getByRole('button', { name: '编辑' }))
  const d = within(await screen.findByRole('dialog'))
  expect(d.queryByRole('button', { name: '保存' })).toBeNull()
  const retry = await d.findByRole('button', { name: /重试/ })
  failed = false
  fireEvent.click(retry)
  await dialogOf('编辑组合模板“组合发布” · v3')
  expect(writes()).toEqual([])
})

it('详情抽屉列出版本和部署次数，点查看切到历史版本，只读', async () => {
  mount()
  fireEvent.click(await screen.findByRole('button', { name: '组合发布' }))
  const d = within(await screen.findByRole('dialog'))
  const v1 = within((await d.findByText('只有甲')).closest('tr')!)
  expect(within(d.getByText('两个成员').closest('tr')!).getByText('当前')).toBeTruthy()
  expect(v1.getByText('3')).toBeTruthy()
  fireEvent.click(v1.getByRole('button', { name: '查看' }))
  expect(await d.findByText('正在看历史版本 v1，只读；部署时可以选它。')).toBeTruthy()
  expect(calls.some((c) => c.path === '/run-groups/g' && c.search === '?version=v1')).toBe(true)
  expect(await d.findByRole('img', { name: /组合模板编排图/ })).toBeTruthy()
  expect(calls.some((c) => c.path.startsWith('/templates/'))).toBe(false)
  expect(writes()).toHaveLength(0)
})

it('只读权限隐藏空操作列；可写可执行时操作列留足宽度防更多按钮裁切', async () => {
  mount()
  await groupRow()
  const cols = Array.from(document.querySelectorAll('colgroup col'))
  const opsWidth = parseInt(
    cols[cols.length - 1]?.getAttribute('style')?.match(/width:\s*(\d+)px/)?.[1] ?? '0',
    10,
  )
  expect(opsWidth).toBe(200)

  cleanup()
  mount(undefined, ['deploy.template:read'])
  await groupRow()
  expect(screen.queryByRole('columnheader', { name: '操作' })).toBeNull()
})

it('编辑成员只重新预览当前草稿，过期错误不覆盖新响应', async () => {
  let release: ((r: Response) => void) | undefined
  const firstReply = new Promise<Response>((resolve) => {
    release = resolve
  })
  mount((r) => {
    if (r.path !== '/run-groups/preview') return
    const next = r.body.members as typeof members
    if (next[0].key === 'later') return firstReply
    if (next[0].key === 'duplicate')
      return json(
        {
          error: {
            message: '校验失败',
            details: { fields: [{ field: 'members[0].key', message: '成员标识不能重复' }] },
          },
        },
        422,
      )
    return json(preview(next))
  })
  const d = await openEdit()
  const key = d.getByDisplayValue('one')
  fireEvent.change(key, { target: { value: 'duplicate' } })
  expect(await d.findByText('成员标识不能重复')).toBeTruthy()
  fireEvent.click(d.getByRole('button', { name: '保存' }))
  expect(calls.filter((r) => r.method === 'PUT')).toHaveLength(0)
  fireEvent.change(key, { target: { value: 'later' } })
  await waitFor(() => expect(writes()).toHaveLength(2))
  fireEvent.change(key, { target: { value: 'ready' } })
  expect(await d.findByRole('img', { name: /组合模板编排图/ })).toBeTruthy()
  release?.(json({ error: { message: '过期错误' } }, 500))
  await waitFor(() => expect(writes()).toHaveLength(3))
  expect(writes().every((r) => r.path === '/run-groups/preview')).toBe(true)
  expect(d.queryByText('过期错误')).toBeNull()
  expect(d.getByDisplayValue('ready')).toBeTruthy()
  expect(writes()[2].body.members).toEqual([
    { ...members[0], key: 'ready' },
    { ...members[1], dependsOn: ['ready'] },
  ])
})
