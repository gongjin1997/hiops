import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { gatewayKeys } from '../api'
import M from '../gatewayMessages.json'
import { queryTags, ruleParameters, ruleRows } from '../gatewayFields'
import { Component } from '../routes'
import { ConfirmProvider } from '@/kit'

const route = {
  id: 'r1',
  name: '示例路由',
  urlType: 'https',
  domainName: 'orders.example.test',
  enabled: true,
}
const service = {
  id: 's1',
  source: 'environment',
  name: '示例上游',
  alias: 'orders',
  baseUrl: 'https://orders.example.test',
  timeoutMs: 15000,
  enabled: true,
}
const rule = {
  id: 'a1',
  name: '订单明细',
  revision: 3,
  method: 'GET',
  path: '/orders',
  service: 'orders',
  enabled: true,
  needAuthorize: true,
  isLimit: true,
  perMinute: 100,
  queryKeys: ['code', 'sort'],
  authAppIds: ['app1', 'app2'],
  parameters: [
    { type: 'query', targetIn: 'query', source: '', target: '' },
    { type: 'query', targetIn: 'query', source: 'id', target: 'key' },
  ],
}
const origin = '/console/env/a/api/'
const reads: string[] = []
const writes: { method: string; path: string; body: Record<string, unknown> }[] = []
const field = (id: string) => fieldEl(id) as HTMLInputElement
const fill = (id: string, value: string) => fireEvent.change(field(id), { target: { value } })
const click = (text: string) => fireEvent.click(screen.getByText(text))
const failed = (status: number, message: string, details = {}) =>
  Response.json(
    { error: { code: status === 422 ? 'VALIDATION_FAILED' : '', message, details } },
    { status },
  )
const invalid = (...issues: [string, string][]) =>
  failed(422, 'private-value', {
    fields: issues.map(([field, message]) => ({ field, message })),
  })
const focused = expectFieldFocus

function mount(
  path: string,
  answers: (Response | Promise<Response>)[],
  write = true,
  binding = { envId: 'a', callerAppId: 'installed-app' },
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'a', name: '甲区' },
    { id: 'b', name: '乙区' },
  ])
  const permissions = [
    'gateway.rule:read',
    ...(write ? ['gateway.rule:write', 'gateway.upstream:write'] : []),
  ]
  client.setQueryData(authKeys.me, { user: { id: 'operator' } })
  for (const env of ['a', 'b'])
    client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const path = new URL(input, 'http://localhost').pathname
    if (init.method !== 'GET') {
      writes.push({ method: init.method!, path, body: JSON.parse(String(init.body)) })
      return answers.shift() ?? Response.json({ id: 'ok' })
    }
    reads.push(path)
    if (path.endsWith('/settings'))
      return Response.json({
        applications: [
          { name: '甲应用', slug: 'app1' },
          { name: '乙应用', slug: 'app2' },
        ],
      })
    if (path.endsWith('/rules/a1')) return Response.json({ ...binding, rule })
    if (path.endsWith('/rules/b1'))
      return Response.json({ rule: { ...rule, id: 'b1', name: '其他接口', needAuthorize: false } })
    const data = path.endsWith('/rules') ? rule : path.endsWith('/routers') ? route : service
    return Response.json({ items: [data], total: 1 })
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/api/*', element: <Component /> }], {
    initialEntries: [origin + path],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { router, client }
}

beforeEach(() => {
  reads.length = 0
  writes.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

async function open(label = '编辑') {
  fireEvent.click(await screen.findByText(label))
  await screen.findByRole('dialog')
}

async function approve() {
  const dialog = (await screen.findByText(/确认修改上游/)).closest<HTMLElement>('[role="dialog"]')!
  fireEvent.click(within(dialog).getByText('保存'))
}

it.each([false, true])(
  '路由编辑=%s，多错按表单顺序聚焦，改一处不清其他错误，保稿重提',
  async (editing) => {
    mount('routes', [
      invalid(
        ['domainName', '请输入域名与端口'],
        ['name', '请输入路由名称'],
        ['name', '请输入路由名称'],
      ),
    ])
    await open(editing ? '编辑' : '新建路由')
    fill('name', '草稿')
    fill('domainName', 'new.example.test')
    click(editing ? '保存' : '创建')
    await focused('name')
    expect(screen.getAllByText('请输入路由名称')).toHaveLength(1)
    expect(screen.queryByRole('alert')).toBeNull()
    expect(field('domainName').value).toBe('new.example.test')
    fill('name', '修改后')
    await waitFor(() => expect(field('name').getAttribute('aria-invalid')).toBeNull())
    expect(field('domainName').getAttribute('aria-invalid')).toBe('true')
    click(editing ? '保存' : '创建')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes.map((w) => w.path)).toEqual(
      Array(2).fill('/api/v1/environments/a/gateway/routers' + (editing ? '/r1' : '')),
    )
    expect(writes[1]).toMatchObject({
      method: editing ? 'PUT' : 'POST',
      body: { name: '修改后', urlType: 'https', domainName: 'new.example.test' },
    })
  },
)

it('新增上游，拒绝原值回显，未知或畸形字段用一条提示，重开无残留', async () => {
  mount('upstreams', [
    invalid(
      ['healthCheckPath', 'private-value'],
      ['unknown.private-value', 'private-value'],
      ['__proto__', 'private-value'],
    ),
  ])
  await open('登记上游')
  fill('alias', 'inventory')
  fill('name', '库存查询')
  fill('baseUrl', 'https://inventory.example.test')
  fill('healthCheckPath', '/test')
  click('登记')
  await focused('healthCheckPath')
  expect(screen.getByText(M.unknown)).toBeTruthy()
  expect(screen.getByText(M.invalid)).toBeTruthy()
  expect(document.body.textContent).not.toContain('private-value')
  expect(writes[0]).toMatchObject({
    method: 'POST',
    path: '/api/v1/environments/a/gateway/upstreams',
    body: { alias: 'inventory' },
  })
  click('取消')
  fireEvent.click(await screen.findByText('离开'))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await open('登记上游')
  expect(field('healthCheckPath').value).toBe('')
  expect(screen.queryByText(M.unknown)).toBeNull()
  expect(document.querySelector('[aria-invalid="true"]')).toBeNull()
})

it.each([true, false])('集成配置显示来源且没有编辑和删除入口（管理权限 %s）', async (write) => {
  const { client } = mount('upstreams', [], write)
  await screen.findByText(service.name)
  await act(async () => {
    client.setQueryData(gatewayKeys.upstreams('a'), {
      items: [{ ...service, id: 'integration:orders', source: 'integration' }],
      total: 1,
    })
  })
  await screen.findByText('集成配置')
  expect(screen.getByText(service.name)).toBeTruthy()
  expect(screen.queryByText('编辑')).toBeNull()
  expect(screen.queryByText('删除')).toBeNull()
  expect(!!screen.queryByText('登记上游')).toBe(write)
})

it('上游编辑必经确认，取消不写，确认后不提交别名并聚焦出错的数字控件', async () => {
  mount('upstreams', [invalid(['timeoutMs', '请求超时需在 100 至 300000 毫秒之间'])])
  await open()
  click('保存')
  const dialog = (await screen.findByText(/确认修改上游/)).closest<HTMLElement>('[role="dialog"]')!
  fireEvent.click(within(dialog).getByText('取消'))
  await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1))
  expect(writes).toHaveLength(0)
  fireEvent.click(within(screen.getByRole('dialog')).getByText('保存'))
  await approve()
  await focused('timeoutMs')
  expect(writes[0].body).not.toHaveProperty('alias')
  expect(field('alias').disabled).toBe(true)
  expect(screen.getByText(/登记后不能修改/)).toBeTruthy()
  expect(writes[0]).toMatchObject({
    method: 'PUT',
    path: '/api/v1/environments/a/gateway/upstreams/s1',
  })
})

it('规则编辑按实际提交行映射错误，删行后不串位，不改变请求体和修订', async () => {
  mount('apis', [
    invalid(
      ['parameters[0].target', '请填写目标参数名'],
      ['parameters[0].source', '请填写来源参数名'],
    ),
    invalid(['parameters[0].target', '请填写目标参数名']),
  ])
  await open()
  click('保存')
  await focused('parameters_1_source')
  expect(field('parameters_0_source').value).toBe('')
  expect(field('parameters_1_target').value).toBe('key')
  expect(writes[0]).toMatchObject({
    method: 'PUT',
    path: '/api/v1/environments/a/gateway/rules/a1',
    body: {
      revision: 3,
      parameters: [{ type: 'query', targetIn: 'query', source: 'id', target: 'key' }],
    },
  })
  expect(writes[0].body).not.toHaveProperty('authAppIds')
  fireEvent.click(screen.getByRole('button', { name: '删除第 1 行' }))
  click('保存')
  await focused('parameters_0_target')
  fill('parameters_0_target', 'next')
  click('保存')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes[2].body.parameters).toEqual([
    { type: 'query', targetIn: 'query', source: 'id', target: 'next' },
  ])
}, 12000)

it('新建规则的上游与路由联动，错误回到上游选择器，受保护请求头保留拒绝原因', async () => {
  mount('apis', [
    invalid(['routerId', '引用的路由服务不存在'], ['service', '上游服务未登记或已停用']),
    failed(403, M.protectedHeader, { fields: [{ field: 'path', message: 'private-value' }] }),
  ])
  await open('新建接口')
  fill('name', '新接口')
  click('创建')
  await screen.findByText('请至少选择一个上游服务或关联路由')
  expect(writes).toHaveLength(0)
  fireEvent.mouseDown(field('service'))
  fireEvent.click((await screen.findAllByText('示例上游')).at(-1)!)
  click('创建')
  await focused('service')
  expect(writes[0]).toMatchObject({
    method: 'POST',
    path: '/api/v1/environments/a/gateway/rules',
    body: { service: 'orders' },
  })
  click('创建')
  expect(await screen.findByText(M.protectedHeader)).toBeTruthy()
  expect(document.body.textContent).not.toContain('private-value')
  expect(field('name').value).toBe('新接口')
  expect(field('routerId').getAttribute('aria-invalid')).toBeNull()
}, 12000)

it('查询键错误归并到多选控件，整行错误归到该行，越界和隐藏字段有兜底', async () => {
  mount('apis', [
    invalid(
      ['queryKeys[1]', '查询参数名称不能重复'],
      ['parameters[0]', 'private-value'],
      ['parameters[200].type', 'private-value'],
      ['perDay', 'private-value'],
    ),
  ])
  await open()
  fireEvent.click(field('isLimit'))
  click('保存')
  await focused('queryKeys')
  expect(screen.getByText(/第 2 项.*查询参数名称不能重复/)).toBeTruthy()
  expect(screen.getByText(M.mapping)).toBeTruthy()
  expect(screen.getByText(M.unknown)).toBeTruthy()
  expect(document.body.textContent).not.toContain('private-value')
})

it('后台刷新了同一接口，保留本地授权草稿和打开时的修订号，提示冲突', async () => {
  const { client } = mount('apis/a1/auth', [
    invalid(['authAppIds[1]', '已授权应用标识不能为空']),
    failed(409, M.revision),
  ])
  await screen.findByText('保存授权')
  await waitFor(() => expect(field('authAppIds')).toBeTruthy())
  fireEvent.click(field('needAuthorize'))
  fireEvent.click(field('needAuthorize'))
  click('保存授权')
  await focused('authAppIds')
  expect(screen.getByText(/第 2 项.*已授权应用标识不能为空/)).toBeTruthy()
  await act(async () => {
    client.setQueryData(gatewayKeys.rule('a', 'a1'), {
      envId: 'a',
      callerAppId: 'installed-app',
      rule: { ...rule, revision: 4, name: '名称已更新', needAuthorize: false, authAppIds: [] },
    })
  })
  await screen.findByText('名称已更新')
  expect(field('authAppIds')).toBeTruthy()
  expect(field('authAppIds').getAttribute('aria-invalid')).toBe('true')
  fireEvent.click(field('needAuthorize'))
  await waitFor(() => expect(field('authAppIds')).toBeNull())
  click('保存授权')
  await screen.findByText(M.revision)
  expect(screen.queryByText('接口授权已更新')).toBeNull()
  expect(field('authAppIds')).toBeNull()
  expect(writes[1]).toEqual({
    path: '/api/v1/environments/a/gateway/rules/a1/auth',
    method: 'PUT',
    body: { revision: 3, needAuthorize: false, authAppIds: [] },
  })
})

it('跟随默认路由的接口仍在使用时，提示先指定其他默认路由并保留编辑内容', async () => {
  mount('routes', [failed(409, M.defaultInUse)])
  await open()
  fill('name', '区域中心')
  click('保存')
  expect((await screen.findByRole('alert')).textContent).toContain(M.defaultInUse)
  expect(field('name').value).toBe('区域中心')
  expect(field('name').maxLength).toBe(64)
})

it.each([403, 409, 500, 502])(
  '非字段错误 %i 不展示响应原值或伪造字段，内部错误可复制',
  async (status) => {
    const requestId = 'req_12ab34cd56789abcde012345'
    const writeText = vi.fn().mockResolvedValue(undefined)
    const original = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    try {
      mount('routes', [
        failed(status, 'private-value', {
          requestId,
          fields: [{ field: 'name', message: 'private-value' }],
        }),
      ])
      await open()
      click('保存')
      const banner = await screen.findByRole('alert')
      expect(banner.textContent).toContain(
        status === 409
          ? M.conflict
          : status === 403
            ? M.denied
            : status === 500
              ? '12ab34cd'
              : M.unavailable,
      )
      expect(document.body.textContent).not.toContain('private-value')
      expect(screen.queryByText('复制请求编号') !== null).toBe(status === 500)
      if (status === 500) {
        click('复制请求编号')
        await waitFor(() => expect(writeText).toHaveBeenCalledWith(requestId))
        expect(writes).toHaveLength(1)
      }
    } finally {
      if (original) Object.defineProperty(navigator, 'clipboard', original)
      else Reflect.deleteProperty(navigator, 'clipboard')
    }
  },
)

it.each(['env', 'object'])('待提交期间更换 %s，迟回不显示旧错误', async (change) => {
  let finish!: (response: Response) => void
  const response = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { router } = mount(change === 'env' ? 'routes' : 'apis/a1/auth', [response])
  if (change === 'env') {
    await open()
    click('保存')
  } else {
    await screen.findByText('保存授权')
    click('保存授权')
  }
  await waitFor(() => expect(writes).toHaveLength(1))
  await act(() =>
    router.navigate(change === 'env' ? '/console/env/b/api/routes' : origin + 'apis/b1/auth'),
  )
  if (change === 'env') await open()
  else await screen.findByText('其他接口')
  await act(async () => {
    finish(invalid([change === 'env' ? 'name' : 'needAuthorize', '请输入路由名称']))
    await response
  })
  expect(document.querySelector('[aria-invalid="true"]')).toBeNull()
  expect(document.body.textContent).not.toContain('请输入路由名称')
  expect(writes).toHaveLength(1)
})

it('只读授权没有保存操作，主动派发表单提交也不写', async () => {
  mount('apis/a1/auth', [], false)
  await screen.findByText('开启调用授权')
  expect(screen.queryByText('保存授权')).toBeNull()
  expect(reads.some((path) => path.endsWith('/settings'))).toBe(false)
  fireEvent.submit(document.querySelector('form')!)
  await act(async () => {})
  expect(writes).toHaveLength(0)
})

it('确认修改上游期间切换环境，旧确认不发起写入', async () => {
  const { router } = mount('upstreams', [])
  await open()
  click('保存')
  await screen.findByText(/确认修改上游/)
  await act(() => router.navigate('/console/env/b/api/upstreams'))
  await approve()
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes).toHaveLength(0)
})

it('提交中的输入只读且重复提交无效，失败后恢复可编辑', async () => {
  let finish!: (response: Response) => void
  const response = new Promise<Response>((resolve) => {
    finish = resolve
  })
  mount('routes', [response])
  await open()
  click('保存')
  await waitFor(() => expect(field('name').disabled).toBe(true))
  fireEvent.submit(document.querySelector('form')!)
  await act(async () => {
    await Promise.resolve()
  })
  expect(writes).toHaveLength(1)
  await act(async () => {
    finish(invalid(['name', '请输入路由名称']))
    await response
  })
  await focused('name')
  expect(field('name').disabled).toBe(false)
  expect(writes).toHaveLength(1)
})

it('整组映射错误定位到添加按钮，可在新增行上修正，再次提交仍定位实际行', async () => {
  mount('apis', [
    invalid(['parameters', '参数映射条目不能超过 128 个']),
    invalid(
      ['parameters[1].source', '请填写来源参数名'],
      ['parameters[1].extraNested', 'private-value'],
    ),
  ])
  await open()
  click('保存')
  const add = await screen.findByRole('button', { name: /添加参数映射/ })
  await waitFor(() => expect(document.activeElement === add).toBe(true))
  expect(add.getAttribute('aria-describedby')).toBe('mapping-errors')
  fireEvent.click(add)
  fill('parameters_2_target', 'next')
  click('保存')
  await focused('parameters_2_source')
  expect(screen.getByText(M.unknown)).toBeTruthy()
  expect(document.body.textContent).not.toContain('private-value')
  expect(writes[1].body.parameters).toHaveLength(2)
}, 10000)

it('提交失败后仅有未知路径或无字段详情，聚焦表单提示且不伪造请求编号', async () => {
  mount('routes', [
    failed(422, 'private-value', {
      fields: [null, { field: 'constructor', message: 'private-value' }],
    }),
    failed(422, 'private-value'),
    failed(500, 'private-value', { requestId: 'bad value' }),
  ])
  await open()
  for (const text of [M.unknown, M.badInput, /请求编号格式异常/]) {
    click('保存')
    const alert = await screen.findByText(text)
    await waitFor(() => expect(document.activeElement === alert).toBe(true))
    expect(document.querySelector('[aria-invalid="true"]')).toBeNull()
    expect(screen.queryByText('复制请求编号')).toBeNull()
    expect(document.body.textContent).not.toContain('private-value')
  }
})

it('授权关闭时不把应用下标错误写到开关，隐藏字段不会在重开时残留', async () => {
  mount('apis/b1/auth', [invalid(['authAppIds[0]', '已授权应用标识不能为空'])])
  await screen.findByText('保存授权')
  click('保存授权')
  expect(await screen.findByText(M.unknown)).toBeTruthy()
  expect(field('needAuthorize').getAttribute('aria-invalid')).toBeNull()
  fireEvent.click(field('needAuthorize'))
  await waitFor(() => expect(field('authAppIds')).toBeTruthy())
  expect(screen.queryByText(M.unknown)).toBeNull()
  expect(field('authAppIds').getAttribute('aria-invalid')).toBeNull()
})

it('传输时过滤空白项，显示序号仍取草稿顺序', () => {
  expect(queryTags([' ', '  key ', '', 'type'])).toEqual([
    { key: 'key', index: 1 },
    { key: 'type', index: 3 },
  ])
  const param = { type: 'query', targetIn: 'query', target: 'result' } as const
  expect(ruleRows([{ ...param, source: '  ', target: '' }, param])).toEqual([
    { index: 1, row: param },
  ])
})

it('无独立控件的静态值错误随本行提示，未识别子字段与对象值不可写入控件', async () => {
  mount('apis', [
    invalid(
      ['parameters[0].value', '只有静态附加可以填写静态取值'],
      ['parameters[0].other', 'private-value'],
      ['parameters[0].type[0]', 'private-value'],
    ),
  ])
  await open()
  click('保存')
  await focused('parameters_1_type')
  expect(screen.getByText('只有静态附加可以填写静态取值')).toBeTruthy()
  expect(screen.getByText(M.unknown)).toBeTruthy()
  expect(document.body.textContent).not.toContain('private-value')
  expect(field('parameters_1_source').value).toBe('id')
})

it('静态附加按目标位置、参数名称及原值提交，拒绝定位参数名称', async () => {
  mount('apis', [invalid(['parameters[0].target', '请填写目标参数名'])])
  await open()
  fireEvent.mouseDown(field('parameters_0_type'))
  click('静态附加')
  expect(field('parameters_0_source')).toBeNull()
  expect(field('parameters_0_target')).toBeTruthy()
  fill('parameters_0_target', 'fixed')
  fill('parameters_0_value', ' text ')
  click('保存')
  await waitFor(() => expect(writes).toHaveLength(1))
  await focused('parameters_0_target')
  expect(writes[0].body.parameters).toEqual([
    { type: 'static', targetIn: 'query', target: 'fixed', value: ' text ' },
    { type: 'query', targetIn: 'query', source: 'id', target: 'key' },
  ])
})

it('请求体中的订单号映射到上游查询参数，目标位置报错时保留草稿', async () => {
  mount('apis', [invalid(['parameters[0].targetIn', '请选择查询参数、请求头或请求体作为目标位置'])])
  await open()
  fireEvent.mouseDown(field('parameters_0_type'))
  click('请求体')
  fill('parameters_0_source', 'orderNo')
  fireEvent.mouseDown(field('parameters_0_targetIn'))
  const choice = await screen.findByRole('option', { name: '查询参数' })
  fireEvent.click(choice)
  fill('parameters_0_target', 'order')
  click('保存')
  await focused('parameters_0_targetIn')
  expect(writes[0].body.parameters).toEqual([
    { type: 'body', source: 'orderNo', targetIn: 'query', target: 'order' },
    { type: 'query', source: 'id', targetIn: 'query', target: 'key' },
  ])
  expect(field('parameters_0_source').value).toBe('orderNo')
})

it('请求体支持跨位置映射，切换来源时清掉不适用的值', () => {
  expect(
    ruleParameters([
      { type: 'body', source: ' order ', targetIn: 'query', target: ' id ' },
      { type: 'static', source: 'stale', targetIn: 'header', target: 'fixed', value: ' x ' },
      { type: 'query', source: 'city', targetIn: 'query', target: 'region', value: 'stale' },
    ]),
  ).toEqual([
    { type: 'body', source: 'order', targetIn: 'query', target: 'id' },
    { type: 'static', targetIn: 'header', target: 'fixed', value: ' x ' },
    { type: 'query', source: 'city', targetIn: 'query', target: 'region' },
  ])
})

it('同环境撤回上游写权再恢复，旧编辑和确认都不能复用', async () => {
  const { client } = mount('upstreams', [])
  await open()
  fill('name', '旧稿')
  click('保存')
  await screen.findByText(/确认修改上游/)
  const change = (write: boolean) =>
    act(async () => {
      client.setQueryData(authKeys.navigation('a'), {
        environmentId: 'a',
        permissions: ['gateway.rule:read', ...(write ? ['gateway.upstream:write'] : [])],
      })
    })
  await change(false)
  await approve()
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await change(true)
  await screen.findByText('编辑')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(writes).toHaveLength(0)
})

it('D14 只显式授权平台认定的环境调用应用，原名单不丢失', async () => {
  mount('apis/a1/auth', [])
  await screen.findByText('保存授权')
  await waitFor(() => expect(field('authAppIds')).toBeTruthy())
  expect(document.body.textContent).toContain('installed-app')
  expect(screen.queryByText(/名单已包含本环境调用应用/)).toBeNull()
  fireEvent.mouseDown(field('authAppIds'))
  fireEvent.click(await screen.findByText('本环境调用应用（installed-app）'))
  click('保存授权')
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(writes[0].body).toEqual({
    revision: 3,
    needAuthorize: true,
    authAppIds: ['app1', 'app2', 'installed-app'],
  })
  expect(reads.some((p) => p.endsWith('/settings'))).toBe(false)
})

it('D14 环境不符拒绝使用响应中的调用应用或旧规则', async () => {
  mount('apis/a1/auth', [], true, { envId: 'other', callerAppId: 'wrong-scope' })
  await screen.findByText(M.scopeMismatch)
  expect(screen.queryByText('保存授权')).toBeNull()
  expect(document.body.textContent).not.toContain('wrong-scope')
  expect(writes).toHaveLength(0)
})
