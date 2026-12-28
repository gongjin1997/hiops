import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { fieldEl } from '@/testing/field'

import { TestShell } from '@/testing/shell'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { msg } from '@/i18n'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { ApiError } from '@/lib/request/errors'
import type { ConfigItemWriteResponse } from '@/api/schema'
import { configKeys, type ConfigItem } from '../api'
import { ConfigItemFormPage } from '../pages/ConfigItemFormPage'
import { initialItem, itemBody, keyError, fieldFeedback, savedId } from '../itemForm'
import M from '../itemFormMessages.json'

const marker = 'synthetic-private-marker'
const plain = {
  id: 'n/1',
  revision: 4,
  key: 'routing',
  labelId: '',
  confId: 'old',
  description: '原说明',
  value: '  original  ',
  sensitive: false,
  hasValue: true,
}
const secret = { ...plain, value: marker, sensitive: true }
const requestId = 'req_12345678abcdef1234567890'
const fail = (status: number, details: object = {}) =>
  Response.json({ error: { message: marker, details } }, { status })
const reject = (...names: string[]) =>
  fail(422, { fields: names.map((field) => ({ field, message: marker })) })
function receipt(patch: Partial<ConfigItemWriteResponse> = {}): ConfigItemWriteResponse {
  return {
    id: plain.id,
    paramsId: plain.id,
    labelId: 'old',
    confId: 'old',
    key: plain.key,
    name: '自定义名称',
    sensitive: false,
    value: plain.value,
    hasValue: true,
    type: 'string',
    description: plain.description,
    appId: 'app',
    updatedBy: 'subject',
    updatedAt: '2026-12-15T11:10:09.123456789+09:00',
    ...patch,
  }
}
const protectedReceipt = () => receipt({ sensitive: true, type: 'pwd', value: '' })
const ok = (patch: Partial<ConfigItemWriteResponse> = {}, status = 200) =>
  Response.json(receipt(patch), { status })
const nav = (environmentId: string, write = true) => ({
  environmentId,
  permissions: ['config.item:read', ...(write ? ['config.item:write'] : [])],
})
const field = (id: string) => fieldEl(id) as HTMLInputElement
const fill = (id: string, value: string) => fireEvent.change(field(id), { target: { value } })
const click = (text: string) => fireEvent.click(screen.getByRole('button', { name: text }))
// 表单本身在对话框里（5 个字段，DESIGN.md「状态与进度」）；确认框是另一个不含表单的对话框。
const confirmDialogs = () => screen.queryAllByRole('dialog').filter((d) => !d.querySelector('form'))
const confirmDialog = () =>
  waitFor(() => {
    const [d] = confirmDialogs()
    expect(d).toBeTruthy()
    return d!
  })
const confirm = async (label: string) =>
  fireEvent.click(within(await confirmDialog()).getByRole('button', { name: label }))
function deferred() {
  let resolve!: (result: Response) => void
  const promise = new Promise<Response>((r) => {
    resolve = r
  })
  return { resolve, promise }
}
let client: QueryClient
let unexpected: string[]
beforeEach(() => {
  unexpected = []
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.stubGlobal('fetch', vi.fn())
  client.setQueryData(authKeys.me, { user: { id: 'subject', subjectType: 'user' } })
  for (const env of ['a', 'b']) client.setQueryData(authKeys.navigation(env), nav(env))
})
afterEach(() => {
  cleanup()
  setUnauthenticatedHandler(null)
  client.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  expect(unexpected).toEqual([])
})
function mount(row?: ConfigItem, replies: (Response | Promise<Response>)[] = []) {
  const writes: { path: string; body: Record<string, unknown>; method: string }[] = []
  const reads: string[] = []
  const matches: (string | null)[] = []
  const rows: Record<string, ConfigItem | undefined> = { a: row, b: { ...plain, key: 'other' } }
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const method = init.method ?? 'GET'
    const root = '/api/v1/environments/'
    const env = path.slice(root.length, root.length + 1)
    const base = root + env + '/config-center/'
    if (method === 'GET') {
      reads.push(path)
      if (path === base + 'labels') return Response.json({ items: [{ id: 'old', name: '原标签' }] })
      if (path.startsWith(base + 'items?')) {
        const items = [rows[env]].filter(Boolean)
        return Response.json({ items, total: items.length })
      }
    }
    if (
      replies.length &&
      ((method === 'POST' && path === base + 'items') ||
        (method === 'PUT' && path === base + 'items/n%2F1'))
    ) {
      matches.push(new Headers(init.headers).get('If-Match'))
      writes.push({ method, path, body: JSON.parse(String(init.body)) })
      return replies.shift()
    }
    unexpected.push(path)
    return fail(400)
  })
  const prefix = '/console/env/:env/config/items'
  const router = createMemoryRouter(
    [
      { path: '/login', element: <div>登录页</div> },
      { path: prefix + '/new', element: <ConfigItemFormPage /> },
      { path: prefix + '/:id/edit', element: <ConfigItemFormPage /> },
      { path: prefix + '/:id', element: <div>详情</div> },
    ],
    { initialEntries: ['/console/env/a/config/items/' + (row ? 'n%2F1/edit' : 'new')] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { writes, reads, router, rows, matches }
}
const ready = () => waitFor(() => expect(field('key')).toBeTruthy())

it('未知类型不转成字符串，旧标签回退 confId，未挂载值不清空，明确清空有效', () => {
  const old = initialItem(plain)!
  const malformed = {
    key: ' routing ',
    sensitive: 1,
    description: {},
    value: false,
    labelId: [],
    name: marker,
    type: 1,
  }
  // @ts-expect-error 非法控件值也要在运行时被拦住。
  expect(itemBody(malformed, old)).toEqual({
    key: 'routing',
    labelId: 'old',
    sensitive: false,
    value: plain.value,
    secretValue: '',
    description: plain.description,
  })
  expect(itemBody({ key: 'new', labelId: null }, old).labelId).toBe('old')
  expect(itemBody({ key: 'new', labelId: undefined, description: '', value: '' }, old)).toEqual({
    key: 'new',
    labelId: '',
    description: '',
    sensitive: false,
    value: '',
    secretValue: '',
  })
  // @ts-expect-error 数组不能作为敏感值写入。
  expect(itemBody({ key: 'a', sensitive: true, value: marker, secretValue: [] }).secretValue).toBe(
    '',
  )
  expect(itemBody({ key: 'a', sensitive: true, secretValue: '   ' }).secretValue).toBe('   ')
  expect(initialItem({ ...plain, description: null as unknown as string })?.description).toBe('')
})
it('旧记录异常时不把敏感内容当作明文，不静默覆盖异常值', () => {
  expect(initialItem(secret)?.value).toBe('')
  for (const row of [
    { type: 'PWD' },
    { secretValue: marker },
    { secretEncB64: marker },
    { value: 42 },
    { confId: {} },
    { description: false },
    { sensitive: 1 },
  ]) {
    expect(initialItem({ ...plain, ...row } as ConfigItem)).toBeUndefined()
  }
})
it('键按服务端去空白与码点计数，保留合法边界，控制字符在裁剪前拦截', () => {
  expect(keyError('\u0085　')).toBeTruthy()
  expect(keyError('\tX')).toBeTruthy()
  expect(keyError('  ' + '𠮷'.repeat(256) + ' ')).toBeUndefined()
  expect(keyError('界'.repeat(257))).toBeTruthy()
  expect(keyError('\uFEFF')).toBeUndefined()
  expect(keyError('\u0000')).toBeTruthy()
})
it('字段顺序、别名、重复与隐藏字段使用固定安全提示', () => {
  const fields = [
    'secretValue',
    'description',
    'key',
    'name',
    'type',
    'labelId',
    'value',
    'sensitive',
    'value',
  ].map((field) => ({ field, message: marker }))
  const issue = fieldFeedback(new ApiError(422, marker, '', { fields }), true)
  expect(issue.fields.map((f) => f.name)).toEqual([
    'labelId',
    'key',
    'sensitive',
    'secretValue',
    'description',
  ])
  expect(issue.notice).toBe(M.metadata)
  expect(JSON.stringify(issue)).not.toContain(marker)
  expect(
    fieldFeedback(new ApiError(422, '加密敏感配置项失败', '', { field: 'value' }), true).fields,
  ).toEqual([{ name: 'secretValue', errors: ['加密敏感配置项失败'] }])
  expect(fieldFeedback(new ApiError(422, marker, '', { field: '__proto__' }), false).notice).toBe(
    M.hidden,
  )
})
it('回执缺失、对象不符或敏感回执夹带明文时不允许跳转', () => {
  const body = itemBody({ key: secret.key, sensitive: true })
  expect(savedId(undefined, body)).toBeUndefined()
  expect(savedId(secret, body)).toBeUndefined()
  expect(savedId({ ...secret, value: '' }, body, 'other')).toBeUndefined()
  expect(savedId({ ...secret, value: '', id: '..' }, body)).toBeUndefined()
})
it('普通创建 422 保稿，修正后仅写指定字段并到详情', async () => {
  const { writes, router } = mount(undefined, [
    reject('description', 'key', 'value', 'type'),
    ok(
      {
        id: 'created',
        paramsId: 'created',
        key: 'again',
        name: 'again',
        labelId: 'default',
        confId: 'default',
        value: '  demo  ',
        description: '保留',
      },
      201,
    ),
  ])
  await ready()
  fill('key', ' new ')
  fill('value', '  demo  ')
  fill('description', ' 保留 ')
  click('创建')
  expect(await screen.findByText(M.metadata)).toBeTruthy()
  expect(field('description').value).toBe(' 保留 ')
  expect(await screen.findByText(M.fields.key)).toBeTruthy()
  expect(document.body.innerText ?? document.body.textContent).not.toContain(marker)
  fill('key', 'again')
  await waitFor(() => expect(screen.queryByText(M.fields.key)).toBeNull())
  expect(await screen.findByText(M.fields.value)).toBeTruthy()
  expect(await screen.findByText(M.fields.description)).toBeTruthy()
  click('创建')
  await screen.findByText('详情')
  expect(router.state.location.pathname).toBe('/console/env/a/config/items/created')
  expect(writes.map((w) => w.body)).toEqual(
    ['new', 'again'].map((key) => ({
      key,
      description: '保留',
      value: '  demo  ',
      sensitive: false,
      labelId: '',
      secretValue: '',
    })),
  )
})
it('编辑不因同内容刷新重填表单，说明和未改普通值保持，按地址编码', async () => {
  const { writes, rows } = mount(plain, [ok({ description: '修订' })])
  await ready()
  fill('description', '修订')
  rows.a = { ...plain }
  await act(() => client.invalidateQueries({ queryKey: configKeys.items('a') }))
  expect(field('description').value).toBe('修订')
  expect(field('value').value).toBe(plain.value)
  click('保存')
  await screen.findByText('详情')
  expect(writes).toEqual([
    {
      method: 'PUT',
      path: '/api/v1/environments/a/config-center/items/n%2F1',
      body: {
        key: 'routing',
        sensitive: false,
        labelId: 'old',
        value: plain.value,
        secretValue: '',
        description: '修订',
      },
    },
  ])
})
it('敏感编辑无回显，空值只保留，回执成功前重复点击和回车只提交一次', async () => {
  const slow = deferred()
  const { writes, reads } = mount(secret, [slow.promise])
  await ready()
  expect(field('secretValue').type).toBe('password')
  expect(field('secretValue').value).toBe('')
  expect(field('value')).toBeNull()
  expect(document.body.innerHTML).not.toContain(marker)
  fill('description', '保持原值')
  const save = screen.getByRole('button', { name: '保存' })
  fireEvent.click(save)
  fireEvent.click(save)
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(field('key').disabled).toBe(true)
  fireEvent.keyDown(field('key'), { key: 'Enter', keyCode: 13 })
  expect(writes[0].body).toEqual({
    key: 'routing',
    description: '保持原值',
    labelId: 'old',
    sensitive: true,
    value: '',
    secretValue: '',
  })
  await act(async () => slow.resolve(ok({ ...protectedReceipt(), description: '保持原值' })))
  await screen.findByText('详情')
  expect(writes).toHaveLength(1)
  expect(reads.some((x) => x.includes('reveal'))).toBe(false)
})
it('替换敏感值须确认，取消零写，422 保留密码输入，改正后仅用 secretValue', async () => {
  const { writes } = mount(secret, [fail(422, { field: 'value' }), ok(protectedReceipt())])
  await ready()
  fill('secretValue', marker)
  click('保存')
  await confirm('取消')
  await waitFor(() => expect(field('secretValue').disabled).toBe(false))
  expect(writes).toHaveLength(0)
  fireEvent.click(await screen.findByRole('button', { name: '保存' }))
  await confirm(M.replace)
  await screen.findByText(M.fields.secretValue)
  expect(field('secretValue').value).toBe(marker)
  expect(document.body.textContent).not.toContain(marker)
  fill('secretValue', ' next ')
  fireEvent.click(await screen.findByRole('button', { name: '保存' }))
  await confirm(M.replace)
  await screen.findByText('详情')
  expect(writes.map((w) => [w.body.value, w.body.secretValue])).toEqual([
    ['', marker],
    ['', ' next '],
  ])
  expect(client.getMutationCache().getAll()).toHaveLength(0)
})
it('从敏感切到普通不会把密码带出，切回时替换输入清空', async () => {
  mount(secret)
  await ready()
  fill('secretValue', marker)
  fireEvent.click(field('sensitive'))
  await waitFor(() => expect(field('value')?.value).toBe(''))
  expect(document.body.innerHTML).not.toContain(marker)
  fireEvent.click(field('sensitive'))
  await waitFor(() => expect(field('secretValue')?.value).toBe(''))
})
it('409 回读显示差异，不自动覆盖，覆盖需要确认', async () => {
  const { writes, reads, rows, matches } = mount({ ...plain, revision: 0 }, [
    fail(409),
    ok({ description: '草稿' }),
  ])
  await ready()
  fill('description', '草稿')
  click('保存')
  await screen.findByText(M.conflict)
  rows.a = { ...plain, revision: 2, description: '其他修改' }
  fireEvent.click(await screen.findByRole('button', { name: M.compare }))
  await screen.findByText('其他修改')
  expect(field('description').value).toBe('草稿')
  expect(writes).toHaveLength(1)
  expect(reads.filter((x) => x.endsWith('/items?id=n%2F1'))).toHaveLength(2)
  fireEvent.click(await screen.findByRole('button', { name: M.overwrite }))
  await confirm(M.overwrite)
  await screen.findByText('详情')
  expect(writes).toHaveLength(2)
  expect(matches).toEqual(['"0"', '"2"'])
})
it('500 保留草稿，提供安全的请求编号，禁止回显服务端原文', async () => {
  mount(undefined, [fail(500, { requestId })])
  await ready()
  fill('key', 'changed')
  click('创建')
  await screen.findByText(msg.common.errors.copyRequestId)
  expect(document.body.textContent).toContain('12345678')
  expect(document.body.textContent).not.toContain(marker)
  expect(field('key').value).toBe('changed')
})
it.each([403, 404, 0])('拒绝或异常回执 %s 不跳转，不允许误重提', async (status) => {
  const { writes } = mount(plain, [status ? fail(status) : ok({ id: 'wrong', paramsId: 'wrong' })])
  await ready()
  click('保存')
  await screen.findByText(M.back)
  expect(field('key').disabled).toBe(true)
  expect(screen.queryByText('保存')).toBeNull()
  expect(writes).toHaveLength(1)
})
it('无写权限和错误环境的权限快照均不读取数据或挂载表单', async () => {
  client.setQueryData(authKeys.navigation('a'), nav('a', false))
  const { reads } = mount(plain)
  expect(field('key')).toBeNull()
  await act(async () => {
    client.setQueryData(authKeys.navigation('a'), nav('b'))
  })
  expect(field('key')).toBeNull()
  expect(reads).toHaveLength(0)
})
it.each(['actor', 'permission', 'environment'])(
  '切换 %s 后隔离同编号迟到成功和旧草稿',
  async (mode) => {
    const slow = deferred()
    const { writes, router } = mount(plain, [slow.promise])
    await ready()
    click('保存')
    await waitFor(() => expect(writes).toHaveLength(1))
    const before = field('key')
    if (mode === 'actor')
      await act(async () => {
        client.setQueryData(authKeys.me, { user: { id: 'someone-else' } })
      })
    if (mode === 'permission') {
      await act(async () => {
        client.setQueryData(authKeys.navigation('a'), nav('a', false))
      })
      await waitFor(() => expect(field('key')).toBeNull())
      await act(async () => {
        client.setQueryData(authKeys.navigation('a'), nav('a'))
      })
    }
    if (mode === 'environment')
      await act(() => router.navigate('/console/env/b/config/items/n%2F1/edit'))
    await waitFor(() => expect(before.isConnected).toBe(false))
    await waitFor(() =>
      expect(field('key')?.value).toBe(mode === 'environment' ? 'other' : 'routing'),
    )
    fill('key', 'fresh')
    await act(async () => slow.resolve(ok()))
    expect(field('key').value).toBe('fresh')
    expect(screen.queryByText('详情')).toBeNull()
    expect(screen.queryByText(msg.config.items.saved)).toBeNull()
    expect(writes).toHaveLength(1)
  },
)

it('同一对象的后台读取发生改变时，保留输入并要求先核对，不静默覆盖', async () => {
  const { writes, rows } = mount(plain)
  await ready()
  fill('description', '表单说明')
  rows.a = { ...plain, value: '另一份值' }
  await act(() => client.invalidateQueries({ queryKey: configKeys.items('a') }))
  await screen.findByText(M.compare)
  expect(field('description').value).toBe('表单说明')
  expect(field('value').value).toBe(plain.value)
  click(M.compare)
  expect(await screen.findByText('另一份值')).toBeTruthy()
  expect(writes).toHaveLength(0)
})
it('确认框内撤回写权限，待确认操作随表单销毁且不发送替换请求', async () => {
  const { writes } = mount(secret)
  await ready()
  fill('secretValue', marker)
  click('保存')
  await confirmDialog()
  await act(async () => {
    client.setQueryData(authKeys.navigation('a'), nav('a', false))
  })
  await waitFor(() =>
    expect(
      screen
        .queryAllByRole('dialog')
        .filter((d) => d.querySelector('form') || d.textContent?.includes(M.replace)),
    ).toHaveLength(0),
  )
  expect(field('secretValue')).toBeNull()
  expect(writes).toHaveLength(0)
  expect(
    JSON.stringify(
      client
        .getQueryCache()
        .getAll()
        .map((q) => q.state.data),
    ),
  ).not.toContain(marker)
})
it('旧请求的 401 不触发新环境退出或未保存确认', async () => {
  const expired = vi.fn()
  setUnauthenticatedHandler(expired)
  const slow = deferred()
  const { router, writes } = mount(plain, [slow.promise])
  await ready()
  click('保存')
  await waitFor(() => expect(writes).toHaveLength(1))
  await act(() => router.navigate('/console/env/b/config/items/n%2F1/edit'))
  await waitFor(() => expect(field('key')?.value).toBe('other'))
  fill('description', '环境乙')
  await act(async () => slow.resolve(fail(401)))
  expect(expired).not.toHaveBeenCalled()
  expect(field('description').value).toBe('环境乙')
  expect(confirmDialogs()).toHaveLength(0)
})
it('当前环境写请求的 401 仍返回登录页，返回地址不含表单内容', async () => {
  const { router } = mount(plain, [fail(401)])
  await ready()
  click('保存')
  await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
  expect(new URLSearchParams(router.state.location.search).get('returnTo')).toBe(
    '/console/env/a/config/items/n%2F1/edit',
  )
})

it('逐项核对 14 个必需字段，缺失、null、类型错误和附带额外属性都拒绝', () => {
  const body = itemBody({ ...initialItem(secret)!, secretValue: marker })
  const valid = protectedReceipt()
  expect(savedId(valid, body, plain.id, 'app')).toBe(plain.id)
  expect(Object.keys(valid)).toHaveLength(14)
  for (const [key, value] of Object.entries(valid)) {
    const copy: Record<string, unknown> = { ...valid }
    delete copy[key]
    expect(savedId(copy, body, plain.id)).toBeUndefined()
    for (const wrong of [null, typeof value === 'boolean' ? 'true' : false, [], {}]) {
      expect(savedId({ ...valid, [key]: wrong }, body, plain.id)).toBeUndefined()
    }
  }
  for (const extra of ['secretValue', 'secretEncB64', 'unexpected']) {
    expect(savedId({ ...valid, [extra]: marker }, body, plain.id)).toBeUndefined()
  }
})
it('目标、标签、键、值、说明和敏感状态必须与写入一致，兼容旧名称与类型', () => {
  const ordinary = itemBody({ ...plain, labelId: 'old' })
  for (const type of ['', 'number', 'boolean', '旧版类型', 'hosts', 'json', 'string']) {
    expect(savedId(receipt({ type }), ordinary, plain.id)).toBe(plain.id)
  }
  for (const diff of [
    { id: 'another', paramsId: 'another' },
    { id: '..', paramsId: '..' },
    { paramsId: 'wrong' },
    { appId: 'other' },
    { labelId: 'other' },
    { confId: 'wrong' },
    { key: 'other' },
    { name: ' ' },
    { updatedBy: '  ' },
    { type: 'pwd' },
    { value: 'changed' },
    { hasValue: false },
    { description: 'changed' },
    { sensitive: true },
    { appId: ' ' },
  ])
    expect(savedId(receipt(diff), ordinary, plain.id, 'app')).toBeUndefined()
  const body = itemBody({ ...secret, labelId: 'old', secretValue: marker })
  for (const diff of [{ value: marker }, { hasValue: false }, { type: 'string' }]) {
    expect(savedId({ ...protectedReceipt(), ...diff }, body, plain.id)).toBeUndefined()
  }
  const blank = { ...body, secretValue: '' }
  for (const hasValue of [false, true]) {
    expect(savedId({ ...protectedReceipt(), hasValue }, blank, plain.id)).toBe(plain.id)
  }
  expect(savedId({ ...protectedReceipt(), hasValue: false }, blank)).toBe(plain.id)
  expect(savedId(protectedReceipt(), blank)).toBeUndefined()
  expect(
    savedId(receipt({ value: '', hasValue: false }), { ...ordinary, value: '' }, plain.id),
  ).toBe(plain.id)
})
it('回执时间允许真实闰日、时差和小数秒，拒绝无时区及不存在的日历时间', () => {
  const body = itemBody({ ...plain, labelId: 'old' })
  for (const updatedAt of [
    '2000-02-29T23:59:59Z',
    '2024-02-29T12:23:34.001+08:00',
    '2026-01-01T00:00:00-04:30',
  ])
    expect(savedId(receipt({ updatedAt }), body, plain.id)).toBe(plain.id)
  for (const updatedAt of [
    '',
    '2026-01-01',
    '1900-02-29T23:59:59Z',
    '2026-02-30T01:00:00Z',
    '2026-04-31T01:00:00Z',
    '2026-01-01T24:00:00Z',
    '2026-01-01T00:00:00',
    '2026-01-01T00:00:00+24:00',
    '2026-01-01T00:00:00+08:60',
  ])
    expect(savedId(receipt({ updatedAt }), body, plain.id)).toBeUndefined()
})
it.each([
  '缺标志',
  '四字段',
  '202',
  '201',
  '204',
  '值未设置',
  '空白更新人',
  '无效日期',
  '不应回显',
] as const)('替换后异常回执 %s 锁写保稿，只允许一次主动 GET 核对', async (mode) => {
  const full = protectedReceipt()
  const raw: Record<string, unknown> = { ...full }
  if (mode === '缺标志') delete raw.hasValue
  if (mode === '四字段')
    for (const name of Object.keys(raw))
      if (!['id', 'key', 'sensitive', 'value'].includes(name)) delete raw[name]
  if (mode === '值未设置') raw.hasValue = false
  if (mode === '空白更新人') raw.updatedBy = ' '
  if (mode === '无效日期') raw.updatedAt = '2026-02-30T00:00:00Z'
  if (mode === '不应回显') raw.secretValue = marker
  const status = Number(mode) || 200
  const res = status === 204 ? new Response(null, { status }) : Response.json(raw, { status })
  const read = vi.spyOn(res, 'text')
  const { writes, reads, router } = mount(secret, [res])
  await ready()
  fill('secretValue', marker)
  click('保存')
  await confirm(M.replace)
  await screen.findByText(M.uncertain)
  if (status !== 200) expect(read).not.toHaveBeenCalled()
  expect(field('secretValue').value).toBe(marker)
  expect(field('secretValue').disabled).toBe(true)
  expect(screen.queryByText('保存')).toBeNull()
  const n = reads.length
  fireEvent.submit(field('key').closest('form')!)
  fireEvent.click(await screen.findByRole('button', { name: M.inspect }))
  await screen.findByText(M.checked, { exact: false })
  expect(reads.slice(n)).toEqual(['/api/v1/environments/a/config-center/items?id=n%2F1'])
  expect(writes).toHaveLength(1)
  expect(screen.queryByText(msg.config.items.saved)).toBeNull()
  expect(router.state.location.pathname).toMatch(/\/edit$/)
  expect(document.body.textContent).not.toContain(marker)
  expect(screen.queryByText('保存')).toBeNull()
})
it.each([200, 202, 204])('创建 %s 不跳转、不重提，按标签和键只读核对', async (status) => {
  const response =
    status === 204
      ? new Response(null, { status })
      : ok(
          {
            labelId: 'default',
            confId: 'default',
            name: plain.key,
            description: '',
            value: '',
            hasValue: false,
          },
          status,
        )
  const { writes, router, rows, reads } = mount(undefined, [response])
  await ready()
  fill('key', plain.key)
  click('创建')
  await screen.findByText(M.uncertain)
  expect(field('key').value).toBe(plain.key)
  expect(field('key').disabled).toBe(true)
  rows.a = { ...plain, confId: 'default' }
  const n = reads.length
  fireEvent.click(await screen.findByRole('button', { name: M.inspect }))
  await screen.findByText(M.checked, { exact: false })
  expect(reads.slice(n)).toEqual([
    '/api/v1/environments/a/config-center/items?labelId=default&key=routing',
  ])
  expect(writes).toHaveLength(1)
  expect(screen.queryByText(msg.config.items.created)).toBeNull()
  expect(router.state.location.pathname).toMatch(/\/new$/)
})

it.each([undefined, -1, 1.5, Number.MAX_SAFE_INTEGER + 1])(
  '已有配置缺少正确修订号 %s，不回退历史或允许无条件覆盖',
  async (revision) => {
    const { writes, reads } = mount({ ...plain, revision })
    await screen.findByText(M.original)
    expect(reads).toEqual(['/api/v1/environments/a/config-center/items?id=n%2F1'])
    expect(screen.queryByRole('button', { name: msg.config.itemForm.save })).toBeNull()
    expect(writes).toHaveLength(0)
  },
)
