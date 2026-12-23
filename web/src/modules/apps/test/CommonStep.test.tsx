import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { StepTypeDescriptor, TemplateStep } from '../api'
import { Component } from '../routes'
import { copyIssue, previewCommon } from '../commonStep/plan'
import { readCommon } from '../commonStep/read'
import L from '../commonStep/messages.json'
import { ConfirmProvider } from '@/kit'

const registry = [
  { type: 'startStep', displayName: '流程控制', inputFields: [] },
  { type: 'common', displayName: '通用模板', inputFields: [] },
  {
    type: 'sleepStep',
    displayName: '延时',
    inputFields: [
      { key: 'seconds', type: 'integer' },
      { key: 'millis', type: 'integer' },
    ],
  },
  {
    type: 'script',
    displayName: '执行脚本',
    available: false,
    unavailableReason: '无通道',
    inputFields: [
      { key: 'scriptId', type: 'string', choice: 'source' },
      { key: 'scriptContent', type: 'string', choice: 'source' },
      { key: 'execUser', type: 'string', required: true },
      { key: 'hosts', type: 'hosts', required: true },
      { key: 'params', type: 'stringMap' },
    ],
  },
] as StepTypeDescriptor[]
const origin = { id: 'z', name: '来源', code: 'z-code', revision: 3 }
const begin = {
  key: 'begin',
  name: '入口',
  type: 'startStep',
  config: { kept: false },
  sourceComponent: origin,
}
const end = { key: 'end', name: '出口', type: 'startStep', dependsOn: ['box'] }
const yaml = `steps:
  - stepType: startStep
    stepName: 检查
    key: inspect
    disable: false
  - stepType: sleepStep
    stepName: 延时
    dependsOn: [inspect]
    key: last
    timeOut: "90"
    sleepSecond: 3
    millis: 0
`
const wrapper = (raw = yaml): TemplateStep => ({
  name: '原步骤',
  type: 'common',
  key: 'box',
  dependsOn: ['begin'],
  disable: false,
  policy: {},
  config: { yamlString: raw, hostInfos: '[{"hostName":"default","ip":"default"}]' },
})
const steps = [begin, wrapper(), end]
const child = { stepType: 'startStep', stepName: '控制' }
const params = [{ key: 'nodes', type: 'host' }]
const plan = (raw: unknown[], changes: Partial<TemplateStep> = {}) =>
  previewCommon(
    [begin, { ...wrapper(JSON.stringify({ steps: raw })), ...changes }, end],
    1,
    registry,
    params,
  )

it('单文档 YAML 按顺序展开，保留来源、显式策略、零值和前后依赖，不变更输入', () => {
  const before = structuredClone(steps)
  const { next, affected } = previewCommon(steps, 1, registry, [])
  expect(steps).toEqual(before)
  expect(next).toEqual([
    begin,
    {
      type: 'startStep',
      name: '检查',
      key: 'inspect',
      dependsOn: ['begin'],
      disable: false,
      config: {},
      policy: {},
    },
    {
      type: 'sleepStep',
      name: '延时',
      key: 'last',
      dependsOn: ['inspect'],
      disable: false,
      policy: { timeoutSeconds: 90 },
      config: { seconds: 3, millis: 0 },
    },
    { ...end, dependsOn: ['last'] },
  ])
  expect(affected).toEqual(['出口'])
})

it('旧 JSON 子步骤缺键及外层后序缺键时固定原始引用、来源和元数据', () => {
  const kids = [
    { ...child, sourceComponent: origin, disable: true, stepId: 'keep' },
    { ...child, stepName: '第二' },
  ]
  const input = [
    begin,
    wrapper(JSON.stringify({ steps: kids })),
    { ...end, key: '' },
    { ...end, key: 'tail', dependsOn: ['step-3'] },
  ]
  const result = previewCommon(input, 1, registry, [])
  expect(result.next?.map((s) => s.key)).toEqual(['begin', 'box-1', 'box', 'step-3', 'tail'])
  expect(result.next?.[1]).toMatchObject({
    sourceComponent: origin,
    stepId: 'keep',
    disable: true,
    dependsOn: ['begin'],
  })
  expect(result.next?.[4].dependsOn).toEqual(['step-3'])
})

it('保留脚本参数、带下标的主机参数和账号，环境条件不足仅提示', () => {
  const one = {
    stepName: '登记',
    stepType: 'script',
    scriptId: 'script-1',
    hostInfos: '${nodes[1,0]}',
    executeUser: 'qa',
    params: { count: '05' },
  }
  const result = plan([one])
  expect(result.rows[0].warning).toBe('无通道')
  expect(result.next?.[1].config).toEqual({
    scriptId: 'script-1',
    hosts: '${nodes[1,0]}',
    execUser: 'qa',
    params: { count: '05' },
  })
  expect(plan([{ ...one, hosts: ['a'] }]).next).toBeUndefined()
  expect(plan([{ ...one, hostInfos: '${other}' }]).next).toBeUndefined()
})

it('所有失败逐条保留位置，不能部分接收或回显原凭据', () => {
  const result = plan([
    child,
    null,
    'x',
    { stepType: 'installMinion', stepName: '主机', pwd: 'hidden-value' },
    { stepType: 'sleepStep', stepName: '等待', startAmId: 'src', startName: 'go' },
    { ...child, key: 'begin' },
    { stepType: 'app', stepName: '引用' },
    { ...child, stepName: '带扩展', extra: false },
  ])
  expect(result.next).toBeUndefined()
  expect(result.rows.map((row) => row.issues[0])).toEqual([
    undefined,
    L.invalid,
    L.invalid,
    L.unsafe,
    L.wait,
    L.key,
    L.unsupported,
    L.extensions,
  ])
  expect(JSON.stringify(result)).not.toContain('hidden-value')
})

it.each([
  [''],
  ['steps: []'],
  ['steps: {name: 1}'],
  ['steps: [ {xxx '],
  ['steps: []\n---\nsteps: []'],
  ['steps:\n- &base {stepName: a, stepType: startStep}\n- *base'],
  ['steps: [{stepType: startStep, stepName: x, stepName: z}]'],
  ['{"steps":[{"stepName":"x","stepType":"startStep","stepId":9007199254740993}]}'],
  ['{"steps":[{"stepName":"x","stepType":"startStep","__proto__":{"x":true}}]}'],
  [yaml + 'extra: kept\n'],
  [yaml + '#'.repeat(20000)],
  [JSON.stringify({ steps: Array(51).fill(child) })],
])('非法、重复、不确定或超限文档拒绝转换 %#', (raw) => {
  const result = previewCommon([begin, wrapper(raw)], 1, registry, [])
  expect(result.next).toBeUndefined()
  expect(result.problems.length || result.rows.some((row) => row.issues.length)).toBeTruthy()
})

it('支持单引号与双引号、注释、嵌套字符串字典和多行正文', () => {
  const r = readCommon(
    "steps:\n - stepName: 'it''s' # test\n   params: {a: \"01\"}\n   script: |-\n     one\n     two\n",
  )
  expect(r.items[0].value).toEqual({ stepName: "it's", params: { a: '01' }, script: 'one\ntwo' })
})

it.each([
  { sourceComponent: origin },
  { policy: { timeoutSeconds: 30 } },
  { disable: true },
  { dependsOn: ['missing'] },
  { config: { yamlString: yaml, unknown: 'must-keep' } },
  { config: { yamlString: yaml, hostInfos: '${nodes}' } },
])('不能无损保留的外层信息阻断 %#', (props) => {
  expect(plan([child], props).next).toBeUndefined()
})

it.each([
  [{ ...child, dependsOn: ['last'] }],
  [{ ...child, key: 'end' }],
  [{ ...child, key: ' ' }],
  [{ ...child, stepType: 'sleepStep', seconds: -1 }],
  [{ ...child, stepType: 'common', yamlString: yaml }],
  [{ ...child, policy: { unknown: 1 } }],
  [{ ...child, timeOut: '10', policy: { timeoutSeconds: 30 } }],
  [{ ...child, type: 'script' }],
  [{ ...child, dependsOn: ['begin', 'begin'] }],
  [{ ...child, stepType: 'sendAPI' }],
  [{ ...child, stepType: 'updateConfig' }],
])('无法表达的子步骤不写入 %#', (row) => {
  const result = plan([row])
  expect(result.next).toBeUndefined()
  expect(result.rows[0].issues.length).toBeGreaterThan(0)
})

it('分支不能绕过尾节点、旧输出引用不改写', () => {
  const result = plan([
    { ...child, key: 'a' },
    { ...child, key: 'b', stepName: '分支' },
    { ...child, key: 'c', stepName: '尾', dependsOn: ['a'] },
  ])
  expect(result.rows[1].issues).toContain(L.branch)
  const refs = [begin, wrapper(), { ...end, config: { rule: '${box.value}' } }]
  expect(previewCommon(refs, 1, registry, []).problems).toContain(L.reference)
  expect(previewCommon(steps, 1, undefined, []).next).toBeUndefined()
  expect(
    previewCommon(
      steps,
      1,
      registry.map((d) => ({ ...d, deprecated: true })),
      [],
    ).next,
  ).toBeUndefined()
})

const root = '/api/v1/environments/a/deploy'
const writes: { path: string; body: { name: string; steps: TemplateStep[] } }[] = []
function mount(
  options: {
    perms?: string[]
    raw?: string
    source?: boolean
    create?: boolean
    types?: StepTypeDescriptor[]
  } = {},
) {
  const tpl = {
    id: 't',
    name: '测试旧件',
    version: '1.0.0',
    readOnly: !!options.source,
    parameters: [],
    steps: [begin, wrapper(options.raw), end],
  }
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'a', name: '甲区' }])
  client.setQueryData(authKeys.navigation('a'), {
    environmentId: 'a',
    permissions: options.perms ?? ['deploy.template:write', 'deploy.template:read'],
  })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const path = new URL(input, 'http://localhost').pathname
    if (init.method === 'POST' || init.method === 'PUT') {
      const body = JSON.parse(String(init.body))
      writes.push({ path, body })
      return Response.json({ ...body, id: 'newcopy' }, { status: 201 })
    }
    if (path === root + '/step-types') return Response.json({ items: options.types ?? registry })
    if (path === root + '/templates/t') return Response.json(tpl)
    if (path === root + '/templates/newcopy')
      return Response.json({ ...writes[0].body, id: 'newcopy' })
    return Response.json({ items: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    { initialEntries: ['/console/env/a/apps/templates/' + (options.create ? 'new' : 't/edit')] },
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
  return { router, client }
}

const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
async function panel() {
  await screen.findByDisplayValue('测试旧件')
  fireEvent.click(screen.getByRole('tab', { name: /部署步骤/ }))
  fireEvent.click(await screen.findByText('原步骤'))
  await screen.findByText(L.original)
}
beforeEach(() => {
  writes.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('预览和取消不动原步骤，确认只改草稿，命名后单独创建副本', async () => {
  const { router } = mount()
  await panel()
  expect(screen.getByRole<HTMLButtonElement>('button', { name: '保存模板' }).disabled).toBe(true)
  await click(L.preview)
  const preview = within(await screen.findByRole('dialog'))
  expect(preview.getByText(/后续依赖改为/)).toBeTruthy()
  fireEvent.click(preview.getByRole('button', { name: '取消' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes).toHaveLength(0)
  await click(L.preview)
  await click(L.accept)
  expect(screen.queryByText(L.preview)).toBeNull()
  expect(writes).toHaveLength(0)
  await click(L.copy)
  const dialog = within(screen.getByRole('dialog'))
  const submit = dialog.getByRole('button', { name: L.copy })
  fireEvent.change(dialog.getByLabelText(L.copyName), { target: { value: '测试旧件' } })
  fireEvent.click(submit)
  await screen.findByText(L.distinct)
  expect(writes).toHaveLength(0)
  fireEvent.change(dialog.getByLabelText(L.copyName), { target: { value: '新副本' } })
  fireEvent.click(submit)
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(writes[0]).toMatchObject({
    path: root + '/templates',
    body: { name: '新副本', steps: previewCommon(steps, 1, registry, []).next },
  })
  await waitFor(() => expect(router.state.location.pathname).toContain('newcopy/edit'))
})

it('不能转换的子步骤保留逐项错误并隐藏敏感值', async () => {
  mount({
    raw: JSON.stringify({
      steps: [child, { ...child, accessToken: 'private-marker' }, { ...child, stepType: 'app' }],
    }),
  })
  await panel()
  await click(L.preview)
  const d = within(screen.getByRole('dialog'))
  expect(d.getByText(/子步骤 2/)).toBeTruthy()
  expect(d.getByText(/子步骤 3/)).toBeTruthy()
  expect(d.queryByText(L.accept)).toBeNull()
  expect(document.body.textContent).not.toContain('private-marker')
  expect(writes).toHaveLength(0)
})

it.each([{ perms: ['deploy.template:read'] }, { source: true }])(
  '只读或版本归属仅展示 %#',
  async (options) => {
    mount(options)
    await panel()
    expect(screen.queryByText(L.preview)).toBeNull()
    expect(screen.queryByText('保存模板')).toBeNull()
    expect(screen.queryByText('另存为')).toBeNull()
    expect(writes).toHaveLength(0)
  },
)

it('即使类型接口错误地提供 common，新建步骤库仍不可选', async () => {
  mount({ create: true })
  fireEvent.click(await screen.findByRole('tab', { name: /部署步骤/ }))
  await click('添加步骤')
  await screen.findByText('流程控制')
  expect(screen.queryByText(L.title)).toBeNull()
})

it('步骤库里多个类型卡在同一原因时只在顶上说一次，各项只标待配置', async () => {
  const off = (d: StepTypeDescriptor) => ({
    ...d,
    available: false,
    unavailableReason: '没有在线节点',
  })
  mount({ create: true, types: [off(registry[0]), off(registry[2])] })
  fireEvent.click(await screen.findByRole('tab', { name: /部署步骤/ }))
  await click('添加步骤')
  await screen.findByText('流程控制')
  expect(screen.getAllByText(/没有在线节点/)).toHaveLength(1)
  expect(screen.getAllByText('待配置')).toHaveLength(2)
})

it('模板有两组时首组仅展开本组，重复确认不得吞掉另一组', () => {
  const other = {
    ...wrapper(JSON.stringify({ steps: [{ ...child, stepName: '新控制' }] })),
    name: '第二组',
    key: 'other',
    dependsOn: ['box'],
  }
  const input: TemplateStep[] = [begin, wrapper(), other, { ...end, dependsOn: ['other'] }]
  const first = previewCommon(input, 1, registry, []).next!
  expect(first[3]).toEqual({ ...other, dependsOn: ['last'] })
  expect(first[3].config).toBe(other.config)
  const second = previewCommon(first, 3, registry, []).next!
  expect(second.map((x) => x.key)).toEqual(['begin', 'inspect', 'last', 'other', 'end'])
  expect(second[3].dependsOn).toEqual(['last'])
  expect(input[2].dependsOn).toEqual(['box'])
})

it('预览后删参数、改来源、缺前置、登记类型撤下都不能继续保存副本', () => {
  const item = { ...begin, config: { hosts: '${nodes}' }, type: 'script' }
  expect(copyIssue([item], registry, params)).toBeUndefined()
  expect(copyIssue([item], registry, [])).toBe(L.missingReference)
  expect(
    copyIssue([{ ...item, sourceComponent: { ...origin, revision: -1 } }], registry, params),
  ).toBe(L.extensions)
  expect(copyIssue([end], registry, [])).toBe(L.dependency)
  expect(copyIssue([begin], [], [])).toBe(L.notReady)
})

it('预览期间撤权后关闭确认入口，无写入', async () => {
  const { client } = mount()
  await panel()
  await click(L.preview)
  await screen.findByText(L.accept)
  client.setQueryData(authKeys.navigation('a'), {
    environmentId: 'a',
    permissions: ['deploy.template:read'],
  })
  await waitFor(() => expect(screen.queryByText(L.accept)).toBeNull())
  expect(screen.queryByText(L.preview)).toBeNull()
  expect(writes).toHaveLength(0)
})

it('生成的子步骤键不得挤占后续原有标识，重复启动名逐项定位', () => {
  const collision = plan([{ ...child, key: 'end' }])
  expect(collision.rows[0].issues).toContain(L.key)
  expect(plan([{ ...child, stepName: begin.name }]).rows[0].issues).toContain(L.startConflict)
})

it('合法分支汇合后保留两条前置边，已有父引用只映射到尾步骤', () => {
  const result = plan(
    ['a', 'b', 'c', 'd'].map((key, i) => ({
      ...child,
      key,
      stepName: key,
      dependsOn: [[], ['a'], ['a'], ['b', 'c']][i],
    })),
  )
  expect(result.next?.map((s) => s.dependsOn)).toEqual([
    undefined,
    ['begin'],
    ['a'],
    ['a'],
    ['b', 'c'],
    ['d'],
  ])
})
