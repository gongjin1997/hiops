import { useState } from 'react'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import * as sizing from '@/lib/compat/useElementWidth'
import { envKeys } from '@/lib/env'
import type {
  RegisteredScriptOption,
  StepInputField,
  StepTypeDescriptor,
  TemplateStep,
} from '../api'
import { StepOrchestrator } from '../sections/StepOrchestrator'
import {
  changed,
  configKey,
  declaredFields,
  fieldPath,
  isApproved,
  remainingIssues,
  replaceFile,
  replaceSql,
  required,
  scriptConfig,
  type Config,
} from '../stepInputs'
import { ConfirmProvider } from '@/kit'

const field = (key: string, type = 'string', choice?: string): StepInputField => ({
  key,
  type,
  required: false,
  choice,
})
const source = (key: string) => field(key, 'string', 'source')
const connection = { ...field('connectionRef'), required: true }
const version = { ...field('sqlVersion'), requiredFor: ['sqlFile', 'kittingFile'] }
const database = [
  connection,
  source('sqlContent'),
  source('sqlFile'),
  source('kittingFile'),
  version,
  field('forceExecute', 'boolean'),
  field('replace', 'replacements'),
  field('lockTimeoutSeconds', 'integer'),
  field('statementTimeoutSeconds', 'integer'),
]
function descriptor(type: string, inputFields?: StepInputField[]): StepTypeDescriptor {
  return { type, displayName: type, targetsHosts: false, category: 'database', inputFields }
}
const ref = { code: 'db', name: '来源', id: 'source', revision: 4 }
const sql = {
  connectionRef: 'prior',
  sqlFile: 'a.sql',
  sqlVersion: 'v3',
  forceExecute: true,
  replace: [{ key: 'k', value: 'v' }],
  lockTimeoutSeconds: 0,
  statementTimeoutSeconds: 11,
}
const step = (config: Config, type = 'sqlTool'): TemplateStep => ({
  key: 'a',
  name: '一',
  type,
  config,
})
const requests: URL[] = []
const reply = (items: unknown[], nextCursor?: string) => Response.json({ items, nextCursor })
function mount(
  initial: TemplateStep,
  library = [descriptor('sqlTool', database)],
  readOnly = false,
  permitted = true,
  following: TemplateStep[] = [],
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(envKeys.list, [{ id: 'main', appId: 'app' }])
  client.setQueryData(authKeys.navigation('main'), {
    permissions: ['deploy.template:read', ...(permitted ? ['delivery.project:read'] : [])],
  })
  vi.stubGlobal('fetch', async (input: string) => {
    const url = new URL(input, 'http://local')
    requests.push(url)
    if (url.pathname.endsWith('/step-types')) return reply(library)
    if (url.pathname.endsWith('/database-connections/candidates'))
      return url.searchParams.get('cursor')
        ? reply([{ id: 'record-id', name: 'another' }])
        : reply([{ id: 'prior', name: 'prior' }], 'next')
    if (url.pathname.endsWith('/product-versions/candidates'))
      return reply([{ id: 'p', product: 'product', version: 'v1', name: '' }])
    if (url.pathname.endsWith('/p/files'))
      return reply([
        { id: 'bad', relPath: 'bad', sha256: '', disabled: true },
        { id: 'qa/ok', relPath: 'qa/ok', sha256: 'a'.repeat(64), sizeBytes: 0 },
      ])
    return reply([])
  })
  let result = [initial, ...following]
  function Editor() {
    const [current, setCurrent] = useState([initial, ...following])
    return (
      <StepOrchestrator
        env="main"
        steps={current}
        readOnly={readOnly}
        onChange={(steps) => {
          result = steps
          setCurrent(steps)
        }}
      />
    )
  }
  render(
    <MemoryRouter>
      <TestShell>
        <QueryClientProvider client={client}>
          <ConfirmProvider>
            <Editor />
          </ConfirmProvider>
        </QueryClientProvider>
      </TestShell>
    </MemoryRouter>,
  )
  return (index = 0) => result[index]
}

const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const change = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } })
beforeEach(() => {
  requests.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('步骤编辑区按实际宽度换行，窄抽屉与手机共用一栏且保留选择', async () => {
  const width = vi.spyOn(sizing, 'useElementWidth').mockReturnValue(354)
  mount(step(sql), undefined, false, true, [{ ...step(sql), key: 'b', name: '第二步' }])
  const select = await screen.findByRole('button', { name: /第二步/ })
  expect(select.closest('[data-stacked]')).toBeTruthy()
  width.mockReturnValue(1060)
  fireEvent.click(select)
  expect(select.closest('[data-stacked]')).toBeNull()
  expect(select.getAttribute('aria-pressed')).toBe('true')
  expect((screen.getByLabelText('步骤名称') as HTMLInputElement).value).toBe('第二步')
})

it('删除前面的步骤时保留当前编辑对象，行内按钮可独立使用键盘', async () => {
  mount(step(sql), undefined, false, true, [
    { ...step(sql), key: 'b', name: '第二步' },
    { ...step(sql), key: 'c', name: '第三步' },
  ])
  fireEvent.click(await screen.findByRole('button', { name: /第二步/ }))
  const remove = screen.getAllByRole('button', { name: '移除' })[0]!
  expect(fireEvent.keyDown(remove, { key: 'Enter' })).toBe(true)
  expect(remove.parentElement?.closest('[role=button],button')).toBeNull()
  fireEvent.click(remove)
  expect((screen.getByLabelText('步骤名称') as HTMLInputElement).value).toBe('第二步')
  expect(screen.getByRole('button', { name: /第二步/ }).getAttribute('aria-pressed')).toBe('true')
})

it('调整步骤顺序时固定原位置标识，依赖不会改指另一条命令', async () => {
  const source = { ...step(sql), key: '', name: '建表' }
  const other = { ...step(sql), key: '', name: '读配置' }
  const dependent = { ...step(sql), key: 'last', name: '写数据', dependsOn: ['step-1'] }
  const read = mount(source, undefined, false, true, [other, dependent])
  const buttons = (name: string) => screen.getAllByRole('button', { name }) as HTMLButtonElement[]
  await screen.findByText('写数据')
  expect(buttons('移除')[0].disabled).toBe(true)
  fireEvent.click(buttons('下移')[0])
  expect(read(0)).toMatchObject({ key: 'step-2', name: '读配置' })
  expect(read(1)).toMatchObject({ key: 'step-1', name: '建表' })
  expect(read(2).dependsOn).toEqual(['step-1'])
  expect(buttons('移除')[0].disabled).toBe(false)
  expect(buttons('移除')[1].disabled).toBe(true)
  expect(buttons('下移')[1].disabled).toBe(true)
  expect((screen.getByLabelText('步骤标识') as HTMLInputElement).value).toBe('step-1')
  expect(source.key).toBe('')
  expect(other.key).toBe('')
})

it('在中间插入步骤时保持原依赖，并避开已占用的标识', async () => {
  const read = mount({ ...step(sql), key: 'step-4', name: '检查连接' }, undefined, false, true, [
    { ...step(sql), key: '', name: '建表' },
    { ...step(sql), key: '', name: '写入', dependsOn: ['step-2'] },
  ])
  fireEvent.click(await screen.findByRole('button', { name: /检查连接/ }))
  await click('添加步骤')
  fireEvent.click(await screen.findByRole('menuitem', { name: 'sqlTool' }))
  expect(read().key).toBe('step-4')
  expect(read(1)).toMatchObject({ key: 'step-5', type: 'sqlTool' })
  expect(read(2)).toMatchObject({ name: '建表', key: 'step-2' })
  expect(read(3)).toMatchObject({ name: '写入', key: 'step-3', dependsOn: ['step-2'] })
})

it('删除前面的步骤时保留后续隐式标识，包括停用项', async () => {
  const read = mount(step(sql), undefined, false, true, [
    { ...step(sql), key: '', name: '备用', disable: true },
    { ...step(sql), key: '', name: '写入', dependsOn: ['step-2'] },
  ])
  await screen.findByText('备用')
  fireEvent.click(screen.getAllByRole('button', { name: '移除' })[0])
  expect(read()).toMatchObject({ name: '备用', key: 'step-2', disable: true })
  expect(read(1)).toMatchObject({ name: '写入', key: 'step-3', dependsOn: ['step-2'] })
  expect((screen.getAllByRole('button', { name: '移除' })[0] as HTMLButtonElement).disabled).toBe(
    true,
  )
})

it('已被引用的前置步骤不可移除或移到引用者之后，解除依赖后恢复编辑', async () => {
  mount(step(sql), undefined, false, true, [
    { ...step(sql), key: 'b', name: '引用者', dependsOn: ['a'] },
    { ...step(sql), key: 'c', name: '不相关' },
  ])
  const buttons = (name: string) => screen.getAllByRole('button', { name }) as HTMLButtonElement[]
  await screen.findByText('引用者')
  expect(buttons('移除')[0].disabled).toBe(true)
  expect(buttons('上移')[1].disabled).toBe(true)
  expect(buttons('下移')[0].disabled).toBe(true)
  expect(buttons('下移')[1].disabled).toBe(false)
  fireEvent.click(buttons('移除')[1])
  expect(buttons('移除')[0].disabled).toBe(false)
  expect(buttons('下移')[0].disabled).toBe(false)
})

it('精确登记，未实现、停用、内部或无声明的类型不猜测字段', () => {
  for (const name of [
    'runSql',
    'dispatchFile',
    'sendAPI',
    'updateConfig',
    'sendArtifact',
    'serviceCheck',
  ]) {
    expect(declaredFields(descriptor(name, database))).toBeUndefined()
  }
  expect(
    declaredFields({ ...descriptor('script', [source('scriptId')]), deprecated: true }),
  ).toBeUndefined()
  expect(declaredFields(descriptor('containerDeploy'))).toBeUndefined()
  expect(declaredFields(descriptor('startStep', []))).toEqual([])
  expect(declaredFields({ ...descriptor('sqlTool', database), available: false })).toEqual(database)
  expect(required(version, { sqlContent: 'select 1' })).toBe(false)
  expect(required(version, { kittingFile: 'kit' })).toBe(true)
})

it('只接受已审核且摘要可用的真实登记', () => {
  const record = { id: 'a', name: '', scriptName: 'A', status: 'approved', sha256: '1'.repeat(64) }
  expect(isApproved(record)).toBe(true)
  for (const patch of [
    { status: undefined },
    { status: 'pending' },
    { digestMismatch: true },
    { sha256: '' },
    { scriptName: '' },
  ]) {
    expect(isApproved({ ...record, ...patch })).toBe(false)
  }
})

it('改选脚本只写一份账号、保留参数与扩展，改正文解绑原摘要', () => {
  const old = {
    script: 'prior',
    scriptContent: 'body',
    scriptName: 'old',
    scriptType: 'shell',
    scriptId: 'a',
    scriptDigest: 'sha',
    executeUser: 'old-user',
    hostInfos: '${nodes[1,0]}',
    params: { arg: 'false' },
    extra: false,
  }
  const next = scriptConfig(old, { id: 'b', executeUser: 'svc' } as RegisteredScriptOption)
  expect(next).toEqual({
    scriptId: 'b',
    execUser: 'svc',
    hostInfos: old.hostInfos,
    params: old.params,
    extra: false,
  })
  expect(scriptConfig(old)).not.toHaveProperty('scriptDigest')
  expect(old.scriptId).toBe('a')
})

it('换仓库文件时清掉旧路径别名和内联正文，未碰字段逐项保留', () => {
  const old = {
    path: '/tmp/old',
    content: 'old',
    hosts: ['b', 'a'],
    execUser: 'svc',
    user: 'app',
    group: 'ops',
    mode: 416,
    extra: false,
  }
  expect(replaceFile(old, { id: 'new', sha256: 'a'.repeat(64) })).toEqual({
    repositoryFileId: 'new',
    repositoryFileSha256: 'a'.repeat(64),
    targetPath: old.path,
    hosts: old.hosts,
    execUser: 'svc',
    user: 'app',
    group: 'ops',
    mode: 416,
    extra: false,
  })
  expect(configKey('targetPath', old)).toBe('path')
  expect(configKey('hosts', { hostInfos: 'old' })).toBe('hostInfos')
  expect(changed(old, 'mode', 0).mode).toBe(0)
})

it('SQL 文件改选重置版本及强制执行，正文移除两类文件与选项', () => {
  const f = replaceSql(sql, 'kittingFile', 'new')
  expect(f).not.toHaveProperty('sqlVersion')
  expect(f).not.toHaveProperty('sqlFile')
  expect(f.forceExecute).toBe(false)
  expect(replaceSql(f, 'sqlContent', 'select 1')).toEqual({
    connectionRef: 'prior',
    sqlContent: 'select 1',
    replace: sql.replace,
    lockTimeoutSeconds: 0,
    statementTimeoutSeconds: 11,
  })
})

it('错误识别平铺、嵌套及行号，改单元格不清另一格，移位不串行', () => {
  expect(fieldPath('config.repositoryFileId')).toBe('file-source')
  expect(fieldPath('hostInfos')).toBe('hosts')
  expect(fieldPath('config.scriptParams[1].value')).toBe('params[1].value')
  const prior = step(sql)
  const errors = ['key', 'value'].map((k) => ({
    field: 'steps[0].config.replace[0].' + k,
    message: k,
  }))
  const next = step({ ...sql, replace: [{ key: 'other', value: 'v' }] })
  expect(remainingIssues(errors, [prior], [next])).toEqual([errors[1]])
  expect(remainingIssues(errors, [prior], [next, prior])[0].field).toBe(
    'steps[1].config.replace[0].key',
  )
  expect(remainingIssues(errors, [prior], [])).toEqual([])
})

it('普通 SQL 只按声明渲染登记名称，无检查目标或隐藏来源', async () => {
  const get = mount(step({}), [descriptor('sqlTool', [connection])])
  fireEvent.mouseDown(await screen.findByLabelText('数据库连接'))
  await click('加载更多')
  fireEvent.click(await screen.findByTitle('another'))
  expect(get().config).toEqual({ connectionRef: 'another' })
  expect(requests.some((u) => u.searchParams.get('cursor') === 'next')).toBe(true)
  expect(requests.some((u) => u.pathname.endsWith('/database-connections'))).toBe(false)
  for (const name of ['检查目标', '更换来源', '脚本版本号'])
    expect(screen.queryByText(name)).toBeNull()
})

it('旧 target 不在打开时丢弃，确认重选后才消除，不触碰未知旧值和来源', async () => {
  const old = { ...step({ ...sql, target: 'old', other: false }), sourceComponent: ref }
  const get = mount(old)
  fireEvent.mouseDown(await screen.findByLabelText('数据库连接'))
  await click('加载更多')
  fireEvent.click(await screen.findByTitle('another'))
  await screen.findByRole('dialog')
  expect(get()).toEqual(old)
  await click('确认更换')
  await waitFor(() =>
    expect(get()).toEqual({ ...old, config: { ...sql, connectionRef: 'another', other: false } }),
  )
})

it('只读模板不显示来源切换或写入，也不预取连接详情', async () => {
  const get = mount(step(sql), undefined, true)
  expect((await screen.findByLabelText('数据库连接')).hasAttribute('disabled')).toBe(true)
  expect(screen.queryByText('更换来源')).toBeNull()
  expect(requests.some((r) => r.pathname.includes('database-connections'))).toBe(false)
  expect(get().config).toEqual(sql)
})

it('选择齐套候选只保存相对路径，缺摘要禁选，0 字节可见', async () => {
  const get = mount(step(sql))
  await click('更换来源')
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(dialog.getByText('齐套文件'))
  fireEvent.mouseDown(await dialog.findByLabelText('产品版本'))
  fireEvent.click(await screen.findByTitle('product · v1'))
  await dialog.findByText('0 字节')
  const buttons = dialog.getAllByRole('button', { name: '选择' })
  expect(buttons[0].hasAttribute('disabled')).toBe(true)
  fireEvent.click(buttons[1])
  expect(get().config).toEqual(sql)
  await click('确认更换')
  expect(get().config).toEqual(replaceSql(sql, 'kittingFile', 'qa/ok'))
})

it('无产品读取权限时不发候选请求，取消保留原值', async () => {
  const get = mount(step(sql), undefined, false, false)
  await click('更换来源')
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(dialog.getByText('齐套文件'))
  await dialog.findByText('缺少本环境产品版本读取权限。')
  await click('取消')
  expect(get().config).toEqual(sql)
  expect(requests.some((r) => r.pathname.includes('product-versions'))).toBe(false)
})

it('登记延时后按秒数与毫秒录入，保留 sleepSecond 别名', async () => {
  const get = mount(step({ sleepSecond: 1, ext: false }, 'sleepStep'), [
    descriptor('sleepStep', [field('seconds', 'integer'), field('millis', 'integer')]),
  ])
  await screen.findByLabelText('等待秒数')
  change('等待秒数', '2')
  change('附加毫秒', '100')
  expect(get().config).toEqual({ sleepSecond: 2, millis: 100, ext: false })
  expect(screen.queryByText('执行命令或动作')).toBeNull()
})

it('按 #120 容器声明只渲染七个字段，不丢掉旧环境、数字 0 和扩展 false', async () => {
  const get = mount(step({ envId: 'main', replicas: 0, hidden: false }, 'containerDeploy'), [
    descriptor('containerDeploy', [
      { ...field('serviceName'), required: true },
      { ...field('manifestRevisionId'), required: true },
      field('namespace'),
      field('replicas', 'integer'),
      field('spec', 'stringMap'),
      field('registryHost'),
      field('rolloutTimeoutSeconds', 'integer'),
    ]),
  ])
  await screen.findByLabelText('服务名称')
  change('服务名称', 'orders')
  change('清单修订', 'rev')
  await click('调整键值')
  await click('添加一行')
  change('资源限制 1 键', 'cpu')
  change('资源限制 1 值', '500m')
  await click('保存')
  expect(get().config).toEqual({
    envId: 'main',
    hidden: false,
    replicas: 0,
    serviceName: 'orders',
    manifestRevisionId: 'rev',
    spec: { cpu: '500m' },
  })
  expect(screen.queryByText('hidden')).toBeNull()
})

it('原版的延时没有 inputFields 时不注入占位命令或主机，原数据只读', async () => {
  const old = step({ sleepSecond: 20, readonlyNote: false }, 'sleepStep')
  const get = mount(old, [descriptor('sleepStep')])
  await screen.findByText('此步骤没有可用的字段声明，已保留原值。')
  expect(screen.getByLabelText('步骤名称').hasAttribute('disabled')).toBe(true)
  expect(screen.queryByText('执行命令或动作')).toBeNull()
  expect(screen.queryByText('目标主机')).toBeNull()
  expect(get()).toEqual(old)
})

it('普通分发把八进制转为整数，旧内联目标不增加第二个路径', async () => {
  const get = mount(
    step({ path: '/tmp/old', content: 'old', execUser: 'svc', user: 'app', mode: 416 }, 'sendFile'),
    [
      descriptor('sendFile', [
        source('repositoryFileId'),
        field('targetPath'),
        field('mode', 'integer'),
      ]),
    ],
  )
  await screen.findByDisplayValue('0640')
  change('目标路径', '/tmp/new')
  change('文件权限（八进制）', '0600')
  change('文件权限（八进制）', '0890')
  expect(screen.getByRole('alert').textContent).toContain('八进制')
  expect(get().config).toEqual({
    path: '/tmp/new',
    content: 'old',
    execUser: 'svc',
    user: 'app',
    mode: 384,
  })
})

it('普通 SQL 文件换直接正文只提交正文和连接配置，取消不动草稿', async () => {
  const get = mount(step(sql))
  await click('更换来源')
  let dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(dialog.getByText('直接编写'))
  change('SQL 正文', 'SELECT 1')
  await click('取消')
  expect(get().config).toEqual(sql)
  await click('更换来源')
  dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(dialog.getByText('直接编写'))
  change('SQL 正文', 'SELECT 2')
  await click('确认更换')
  expect(get().config).toEqual(replaceSql(sql, 'sqlContent', 'SELECT 2'))
  expect(screen.queryByText('脚本版本号')).toBeNull()
  expect(screen.queryByText('强制执行')).toBeNull()
})

it.each([
  '/console/admin/environments/main/database-connections',
  '/console/admin/environments/other/database-connections',
  '/console/admin/environments/main/k8s',
  'https://example.invalid/',
])('SQL 保存要求与同环境登记入口 %s', async (fixPath) => {
  const get = mount(step(sql), [
    {
      ...descriptor('sqlTool', database),
      available: false,
      fixPath,
      unavailableReason: '本环境尚未登记数据库连接',
    },
  ])
  await screen.findByText(/保存前请先在当前环境登记数据库连接/)
  expect(document.body.textContent).not.toContain('可以先编排、保存模板')
  const link = screen.queryByRole('link', { name: '去配置' })
  const target = '/console/admin/environments/main/database-connections'
  expect(link?.getAttribute('href')).toBe(fixPath === target ? target : undefined)
  expect(get().config).toEqual(sql)
})

it('缺环境声明时保留旧 SQL 原值，不猜停用或登记入口', async () => {
  const get = mount(step(sql), [])
  await screen.findByText('此步骤没有可用的字段声明，已保留原值。')
  expect(screen.queryByRole('link', { name: '去配置' })).toBeNull()
  expect(screen.queryByText(/此步骤类型已停用/)).toBeNull()
  expect(get().config).toEqual(sql)
})

it('P-12：主机步骤可设每批主机数、最大并发、容忍比例和取消其余主机，其他步骤不显示', async () => {
  const hostType = {
    ...descriptor('script', [field('command')]),
    targetsHosts: true,
    category: 'host',
  }
  const get = mount(step({ command: 'echo' }, 'script'), [hostType])
  // 标签关联到输入框（点标签就聚焦），说明是字段说明，不是输入框旁边的另一段文字
  const batch = await screen.findByLabelText('每批主机数')
  expect(
    document.querySelector<HTMLLabelElement>('[data-field="policy.batchSize"] label')?.htmlFor,
  ).toBe(batch.id)
  for (const [key, hint] of [
    ['batchSize', '填 0 表示不分批'],
    ['maxConcurrency', '填 0 表示不限'],
    ['failureTolerancePercent', '失败主机占比不超过这个值时继续，默认 0'],
  ]) {
    expect(document.querySelector(`[data-field="policy.${key}"] [id$='-msg']`)?.textContent).toBe(
      hint,
    )
  }
  change('每批主机数', '5')
  change('最大并发主机数', '2')
  change('失败容忍比例（%）', '20')
  fireEvent.click(screen.getByRole('checkbox', { name: '取消其余主机' }))
  expect(get().policy).toMatchObject({
    batchSize: 5,
    maxConcurrency: 2,
    failureTolerancePercent: 20,
    cancelOthersOnFailure: false,
  })
  cleanup()
  mount(step({ sleepSecond: 1 }, 'sleepStep'), [
    descriptor('sleepStep', [field('seconds', 'integer')]),
  ])
  await screen.findByLabelText('等待秒数')
  expect(screen.queryByLabelText('每批主机数')).toBeNull()
})
