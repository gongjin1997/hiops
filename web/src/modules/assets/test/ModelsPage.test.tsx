import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { assetKeys } from '../api'
import { Component } from '../routes'
import { confirmed, payload } from '../model/contract'
import L from '../model/messages.json'

const M = msg.assets.models
const read = 'cmdb.asset:read'
const model = 'cmdb.model:write'
const asset = 'cmdb.asset:write'
const grants = [read, model]
const row = {
  id: 'entry/甲+1',
  name: 'demo',
  code: 'm-v137',
  groupName: 'cache',
  description: 'first\nsecond',
}
const base = (env: string) => '/api/v1/environments/' + env + '/cmdb/models'
const url = (env: string) => '/console/env/' + env + '/assets/models'
const hidden = 'private-marker'
const key = 'req_3f9c2a1e4d6b708192a3b4c5'
const rejected = (status: number, details = {}) =>
  Response.json(
    { error: { code: status === 422 ? 'VALIDATION_FAILED' : 'ERROR', message: hidden, details } },
    { status },
  )
const methods = ['POST', 'PUT', 'DELETE'] as const
type Method = (typeof methods)[number]
type Write = { path: string; method: string; body?: Record<string, string> }
function receipt({ method, body }: Write) {
  if (method === 'DELETE') return { id: row.id, deleted: true }
  return {
    ...body,
    uniqueId: body?.code,
    id: method === 'PUT' ? row.id : 'added',
    appid: 'lab-app',
    updatedBy: 'actor',
    updatedAt: '2026-12-15T01:02:03Z',
  }
}
function success(w: Write) {
  return Response.json(receipt(w), { status: w.method === 'POST' ? 201 : 200 })
}
function mount(
  opts: {
    permissions?: string[]
    navEnv?: string
    rows?: unknown[]
    search?: string
    respond?: (w: Write, n: number) => Response | Promise<Response>
    list?: (env: string, n: number) => Response | Promise<Response>
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'actor', subjectType: 'user' } })
  const envs = ['lab', 'other']
  client.setQueryData(
    envKeys.list,
    envs.map((id) => ({ id, name: id, class: 'development', appId: id + '-app' })),
  )
  for (const env of envs)
    client.setQueryData(authKeys.navigation(env), {
      environmentId: opts.navEnv ?? env,
      permissions: opts.permissions ?? grants,
    })
  const reads: string[] = []
  const writes: Write[] = []
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    if (init.method === 'GET') {
      reads.push(path)
      const env = envs.find((name) => path === base(name) + '?pageSize=200')
      if (!env) throw new Error(path)
      return (
        opts.list?.(env, reads.length) ??
        Response.json({
          items: opts.rows ?? [{ ...row, appid: env + '-app', name: env + '-demo' }],
        })
      )
    }
    const w = {
      method: init.method!,
      path,
      body: init.body ? JSON.parse(String(init.body)) : undefined,
    }
    writes.push(w)
    return opts.respond?.(w, writes.length) ?? success(w)
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/assets/*', element: <Component /> },
      { path: '/login', element: <div /> },
    ],
    { initialEntries: [url('lab') + (opts.search ?? '')] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  const changeAuth = (permissions: string[]) =>
    client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions })
  return {
    client,
    router,
    reads,
    writes,
    changeAuth,
    go: () =>
      act(async () => {
        await router.navigate(url('other'))
      }),
  }
}

let user: ReturnType<typeof userEvent.setup>
beforeEach(() => {
  user = userEvent.setup()
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  setUnauthenticatedHandler(null)
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
const panel = () => within(screen.getByRole('dialog'))
const field = (name: string) => panel().getByRole<HTMLInputElement>('textbox', { name })
const change = (label: string, value: string) =>
  fireEvent.change(field(label), { target: { value } })
const save = (method: Method = 'POST') =>
  panel().getByRole('button', { name: method === 'DELETE' ? M.remove : msg.common.save })
const submit = (method?: Method) => fireEvent.click(save(method))
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
async function open(method: Method) {
  if (method === 'DELETE') {
    fireEvent.click(await screen.findByRole('button', { name: msg.common.more }))
    fireEvent.click(await screen.findByText(M.remove))
  } else {
    const action = await screen.findByRole<HTMLButtonElement>('button', {
      name: method === 'POST' ? M.add : M.edit,
    })
    await waitFor(() => expect(action.disabled).toBe(false))
    fireEvent.click(action)
  }
  await screen.findByRole('dialog')
}
async function prepare(method: Method) {
  await open(method)
  if (method === 'DELETE') return
  change(M.name, '  working  ')
  if (method === 'POST') change(M.code, ' a ')
}

it.each([{ permissions: [read] }, { permissions: [read, asset] }])(
  '没有模型写权限时不提供新增、编辑或删除 %#',
  async (opts) => {
    const { writes } = mount(opts)
    await screen.findByText('lab-demo')
    for (const label of [M.add, M.edit, M.remove]) expect(screen.queryByText(label)).toBeNull()
    expect(screen.queryByRole('button', { name: msg.common.more })).toBeNull()
    expect(writes).toEqual([])
  },
)

it.each([{ permissions: [model, asset] }, { navEnv: 'other' }])(
  '路由不可读或授权环境不符时禁止读取和写入 %#',
  async (opts) => {
    const { reads, writes } = mount(opts)
    await screen.findByText(msg.shell.states.forbiddenPageTitle)
    expect(reads).toEqual([])
    expect(writes).toEqual([])
  },
)

for (const method of methods) {
  it.each([{ permissions: grants }, { permissions: [...grants, asset] }])(
    method + ' 模型写权允许且连点只提交一次 %#',
    async (opts) => {
      let finish!: (result: Response) => void
      const { reads, writes } = mount({
        ...opts,
        respond: () =>
          new Promise<Response>((resolve) => {
            finish = resolve
          }),
      })
      await prepare(method)
      expect(writes).toEqual([])
      const button = save(method)
      act(() => {
        fireEvent.click(button)
        fireEvent.click(button)
      })
      await waitFor(() => expect(writes).toHaveLength(1))
      expect(writes[0]).toEqual({
        method,
        path: base('lab') + (method === 'POST' ? '' : '/' + encodeURIComponent(row.id)),
        body:
          method === 'DELETE'
            ? undefined
            : {
                name: 'working',
                code: method === 'POST' ? 'a' : row.code,
                groupName: method === 'POST' ? '' : 'cache',
                description: method === 'POST' ? '' : 'first\nsecond',
              },
      })
      expect(
        panel().getByRole<HTMLButtonElement>('button', { name: msg.common.cancel }).disabled,
      ).toBe(true)
      if (method !== 'DELETE') expect(field(M.name).disabled).toBe(true)
      await user.keyboard('{Escape}')
      expect(screen.getByRole('dialog')).toBeTruthy()
      await act(async () => finish(success(writes[0])))
      await screen.findByText(method === 'DELETE' ? M.removed : M.saved)
      await closed()
      expect(reads).toEqual([base('lab') + '?pageSize=200', base('lab') + '?pageSize=200'])
      expect(writes).toHaveLength(1)
    },
  )
}

it.each(['POST', 'PUT'] as const)(
  '%s 422 多字段按界面顺序，首错聚焦、改一项保留其余错误及草稿，回车重提',
  async (method) => {
    const fields = ['code', 'name', 'groupName', 'description', hidden].map((field) => ({
      field,
      message: field === 'name' ? L.labels.name + L.required : hidden,
    }))
    const { writes } = mount({
      respond: (w, n) => (n === 1 ? rejected(422, { fields }) : success(w)),
    })
    await prepare(method)
    change(M.group, ' draft ')
    change(M.description, ' one\n two ')
    submit()
    await panel().findByText(L.other)
    await waitFor(() => expect(document.activeElement).toBe(field(M.name)))
    expect(field(M.name).value).toBe('  working  ')
    expect(field(M.group).value).toBe(' draft ')
    expect(field(M.description).value).toBe(' one\n two ')
    expect(field(M.code).readOnly).toBe(method === 'PUT')
    expect(panel().getByText(L.labels.code + L.invalidField)).toBeTruthy()
    expect(document.body.innerHTML).not.toContain(hidden)
    expect(writes).toHaveLength(1)
    change(M.name, 'fixed')
    await waitFor(() => expect(panel().queryByText(L.labels.name + L.required)).toBeNull())
    expect(panel().getByText(L.labels.groupName + L.invalidField)).toBeTruthy()
    field(M.name).focus()
    await user.keyboard('{Enter}')
    await screen.findByText(M.saved)
    expect(writes).toEqual([
      writes[0],
      { ...writes[0], body: { ...writes[0].body, name: 'fixed' } },
    ])
  },
)

it.each(methods)('%s 403 服务端拒绝不回显原文及再次提交', async (method) => {
  const { writes } = mount({ respond: () => rejected(403) })
  await prepare(method)
  submit(method)
  await panel().findByText(L.denied)
  expect(panel().queryByText(method === 'DELETE' ? M.remove : msg.common.save)).toBeNull()
  expect(document.body.innerHTML).not.toContain(hidden)
  if (method !== 'DELETE') expect(field(M.name).value).toBe('  working  ')
  expect(writes).toHaveLength(1)
})

it.each(methods)('%s 撤权与提交同一轮时零写，重新授权不恢复旧编辑或确认', async (method) => {
  const { writes, changeAuth } = mount()
  await prepare(method)
  const button = save(method)
  act(() => {
    changeAuth([read, asset])
    fireEvent.click(button)
  })
  await closed()
  act(() => {
    changeAuth(grants)
  })
  await screen.findByText(M.add)
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(writes).toEqual([])
})

it.each(methods)('%s 旧请求成功迟回不干扰新环境同号草稿', async (method) => {
  let finish!: (r: Response) => void
  const { reads, writes, go } = mount({
    respond: () =>
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
  })
  await prepare(method)
  submit(method)
  await waitFor(() => expect(writes).toHaveLength(1))
  await go()
  await screen.findByText('other-demo')
  await closed()
  await prepare('PUT')
  await act(async () => finish(success(writes[0])))
  expect(field(M.name).value).toBe('  working  ')
  expect(screen.queryByText(M.saved)).toBeNull()
  expect(screen.queryByText(M.removed)).toBeNull()
  expect(reads).toHaveLength(2)
  expect(writes).toHaveLength(1)
})

it.each(methods)('%s 写后撤权，原 422 不显示，不触发旧查询', async (method) => {
  let finish!: (r: Response) => void
  const { writes, reads, changeAuth } = mount({
    respond: () =>
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
  })
  await prepare(method)
  submit(method)
  await waitFor(() => expect(writes).toHaveLength(1))
  await act(async () => {
    changeAuth([read])
    finish(rejected(422, { fields: [{ field: 'name', message: hidden }] }))
  })
  await closed()
  expect(screen.queryByText(L.labels.name + L.invalidField)).toBeNull()
  expect(reads).toHaveLength(1)
  expect(writes).toHaveLength(1)
})

it.each([
  { code: 'm-v137', groupName: null, description: null },
  { code: 'a', groupName: undefined, description: undefined },
  { code: '缓存-v2.1', groupName: 'g\nr', description: '甲\n乙' },
  { code: 'A'.repeat(100), groupName: '样例', description: '有 内部 空格' },
])('合法旧编码及可选字段保留 %#', async (values) => {
  const { writes } = mount({ rows: [{ ...row, ...values, scope: 1, appId: 'lab-app' }] })
  await open('PUT')
  expect(field(M.code).value).toBe(values.code)
  expect(field(M.code).readOnly).toBe(true)
  change(M.name, 'edited')
  submit()
  await screen.findByText(M.saved)
  expect(writes[0].body).toEqual({
    code: values.code,
    name: 'edited',
    groupName: values.groupName ?? '',
    description: values.description ?? '',
  })
})

it('旧记录仅有 uniqueId 和 modelName，编辑沿用原编号，正文不附加归属或兼容字段', async () => {
  const { writes } = mount({
    rows: [{ id: row.id, uniqueId: 'x', modelName: 'legacy', updatedBy: 'operator' }],
  })
  await prepare('PUT')
  submit()
  await screen.findByText(M.saved)
  expect(writes).toEqual([
    {
      method: 'PUT',
      path: base('lab') + '/' + encodeURIComponent(row.id),
      body: { name: 'working', code: 'x', groupName: '', description: '' },
    },
  ])
})

it.each([
  { scope: 0 },
  { scope: -0 },
  { scope: '0' },
  { appid: 'cmdb_system' },
  { appid: 'foreign' },
  { appid: 'lab-app', appId: 'foreign' },
  { envId: 'other' },
  { environmentId: 'other' },
  { projectId: 'other' },
])('内置和明确外环境模型只读 %#', async (properties) => {
  const { writes } = mount({ rows: [{ ...row, ...properties }] })
  await screen.findByText(row.name)
  expect(screen.queryByText(M.edit)).toBeNull()
  expect(screen.queryByRole('button', { name: msg.common.more })).toBeNull()
  expect(screen.getByText(L.protected)).toBeTruthy()
  expect(writes).toHaveLength(0)
})

it.each([
  [null],
  [{ ...row, groupName: [] }],
  [{ ...row, description: {} }],
  [{ ...row, id: ' ' }],
  [{ ...row, id: '..' }],
  [{ ...row, id: 5 }],
  [row, row],
])('异常行不能触发编辑或删除 %#', async (...rows) => {
  const { writes } = mount({ rows })
  await screen.findByText(L.invalid)
  expect(screen.queryByText(M.edit)).toBeNull()
  expect(screen.queryByRole('button', { name: msg.common.more })).toBeNull()
  expect(writes).toHaveLength(0)
})

it('空白必填、空字符和字节上限在本地拦截，单字符编码允许，多行回车不提交', async () => {
  const { writes } = mount()
  await open('POST')
  change(M.name, '　 ')
  change(M.description, 'bad\0')
  submit()
  await screen.findByText(L.labels.name + L.required)
  expect(screen.getByText(L.labels.code + L.required)).toBeTruthy()
  expect(screen.getByText(L.labels.description + L.zero)).toBeTruthy()
  change(M.name, 'valid')
  change(M.code, 'x')
  change(M.description, '甲'.repeat(22000))
  submit()
  await screen.findByText(L.limit)
  change(M.description, 'line1')
  field(M.description).focus()
  await user.keyboard('{Enter}line2')
  expect(writes).toEqual([])
  submit()
  await screen.findByText(M.saved)
  expect(writes[0].body?.description).toBe('line1\nline2')
})

it('兼容接口默认的可选字段，保留内部空格和换行', () => {
  expect(payload({ name: ' n ', code: ' a ', description: null })).toEqual({
    name: 'n',
    code: 'a',
    groupName: '',
    description: '',
  })
  expect(
    payload({ name: ' n ', code: 'a', groupName: '  g  ', description: ' a \nb ' }).description,
  ).toBe('a \nb')
})

it.each(['POST', 'PUT'] as const)(
  '%s 400 明确拒绝后保稿手动重提，未知字段不会成为控件名',
  async (method) => {
    const { writes } = mount({
      respond: (w, n) =>
        n === 1
          ? rejected(400)
          : n === 2
            ? rejected(422, { fields: [{ field: 'name[0]', message: hidden }, null] })
            : success(w),
    })
    await prepare(method)
    submit()
    await screen.findByText(L.rejected)
    expect(writes).toHaveLength(1)
    submit()
    await screen.findByText(L.other)
    expect(field(M.name).value).toBe('  working  ')
    expect(document.body.innerHTML).not.toContain(hidden)
    change(M.name, 'fixed')
    submit()
    await screen.findByText(M.saved)
    expect(writes).toHaveLength(3)
  },
)

it.each(methods)('%s 无法确认结果时仅允许重新读取，不重复写', async (method) => {
  const { writes, reads } = mount({
    respond: () => {
      throw new TypeError(hidden)
    },
  })
  await prepare(method)
  submit(method)
  const problem = await panel().findByText(L.uncertain)
  expect(problem).toBeTruthy()
  expect(document.body.innerHTML).not.toContain(hidden)
  expect(panel().queryByText(method === 'DELETE' ? M.remove : msg.common.save)).toBeNull()
  const refresh = panel().getByText(msg.common.refresh)
  fireEvent.click(refresh)
  await panel().findByText(L.reloaded)
  fireEvent.click(refresh)
  await waitFor(() => expect(reads).toHaveLength(3))
  expect(writes).toHaveLength(1)
})

it('500 只显示短编号并允许复制，重读失败不重复提交', async () => {
  const writeText = vi.fn().mockResolvedValue(undefined)
  vi.spyOn(navigator, 'clipboard', 'get').mockReturnValue({ writeText } as unknown as Clipboard)
  const { writes } = mount({
    respond: () => rejected(500, { requestId: key }),
    list: (_, n) => (n === 1 ? Response.json({ items: [row] }) : rejected(503)),
  })
  await prepare('POST')
  submit()
  await panel().findByText(msg.common.errors.requestFailed('3f9c2a1e'))
  expect(document.body.textContent).not.toContain(key)
  const copy = panel().getByRole('button', { name: msg.common.errors.copyRequestId })
  copy.focus()
  await user.keyboard('{Enter}')
  expect(writeText).toHaveBeenCalledWith(key)
  fireEvent.click(panel().getByText(msg.common.refresh))
  await panel().findByText(L.readFailed)
  expect(field(M.name).value).toBe('  working  ')
  expect(writes).toHaveLength(1)
})

it.each([
  { id: 'other' },
  { uniqueId: 'other' },
  { appid: 'other' },
  { name: undefined },
  { code: 'other' },
  { updatedAt: 'bad' },
  { description: 1 },
  { groupName: ['x'] },
])('PUT 回执无法核实时不报成功 %#', async (patch) => {
  const { writes } = mount({ respond: (w) => Response.json({ ...receipt(w), ...patch }) })
  await prepare('PUT')
  submit()
  await panel().findByText(L.uncertain)
  expect(field(M.name).value).toBe('  working  ')
  expect(screen.queryByText(M.saved)).toBeNull()
  expect(writes).toHaveLength(1)
})

it.each(['PUT', 'DELETE'] as const)('%s 打开后列表同号对象变化不写入', async (method) => {
  const { client, writes } = mount()
  await prepare(method)
  await act(async () => {
    client.setQueryData(assetKeys.models('lab'), { items: [{ ...row, name: 'updated' }] })
  })
  submit(method)
  await screen.findByText(L.changed)
  expect(writes).toHaveLength(0)
})

it.each(['PUT', 'DELETE'] as const)('%s 返回 404 后不能直接再次提交', async (method) => {
  const { writes } = mount({ respond: () => rejected(404) })
  await prepare(method)
  submit(method)
  await screen.findByText(L.missing)
  expect(panel().queryByText(method === 'DELETE' ? M.remove : msg.common.save)).toBeNull()
  expect(writes).toHaveLength(1)
})

it('删除确认只在明确确认后发送，异常回执不能宣布已删除', async () => {
  const { writes } = mount({ respond: () => Response.json({ id: row.id, deleted: false }) })
  await open('DELETE')
  fireEvent.click(panel().getByText(msg.common.cancel))
  await closed()
  expect(writes).toHaveLength(0)
  await open('DELETE')
  submit('DELETE')
  await screen.findByText(L.uncertain)
  expect(screen.queryByText(M.removed)).toBeNull()
  expect(writes).toHaveLength(1)
})

it('删除打开时焦点在取消，键盘回车不会发送 DELETE', async () => {
  const { writes } = mount()
  await open('DELETE')
  const cancel = panel().getByRole('button', { name: msg.common.cancel })
  await waitFor(() => expect(document.activeElement).toBe(cancel))
  await user.keyboard('{Enter}')
  await closed()
  expect(writes).toEqual([])
})

it.each(['POST', 'PUT', 'DELETE'] as const)(
  '%s 切换到资产写权后操作失效，读权撤销后清空页面',
  async (method) => {
    const { changeAuth, writes } = mount()
    await prepare(method)
    await act(async () => {
      changeAuth([read, asset])
    })
    await closed()
    expect(screen.queryByText(M.edit)).toBeNull()
    await act(async () => {
      changeAuth([])
    })
    await screen.findByText(msg.shell.states.forbiddenPageTitle)
    expect(screen.queryByText('lab-demo')).toBeNull()
    expect(writes).toEqual([])
  },
)

it('422 记录编号失败时禁用保存，刷新前禁止空标识回退到新增', async () => {
  const { writes } = mount({
    respond: () => rejected(422, { fields: [{ field: 'code' }, { field: 'id' }] }),
  })
  await prepare('PUT')
  submit()
  await screen.findByText(L.path)
  expect(panel().queryByText(msg.common.save)).toBeNull()
  expect(writes.map((w) => w.method)).toEqual(['PUT'])
})

it('编辑时服务端单独拒绝原编码，聚焦只读编码并保留草稿', async () => {
  const { writes } = mount({ respond: () => rejected(422, { fields: [{ field: 'code' }] }) })
  await prepare('PUT')
  submit()
  await screen.findByText(L.labels.code + L.invalidField)
  await waitFor(() => expect(document.activeElement).toBe(field(M.code)))
  expect(field(M.name).value).toBe('  working  ')
  expect(writes).toHaveLength(1)
})

// #187 e2851 的八个完整回执和相邻的错误状态。只允许用户主动读取。
const ambiguous: [Method, number, object][] = [
  ['POST', 202, {}],
  ['PUT', 202, {}],
  ['DELETE', 202, {}],
  ['POST', 201, { updatedAt: '7' }],
  ['PUT', 200, { updatedAt: '7' }],
  ['POST', 201, { updatedBy: '   ' }],
  ['PUT', 200, { updatedBy: '   ' }],
  ['PUT', 200, { updatedAt: '2026-02-30T12:00:00Z' }],
  ['POST', 200, {}],
  ['PUT', 201, {}],
  ['DELETE', 201, {}],
  ['DELETE', 204, {}],
  ['POST', 201, { appid: 'another-app' }],
  ['POST', 201, { id: '' }],
  ['DELETE', 200, { id: 'other' }],
]
it.each(ambiguous)(
  '%s 回执 %i %# 不确认，保留表单且只能主动核对',
  async (method, status, patch) => {
    const { reads, writes } = mount({
      respond: (w) =>
        status === 204
          ? new Response(null, { status })
          : Response.json({ ...receipt(w), ...patch }, { status }),
    })
    await prepare(method)
    const snapshot = () =>
      panel()
        .queryAllByRole<HTMLInputElement>('textbox')
        .map((el) => el.value)
    const draft = snapshot()
    submit(method)
    await panel().findByText(L.uncertain)
    const locked = () => {
      expect(panel().queryByText(method === 'DELETE' ? M.remove : msg.common.save)).toBeNull()
      expect(screen.queryByText(method === 'DELETE' ? M.removed : M.saved)).toBeNull()
      expect(snapshot()).toEqual(draft)
      for (const el of panel().queryAllByRole<HTMLInputElement>('textbox'))
        expect(el.disabled).toBe(true)
      expect(writes.map((w) => w.method)).toEqual([method])
    }
    locked()
    await waitFor(() => expect(document.activeElement?.textContent).toContain(L.uncertain))
    await user.keyboard('{Enter}')
    expect(reads).toEqual([base('lab') + '?pageSize=200'])
    fireEvent.click(panel().getByText(msg.common.refresh))
    await panel().findByText(L.reloaded)
    expect(reads).toEqual([base('lab') + '?pageSize=200', base('lab') + '?pageSize=200'])
    locked()
  },
)

it.each(['POST', 'PUT'] as const)('%s 接受合法偏移、闰日与小数秒', async (method) => {
  const { writes, reads } = mount({
    respond: (w) =>
      Response.json(
        {
          ...receipt(w),
          updatedAt:
            method === 'POST' ? '2024-02-29T23:59:59.987654321-03:30' : '2026-12-15T10:30:00+08:00',
        },
        { status: method === 'POST' ? 201 : 200 },
      ),
  })
  await prepare(method)
  submit(method)
  await screen.findByText(M.saved)
  await closed()
  expect(writes).toHaveLength(1)
  expect(reads).toHaveLength(2)
})

const body = { code: 'a', name: 'demo', groupName: '', description: '' }
const saved = {
  ...body,
  uniqueId: body.code,
  id: 'new',
  appid: 'lab-app',
  updatedBy: 'actor',
  updatedAt: '2020-02-29T00:00:00Z',
}
it.each([
  '2025-02-29T00:00:00Z',
  '1900-02-29T00:00:00Z',
  '2026-04-31T00:00:00Z',
  '2026-13-01T00:00:00Z',
  '2026-12-15',
  '2026-12-15T12:34:56',
  '2026-12-15 12:34:56Z',
  '2026-12-15T24:00:00Z',
  '2026-12-15T12:60:00Z',
  '2026-12-15T12:00:61Z',
  '2026-12-15T00:00:00+24:00',
  '2026-12-15T00:00:00-05:60',
  '2026-12-15T12:34:56Z\n',
  '2026-12-15T12:34:56.Z',
  '2026-12-15T12:34:56+0800',
  null,
  7,
])('拒绝非法日期、时间或时区 %#', (updatedAt) => {
  expect(confirmed({ ...saved, updatedAt }, { kind: 'create' }, body, 'lab-app')).toBe(false)
})
it.each(['', '\t\r\n', '\u3000\u00a0', '\uFEFF', null, 7])('拒绝无效的更新人 %#', (updatedBy) => {
  expect(confirmed({ ...saved, updatedBy }, { kind: 'create' }, body, 'lab-app')).toBe(false)
})

it.each(methods)('%s 401 不重试且不泄露响应原文', async (method) => {
  const expired = vi.fn()
  setUnauthenticatedHandler(expired)
  const search = '?q=demo&from=a%2Fb'
  const { router, writes, reads } = mount({ search, respond: () => rejected(401) })
  await prepare(method)
  submit(method)
  await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
  expect(router.state.historyAction).toBe('REPLACE')
  expect(new URLSearchParams(router.state.location.search).get('returnTo')).toBe(
    url('lab') + search,
  )
  expect(expired).not.toHaveBeenCalled()
  await closed()
  expect(reads).toHaveLength(1)
  expect(document.body.innerHTML).not.toContain(hidden)
  expect(writes).toHaveLength(1)
})

it.each(methods)('%s 同一环境和权限下主体切换，与提交同一轮时零写', async (method) => {
  const { client, writes } = mount()
  await prepare(method)
  const button = save(method)
  act(() => {
    client.setQueryData(authKeys.me, { user: { id: 'other', subjectType: 'user' } })
    fireEvent.click(button)
  })
  await closed()
  expect(writes).toEqual([])
})

it.each(methods)('%s 同编号换主体后，旧成功回执不关闭新草稿或刷新列表', async (method) => {
  let release!: (value: Response) => void
  const { client, writes, reads } = mount({
    respond: () =>
      new Promise((resolve) => {
        release = resolve
      }),
  })
  await prepare(method)
  submit(method)
  await waitFor(() => expect(writes).toHaveLength(1))
  await act(async () => {
    client.setQueryData(authKeys.me, { user: { id: 'actor', subjectType: 'service_account' } })
  })
  await closed()
  await open('PUT')
  change(M.name, '新主体草稿')
  const before = reads.length
  await act(async () => release(success(writes[0])))
  expect(field(M.name).value).toBe('新主体草稿')
  expect(screen.queryByText(method === 'DELETE' ? M.removed : M.saved)).toBeNull()
  expect(reads).toHaveLength(before)
  expect(writes).toHaveLength(1)
})

for (const method of methods) {
  it.each(['换编号', '同编号换主体类型', '切环境', '换应用', '撤权后恢复'])(
    method + ' %s 后旧 401 不跳转、不追加请求、不影响新草稿',
    async (changeKind) => {
      const expired = vi.fn()
      setUnauthenticatedHandler(expired)
      let release!: (response: Response) => void
      const { client, router, reads, writes, changeAuth, go } = mount({
        respond: () =>
          new Promise((resolve) => {
            release = resolve
          }),
      })
      await prepare(method)
      submit(method)
      await waitFor(() => expect(writes).toHaveLength(1))
      if (changeKind === '切环境') {
        await go()
      } else if (changeKind === '换应用') {
        await act(async () => {
          client.setQueryData(envKeys.list, [{ id: 'lab', appId: 'next-app' }])
        })
      } else if (changeKind === '撤权后恢复') {
        await act(async () => {
          changeAuth([read])
        })
        await closed()
        await act(async () => {
          changeAuth(grants)
        })
      } else {
        const user =
          changeKind === '换编号'
            ? { id: 'other', subjectType: 'user' }
            : { id: 'actor', subjectType: 'service_account' }
        await act(async () => {
          client.setQueryData(authKeys.me, { user })
        })
      }
      await closed()
      await open(changeKind === '换应用' ? 'POST' : 'PUT')
      change(M.name, '新草稿')
      const before = reads.length
      const navigated = vi.fn()
      const unsubscribe = router.subscribe(navigated)
      await act(async () => release(rejected(401)))
      unsubscribe()
      expect(expired).not.toHaveBeenCalled()
      expect(navigated).not.toHaveBeenCalled()
      expect(reads).toHaveLength(before)
      expect(writes.map((w) => w.method)).toEqual([method])
      expect(field(M.name).value).toBe('新草稿')
      expect(field(M.name).disabled).toBe(false)
      expect(screen.queryByText(L.denied)).toBeNull()
    },
  )
}
