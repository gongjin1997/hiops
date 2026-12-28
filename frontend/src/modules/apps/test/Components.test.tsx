import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../routes'
import { ConfirmProvider } from '@/kit'

const base = '/api/v1/environments/a/deploy/components'
const origin = { id: 'component-pair', code: 'pair', name: '两步组件', revision: 3 }
const first = {
  key: 'a',
  name: '准备',
  type: 'startStep',
  disable: false,
  config: { extension: false },
}
const second = {
  key: 'b',
  name: '收尾',
  type: 'startStep',
  disable: true,
  dependsOn: ['a'],
  policy: { retryCount: 2 },
}
const item = {
  ...origin,
  disabled: false,
  steps: [first, second],
}
const summary = { ...origin, disabled: false, stepNames: [first.name, second.name] }
const path = base + '/' + origin.id
const tpl = '/api/v1/environments/a/deploy/templates/t'
const read = 'deploy.template:read'
const maintain = 'deploy.component:write'
const write = 'deploy.template:write'
const expansion = (n: number) => [
  { ...first, key: 'x' + n, sourceComponent: origin },
  { ...second, key: 'y' + n, dependsOn: ['x' + n], sourceComponent: origin },
]
const conflict = () =>
  Response.json(
    { error: { message: '过期', details: { fields: [{ field: 'revision', message: '旧版' }] } } },
    { status: 409 },
  )
const history: { url: URL; method: string; body?: unknown }[] = []
const writes = () => history.filter((r) => r.method !== 'GET')
const response = (value: unknown) => Response.json(value)

function mount(
  permissions: string[],
  serve?: (url: URL, method: string) => Response | Promise<Response> | undefined,
  page = 'components',
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u' } })
  client.setQueryData(envKeys.list, [
    { id: 'a', appId: 'app-a' },
    { id: 'b', appId: 'app-b' },
  ])
  for (const env of ['a', 'b'])
    client.setQueryData(authKeys.navigation(env), {
      environmentId: env,
      permissions: [read, ...permissions],
    })
  vi.stubGlobal('fetch', async (addr: string, init: RequestInit) => {
    const url = new URL(addr, 'http://localhost')
    const method = init.method ?? 'GET'
    history.push({
      url,
      method,
      body: typeof init.body === 'string' ? JSON.parse(init.body) : (init.body ?? undefined),
    })
    const custom = serve?.(url, method)
    if (custom) return custom
    if (url.pathname === base)
      return response({ items: [summary], total: 1, page: 1, pageSize: 20 })
    if (url.pathname === path) return response(item)
    if (url.pathname === tpl + '/versions')
      return response({
        templateId: 't',
        currentVersion: 'v1',
        revision: 'read',
        items: [{ version: 'v1', revision: 'read', current: true }],
      })
    if (url.pathname === tpl)
      return response({
        id: 't',
        version: 'v1',
        revision: 'read',
        name: '模板',
        steps: [{ ...first, name: '原有' }],
      })
    if (url.pathname.endsWith('/step-types'))
      return response({
        items: [
          { type: 'startStep', displayName: '流程控制项' },
          { type: 'script', inputFields: [{ key: 'scriptId', type: 'string', choice: 'source' }] },
          {
            type: 'sendFile',
            inputFields: [
              { key: 'repositoryFileId', type: 'string', choice: 'source' },
              { key: 'repositoryFileSha256', type: 'string', choice: 'source' },
              { key: 'targetPath', type: 'string' },
            ],
          },
          {
            type: 'sqlTool',
            inputFields: [{ key: 'connectionRef', type: 'string', required: true }],
          },
        ],
      })
    return response({ items: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    { initialEntries: ['/console/env/a/apps/' + page] },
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
  return router
}

const click = async (label: string) => fireEvent.click(await screen.findByText(label))
const change = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } })
async function steps() {
  await screen.findByDisplayValue('模板')
  fireEvent.click(screen.getByRole('tab', { name: /部署步骤/ }))
}
async function insert() {
  await click('从组件插入')
  const picker = within(await screen.findByRole('dialog'))
  fireEvent.click(await picker.findByText('插入'))
}

beforeEach(() => {
  history.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('导入组件保留原文件，步骤标识原样发给服务端', async () => {
  mount([maintain], (url) => (url.pathname === base + '/import' ? response(item) : undefined))
  await screen.findByText('两步组件')
  await click('导入')
  const dialog = within(await screen.findByRole('dialog'))
  const raw =
    '{"formatVersion":1,"component":{"name":"长编号","code":"number","steps":[{"type":"startStep","name":"准备","key":"9007199254740993"}]}}'
  const file = new File([raw], 'component.json', { type: 'application/json' })
  fireEvent.change(dialog.getByLabelText('导入组件'), { target: { files: [file] } })
  fireEvent.click(dialog.getByRole('button', { name: '导入' }))
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0].body).toBe(file)
})

it('组件读者和仅有模板写入的用户均不能维护组件，搜索与分页走服务端', async () => {
  mount([write], undefined, 'components?q=pair&pageSize=10')
  await screen.findByText('两步组件')
  expect(Object.fromEntries(history[0].url.searchParams)).toEqual({
    q: 'pair',
    page: '1',
    pageSize: '10',
  })
  for (const label of ['新建组件', '导入', '编辑', '删除', '复制'])
    expect(screen.queryByText(label)).toBeNull()
  await click('两步组件')
  await screen.findByDisplayValue('准备')
  expect(screen.queryByText('从组件插入')).toBeNull()
  expect(screen.getByLabelText('步骤名称').hasAttribute('disabled')).toBe(true)
  expect(writes()).toHaveLength(0)
})

it('组件独立写权限支持新增，缺编码不写入，不允许嵌套', async () => {
  mount([maintain])
  await click('新建组件')
  change('组件名称', ' 新组 ')
  await click('添加步骤')
  await click('流程控制项')
  expect(screen.queryByText('从组件插入')).toBeNull()
  await click('保存组件')
  expect(screen.getByRole('alert').textContent).toContain('组件编码')
  expect(writes()).toHaveLength(0)
  change('组件编码', ' X-1 ')
  await click('保存组件')
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0]).toMatchObject({
    method: 'POST',
    body: { name: '新组', code: 'X-1', steps: [{ type: 'startStep' }] },
  })
})

it('编辑仅改名，保留原步骤和修订。冲突后保留草稿且不覆盖', async () => {
  mount([maintain], (_url, method) => (method === 'PUT' ? conflict() : undefined))
  await click('编辑')
  await screen.findByDisplayValue('两步组件')
  change('组件名称', '本地草稿')
  await click('保存组件')
  await screen.findByText('查看最新版本')
  expect(writes()[0].url.pathname).toBe(path)
  expect(writes()[0].body).toEqual({
    code: 'pair',
    name: '本地草稿',
    description: '',
    category: '',
    revision: 3,
    disabled: false,
    steps: item.steps,
  })
  expect(screen.getByDisplayValue('本地草稿')).toBeTruthy()
  await click('保存组件')
  expect(writes()).toHaveLength(1)
})

it('编辑和复制各有地址，保存或取消后回到原来的条件', async () => {
  const router = mount([maintain], undefined, 'components?q=pair')
  await click('编辑')
  await screen.findByDisplayValue('pair')
  expect(router.state.location.pathname).toBe('/console/env/a/apps/components/component-pair/edit')
  await click('取消')
  await screen.findByText('新建组件')
  expect(router.state.location.search).toBe('?q=pair')
  await act(() => router.navigate('/console/env/a/apps/components/new?from=component-pair'))
  await screen.findByDisplayValue('准备')
  expect(screen.getByLabelText<HTMLInputElement>('组件编码').value).toBe('')
})

it('组件维护权限不授权模板插入', async () => {
  mount([maintain], undefined, 'templates/t/edit')
  await steps()
  await screen.findByDisplayValue('原有')
  expect(screen.queryByText('从组件插入')).toBeNull()
  expect(screen.queryByText('保存模板')).toBeNull()
})

it('每次插入均以修订展开，第二组不引用第一组，禁用、策略与来源原样保存', async () => {
  let n = 0
  mount(
    [write],
    (u) => (u.pathname === path + '/expand' ? response({ steps: expansion(++n) }) : undefined),
    'templates/t/edit',
  )
  await steps()
  await insert()
  await screen.findByDisplayValue('收尾')
  change('步骤名称', '仅改第一份')
  await insert()
  await waitFor(() => expect(screen.getAllByText('来自组件 两步组件 第 3 版')).toHaveLength(4))
  expect(
    history
      .filter((r) => r.url.pathname === base)
      .every((r) => r.url.searchParams.get('usableOnly') === 'true'),
  ).toBe(true)
  await click('保存模板')
  await click('确认保存')
  await waitFor(() => expect(writes()).toHaveLength(3))
  expect(
    writes()
      .slice(0, 2)
      .map((x) => x.body),
  ).toEqual([{ revision: 3 }, { revision: 3 }])
  expect(writes()[2].body).toMatchObject({
    steps: [
      { ...first, name: '原有' },
      expansion(1)[0],
      { ...expansion(1)[1], name: '仅改第一份' },
      ...expansion(2),
    ],
  })
})

it('冲突后只刷新候选，不用列表旧步骤插入', async () => {
  mount(
    [write],
    (u) => (u.pathname.endsWith('/expand') ? conflict() : undefined),
    'templates/t/edit',
  )
  await steps()
  await insert()
  const dialog = within(await screen.findByRole('dialog'))
  await dialog.findByText(/当前步骤未改变/)
  fireEvent.click(dialog.getByText('刷新'))
  await waitFor(() => expect(history.filter((r) => r.url.pathname === base)).toHaveLength(2))
  expect(writes()).toHaveLength(1)
  expect(screen.queryByText(/来自组件/)).toBeNull()
  expect(screen.getByDisplayValue('原有')).toBeTruthy()
})

it.each(['collision', 'outside', 'self', 'revision'])(
  '拒绝异常展开 %s，原有步骤不变',
  async (reason) => {
    const group = expansion(1)
    if (reason === 'collision') group[0].key = 'a'
    if (reason === 'outside' || reason === 'self')
      group[1] = { ...group[1], dependsOn: [reason === 'self' ? 'y1' : 'a'] }
    if (reason === 'revision') group[0].sourceComponent = { ...origin, revision: 4 }
    mount(
      [write],
      (u) => (u.pathname.endsWith('/expand') ? response({ steps: group }) : undefined),
      'templates/t/edit',
    )
    await steps()
    await insert()
    await screen.findByText(/未插入任何步骤/)
    expect(screen.getByDisplayValue('原有')).toBeTruthy()
  },
)

it('切换环境后旧展开响应不能进入新模板', async () => {
  let release!: (r: Response) => void
  const pending = new Promise<Response>((done) => {
    release = done
  })
  const router = mount(
    [write],
    (u) =>
      u.pathname.endsWith('/expand')
        ? pending
        : u.pathname.endsWith('/b/deploy/templates/t')
          ? response({ id: 't', name: '乙模板', version: 'v1', revision: 'other', steps: [] })
          : undefined,
    'templates/t/edit',
  )
  await steps()
  await insert()
  await act(() => router.navigate('/console/env/b/apps/templates/t/edit'))
  await screen.findByDisplayValue('乙模板')
  await act(async () => release(response({ steps: expansion(1) })))
  fireEvent.click(screen.getByRole('tab', { name: /部署步骤/ }))
  await screen.findByText('还没有部署步骤')
  expect(screen.queryByText(/来自组件/)).toBeNull()
})

const chosen = { repositoryFileId: 'old', repositoryFileSha256: 'a'.repeat(64) }
const newer = { repositoryFileId: 'next', repositoryFileSha256: 'b'.repeat(64) }
const repository = (url: URL) =>
  url.pathname.endsWith('/deploy/software-files/candidates')
    ? response({
        items: [
          {
            id: newer.repositoryFileId,
            sha256: newer.repositoryFileSha256,
            name: 'app.conf',
            software: 'demo',
            version: '1.2.0',
            sizeBytes: 12,
          },
        ],
      })
    : undefined
const librarian = [maintain, 'deploy.template:write', 'ops.record:read']

it('取消更换仓库文件后，原编号、摘要和参数顺序原样保留', async () => {
  const config = {
    ...chosen,
    hosts: '${nodes[1,0]}',
    targetPath: '/app/old',
    execUser: 'app',
  }
  const file = { ...item, steps: [{ ...first, type: 'sendFile', config }] }
  mount(librarian, (u) => repository(u) ?? (u.pathname === path ? response(file) : undefined))
  await click('编辑')
  await click('更换来源')
  const dialog = within(await screen.findByRole('dialog', { name: '更换来源' }))
  await dialog.findByText('app.conf')
  expect(dialog.getByText('demo 1.2.0')).toBeTruthy()
  fireEvent.click(dialog.getByRole('button', { name: '选择' }))
  fireEvent.click(dialog.getByText('取消'))
  change('目标路径', '/app/other')
  await click('保存组件')
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0].body).toMatchObject({
    steps: [{ config: { ...config, targetPath: '/app/other' } }],
  })
})

it('组件更换仓库文件后保留目标、主机和账号', async () => {
  const config = { ...chosen, targetPath: '/app/file', hosts: ['alpha'], execUser: 'app' }
  const file = { ...item, steps: [{ ...first, type: 'sendFile', config }] }
  mount(
    librarian,
    (u) => repository(u) ?? (u.pathname === path && !writes().length ? response(file) : undefined),
  )
  await click('编辑')
  await screen.findByText(chosen.repositoryFileId)
  await click('更换来源')
  const dialog = within(await screen.findByRole('dialog', { name: '更换来源' }))
  fireEvent.click(await dialog.findByRole('button', { name: '选择' }))
  fireEvent.click(dialog.getByRole('button', { name: '确认更换' }))
  await click('保存组件')
  await waitFor(() => expect(writes()).toHaveLength(1))
  const body = writes()[0].body as { steps: { config: unknown }[] }
  expect(body.steps[0].config).toEqual({
    ...newer,
    targetPath: '/app/file',
    hosts: ['alpha'],
    execUser: 'app',
  })
})

it('没有仓库读取权限时说明缺什么，不给更换按钮', async () => {
  const file = { ...item, steps: [{ ...first, type: 'sendFile', config: chosen }] }
  mount([maintain], (u) => (u.pathname === path ? response(file) : undefined))
  await click('编辑')
  await screen.findByText('old')
  expect(screen.getByText('选择仓库文件需要本环境的模板维护和运维记录读取权限。')).toBeTruthy()
  expect(screen.queryByText('更换来源')).toBeNull()
})

it('脚本只列摘要一致的登记选项，确认改选清旧摘要并沿用既有参数', async () => {
  const config = {
    scriptId: 'old',
    scriptDigest: 'pin',
    scriptName: 'prior',
    scriptType: 'shell',
    execUser: 'oldUser',
    params: { flag: 'false' },
  }
  mount([maintain], (u) =>
    u.pathname === path
      ? response({ ...item, steps: [{ ...first, type: 'script', config }] })
      : u.pathname.endsWith('/ops/scripts')
        ? response({
            items: [
              {
                id: 'bad',
                scriptName: '失效',
                sha256: 'f'.repeat(64),
                status: 'approved',
                digestMismatch: true,
              },
              {
                id: 'new',
                scriptName: '新登记',
                sha256: '1'.repeat(64),
                type: 'shell',
                status: 'approved',
                executeUser: 'svc',
              },
            ],
          })
        : undefined,
  )
  await click('编辑')
  fireEvent.mouseDown(await screen.findByLabelText('登记脚本标识'))
  await click('新登记 (shell)')
  expect(screen.queryByText('失效 (shell)')).toBeNull()
  fireEvent.click(await screen.findByRole('button', { name: '确认更换' }))
  await click('保存组件')
  await waitFor(() => expect(writes()).toHaveLength(1))
  const body = writes()[0].body as { steps: { config: unknown }[] }
  expect(body.steps[0].config).toEqual({
    scriptId: 'new',
    execUser: 'svc',
    params: { flag: 'false' },
  })
})

it('SQL 更改连接不清已有文件、版本、替换项或强制开关', async () => {
  const config = {
    connectionRef: 'db-a',
    sqlFile: 'upgrade.sql',
    sqlVersion: 'v2',
    forceExecute: true,
    replace: [{ key: 'n', value: '1' }],
  }
  mount([maintain], (u) =>
    u.pathname === path
      ? response({ ...item, steps: [{ ...first, type: 'sqlTool', config }] })
      : u.pathname.endsWith('/database-connections/candidates')
        ? response({ items: [{ id: 'db-b', name: 'db-b' }] })
        : undefined,
  )
  await click('编辑')
  fireEvent.mouseDown(await screen.findByLabelText('数据库连接'))
  fireEvent.click(await screen.findByTitle('db-b'))
  await click('保存组件')
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0].body).toMatchObject({
    steps: [{ config: { ...config, connectionRef: 'db-b' } }],
  })
})
