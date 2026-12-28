import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { fieldEl } from '@/testing/field'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { readAllMasterData, masterLevels } from '@/lib/query/tree'
import { labelBody, masterBody } from '../catalogForms'
import T from '../catalogMessages.json'
import { ConfigCenterPage } from '../pages/ConfigCenterPage'
import { MasterDataPage } from '../pages/MasterDataPage'

const root = '/api/v1/environments/a'
const labels = root + '/config-center/labels'
const master = root + '/master-data'
const masterBase = {
  appId: 'lab',
  parentId: '',
  code: '',
  description: '',
  childCount: 0,
  hostCount: 0,
  ruleCount: 0,
  referenceCount: 0,
  updatedBy: 'test',
  createDate: '2026-01-01T00:00:00Z',
}
const parent = {
  ...masterBase,
  id: 'p',
  sourceType: 'region',
  sourceName: '演示区域',
  childCount: 1,
} as const
const node = {
  ...masterBase,
  id: 'n/1',
  sourceType: 'security_domain' as const,
  sourceName: '演示安全域',
  parentId: 'p',
  code: 'A1',
  description: '原说明',
}
const labelWrite = 'config.item:write'
const masterWrite = 'config.masterdata:write'
const id = 'req_34567890abcdefabcdef1234'
const nav = (environmentId: string, permissions = [labelWrite, masterWrite]) => ({
  environmentId,
  permissions: ['config.item:read', ...permissions],
})
const failure = (status: number, details: object = {}) =>
  Response.json(
    {
      error: {
        code: status === 422 ? 'VALIDATION_FAILED' : 'ERROR',
        message: 'private-value',
        details,
      },
    },
    { status },
  )
const invalid = (...names: string[]) =>
  failure(422, { fields: names.map((field) => ({ field, message: 'private-value' })) })
const ok = (key = 'created') => Response.json({ id: key }, { status: key === node.id ? 200 : 201 })

let client: QueryClient
const unexpected: string[] = []
beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  client.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  expect(unexpected.splice(0)).toEqual([])
})

function mount(
  page: 'labels' | 'master',
  replies: Array<Response | Promise<Response>> = [],
  access = nav('a'),
  rows: unknown[] = [parent, node],
  next?: unknown[],
) {
  client.setQueryData(authKeys.me, { user: { id: 'demo', subjectType: 'user' } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(envKeys.list, [{ id: 'a' }, { id: 'b' }])
  client.setQueryData(authKeys.navigation('a'), access)
  client.setQueryData(authKeys.navigation('b'), nav('b'))
  const writes: { url: string; method: string; body: unknown }[] = []
  const reads: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const method = init.method
    const path = url.replace('/environments/b/', '/environments/a/')
    if (method === 'GET') {
      reads.push(url)
      if (path === labels) return Response.json({ items: [{ id: 'l', name: '演示标签' }] })
      if (path === root + '/config-center/items?page=1&pageSize=20')
        return Response.json({ items: [], total: 0 })
      if (path === root + '/settings')
        return Response.json({ environments: [{ slug: 'dev', name: '研发目标' }] })
      if (path === master)
        return Response.json({
          items: rows,
          total: rows.length + (next?.length ?? 0),
          nextCursor: next ? 'after-1' : undefined,
        })
      if (next && path === master + '?cursor=after-1')
        return Response.json({ items: next, total: rows.length + next.length })
    }
    if (
      replies.length &&
      ((method === 'POST' && [labels, master].includes(url)) ||
        (method === 'PUT' && url === master + '/n%2F1'))
    ) {
      writes.push({ url, method, body: JSON.parse(String(init.body)) })
      return replies.shift()
    }
    unexpected.push(method + ' ' + url)
    return failure(400)
  })
  const router = createMemoryRouter(
    [{ path: '/:env', element: page === 'labels' ? <ConfigCenterPage /> : <MasterDataPage /> }],
    { initialEntries: ['/a'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { writes, reads, router }
}

async function open(action: '新建标签' | '新建企业' | '编辑' | '复制' | '新增下级') {
  const label = action === '新建标签'
  if (action === '编辑' || action === '复制' || action === '新增下级') {
    const row = within(
      (
        await screen.findByText(action === '新增下级' ? parent.sourceName : node.sourceName)
      ).closest('tr')!,
    )
    fireEvent.click(row.getByText(action))
  } else fireEvent.click(await screen.findByText(action))
  const dialog = await screen.findByRole('dialog')
  const modal = within(dialog)
  const field = (name: string) => fieldEl<HTMLInputElement>(name, dialog)!
  const fill = (name: string, value: string) => fireEvent.change(field(name), { target: { value } })
  const submit = () => fireEvent.click(modal.getByText(label ? '创建' : '保存'))
  return { modal, field, fill, submit, name: label ? 'name' : 'sourceName' }
}

it('标签和资源分组提交时将空值写成空串', () => {
  expect(labelBody({ name: ' 组 ', description: null })).toEqual({
    name: '组',
    description: '',
  })
  expect(
    masterBody({
      sourceName: ' A ',
      sourceType: 'region',
      parentId: null,
      code: undefined,
      description: ' ',
    }),
  ).toEqual({ sourceName: 'A', sourceType: 'region', parentId: '', code: '', description: '' })
})

it.each(masterLevels)('编辑 %s 仅改名称，保留类型和原串', (sourceType) => {
  const old = { ...node, sourceType, code: ' A ', description: '原值 ' }
  const body = masterBody({ sourceType: 'region', sourceName: '新名称' }, old)
  expect(body).toEqual({
    sourceType,
    sourceName: '新名称',
    parentId: 'p',
    code: ' A ',
    description: '原值 ',
  })
})

it.each(['', null, undefined])('明确清空可选值 %# 不回填旧上级', (value) => {
  const body = masterBody(
    {
      sourceType: node.sourceType,
      sourceName: '更名',
      parentId: value,
      code: value,
      description: value,
    },
    node,
  )
  expect(body).toEqual({
    sourceType: node.sourceType,
    sourceName: '更名',
    parentId: '',
    code: '',
    description: '',
  })
})

it.each(['新建标签', '新建企业', '复制', '编辑', '新增下级'] as const)(
  '%s 保稿、首错与重提',
  async (action) => {
    const label = action === '新建标签'
    const edit = action === '编辑'
    const { writes, reads } = mount(label ? 'labels' : 'master', [
      invalid('description', 'internal-name', label ? 'name' : 'sourceName'),
      ok(edit ? node.id : undefined),
    ])
    const { field, fill, name, modal, submit } = await open(action)
    if (action === '复制') {
      expect(field(name).value).toBe(node.sourceName + msg.config.masterData.copySuffix)
      expect(field('code').value).toBe('')
      expect(field('description').value).toBe(node.description)
    }
    fill(name, '新名称')
    submit()
    await modal.findByText(T.fields.description)
    await modal.findByText(T.hidden)
    await waitFor(() => expect(document.activeElement === field(name)).toBe(true))
    expect(field(name).getAttribute('aria-invalid')).toBe('true')
    expect(field(name).value).toBe('新名称')
    expect(document.body.textContent).not.toContain('private-')
    expect(document.body.textContent).not.toContain('internal-name')
    fill(name, ' 修改后 ')
    await waitFor(() => expect(field(name).hasAttribute('aria-invalid')).toBe(false))
    submit()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes).toHaveLength(2)
    const child = action === '新增下级'
    const fresh = action === '新建企业'
    const body = label
      ? { name: '修改后', description: '' }
      : {
          sourceName: '修改后',
          sourceType: fresh ? 'enterprise' : node.sourceType,
          parentId: fresh ? '' : 'p',
          code: edit ? node.code : '',
          description: child || fresh ? '' : node.description,
        }
    expect(writes[1]).toEqual({
      url: label ? labels : edit ? master + '/n%2F1' : master,
      method: edit ? 'PUT' : 'POST',
      body,
    })
    expect(reads.filter((url) => url === (label ? labels : master))).toHaveLength(2)
  },
)

it.each(['新建标签', '编辑'] as const)(
  '%s 只改名称时不重聚焦，重提只显示新一轮错误',
  async (action) => {
    const label = action === '新建标签'
    const { writes } = mount(label ? 'labels' : 'master', [
      label ? invalid('description', 'name') : invalid('code', 'description', 'sourceName'),
      failure(500, { requestId: id }),
      invalid('description'),
    ])
    const { modal, name, fill, field, submit } = await open(action)
    fill(name, '新内容')
    submit()
    await modal.findByText(T.fields.description)
    await waitFor(() => expect(document.activeElement === field(name)).toBe(true))
    fill(name, '改后')
    expect(document.activeElement === field(name)).toBe(true)
    submit()
    await modal.findByText(msg.common.errors.copyRequestId)
    await waitFor(() => expect(modal.queryByText(T.fields.description)).toBeNull())
    if (!label) expect(field('code').hasAttribute('aria-invalid')).toBe(false)
    submit()
    await modal.findByText(T.fields.description)
    await waitFor(() => expect(document.activeElement === field('description')).toBe(true))
    expect(modal.queryByText(msg.common.errors.copyRequestId)).toBeNull()
    expect(writes).toHaveLength(3)
  },
)

it('多字段中层级和上级固定时改聚焦编码，保留可见提示', async () => {
  const { writes } = mount('master', [invalid('sourceType', 'parentId', 'code')])
  const { modal, field, fill, submit } = await open('新增下级')
  fill('sourceName', '区域')
  submit()
  await modal.findByText(T.hidden)
  await waitFor(() => expect(document.activeElement === field('code')).toBe(true))
  expect(field('parentId').disabled).toBe(true)
  expect(writes).toHaveLength(1)
})

it('编辑时只保留正式上级编号，编码和说明可以清空', async () => {
  const { writes } = mount('master', [ok(node.id)])
  const { fill, submit } = await open('编辑')
  fill('code', '')
  fill('description', '')
  submit()
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(writes[0].body).toEqual({
    parentId: parent.id,
    sourceName: node.sourceName,
    sourceType: node.sourceType,
    code: '',
    description: '',
  })
})

it.each([
  { ...node, code: { private: 'private-value' } },
  { ...node, parentId: 'missing' },
  { ...node, sourceType: 'security_zone' },
  { ...node, parentId: node.id },
])('分组字段或层级错误时不提供残缺树供编辑 %#', async (row) => {
  const { writes } = mount('master', [], nav('a'), [parent, row])
  await waitFor(() =>
    expect(client.getQueryState(['a', 'assets', 'master-data'])?.status).toBe('error'),
  )
  expect(screen.queryByText('编辑')).toBeNull()
  expect(document.body.textContent).not.toContain('private-value')
  expect(writes).toHaveLength(0)
})

it.each(['新建标签', '编辑'] as const)('%s 键盘复制完整请求编号，不会误重提', async (action) => {
  const user = userEvent.setup()
  const writeText = vi.fn().mockResolvedValue(undefined)
  vi.spyOn(navigator, 'clipboard', 'get').mockReturnValue({ writeText } as unknown as Clipboard)
  const { writes } = mount(action === '编辑' ? 'master' : 'labels', [
    failure(500, { requestId: id }),
  ])
  const { modal, fill, field, name, submit } = await open(action)
  fill(name, '保留名称')
  submit()
  const button = await modal.findByRole('button', { name: msg.common.errors.copyRequestId })
  await waitFor(() =>
    expect(document.activeElement === button.closest("[tabindex='-1']")).toBe(true),
  )
  await user.tab()
  expect(document.activeElement === button).toBe(true)
  await user.keyboard('{Enter}')
  expect(writeText.mock.calls).toEqual([[id]])
  expect(field(name).value).toBe('保留名称')
  expect(writes).toHaveLength(1)
})

it.each([
  [400, T.invalid],
  [403, T.denied],
  [404, T.missing],
  [409, T.conflict],
  [422, T.invalid],
  [500, msg.common.errors.internal],
] as const)('非字段错误 %i 展示安全内容', async (status, notice) => {
  mount('master', [failure(status)])
  const { modal, fill, field, name, submit } = await open('编辑')
  fill(name, '保留名称')
  submit()
  await modal.findByText(notice)
  expect(field(name).value).toBe('保留名称')
  expect(document.body.textContent).not.toContain('private-value')
  expect(modal.queryByText('保存') === null).toBe(status === 403 || status === 404)
})

it.each(['labels', 'master'] as const)('%s 只读、另一种写权限及错环境无入口', async (page) => {
  const access = nav('a', [page === 'labels' ? masterWrite : labelWrite])
  mount(page, [], access)
  await screen.findByText(page === 'labels' ? '演示标签' : node.sourceName)
  const create = page === 'labels' ? '新建标签' : '新建企业'
  expect(screen.queryByText(create)).toBeNull()
  await act(async () => {
    client.setQueryData(authKeys.navigation('a'), nav('b'))
  })
  expect(screen.queryByText(create)).toBeNull()
})

it.each(['新建标签', '编辑'] as const)(
  '%s 提交中切换环境，同号迟回不干扰新表单',
  async (action) => {
    let done!: (r: Response) => void
    const { router, writes, reads } = mount(action === '编辑' ? 'master' : 'labels', [
      new Promise<Response>((resolve) => {
        done = resolve
      }),
    ])
    const old = await open(action)
    old.fill(old.name, '旧稿')
    old.submit()
    await waitFor(() => expect(old.field(old.name).disabled).toBe(true))
    old.submit()
    await act(async () => {
      await router.navigate('/b')
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    const fresh = await open(action)
    fresh.fill(fresh.name, '新稿')
    await act(async () => {
      done(action === '编辑' ? ok(node.id) : invalid('name'))
    })
    expect(fresh.field(fresh.name).value).toBe('新稿')
    expect(fresh.field(fresh.name).hasAttribute('aria-invalid')).toBe(false)
    expect(writes).toHaveLength(1)
    expect(reads.filter((url) => url === (action === '编辑' ? master : labels))).toHaveLength(1)
    expect(screen.queryByText(msg.config.masterData.saved)).toBeNull()
  },
)

it.each(['permission', 'user'] as const)('编辑时 %s 变更，移除旧确认和草稿', async (kind) => {
  mount('master')
  const old = await open('编辑')
  old.fill(old.name, '未保存')
  fireEvent.click(old.modal.getByText(msg.common.cancel))
  await screen.findByText(msg.common.leave)
  await act(async () => {
    if (kind === 'permission') client.setQueryData(authKeys.navigation('a'), nav('a', []))
    else client.setQueryData(authKeys.me, { user: { id: 'other' } })
  })
  await waitFor(() => expect(screen.queryAllByRole('dialog')).toHaveLength(0))
  if (kind === 'permission') expect(screen.queryByText('编辑')).toBeNull()
  else expect((await open('编辑')).field('sourceName').value).toBe(node.sourceName)
})

it('基础数据每行的第一个操作都是编辑；能加下级的行接着是新增下级，最后一级接着是复制，删除在“更多”里', async () => {
  mount('master')
  const actions = (name: string) =>
    within(screen.getByText(name).closest('tr')!.lastElementChild as HTMLElement)
      .getAllByRole('button')
      .map((b) => b.getAttribute('aria-label') ?? b.textContent)
  await screen.findByText(parent.sourceName)
  expect(actions(parent.sourceName)).toEqual(['编辑', '新增下级', '更多'])
  expect(actions(node.sourceName)).toEqual(['编辑', '复制', '更多'])
})

it('基础数据按游标补齐跨页父级，引用和子节点均阻止删除', async () => {
  const leaf = {
    ...node,
    sourceType: 'security_domain',
    parentId: parent.id,
    referenceCount: 3,
    ruleCount: 2,
    hostCount: 1,
  }
  const owner = parent
  const { reads, writes } = mount('master', [], nav('a'), [leaf], [owner])
  await screen.findByText(node.sourceName)
  expect(reads).toEqual([master, master + '?cursor=after-1'])
  const rows = screen.getAllByRole('row').filter((r) => r.hasAttribute('data-row-key'))
  expect(rows.map((r) => r.getAttribute('data-row-key'))).toEqual([parent.id, node.id])
  expect(rows[1].textContent).toContain('3 处引用')
  for (const [i, reason] of [
    msg.config.masterData.deleteChildren(1),
    msg.config.masterData.deleteReferenced(3),
  ].entries()) {
    const more = within(rows[i]).getByRole('button', { name: /更多/ })
    fireEvent.click(more)
    const menuItem = (await screen.findByText(reason)).closest('[role="menuitem"]')
    expect(menuItem?.getAttribute('aria-disabled')).toBe('true')
    fireEvent.keyDown(menuItem!, { key: 'Escape' })
  }
  expect(writes).toEqual([])
})

it.each(['cursor', 'count', 'duplicate'])('基础数据分页不完整时不交出残缺树 %s', async (mode) => {
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(Response.json({ items: [parent], total: 2, nextCursor: 'cursor' }))
    .mockResolvedValueOnce(
      Response.json({
        items: [mode === 'duplicate' ? parent : node],
        total: mode === 'count' ? 3 : 2,
        nextCursor: mode === 'cursor' ? 'cursor' : undefined,
      }),
    )
  vi.stubGlobal('fetch', fetch)
  await expect(readAllMasterData('a')).rejects.toThrow(msg.config.masterData.incomplete)
  expect(fetch).toHaveBeenCalledTimes(2)
})

it('内置分组不可编辑或删除，可新增下级', async () => {
  mount('master', [], nav('a'), [{ ...parent, appId: 'cmdb_system' }, node])
  await screen.findByText(node.sourceName)
  const row = screen.getByText(parent.sourceName).closest('tr')!
  expect(within(row).queryByText('编辑')).toBeNull()
  expect(within(row).getByText('新增下级')).toBeTruthy()
  fireEvent.click(within(row).getByRole('button', { name: /更多/ }))
  expect(await screen.findByText(msg.config.masterData.builtin)).toBeTruthy()
})
