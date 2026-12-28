import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ApiError } from '@/lib/request/errors'
import type { StepTypeDescriptor, TemplateParam, TemplateStep } from '../api'
import { TemplateEditorPage } from '../pages/TemplateEditorPage'
import { ComponentEditor } from '../sections/ComponentEditor'
import { declaredFields, remainingIssues } from '../stepInputs'
import {
  apiRegistered,
  matchRule,
  scopedRules,
  sensitiveKey,
  type APICallRule,
} from '../apiStep/rules'
import {
  apiSaveError,
  initialRequest,
  protectedRequest,
  references,
  requestData,
  validateRequest,
  type RequestData,
} from '../apiStep/input'
import L from '../apiStep/messages.json'
import { ConfirmProvider } from '@/kit'

const keys = [
  'execMachine',
  'apiUrl',
  'apiType',
  'ruleId',
  'authType',
  'header',
  'receiveParams',
  'bodyFormat',
  'bodyFields',
  'body',
  'timeoutSeconds',
  'successCode',
  'successTexts',
]
const kinds: Record<string, string> = {
  header: 'headers',
  receiveParams: 'params',
  bodyFields: 'bodyFields',
  timeoutSeconds: 'integer',
  successTexts: 'stringList',
}
const descriptor: StepTypeDescriptor = {
  type: 'sendAPI',
  displayName: L.api,
  category: 'external',
  available: true,
  targetsHosts: false,
  requires: ['api_call_rule'],
  inputFields: keys.map((key) => ({
    key,
    type: kinds[key] ?? 'string',
    required: ['apiUrl', 'apiType'].includes(key),
  })),
}
const target = 'https://api.example.invalid/service'
const root: APICallRule = {
  name: '普通规则',
  id: 'r1',
  appId: 'bound',
  httpsPrefix: target,
  authType: 'none',
  hasCredentials: false,
}
const nested = {
  ...root,
  name: '子路径',
  id: 'r2',
  httpsPrefix: target + '/nested',
  authType: 'bearer',
  hasCredentials: true,
}
const foreign = { ...root, name: '其他应用', id: 'other', appId: 'main' }
const valid = (): RequestData => ({
  ...initialRequest(),
  apiType: 'POST',
  apiUrl: target,
  ruleId: root.id,
  authType: 'none',
})
const step = (config?: Record<string, unknown>): TemplateStep => ({
  type: 'sendAPI',
  name: '接口样例',
  key: 'api',
  config,
})
const editable = (v: RequestData = valid()) => step(v)
const permissions = ['deploy.template:read', 'deploy.template:write', 'env.settings:read']
const params: TemplateParam[] = [
  { key: 'flag', type: 'bool', label: '开关' },
  { key: 'part', type: 'string', label: '片段' },
  { key: 'hidden', sensitive: true, type: 'string' },
  { key: 'nodes', type: 'host' },
]
const rules = scopedRules([root, nested, foreign], root.appId)
const fields = (config: Partial<RequestData>, component = false) =>
  validateRequest(editable(), 1, { ...valid(), ...config }, rules, params, component).map((f) =>
    f.field.replace('steps[1].config.', ''),
  )
const sent: TemplateStep[][] = []
const reads: string[] = []
const page = (items: unknown[]) => Response.json({ items })
const marker = () => crypto.randomUUID()
const rejected = (status: number) => Response.json({ error: { message: '拒绝' } }, { status })
type Options = {
  perms?: string[]
  types?: StepTypeDescriptor[]
  component?: boolean
  readOnly?: boolean
  rules?: (path: string) => Response | Promise<Response>
  put?: () => Response
  nav?: string
}
async function mount(steps: TemplateStep[], o: Options = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'main', appId: root.appId },
    { id: 'other', appId: 'other-app' },
  ])
  for (const env of ['main', 'other'])
    client.setQueryData(authKeys.navigation(env), {
      environmentId: o.nav ?? env,
      permissions: o.perms ?? permissions,
    })
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const p = new URL(path, 'http://localhost').pathname
    if (init.method === 'PUT') {
      sent.push(JSON.parse(String(init.body)).steps)
      if (o.put) return o.put()
    }
    reads.push(p)
    if (p.endsWith('/templates/t/versions'))
      return Response.json({
        templateId: 't',
        currentVersion: 'v1',
        revision: 'read',
        items: [{ version: 'v1', revision: 'read', current: true }],
      })
    if (p.endsWith('/step-types')) return page(o.types ?? [descriptor])
    if (p.endsWith('/api-call-rules')) return o.rules ? o.rules(p) : page([root, nested, foreign])
    if (p.endsWith('/templates/t') || p.endsWith('/components/c'))
      return Response.json({
        id: o.component ? 'c' : 't',
        name: '普通模板',
        version: 'v1',
        code: 'demo',
        revision: o.component ? 2 : 'read',
        parameters: params,
        steps,
        readOnly: o.readOnly,
      })
    return page([])
  })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env/apps/templates/:id/edit',
        element: o.component ? (
          <ComponentEditor env="main" id="c" close={() => undefined} />
        ) : (
          <TemplateEditorPage />
        ),
      },
    ],
    { initialEntries: ['/console/env/main/apps/templates/t/edit'] },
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
  if (!o.component) await open()
  return { client, router }
}
async function open() {
  await screen.findByDisplayValue('普通模板')
  fireEvent.click(screen.getByRole('tab', { name: /部署步骤/ }))
}
const change = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } })
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const ready = async () => screen.findByLabelText<HTMLInputElement>(L.url)
const save = () => click('保存模板')
const disabled = (name = '保存模板') =>
  screen.getByRole<HTMLButtonElement>('button', { name }).disabled
const requested = () => reads.some((p) => p.endsWith('/api-call-rules'))
const sentOne = async () => waitFor(() => expect(sent.length).toBe(1))
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  sent.length = reads.length = 0
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('只开放本次完整且可用的登记，不使用旧主机字段或其他执行器', () => {
  expect(apiRegistered(descriptor)).toBe(true)
  for (const v of [
    { available: false },
    { available: undefined },
    { type: 'common' },
    { targetsHosts: true },
    { inputFields: descriptor.inputFields?.slice(1) },
    { inputFields: [] },
  ])
    expect(declaredFields({ ...descriptor, ...v })).toBeUndefined()
})

it('按绑定应用、主机、端口、路径边界和最长静态前缀匹配，不执行探测', () => {
  expect(rules.length).toBe(2)
  expect(matchRule(rules, 'https://API.EXAMPLE.INVALID:443/service/nested/p').rule?.id).toBe(
    nested.id,
  )
  expect(matchRule(rules, target + '/nested-other').rule?.id).toBe(root.id)
  expect(matchRule(rules, target + '/nested/${part}').rule?.id).toBe(nested.id)
  expect(matchRule(rules, target + '/${part}').rule?.id).toBe(root.id)
  for (const url of [
    target + '-other',
    target.replace('.invalid', '.invalid:8443'),
    target.replace('https', 'http'),
    'https://${part}/service',
    target + '/../out',
    target + '/%2e%2e',
    target + '/a%2fb',
    target + '#tail',
    target + '?x=1&x=2',
    target + '?%74oken=a',
    'https://user@api.example.invalid/service',
  ]) {
    expect(!!matchRule(rules, url).error).toBe(true)
  }
})
it('最长规则不可用时不降级，缺凭据、未知认证、禁用、越界或不安全目标不可选', () => {
  for (const patch of [
    { hasCredentials: false },
    { authType: 'other' },
    { disabled: true },
    { credentials: {} },
  ]) {
    const list = scopedRules([root, { ...nested, ...patch }], root.appId)
    expect(matchRule(list, nested.httpsPrefix).rule === undefined).toBe(true)
  }
  for (const httpsPrefix of [
    'https://127.0.0.1/demo',
    'https://localhost/',
    'https://metadata.google.internal/',
    'https://test.invalid/unknown?q=1',
  ])
    expect(scopedRules([{ ...root, httpsPrefix }], root.appId).length).toBe(0)
  expect(scopedRules([foreign], root.appId)).toHaveLength(0)
})

it('结构化值原样保留空文本、零、否和引用，表单与 JSON 共用同一契约', () => {
  for (const bodyFormat of ['form', 'json'] as const)
    expect(
      fields({
        bodyFormat,
        bodyFields: [
          { key: 'a', type: 'string', value: '' },
          { key: 'b', type: 'number', value: 0 },
          { key: 'c', type: 'boolean', value: false },
          { key: 'd', type: 'ref', value: '${flag}' },
        ],
      }),
    ).toEqual([])
  expect(
    fields({ bodyFormat: 'form', header: [{ key: 'Content-Type', value: 'application/json' }] }),
  ).toContain('header[0].value')
  expect(fields({ apiType: 'GET', bodyFormat: 'json' })).toContain('bodyFormat')
})

it('参数映射按前序解析，不允许敏感、主机、失效与后向引用', () => {
  expect(references(params).map((p) => p.value)).toEqual(['${flag}', '${part}'])
  expect(
    fields({ apiUrl: target + '/${alias}', receiveParams: [{ key: 'alias', value: '${part}' }] }),
  ).toEqual([])
  expect(
    fields({
      receiveParams: [
        { key: 'x', value: '${later}' },
        { key: 'later', value: 'ok' },
      ],
    }),
  ).toContain('receiveParams[0].value')
  for (const key of ['hidden', 'nodes', 'lost']) {
    expect(fields({ apiUrl: target + '/${' + key + '}' })).toContain('apiUrl')
  }
  expect(fields({ apiUrl: target + '/${later}' }, true)).toEqual([])
})

it('行号对应真实契约，头部大小写去重，禁止受控头，超时不超过请求与策略边界', () => {
  const bad = fields({
    header: [
      { key: 'X-Mode', value: '' },
      { key: 'x-mode', value: '' },
      { key: 'Host', value: '' },
    ],
    bodyFormat: 'json',
    bodyFields: [
      { key: 'a', type: 'number', value: null },
      { key: 'a', type: 'string', value: '' },
    ],
    successTexts: ['x', 'x'],
    successCode: '600',
    timeoutSeconds: 301,
  })
  expect(bad).toEqual(
    expect.arrayContaining([
      'header[1].key',
      'header[2].key',
      'bodyFields[0].value',
      'bodyFields[1].key',
      'successTexts[1]',
      'successCode',
      'timeoutSeconds',
    ]),
  )
  const st = { ...editable(), policy: { retryCount: 1, timeoutSeconds: 10 } }
  expect(
    validateRequest(st, 0, { ...valid(), timeoutSeconds: 11 }, rules, params, false),
  ).toHaveLength(2)
  expect(fields({ timeoutSeconds: 0 })).toContain('timeoutSeconds')
  expect(
    fields({
      bodyFormat: 'form',
      bodyFields: [{ key: 'a', type: 'string', value: '字'.repeat(22000) }],
    }),
  ).toContain('bodyFields')
})

it('保护迁移、混合输入、明文凭据和旧主机内容，字段定位不携带上游原文', () => {
  const v = marker()
  for (const key of ['Authorization', 'X-Api-Key', 'clientSecret', 'access_token'])
    expect(sensitiveKey(key)).toBe(true)
  for (const patch of [
    { execMachine: 'remote' },
    { authMigrationStatus: '需重新配置认证' },
    { body: v },
    { bodyFormat: 'raw' },
    { outParam: v },
    { headerList: [] },
    { header: [{ key: 'authorization', value: v }] },
    { apiUrl: target + '?token=' + v },
  ]) {
    expect(!!protectedRequest(step({ ...valid(), ...patch }))).toBe(true)
  }
  const error = new ApiError(422, v, '', {
    fields: [{ field: 'steps[0].config.' + v, message: v }],
  })
  const safe = apiSaveError(error, [editable()]) as ApiError
  expect(!JSON.stringify(safe).includes(v) && safe.fieldErrors[0].field === 'steps[0].config').toBe(
    true,
  )
})

it('只清已改行的错误，地址改动清理旧规则错误', () => {
  const before = editable({ ...valid(), successTexts: ['first', 'second'] })
  const after = editable({ ...valid(), successTexts: ['first', 'new'], apiUrl: target + '/next' })
  const errors = ['ruleId', 'successTexts[0]', 'successTexts[1]'].map((field) => ({
    field: 'steps[0].config.' + field,
    message: '错',
  }))
  expect(remainingIssues(errors, [before], [after])).toEqual([errors[1]])
})

it('规则选择不暴露其他应用，改选需确认，取消后保持输入', async () => {
  await mount([editable()])
  await ready()
  const choose = async () => {
    fireEvent.mouseDown(screen.getByLabelText(L.rule))
    await waitFor(() =>
      expect(document.querySelectorAll('[title^="子路径"]').length > 0).toBe(true),
    )
    expect(document.body.textContent?.includes(foreign.name)).toBe(false)
    fireEvent.click(document.querySelector('[title^="子路径"]')!)
  }
  await choose()
  await click('取消')
  expect((await ready()).value === target).toBe(true)
  await choose()
  await click(L.confirm)
  await waitFor(() =>
    expect(screen.getByLabelText<HTMLInputElement>(L.url).value === nested.httpsPrefix).toBe(true),
  )
  await save()
  await click('确认保存')
  await sentOne()
  const c = requestData(sent[0][0])
  expect(c?.ruleId === nested.id && c.authType === nested.authType && !('credentials' in c)).toBe(
    true,
  )
})

it('不匹配时不提交，更新合法地址只改当前步骤并保留旧配置、参数与来源', async () => {
  const origin = { id: 'c', code: 'old', name: '原组件', revision: 7 }
  const other = { key: 'begin', name: '原有步骤', type: 'startStep', config: { kept: false } }
  await mount([{ ...editable(), sourceComponent: origin }, other])
  await ready()
  change(L.url, target + '-extra')
  await save()
  expect(sent.length).toBe(0)
  await screen.findAllByText(L.noRule)
  change(L.url, target + '/${part}')
  await save()
  await click('确认保存')
  await sentOne()
  expect(sent[0][0].sourceComponent?.revision).toBe(7)
  expect(sent[0][1]).toEqual(other)
})
it('后端 422 定位行并保留输入，未知键、值和顶层原文不回显', async () => {
  const v = marker(),
    kept = marker()
  await mount([editable({ ...valid(), header: [{ key: 'Test', value: kept }] })], {
    put: () =>
      Response.json(
        {
          error: {
            message: v,
            details: { fields: [{ field: 'steps[0].config.header[0].value', message: v }] },
          },
        },
        { status: 422 },
      ),
  })
  await ready()
  await save()
  await click('确认保存')
  fireEvent.click(await screen.findByRole('button', { name: /header\[0\]\.value/ }))
  const node = screen.getByLabelText<HTMLInputElement>('请求头 1 值')
  expect(
    document.activeElement === node &&
      node.value === kept &&
      !document.body.textContent?.includes(v),
  ).toBe(true)
})

it.each(['deploy.template:write', 'env.settings:read'])(
  '缺少 %s 不发规则请求、不显示请求内容',
  async (perm) => {
    await mount([editable()], { perms: permissions.filter((p) => p !== perm) })
    await screen.findAllByText(perm === 'deploy.template:write' ? L.readonly : L.denied)
    expect(requested() || screen.queryByLabelText(L.url) !== null).toBe(false)
  },
)
it('环境或用户权限变化后旧成功不能继续使用', async () => {
  const { client } = await mount([editable()])
  await ready()
  await act(async () => {
    client.setQueryData(authKeys.navigation('main'), {
      environmentId: 'main',
      permissions: permissions.slice(0, 2),
    })
  })
  await screen.findAllByText(L.denied)
  expect(disabled() && screen.queryByLabelText(L.url) === null).toBe(true)
})
it('环境切换时排除迟到的候选', async () => {
  let release!: (r: Response) => void
  const pending = new Promise<Response>((done) => {
    release = done
  })
  const { router } = await mount([editable()], {
    rules: (path) => (path.includes('/main/') ? pending : page([])),
  })
  await screen.findByText(L.loading)
  await act(async () => {
    await router.navigate('/console/env/other/apps/templates/t/edit')
  })
  await open()
  await screen.findAllByText(L.missing)
  await act(async () => {
    release(page([root]))
  })
  expect(disabled() && screen.queryByLabelText(L.url) === null).toBe(true)
})

it.each([403, 404, 500])('规则拒绝 %i 只允许重读，保留草稿且不创建请求', async (status) => {
  let failure = false
  await mount([editable()], { rules: () => (failure ? rejected(status) : page([root])) })
  await ready()
  change(L.url, target + '/draft')
  failure = true
  await click(L.refresh)
  await screen.findAllByText(status === 403 ? L.denied : status === 404 ? L.offline : L.loadError)
  expect(disabled() && screen.queryByLabelText(L.url) === null).toBe(true)
  failure = false
  await click(L.refresh)
  expect((await ready()).value === target + '/draft' && sent.length === 0).toBe(true)
})

it('能力未登记时保护旧稿，不读取规则', async () => {
  await mount([editable()], { types: [] })
  await screen.findByText(L.unsupported)
  expect(!requested() && disabled()).toBe(true)
})
it('敏感旧内容、迁移标记和只读步骤不能在页面回显或覆盖', async () => {
  const v = marker()
  await mount([
    step({
      ...valid(),
      header: [{ key: 'Authorization', value: v }],
      authMigrationStatus: '需重新配置认证',
    }),
  ])
  await screen.findByText(L.migrate)
  expect(
    !document.body.innerHTML.includes(v) && disabled() && screen.queryByLabelText(L.url) === null,
  ).toBe(true)
})
it('只用模板与规则读取授权，无维护权限不能跳转管理', async () => {
  await mount([editable()])
  await ready()
  expect(screen.queryByText(L.manage) === null).toBe(true)
  expect(screen.getByText(L.remote).closest<HTMLButtonElement>('button')?.disabled).toBe(true)
})
it('组件写权不能替代接口保存要求的模板写权', async () => {
  await mount([editable()], {
    component: true,
    perms: ['deploy.template:read', 'deploy.component:write', 'env.settings:read'],
  })
  await screen.findByText(L.noWrite)
  expect(disabled('保存组件') && !requested()).toBe(true)
})

it('目标被服务端拒绝后重读候选并撤销匹配，保留表单且不重试保存', async () => {
  let count = 0
  await mount([editable()], {
    rules: () => page(++count === 1 ? [root] : [nested]),
    put: () =>
      Response.json(
        {
          error: {
            message: '目标已变化',
            details: { fields: [{ field: 'steps[0].config.apiUrl', message: marker() }] },
          },
        },
        { status: 422 },
      ),
  })
  await ready()
  await save()
  await click('确认保存')
  await waitFor(() => expect(count).toBe(2))
  expect((await ready()).value === target && sent.length === 1).toBe(true)
  expect(screen.queryByText(/匹配规则 · 普通规则/) === null).toBe(true)
  await save()
  expect(sent.length).toBe(1)
})

it('仅有维护权限且能到达管理页才允许在本环境另页登记，空列表不能保存', async () => {
  await mount([editable()], {
    perms: [...permissions, 'env.settings:write', 'system.environment:read'],
    rules: () => page([]),
  })
  await screen.findAllByText(L.missing)
  const link = screen.getByRole('link', { name: L.manage })
  expect(link.getAttribute('href')).toBe('/console/admin/environments/main/apicall')
  expect(link.getAttribute('target')).toBe('_blank')
  expect(disabled()).toBe(true)
})
it('导航环境不符不可取规则，全部候选不可用时无写入口', async () => {
  await mount([editable()], { nav: 'other' })
  await screen.findAllByText(L.readonly)
  expect(
    !requested() &&
      !screen.queryByRole('button', { name: '保存模板' }) &&
      screen.queryByLabelText(L.url) === null,
  ).toBe(true)
})
it('不完整的规则不能暴露旧地址或允许编辑', async () => {
  await mount([editable()], { rules: () => page([foreign, { ...nested, hasCredentials: false }]) })
  await screen.findByText(L.invalidRule)
  expect(disabled() && screen.queryByLabelText(L.url) === null).toBe(true)
})
it('带认证的地址粘贴被拦截，不在提示或提交中回显', async () => {
  const v = marker()
  await mount([editable()])
  await ready()
  change(L.url, target + '?token=' + v)
  await screen.findByText(L.protected)
  expect((await ready()).value === target && !document.body.innerHTML.includes(v)).toBe(true)
  await save()
  await click('确认保存')
  await sentOne()
  expect(!JSON.stringify(sent).includes(v)).toBe(true)
})
it('表格 JSON 改 GET 须确认，取消无损，确认不遗留请求体', async () => {
  const bodyFields = [{ key: 'enabled', type: 'boolean' as const, value: false }]
  await mount([editable({ ...valid(), bodyFormat: 'json', bodyFields })])
  await ready()
  const get = async () => {
    fireEvent.mouseDown(screen.getByLabelText(L.method))
    fireEvent.click(await screen.findByTitle('GET'))
    await screen.findByText(L.bodyClear)
  }
  await get()
  await click(L.keep)
  expect(screen.getByLabelText('请求体字段 1 值').getAttribute('aria-checked')).toBe('false')
  await get()
  await click(L.confirm)
  await waitFor(() => expect(screen.queryByLabelText('请求体字段 1 值') === null).toBe(true))
  await save()
  await click('确认保存')
  await sentOne()
  const c = requestData(sent[0][0])
  expect(
    c?.apiType === 'GET' && c.bodyFormat === 'none' && !('body' in c) && !('bodyFields' in c),
  ).toBe(true)
})
it('完整授权的组件可保留普通引用占位', async () => {
  const old = editable({ ...valid(), apiUrl: target + '/${future}' })
  await mount([old], { component: true, perms: [...permissions, 'deploy.component:write'] })
  await ready()
  await click('保存组件')
  await sentOne()
  expect(requestData(sent[0][0])?.apiUrl === old.config?.apiUrl).toBe(true)
})

it('等长前缀按规则名和编号决定唯一候选，不能手选同路径的另一条', () => {
  const alternate = { ...root, id: 'z', name: 'ZZZ' }
  const first = { ...root, id: 'a', name: 'AAA' }
  const result = scopedRules([alternate, first, { ...first, id: 'b' }], root.appId)
  expect(result.length).toBe(1)
  expect(matchRule(result, target).rule?.id).toBe('a')
})
