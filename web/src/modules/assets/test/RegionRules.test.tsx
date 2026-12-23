import { afterAll, afterEach, beforeAll, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ApiError } from '@/lib/request/errors'
import { Component } from '../routes'
import { feedback } from '../region/feedback'
import { draft, ruleDefaults, submission } from '../region/rules'
import L from '../region/messages.json'

const R = msg.assets.topology.rules
const read = 'cmdb.asset:read'
const grants = [read, 'cmdb.region:write']
const req = 'req_3f9c2a1e4d6b708192a3b4c5'
const hidden = 'private-marker'
const route = (env: string) => '/console/env/' + env + '/assets/topology/rules'
const endpoint = '/api/v1/environments/lab/region-rules'
const row = {
  id: 'same',
  name: 'demo',
  priority: 100000,
  enabled: false,
  labels: { 'app.env': 'dev' },
  targetRegion: 'old',
  targetSecurityZone: 'unlisted',
  targetTopologyNode: 'legacy',
  description: 'memo',
}
const master = [
  { id: 'a', sourceType: 'region', sourceId: 'a1', sourceName: 'North' },
  { id: 'b', sourceType: 'security_domain', sourceName: 'Zone' },
]
type Write = { url: string; method: string; data: Record<string, unknown> }
const failure = (
  status: number,
  details: unknown,
  code = status === 422 ? 'VALIDATION_FAILED' : 'ERROR',
) => Response.json({ error: { code, message: hidden, details }, requestId: hidden }, { status })
const rejected = (...fields: string[]) =>
  failure(422, { fields: fields.map((field) => ({ field, message: hidden })) })
const success = ({ method, data }: Write) =>
  Response.json(
    { ...data, projectId: 'lab', id: method === 'POST' ? 'added' : 'same' },
    { status: method === 'POST' ? 201 : 200 },
  )

function mount(
  options: {
    permissions?: string[]
    rule?: object
    navEnv?: string
    save?: (write: Write, n: number) => Response | Promise<Response>
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(
    envKeys.list,
    ['lab', 'other'].map((id) => ({ id, name: id, class: 'development' })),
  )
  for (const env of ['lab', 'other'])
    client.setQueryData(authKeys.navigation(env), {
      environmentId: options.navEnv ?? env,
      permissions: options.permissions ?? grants,
    })
  const writes: Write[] = []
  const reads: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method === 'GET') {
      reads.push(url)
      if (url.endsWith('/region-rules')) return Response.json({ items: [options.rule ?? row] })
      if (url.includes('/master-data?')) return Response.json({ items: master, total: 2 })
      if (url.includes('/cmdb/topology?'))
        return Response.json({ items: [{ id: 't', name: 'Node' }], total: 1 })
      throw new Error(url)
    }
    const write = { url, method: init.method!, data: JSON.parse(String(init.body)) }
    writes.push(write)
    return options.save?.(write, writes.length) ?? success(write)
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/assets/*', element: <Component /> }],
    { initialEntries: [route('lab')] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    writes,
    reads,
    client,
    go: () =>
      act(async () => {
        await router.navigate(route('other'))
      }),
  }
}

const button = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name })
const click = (name: string) => fireEvent.click(button(name))
const input = (name: string) => screen.getByRole<HTMLInputElement>('textbox', { name })
const select = (name: string) => screen.getByRole<HTMLInputElement>('combobox', { name })
const change = (field: HTMLElement, value: string) => fireEvent.change(field, { target: { value } })
const save = () => click(msg.common.save)
const clean = () => expect(document.body.innerHTML).not.toContain(hidden)
const focused = (el: HTMLElement) => waitFor(() => expect(document.activeElement).toBe(el))
async function open(edit = true) {
  fireEvent.click(await screen.findByRole('button', { name: edit ? R.edit : R.add }))
  await screen.findByRole('dialog')
  return input(R.name)
}
async function choose(target: string, value: string) {
  fireEvent.mouseDown(select(target))
  fireEvent.click(await screen.findByText(value, { selector: "[role='option'] *" }))
}
// jsdom has no element scrolling. The browser suite checks the hint's actual bounds.
const nativeScroll = Object.getOwnPropertyDescriptor(Element.prototype, 'scroll')
beforeAll(() => {
  if (!nativeScroll)
    Object.defineProperty(Element.prototype, 'scroll', { configurable: true, value: vi.fn() })
})
afterAll(() => {
  if (!nativeScroll) Reflect.deleteProperty(Element.prototype, 'scroll')
})
let user: ReturnType<typeof userEvent.setup>
beforeEach(() => {
  user = userEvent.setup()
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('新增按表单顺序聚焦，空行和重复项按原行定位，改名后其他错误保留，回车仅重提一次', async () => {
  const { writes, reads } = mount({
    save: (w, n) =>
      n === 1
        ? failure(422, {
            fields: [
              'priority',
              'enabled',
              'cidrs[1]',
              'hostnamePatterns[0]',
              'labels.env',
              hidden,
              'name',
              'targetRegion',
            ].map((field) => ({ field, message: field === 'name' ? L.required : hidden })),
          })
        : success(w),
  })
  const name = await open(false)
  change(name, '  draft ')
  const raw = ' 192.0.2.0/24 \n\n192.0.2.0/24\n  bad '
  change(input(R.cidrs), raw)
  change(input(R.patterns), '\nweb-*')
  await choose(R.region, 'North')
  save()
  await screen.findByText(L.required)
  await focused(name)
  expect(name.value).toBe('  draft ')
  expect(input(R.cidrs).value).toBe(raw)
  for (const error of [
    L.priority,
    L.enabled,
    '第 4 行 · ' + L.cidrs,
    '第 2 行 · ' + L.patterns,
    L.targetRegion,
    L.labelError + ' ' + L.other,
  ])
    expect(screen.getByText(error)).toBeTruthy()
  clean()
  const body = {
    name: 'draft',
    priority: 100,
    enabled: true,
    cidrs: ['192.0.2.0/24', 'bad'],
    hostnamePatterns: ['web-*'],
    targetRegion: 'a1',
    description: '',
  }
  expect(writes).toEqual([{ method: 'POST', url: endpoint, data: body }])
  change(name, 'corrected')
  await waitFor(() => expect(screen.queryByText(L.required)).toBeNull())
  expect(screen.getByText(L.priority)).toBeTruthy()
  change(input(R.cidrs), '192.0.2.0/24')
  name.focus()
  await user.keyboard('{Enter}')
  await screen.findByText(R.saved)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes).toEqual([
    writes[0],
    {
      method: 'POST',
      url: endpoint,
      data: { ...body, name: 'corrected', cidrs: ['192.0.2.0/24'] },
    },
  ])
  expect(reads.filter((p) => p === endpoint)).toHaveLength(2)
})

it('仅标签旧规则编辑保留禁用、优先级上限和候选外目标，区域与安全域分别纠正', async () => {
  const { writes } = mount({
    save: (w, n) => (n === 1 ? rejected('targetSecurityZone', 'targetRegion') : success(w)),
  })
  const name = await open()
  expect(input(L.labelValue).value).toBe('dev')
  change(name, 'renamed')
  save()
  await screen.findByText(L.targetRegion)
  await focused(select(R.region))
  expect(screen.getByText(L.targetSecurityZone)).toBeTruthy()
  clean()
  const data = {
    name: 'renamed',
    priority: 100000,
    enabled: false,
    labels: row.labels,
    cidrs: [],
    hostnamePatterns: [],
    targetRegion: 'old',
    targetSecurityZone: 'unlisted',
    targetTopologyNode: 'legacy',
    description: 'memo',
  }
  expect(writes).toEqual([{ url: endpoint + '/same', method: 'PUT', data }])
  await choose(R.region, 'North')
  await waitFor(() => expect(screen.queryByText(L.targetRegion)).toBeNull())
  expect(screen.getByText(L.targetSecurityZone)).toBeTruthy()
  await choose(R.zone, 'Zone')
  save()
  await screen.findByText(R.saved)
  expect(writes).toEqual([
    writes[0],
    { ...writes[0], data: { ...data, targetRegion: 'a1', targetSecurityZone: 'Zone' } },
  ])
})

it('标签名含点时只定位提交的行，保留其他值和原名称', async () => {
  const { writes } = mount({ save: (w, n) => (n === 1 ? rejected('labels.app.env') : success(w)) })
  await open()
  save()
  await screen.findByText(L.labelValueError)
  await focused(input(L.labelValue))
  clean()
  change(input(L.labelValue), 'stage')
  await user.keyboard('{Enter}')
  await screen.findByText(R.saved)
  expect(writes[1].data).toEqual({ ...writes[0].data, labels: { 'app.env': 'stage' } })
})

it('首个错误为主机名下标时聚焦文本框，多行回车无写入', async () => {
  const { writes } = mount({
    save: () => rejected('description', 'hostnamePatterns[1]', 'hostnamePatterns[0]'),
  })
  await open()
  const field = input(R.patterns)
  change(field, 'api-*\napi-*\n\nworker-?')
  field.focus()
  await user.keyboard('{Enter}')
  expect(writes).toEqual([])
  save()
  await screen.findByText('第 4 行 · ' + L.patterns)
  expect(screen.getByText('第 1 行 · ' + L.patterns)).toBeTruthy()
  await focused(field)
  expect(writes[0].data.hostnamePatterns).toEqual(['api-*', 'worker-?'])
  clean()
})

it.each([false, true])(
  '编辑=%s 服务端 500 只显示短号，键盘复制完整安全编号，保留原稿重试',
  async (edit) => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    vi.spyOn(navigator, 'clipboard', 'get').mockReturnValue({ writeText } as unknown as Clipboard)
    const { writes } = mount({
      save: (w, n) =>
        n === 1
          ? failure(
              500,
              { requestId: req, fields: [{ field: 'name', message: hidden }] },
              'INTERNAL_ERROR',
            )
          : success(w),
    })
    const name = await open(edit)
    change(name, 'draft')
    if (!edit) {
      click(L.addLabel)
      change(input(L.labelKey), 'env')
      change(input(L.labelValue), 'dev')
      await choose(R.zone, 'Zone')
    }
    save()
    await screen.findByText(msg.common.errors.requestFailed('3f9c2a1e'))
    expect(name.value).toBe('draft')
    clean()
    expect(document.body.textContent).not.toContain(req)
    button(msg.common.errors.copyRequestId).focus()
    await user.keyboard('{Enter}')
    expect(writeText).toHaveBeenCalledWith(req)
    expect(writes).toHaveLength(1)
    save()
    await screen.findByText(R.saved)
    expect(writes).toEqual([writes[0], writes[0]])
  },
)

it.each([
  [400, {}, L.failed],
  [403, {}, L.denied],
  [404, {}, L.missing],
  [409, {}, L.conflict],
  [422, { fields: [{ field: 'id', message: hidden }] }, L.id],
  [422, { fields: [null, 1, { field: 'cidrs[0]' }] }, L.other],
  [422, { fields: 'bad' }, L.other],
  [500, {}, msg.common.errors.internal],
  [500, { requestId: 'unsafe/id' }, msg.common.errors.invalidRequestId],
  [503, {}, L.failed],
] as const)('%i 拒绝或异常只显示安全提示，保留草稿 %#', async (status, details, expected) => {
  const { writes } = mount({ save: () => failure(status, details) })
  const name = await open()
  change(name, 'my-draft')
  save()
  const problem = await screen.findByText(expected)
  expect(problem.closest('[role="alert"]')).toBeTruthy()
  expect(screen.queryByText(msg.common.errors.copyRequestId)).toBeNull()
  expect(name.value).toBe('my-draft')
  clean()
  expect(writes).toHaveLength(1)
})

it.each([false, true])(
  '编辑=%s 请求中不重复保存，切换环境后同号草稿与焦点不受迟回影响',
  async (edit) => {
    let finish!: (r: Response) => void
    const { writes, go, reads } = mount({
      save: () =>
        new Promise<Response>((resolve) => {
          finish = resolve
        }),
    })
    const first = await open(edit)
    change(first, 'original')
    if (!edit) {
      change(input(R.patterns), 'web-*')
      await choose(R.region, 'North')
    }
    const ok = button(msg.common.save)
    fireEvent.click(ok)
    fireEvent.click(ok)
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(first.disabled).toBe(true)
    expect(button(msg.common.cancel).disabled).toBe(true)
    await user.keyboard('{Escape}')
    expect(screen.getByRole('dialog')).toBeTruthy()
    await go()
    expect(screen.queryByRole('dialog')).toBeNull()
    const second = await open(edit)
    change(second, 'new-draft')
    second.focus()
    await act(async () => finish(edit ? success(writes[0]) : rejected('priority')))
    expect(second.value).toBe('new-draft')
    expect(document.activeElement).toBe(second)
    expect(screen.queryByText(R.saved)).toBeNull()
    expect(screen.queryByText(L.priority)).toBeNull()
    expect(writes).toHaveLength(1)
    expect(writes[0].url).toContain('/lab/')
    expect(reads.filter((url) => url.endsWith('/region-rules'))).toHaveLength(2)
  },
)

it('撤权后旧成功回执不显示，编辑状态清空', async () => {
  let finish!: (r: Response) => void
  const { client, writes } = mount({
    save: () =>
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
  })
  await open()
  save()
  await waitFor(() => expect(writes).toHaveLength(1))
  await act(async () => {
    client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions: [read] })
    finish(success(writes[0]))
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(R.add)).toBeNull()
  expect(screen.queryByText(R.saved)).toBeNull()
})
it.each([
  { permissions: [read] },
  { permissions: [read, 'cmdb.asset:write'] },
  { navEnv: 'other' },
])('仅资产可读、资产可写或其他环境授权均不提供区域写入口 %#', async (options) => {
  const { writes } = mount(options)
  await screen.findByText(row.name)
  for (const action of [R.add, R.edit, R.remove, R.reclassify])
    expect(screen.queryByText(action)).toBeNull()
  expect(writes).toEqual([])
})

it('新建空白名称、空条件和无目标一起提示，Esc 确认保稿，不提交', async () => {
  const { writes } = mount()
  const name = await open(false)
  change(name, '   ')
  save()
  await screen.findByText(L.required)
  await focused(name)
  expect(screen.getByText(L.needCondition)).toBeTruthy()
  expect(screen.getByText(R.needTarget)).toBeTruthy()
  change(name, 'draft')
  await user.keyboard('{Escape}')
  await screen.findByText(msg.common.leaveTitle)
  click(msg.common.continueEditing)
  expect(name.value).toBe('draft')
  expect(writes).toEqual([])
})

it('顺序超过上限不截断也不写入，改为 0 按默认值提交', async () => {
  const { writes } = mount()
  await open()
  const priority = screen.getByRole<HTMLInputElement>('spinbutton')
  change(priority, '100001')
  save()
  await screen.findByText(L.priority)
  await focused(priority)
  expect(priority.value).toBe('100001')
  expect(writes).toEqual([])
  change(priority, '0')
  save()
  await screen.findByText(R.saved)
  expect(writes[0].data.priority).toBe(100)
})

it('同名标签不能在组装对象时被覆盖，修正后同一草稿可提交', async () => {
  const { writes } = mount()
  await open()
  click(L.addLabel)
  const key = screen.getAllByRole('textbox', { name: L.labelKey })[1]
  change(key, ' app.env ')
  change(screen.getAllByRole('textbox', { name: L.labelValue })[1], 'new')
  save()
  await screen.findAllByText(L.labelKeyError)
  expect(writes).toEqual([])
  change(key, 'app.env2')
  save()
  await screen.findByText(R.saved)
  expect(writes[0].data.labels).toEqual({ ...row.labels, 'app.env2': 'new' })
})

it.each([{}, { priority: null, enabled: null }, { priority: 0 }, { priority: 1, enabled: false }])(
  '旧记录保留省略、空值、0 与显式禁用语义 %#',
  async (properties) => {
    const { writes } = mount({
      rule: {
        id: 'same',
        name: 'old',
        targetRegion: 'legacy',
        hostnamePatterns: ['api*'],
        cidrs: null,
        labels: null,
        ...properties,
      },
    })
    await open()
    save()
    await screen.findByText(R.saved)
    expect(writes[0]).toEqual({
      url: endpoint + '/same',
      method: 'PUT',
      data: {
        priority: properties.priority || 100,
        enabled: properties.enabled ?? true,
        description: '',
        targetRegion: 'legacy',
        name: 'old',
        cidrs: [],
        hostnamePatterns: ['api*'],
      },
    })
  },
)

it.each([
  { id: null },
  { id: 0 },
  { id: '' },
  { id: undefined },
  { priority: {} },
  { enabled: 'false' },
  { projectId: 'other' },
  { labels: { key: {} } },
  { cidrs: 'bad' },
])('异常或跨环境记录不能退回新增 %#', async (properties) => {
  const { writes } = mount({ rule: { ...row, ...properties } })
  await screen.findByText(L.invalidRow)
  expect(screen.queryByText(R.edit)).toBeNull()
  expect(writes).toEqual([])
})

it.each([{}, { ...row, projectId: 'other' }, { ...row, id: 'different' }, { ...row, enabled: 1 }])(
  '错误的成功回执不能关闭当前草稿或提示成功 %#',
  async (result) => {
    const { writes } = mount({ save: () => Response.json(result) })
    const name = await open()
    change(name, 'draft')
    save()
    await screen.findByText(L.failed)
    expect(name.value).toBe('draft')
    expect(screen.queryByText(R.saved)).toBeNull()
    expect(writes).toHaveLength(1)
  },
)

it.each([
  {},
  { id: null },
  { id: '' },
  { priority: null },
  { priority: 0 },
  { enabled: null },
  { id: null, priority: null, enabled: null },
])('可选输入符合服务端默认值 %#', (input) => {
  expect(ruleDefaults(input)).toEqual({ id: undefined, priority: 100, enabled: true })
})
it.each([
  { id: 1 },
  { id: ' ' },
  { id: 'x\n' },
  { id: 'x'.repeat(129) },
  { id: '.' },
  { id: '..' },
  { id: {} },
  { priority: '0' },
  { priority: false },
  { priority: 1.2 },
  { priority: -1 },
  { priority: 100001 },
  { enabled: 'false' },
  { enabled: 0 },
  { enabled: [] },
])('生成的 unknown 非法值不得强制转换 %#', (input) => {
  expect(ruleDefaults(input)).toBeUndefined()
})
it('只采用当前请求的已知路径和下标，CRLF、点号键、重复项和乱序均安全', () => {
  const sent = submission({ ...draft(row), cidrsText: '\r\nx\r\n x \r\ny', patternsText: 'z' })
  const fields = [
    null,
    ...[
      'labels.app.env',
      'hostnamePatterns[0]',
      'cidrs[1]',
      'cidrs[1]',
      'cidrs[0]',
      'priority',
      'labels.' + hidden,
      'cidrs[2]',
      'cidrs[-1]',
      'patternsText',
      'constructor',
      'labels.__proto__',
    ].map((field) => ({ field, message: hidden })),
  ]
  const issue = feedback(new ApiError(422, hidden, 'VALIDATION_FAILED', { fields }), sent)
  expect(issue.fields.map((f) => f.name)).toEqual([
    'priority',
    'cidrsText',
    'patternsText',
    ['labels', 0, 'value'],
  ])
  expect(issue.fields[1].errors).toEqual(['第 4 行 · ' + L.cidrs, '第 2 行 · ' + L.cidrs])
  expect(issue.top).toContain(L.other)
  expect(JSON.stringify(issue)).not.toContain(hidden)
  expect(feedback(new ApiError(422, hidden, 'OTHER', { fields }), sent)).toEqual({
    fields: [],
    failure: L.failed,
  })
})

it.each(['enabled', 'priority', 'targetTopologyNode', 'description'] as const)(
  '单字段 %s 接收焦点，异常详情不被回显',
  async (key) => {
    const { writes } = mount({ save: () => rejected(key) })
    await open()
    save()
    await screen.findByText(L[key])
    const focus =
      key === 'enabled'
        ? screen.getByRole('switch')
        : key === 'priority'
          ? screen.getByRole('spinbutton')
          : key === 'targetTopologyNode'
            ? select(R.node)
            : input(R.description)
    await focused(focus)
    expect(writes).toHaveLength(1)
    clean()
  },
)

it('重试只显示当次拒绝，旧的通配符错误不会遗留', async () => {
  const { writes } = mount({
    save: (_, n) => (n === 1 ? rejected('hostnamePatterns[0]') : failure(409, {})),
  })
  await open()
  change(input(R.patterns), 'api-?')
  save()
  await screen.findByText('第 1 行 · ' + L.patterns)
  save()
  await screen.findByText(L.conflict)
  await waitFor(() => expect(screen.queryByText('第 1 行 · ' + L.patterns)).toBeNull())
  expect(input(R.patterns).value).toBe('api-?')
  expect(writes).toEqual([writes[0], writes[0]])
})

it('切换环境会一起撤下原草稿的离开确认', async () => {
  const { go, writes } = mount()
  const field = await open()
  change(field, 'old draft')
  await user.keyboard('{Escape}')
  await screen.findByText(msg.common.leaveTitle)
  await go()
  expect(screen.queryByText(msg.common.leaveTitle)).toBeNull()
  expect(screen.queryByRole('dialog')).toBeNull()
  expect((await open()).value).toBe('demo')
  expect(writes).toEqual([])
})

it('编号只进入编码后的更新路径，名称按码点计数，标签键按 UTF-8 字节计数', async () => {
  const id = 'rule-甲#1'
  const { writes } = mount({ rule: { ...row, id }, save: (w) => Response.json({ ...w.data, id }) })
  const name = await open()
  const key = input(L.labelKey)
  change(name, '😀'.repeat(129))
  change(key, '甲'.repeat(22))
  save()
  await screen.findByText(L.name)
  expect(screen.getByText(L.labelKeyError)).toBeTruthy()
  expect(writes).toEqual([])
  change(name, '😀'.repeat(128))
  change(key, '甲'.repeat(21) + '0')
  save()
  await screen.findByText(R.saved)
  expect(writes[0].url).toBe(endpoint + '/' + encodeURIComponent(id))
  expect(writes[0].data).not.toHaveProperty('id')
  expect(writes[0].data).not.toHaveProperty('projectId')
})
