import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { fieldEl } from '@/testing/field'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ApiError } from '@/lib/request/errors'
import type { CheckConfig as WireConfig } from '@/api/schema'
import { monitorKeys, type CheckDefinition } from '../api'
import { ChecksPage } from '../pages/ChecksPage'
import {
  checkRequest,
  initialCheck,
  type CheckFormValues,
  type CheckKind,
} from '../checks/definition'
import { checkIssues } from '../checks/feedback'
import L from '../checks/messages.json'

const C = msg.monitor.checks
const M = msg.monitor.common
const read = 'observe.metric:read'
const write = 'observe.check:write'
const hidden = 'private-test-marker'
const requestId = 'req_3f9c2a1e4d6b708192a3b4c5'
const config = { host: 'example.invalid', port: 443, targetHosts: ['b', 'a'] }
const rule: CheckDefinition = {
  id: 'rule/1',
  envId: 'lab',
  name: '初始定义',
  checkType: 'tcp',
  executor: 'platform',
  status: 'disabled',
  scopeType: 'service',
  scopeId: 'demo-service',
  stage: 'start',
  config,
  startupDelaySeconds: 22,
  attempts: 17,
  intervalSeconds: 0,
  timeoutSeconds: 90,
  periodSeconds: 0,
  alertAfterFailures: 35,
  passThresholdPercent: 80,
  consecutiveFailures: 3,
  lastVerdict: 'failed',
}
const api = (env = 'lab') => '/api/v1/environments/' + env + '/checks'
const success = (w: Submission) =>
  Response.json(
    { ...w.body, envId: 'lab', id: w.method === 'POST' ? 'added' : rule.id },
    { status: w.method === 'POST' ? 201 : 200 },
  )
const failure = (status: number, details: unknown = {}) =>
  Response.json(
    {
      error: { code: status === 422 ? 'VALIDATION_FAILED' : 'ERROR', details, message: hidden },
      requestId: hidden,
    },
    { status },
  )
const reject = (...fields: string[]) =>
  failure(422, { fields: fields.map((field) => ({ field, message: hidden })) })
type Submission = { path: string; method: string; body: Record<string, unknown> }
function mount(
  options: {
    row?: object
    grants?: string[]
    navEnv?: string
    save?: (submission: Submission, n: number) => Response | Promise<Response>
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
      permissions: options.grants ?? [read, write],
    })
  const submissions: Submission[] = []
  const reads: string[] = []
  const unexpected: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method === 'GET') {
      reads.push(url)
      if (url.endsWith('/notification-options?purpose=alert')) return Response.json({ items: [] })
      for (const env of ['lab', 'other']) {
        if (url === api(env))
          return Response.json({ items: [{ ...rule, envId: env, ...options.row }] })
      }
    }
    if (
      (init.method === 'POST' && url === api()) ||
      (init.method === 'PUT' && url === api() + '/rule%2F1')
    ) {
      const w = { method: init.method, path: url, body: JSON.parse(String(init.body)) }
      submissions.push(w)
      return options.save?.(w, submissions.length) ?? success(w)
    }
    unexpected.push(url)
    return failure(403)
  })
  const router = createMemoryRouter([{ path: '/:env', element: <ChecksPage /> }], {
    initialEntries: ['/lab'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    submissions,
    reads,
    unexpected,
    client,
    go: () =>
      act(async () => {
        await router.navigate('/other')
      }),
  }
}

const box = () => within(screen.getByRole('dialog'))
const input = (id: string) => fieldEl(id) as HTMLInputElement
const change = (id: string, value: string) => fireEvent.change(input(id), { target: { value } })
const save = (edit = true) =>
  fireEvent.click(box().getByRole('button', { name: edit ? M.save : M.create }))
const clean = () => expect(document.body.innerHTML).not.toContain(hidden)
async function open(edit = true) {
  await screen.findByText(rule.name)
  if (edit) {
    fireEvent.click(await screen.findByRole('button', { name: '更多' }))
    fireEvent.click(await screen.findByText(M.edit))
  } else fireEvent.click(screen.getByText(C.create))
  await screen.findByRole('dialog')
  return input('name')
}
async function select(id: string, label: string) {
  fireEvent.mouseDown(input(id))
  const choice = (await screen.findAllByText(label)).find(
    (el) =>
      el.closest('[role="listbox"]') ||
      el.closest('[role="option"]') ||
      (!el.closest('table') && !el.closest('[role="dialog"]')),
  )
  fireEvent.click(choice!)
}
async function prepare(edit: boolean) {
  const name = await open(edit)
  change('name', '  草稿  ')
  if (!edit) {
    await select('checkType', C.types.tcp)
    await waitFor(() => expect(input('host')).toBeTruthy())
    change('host', 'example.invalid')
    change('port', '443')
  }
  return name
}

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

it.each([false, true])('编辑=%s 多字段 422 聚焦表单首错，保留草稿，按原路重提', async (edit) => {
  const { submissions, reads, unexpected } = mount({
    save: (w, n) =>
      n === 1 ? reject('attempts', 'config.port', 'name', 'config.host') : success(w),
  })
  const name = await prepare(edit)
  save(edit)
  await screen.findByText(L.fields.host)
  await waitFor(() => expect(document.activeElement).toBe(name))
  expect(name.value).toBe('  草稿  ')
  expect(screen.getByText(L.fields.port)).toBeTruthy()
  expect(screen.getByText(L.fields.attempts)).toBeTruthy()
  expect(submissions).toHaveLength(1)
  expect(reads.filter((p) => p === api())).toHaveLength(1)
  clean()
  change('name', '修正')
  await waitFor(() => expect(screen.queryByText(L.fields.name)).toBeNull())
  expect(screen.getByText(L.fields.host)).toBeTruthy()
  change('host', ' changed.invalid ')
  change('port', '9443')
  change('attempts', '20')
  name.focus()
  await user.keyboard('{Enter}')
  await screen.findByText(edit ? C.saved : C.created)
  expect(submissions).toHaveLength(2)
  expect(submissions[1]).toMatchObject({
    method: edit ? 'PUT' : 'POST',
    path: edit ? api() + '/rule%2F1' : api(),
    body: {
      scopeType: edit ? 'service' : 'periodic',
      name: '修正',
      attempts: 20,
      config: { host: 'changed.invalid', port: 9443 },
    },
  })
  if (edit)
    expect(submissions[1].body).toMatchObject({
      scopeId: rule.scopeId,
      stage: rule.stage,
      startupDelaySeconds: 22,
      intervalSeconds: 0,
      alertAfterFailures: 35,
      config: { targetHosts: config.targetHosts },
    })
  for (const key of [
    'id',
    'envId',
    'updatedBy',
    'lastVerdict',
    'consecutiveFailures',
    'channelIds',
    'events',
  ]) {
    expect(submissions[1].body).not.toHaveProperty(key)
  }
  expect(reads.filter((p) => p === api())).toHaveLength(2)
  expect(unexpected).toEqual([])
})

it('嵌套字段按显示顺序聚焦，未知和隐藏字段只呈现安全摘要', async () => {
  mount({
    save: () =>
      reject(
        'attempts',
        'config.port',
        'config.host',
        'config.headers',
        'config.targetHosts[1]',
        'config.scriptArgs.' + hidden,
        'config.url',
        '__proto__',
        'config.port',
      ),
  })
  await open()
  save()
  await screen.findByText(L.fields.host)
  await waitFor(() => expect(document.activeElement).toBe(input('host')))
  expect(screen.getAllByText(L.fields.port)).toHaveLength(1)
  expect(screen.getByText(/目标主机第 2 项/).textContent).toContain(L.hidden['config.headers'])
  expect(screen.getByText(/目标主机第 2 项/).textContent).toContain(L.unmatched)
  expect(screen.queryByText(L.fields.url)).toBeNull()
  clean()
})

it.each([false, true])('编辑=%s 500 仅显示安全短号，键盘复制完整编号后再次保存', async (edit) => {
  const writeText = vi.fn().mockResolvedValue(undefined)
  vi.spyOn(navigator, 'clipboard', 'get').mockReturnValue({ writeText } as unknown as Clipboard)
  const { submissions } = mount({
    save: (w, n) =>
      n === 1
        ? failure(500, { requestId, fields: [{ field: 'name', message: hidden }] })
        : success(w),
  })
  const name = await prepare(edit)
  save(edit)
  await screen.findByText(msg.common.errors.requestFailed('3f9c2a1e'))
  expect(document.body.innerHTML).not.toContain(requestId)
  clean()
  const copy = box().getByRole('button', { name: msg.common.errors.copyRequestId })
  await waitFor(() => expect(document.activeElement).toBe(copy.closest('[tabindex="-1"]')))
  await user.tab()
  expect(document.activeElement).toBe(copy)
  await user.keyboard('{Enter}')
  expect(writeText).toHaveBeenCalledWith(requestId)
  expect(name.value).toBe('  草稿  ')
  expect(submissions).toHaveLength(1)
  save(edit)
  await screen.findByText(edit ? C.saved : C.created)
  expect(submissions).toEqual([submissions[0], submissions[0]])
})

const variants: { kind: CheckKind; cfg: WireConfig }[] = [
  {
    kind: 'http',
    cfg: {
      url: 'https://example.invalid/a',
      method: 'HEAD',
      headers: { 'X-Example': hidden },
      expectStatusMin: 204,
      expectBodyContains: ' spaced ',
      targetHosts: ['demo-2', 'demo-1'],
    },
  },
  { kind: 'tcp', cfg: config },
  { kind: 'process', cfg: { processPattern: 'job-.*', targetHosts: ['demo'], minInstances: 2 } },
  {
    kind: 'script',
    cfg: {
      scriptId: 'ref',
      scriptArgs: { arg: hidden, empty: '' },
      executeUser: 'sample',
      expectExitCode: 0,
      targetHosts: ['demo'],
    },
  },
]

it('更换脚本后不沿用原登记的隐藏参数和退出码', () => {
  const current: CheckDefinition = {
    ...rule,
    checkType: 'script',
    config: { scriptId: 'first', scriptArgs: { arg: hidden }, expectExitCode: 2 },
  }
  const result = checkRequest({ ...initialCheck(current), scriptId: 'second' }, current)
  expect(result.body?.config).toEqual({ scriptId: 'second' })
})

it.each(variants)(
  '编辑 $kind 仅改名称时保持完整配置、堆栈阶段及未编辑参数',
  async ({ kind, cfg }) => {
    const { submissions, unexpected } = mount({
      row: {
        scopeType: 'stack',
        scopeId: 'blue',
        stage: 'test',
        checkType: kind,
        config: cfg,
        executor: 'node',
        channelIds: ['duty'],
        revision: 9,
        events: ['triggered'],
      },
    })
    await open()
    clean()
    change('name', 'renamed')
    save()
    await screen.findByText(C.saved)
    expect(submissions[0].body.config).toEqual(cfg)
    expect(submissions[0].body).toMatchObject({
      name: 'renamed',
      scopeType: 'stack',
      scopeId: 'blue',
      stage: 'test',
      startupDelaySeconds: 22,
      executor: 'node',
      intervalSeconds: 0,
      periodSeconds: 0,
    })
    for (const field of ['revision', 'events', 'channelIds'])
      expect(submissions[0].body).not.toHaveProperty(field)
    expect(unexpected).toEqual([])
  },
)

it.each(variants)('编辑 $kind 待配置记录不强填目标或改变状态', async ({ kind }) => {
  const { submissions } = mount({
    row: {
      checkType: kind,
      status: 'pending_config',
      config: {},
      executor: kind === 'process' || kind === 'script' ? 'node' : 'platform',
    },
  })
  await open()
  change('name', 'pending')
  save()
  await screen.findByText(C.saved)
  expect(submissions[0].body.status).toBe('pending_config')
  expect(submissions[0].body.config).toEqual({})
})

it.each(['headers', 'scriptArgs'])('原配置 %s 拒绝非字符串值，不转换也不漏传覆盖', (key) => {
  for (const val of [
    null,
    false,
    3,
    'raw',
    [],
    { a: 1 },
    { b: null },
    { arg: [hidden] },
    { id: { secret: hidden } },
  ]) {
    const row = { ...rule, config: { ...config, [key]: val } }
    expect(checkRequest(initialCheck(row), row)).toEqual({ error: L.invalidMap })
  }
})

it.each(['headers', 'scriptArgs'])('不安全的 %s 在抽屉内留稿、无请求且无回显', async (key) => {
  const { submissions } = mount({ row: { config: { ...config, [key]: { [hidden]: 3 } } } })
  const name = await open()
  change('name', 'safe draft')
  save()
  await screen.findByText(L.invalidMap)
  expect(name.value).toBe('safe draft')
  expect(submissions).toHaveLength(0)
  clean()
})

it('节点目标按首次出现顺序去重，空白主机阻止提交', () => {
  const values: CheckFormValues = {
    ...initialCheck(rule),
    executor: 'node',
    targetHosts: [' b ', 'a', 'b'],
  }
  expect(checkRequest(values, rule).body?.config.targetHosts).toEqual(['b', 'a'])
  expect(checkRequest({ ...values, targetHosts: ['b', ' '] }, rule)).toEqual({
    error: L.invalidTargets,
  })
})

it('拒绝错误的目标数组，切换检查类型时不带出其他类型的配置', () => {
  for (const targetHosts of [null, true, 'abc', [3], [{}]]) {
    // 模拟接口返回的错误数据，页面必须拦截。
    const row = { ...rule, config: { ...config, targetHosts } } as unknown as CheckDefinition
    expect(checkRequest(initialCheck(row), row)).toEqual({ error: L.invalidTargets })
  }
  const row = {
    ...rule,
    config: { ...config, headers: { name: hidden }, scriptArgs: { x: hidden } },
  }
  const values = { ...initialCheck(row), checkType: 'process' as const, processName: 'worker' }
  const result = checkRequest(values, row)
  expect(result.body?.executor).toBe('node')
  expect(result.body?.config).toEqual({
    targetHosts: config.targetHosts,
    processName: 'worker',
    minInstances: 1,
  })
  expect(JSON.stringify(result)).not.toContain(hidden)
})

it('实际修改 HTTP 条件只覆盖对应字段，空正文明确清除，原请求头不变', () => {
  const row: CheckDefinition = { ...rule, checkType: 'http', config: variants[0].cfg }
  const next = checkRequest(
    { ...initialCheck(row), expectBodyContains: '', expectStatusMax: 299 },
    row,
  )
  expect(next.body?.config).toEqual({
    url: 'https://example.invalid/a',
    method: 'HEAD',
    headers: { 'X-Example': hidden },
    targetHosts: ['demo-2', 'demo-1'],
    expectStatusMin: 204,
    expectStatusMax: 299,
  })
  expect(row.config.expectBodyContains).toBe(' spaced ')
})

it.each([
  ['http', ['method', 'url', 'expectStatusMin', 'expectStatusMax', 'expectBodyContains']],
  ['tcp', ['host', 'port']],
  ['process', ['processName', 'processPattern', 'minInstances']],
  ['script', ['scriptId', 'executeUser']],
] as const)('%s 仅映射当前页准确嵌套路径，按表单顺序选首错并去重', (kind, keys) => {
  const fields = [...keys, ...keys]
    .reverse()
    .map((key) => ({ field: 'config.' + key, message: hidden }))
  const result = checkIssues(kind, new ApiError(422, hidden, 'VALIDATION_FAILED', { fields }))
  expect(result.focus).toBe(keys[0])
  expect(result.fields.size).toBe(keys.length)
  expect([...result.fields.values()].every((v) => v.length === 1)).toBe(true)
  expect(result.summary).toBe('')
  expect([...result.fields.values()].join()).not.toContain(hidden)
})

it('未编辑配置和未知路径不能注入表单或泄漏字段名与值', () => {
  const fields = [
    'config.headers',
    'config.targetHosts[3]',
    'config.scriptArgs',
    'config.scriptArgs.' + hidden,
    'scopeType',
    'stage',
    'config.url.__proto__',
    'constructor',
    'url',
    'config.name',
    '__proto__',
  ].map((field) => ({ field, message: hidden }))
  const result = checkIssues('http', new ApiError(422, hidden, 'VALIDATION_FAILED', { fields }))
  expect(result.fields.size).toBe(0)
  expect(result.summary).toContain(L.hidden['config.headers'])
  expect(result.summary).toContain(L.hidden['config.scriptArgs'])
  expect(result.summary).toContain('目标主机第 4 项')
  expect(result.summary).toContain(L.unmatched)
  expect(result.summary).not.toContain(hidden)
})

it.each([
  [400, {}, L.badRequest],
  [403, {}, L.denied],
  [404, {}, L.missing],
  [409, {}, L.conflict],
  [422, { fields: {} }, L.unmatched],
  [500, {}, msg.common.errors.internal],
  [500, { requestId: 'unsafe/id' }, msg.common.errors.invalidRequestId],
  [500, { requestId: 'hiops_pat_private-test-marker' }, msg.common.errors.invalidRequestId],
  [503, {}, L.failed],
] as const)('%i 保稿，安全反馈不回显异常内容 %#', async (status, details, message) => {
  const { submissions } = mount({ save: () => failure(status, details) })
  const name = await open()
  change('name', 'draft')
  save()
  await screen.findByText(message)
  expect(name.value).toBe('draft')
  expect(screen.queryByText(msg.common.errors.copyRequestId)).toBeNull()
  expect(screen.queryByText(C.saved)).toBeNull()
  expect(submissions).toHaveLength(1)
  clean()
})

it.each([{ grants: [read] }, { grants: [write] }, { grants: [read, write], navEnv: 'other' }])(
  '缺少本环境读写授权时没有写入入口 %#',
  async (opts) => {
    const { submissions } = mount(opts)
    await screen.findByText(rule.name)
    expect(screen.queryByText(C.create)).toBeNull()
    expect(screen.queryByText(C.runNow)).toBeNull()
    expect(screen.queryByText(M.edit)).toBeNull()
    expect(submissions).toEqual([])
  },
)

it.each([true, false])(
  '编辑=%s 换环境中断界面关联，同号异环境的成功或 422 迟回不干扰新稿',
  async (edit) => {
    let finish!: (r: Response) => void
    const { submissions, go, client } = mount({
      save: () =>
        new Promise<Response>((resolve) => {
          finish = resolve
        }),
    })
    const name = await prepare(edit)
    save(edit)
    save(edit)
    await waitFor(() => expect(submissions).toHaveLength(1))
    expect(name.disabled).toBe(true)
    expect(input('executor').disabled).toBe(true)
    await user.keyboard('{Escape}')
    expect(screen.getByRole('dialog')).toBeTruthy()
    await go()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    const next = await open()
    change('name', 'other draft')
    next.focus()
    await act(async () => finish(edit ? success(submissions[0]) : reject('name', 'config.host')))
    expect(next.value).toBe('other draft')
    expect(document.activeElement).toBe(next)
    expect(client.getQueryState(monitorKeys.checks('other'))?.isInvalidated).toBe(false)
    expect(screen.queryByText(L.fields.host)).toBeNull()
    expect(screen.queryByText(edit ? C.saved : C.created)).toBeNull()
    expect(submissions).toHaveLength(1)
  },
)

it('撤权在响应到达时生效，恢复权限也不会重新打开旧稿', async () => {
  let finish!: (r: Response) => void
  const { client, submissions } = mount({
    save: () =>
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
  })
  await prepare(true)
  save()
  await waitFor(() => expect(submissions).toHaveLength(1))
  await act(async () => {
    client.setQueryData(authKeys.navigation('lab'), { permissions: [read] })
    finish(success(submissions[0]))
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(C.saved)).toBeNull()
  act(() => {
    client.setQueryData(authKeys.navigation('lab'), { permissions: [read, write] })
  })
  await screen.findByText(C.create)
  expect(screen.queryByRole('dialog')).toBeNull()
})

it.each([{ id: 'wrong', envId: 'lab' }, { id: rule.id, envId: 'other' }, { id: rule.id }, {}])(
  '拒绝错误成功回执 %#',
  async (data) => {
    mount({ save: () => Response.json(data) })
    const name = await open()
    change('name', 'draft')
    save()
    await screen.findByText(L.failed)
    expect(name.value).toBe('draft')
    expect(screen.queryByText(C.saved)).toBeNull()
  },
)

it('切换检查类型后只保留可见字段的错误，返回原类型不遗留旧错误', async () => {
  const { submissions } = mount({ save: () => reject('config.host', 'attempts') })
  await open()
  save()
  await screen.findByText(L.fields.host)
  await select('checkType', C.types.process)
  await waitFor(() => expect(input('processName')).toBeTruthy())
  expect(input('executor').disabled).toBe(true)
  expect(screen.getByText(L.fields.attempts)).toBeTruthy()
  await select('checkType', C.types.tcp)
  await waitFor(() => expect(input('host')).toBeTruthy())
  expect(screen.queryByText(L.fields.host)).toBeNull()
  expect(input('host').value).toBe(config.host)
  expect(submissions).toHaveLength(1)
})

it('脚本检查 422 提示与监控检查文案使用登记语义，不含批准旧称', () => {
  expect(JSON.stringify(L)).not.toMatch(/批准|审批/)
  const result = checkIssues(
    'script',
    new ApiError(422, hidden, 'VALIDATION_FAILED', {
      fields: [{ field: 'config.scriptId', message: hidden }],
    }),
  )
  expect(result.focus).toBe('scriptId')
  expect(result.fields.get('scriptId')).toEqual([L.fields.scriptId])
  expect(L.fields.scriptId).toBe('脚本检查缺少已登记脚本标识，请补全配置')
})
