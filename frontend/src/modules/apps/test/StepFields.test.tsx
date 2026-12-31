// 步骤属性表单：按服务端步骤库给的字段渲染，报错跟着字段走。来源选择另见 sources/test。
import type { DeployStepType, StepInputField } from '@/api/schema'
import { useState } from 'react'
import { cleanup, fireEvent, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'

import * as sizing from '@/lib/compat/useElementWidth'

import { mountEnv } from '@/testing/env'
import type { TemplateStep } from '../api'
import O from '../hostOperations/messages.json'
import { StepOrchestrator } from '../sections/StepOrchestrator'
import {
  changed,
  fieldPath,
  remainingIssues,
  replaceSql,
  required,
  scriptConfig,
  type Config,
} from '../stepInputs'

const field = (key: string, type = 'string'): StepInputField => ({ key, type, required: false })
const version = { ...field('sqlVersion'), requiredFor: ['sqlFile'] }
const database = [
  { ...field('connectionRef'), required: true },
  field('sqlContent'),
  field('sqlFile'),
  version,
  field('forceExecute', 'boolean'),
  field('replace', 'replacements'),
  field('lockTimeoutSeconds', 'integer'),
]
const descriptor = (type: string, inputFields?: StepInputField[]): DeployStepType => ({
  type,
  displayName: type,
  targetsHosts: false,
  category: 'database',
  available: true,
  inputFields,
})
const sql = {
  connectionRef: 'main',
  sqlFile: 'a.sql',
  sqlVersion: 'v3',
  forceExecute: true,
  replace: [{ key: 'k', value: 'v' }],
  lockTimeoutSeconds: 0,
}
const step = (config: Config, type = 'sqlTool'): TemplateStep => ({
  key: 'a',
  name: '一',
  type,
  config,
})
function mount(
  initial: TemplateStep,
  library: DeployStepType[],
  readOnly = false,
  following: TemplateStep[] = [],
) {
  let result = [initial, ...following]
  function Editor() {
    const [current, setCurrent] = useState(result)
    return (
      <StepOrchestrator
        env="lab"
        steps={current}
        readOnly={readOnly}
        onChange={(next) => {
          result = next
          setCurrent(next)
        }}
      />
    )
  }
  const page = mountEnv({
    page: Editor,
    at: 'apps/x',
    perms: ['deploy.template:read'],
    routes: { '/deploy/step-types': { items: library } },
  })
  return { ...page, step: (index = 0) => result[index] }
}
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const change = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } })

it('选了 SQL 文件才要版本号；清空的字段从步骤里拿掉，0 保留', () => {
  expect(required(version, { sqlContent: 'select 1' })).toBe(false)
  expect(required(version, { sqlFile: 's3://delivery/db/x.sql' })).toBe(true)
  expect(changed({ mode: 416 }, 'mode', 0)).toEqual({ mode: 0 })
  expect(changed({ mode: 416 }, 'mode', '')).toEqual({})
})

it('换脚本：只留登记里有的参数，用登记的账号，去掉旧正文和旧摘要，其他字段不动', () => {
  const old = {
    scriptContent: 'body',
    scriptType: 'shell',
    scriptDigest: 'sha',
    hosts: ['web-01'],
    execUser: 'ops',
    params: { DAYS: '7', OLD: 'x' },
  }
  const script = {
    id: 'b',
    scriptName: '清理',
    type: 'shell',
    executeUser: 'svc',
    paramRules: { DAYS: '\\d+', DIR: '.*' },
    sha256: 'b'.repeat(64),
  } as unknown as Parameters<typeof scriptConfig>[2]
  expect(scriptConfig(old, false, script)).toEqual({
    scriptId: 'b',
    scriptDigest: 'b'.repeat(64),
    execUser: 'svc',
    hosts: ['web-01'],
    params: { DAYS: '7' },
  })
  expect(scriptConfig({ scriptId: 'a', execUser: 'ops' }, true)).toEqual({
    execUser: 'ops',
    scriptType: 'shell',
    scriptContent: '',
  })
  expect(old.scriptDigest).toBe('sha')
})

it('换 SQL 来源：版本号重填，强制执行恢复关闭；直接编写时这两项都不要', () => {
  const file = replaceSql(sql, 'sqlFile', 'new')
  expect(file).toEqual({
    connectionRef: 'main',
    sqlFile: 'new',
    forceExecute: false,
    replace: sql.replace,
    lockTimeoutSeconds: 0,
  })
  expect(replaceSql(file, 'sqlContent', 'select 1')).toEqual({
    connectionRef: 'main',
    sqlContent: 'select 1',
    replace: sql.replace,
    lockTimeoutSeconds: 0,
  })
})

it('报错跟着字段：改一格不清另一格，步骤移动后报错跟着走，删掉就没了', () => {
  expect(fieldPath('config.repositoryFileId')).toBe('file-source')
  expect(fieldPath('config.params.DAYS')).toBe('params.DAYS')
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
  // 换了来源，另一种来源的报错也不成立了
  const source = [{ field: 'steps[0].config.sqlFile', message: '文件不存在' }]
  expect(remainingIssues(source, [prior], [step(replaceSql(sql, 'sqlContent', ''))])).toEqual([])
})

it('只读时能看不能改，也不去读候选', async () => {
  const { step: get, calls } = mount(step(sql), [descriptor('sqlTool', database)], true)
  expect((await screen.findByLabelText('数据库连接')).hasAttribute('disabled')).toBe(true)
  expect(calls.some((c) => c.path.includes('candidates'))).toBe(false)
  expect(get().config).toEqual(sql)
})

it('延时按秒和毫秒填写', async () => {
  const { step: get } = mount(step({ seconds: 1 }, 'sleepStep'), [
    descriptor('sleepStep', [field('seconds', 'integer'), field('millis', 'integer')]),
  ])
  await screen.findByLabelText('等待秒数')
  change('等待秒数', '2')
  change('附加毫秒', '100')
  expect(get().config).toEqual({ seconds: 2, millis: 100 })
})

it('键值表在弹窗里改，重复的键不能保存；副本数 0 不丢', async () => {
  const { step: get } = mount(step({ replicas: 0 }, 'containerDeploy'), [
    descriptor('containerDeploy', [
      field('replicas', 'integer'),
      field('spec', 'stringMap'),
      field('registryHost'),
    ]),
  ])
  await screen.findByLabelText('副本数')
  await click('调整键值')
  await click('添加一行')
  change('资源限制 1 键', 'cpu')
  change('资源限制 1 值', '500m')
  await click('添加一行')
  change('资源限制 2 键', 'cpu')
  await click('保存')
  expect(get().config).toEqual({ replicas: 0 })
  change('资源限制 2 键', 'memory')
  change('资源限制 2 值', '1Gi')
  await click('保存')
  expect(get().config).toEqual({ replicas: 0, spec: { cpu: '500m', memory: '1Gi' } })
})

it('文件权限按八进制填写，存成整数；不合法时不改原值', async () => {
  const { step: get } = mount(step({ targetPath: '/tmp/a', mode: 416 }, 'sendFile'), [
    descriptor('sendFile', [field('targetPath'), field('user'), field('mode', 'integer')]),
  ])
  await screen.findByDisplayValue('0640')
  expect(screen.queryByText('执行账号')).toBeNull()
  expect(screen.getByLabelText('文件属主')).toBeTruthy()
  change('文件权限（八进制）', '0000')
  expect(get().config?.mode).toBe(0)
  change('文件权限（八进制）', '')
  expect(get().config?.mode).toBeUndefined()
  expect(screen.getByPlaceholderText('留空默认 0600')).toBeTruthy()
  change('文件权限（八进制）', '0600')
  change('文件权限（八进制）', '0890')
  expect(screen.getByRole('alert').textContent).toContain('八进制')
  expect(get().config).toEqual({ targetPath: '/tmp/a', mode: 384 })
})

it('本环境还不能执行这类步骤时，照服务端说的原因和去处提示', async () => {
  const fixPath = '/console/admin/environments/lab/database-connections'
  mount(step(sql), [
    {
      ...descriptor('sqlTool', database),
      available: false,
      fixPath,
      unavailableReason: '本环境尚未登记数据库连接',
    },
  ])
  await screen.findAllByText('本环境尚未登记数据库连接')
  await screen.findByText(/可以先引用文本参数保存模板/)
  expect(screen.getByRole('link', { name: '去配置' }).getAttribute('href')).toBe(fixPath)
})

it('步骤库里没有的类型只提示，不显示字段，也不改原内容', async () => {
  const { step: get } = mount(step(sql, 'gone'), [descriptor('sqlTool', database)])
  expect((await screen.findAllByText(O.missing)).length).toBeGreaterThan(0)
  expect(screen.queryByLabelText('数据库连接')).toBeNull()
  expect(get().config).toEqual(sql)
})

it('P-12：主机步骤可设每批主机数、最大并发、容忍比例和取消其余主机，其他步骤不显示', async () => {
  const hostType = {
    ...descriptor('script', [field('targetPath')]),
    targetsHosts: true,
    category: 'host',
  }
  const { step: get } = mount(step({}, 'script'), [hostType])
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
  mount(step({ seconds: 1 }, 'sleepStep'), [descriptor('sleepStep', [field('seconds', 'integer')])])
  await screen.findByLabelText('等待秒数')
  expect(screen.queryByLabelText('每批主机数')).toBeNull()
})

const sleepStep = (key: string, name: string, dependsOn?: string[]): TemplateStep => ({
  ...step({ seconds: 1 }, 'sleepStep'),
  key,
  name,
  dependsOn,
})
const sleepTypes = [descriptor('sleepStep', [field('seconds', 'integer')])]
const rowButtons = (name: string) => screen.getAllByRole<HTMLButtonElement>('button', { name })

it('步骤编辑区以 768 像素为界，换排保留当前步骤和草稿', async () => {
  const width = vi.spyOn(sizing, 'useElementWidth').mockReturnValue(767)
  try {
    mount(sleepStep('a', '第一步'), sleepTypes, false, [sleepStep('b', '第二步')])
    const select = await screen.findByRole('button', { name: /第二步/ })
    expect(select.closest('[data-stacked]')).toBeTruthy()
    fireEvent.click(select)
    width.mockReturnValue(768)
    change('步骤名称', '第二步草稿')
    expect(select.closest('[data-stacked]')).toBeNull()
    expect(select.getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByLabelText<HTMLInputElement>('步骤名称').value).toBe('第二步草稿')
    width.mockReturnValue(350)
    change('步骤名称', '继续编辑')
    expect(select.closest('[data-stacked]')).toBeTruthy()
    expect(select.getAttribute('aria-pressed')).toBe('true')
  } finally {
    width.mockRestore()
  }
})

it('移除前面一行后，保留当前编辑对象和草稿', async () => {
  mount(sleepStep('a', '第一步'), sleepTypes, false, [
    sleepStep('b', '第二步'),
    sleepStep('c', '第三步'),
  ])
  fireEvent.click(await screen.findByRole('button', { name: /第二步/ }))
  change('步骤名称', '第二步草稿')
  const remove = rowButtons('移除')[0]
  expect(remove.parentElement?.closest('[role=button],button')).toBeNull()
  fireEvent.click(remove)
  expect(screen.getByLabelText<HTMLInputElement>('步骤名称').value).toBe('第二步草稿')
  expect(screen.getByRole('button', { name: /第二步草稿/ }).getAttribute('aria-pressed')).toBe(
    'true',
  )
})

it('被引用的步骤不能移除，交换相邻步骤不会颠倒前置依赖', async () => {
  mount(sleepStep('a', '准备'), sleepTypes, false, [
    sleepStep('b', '部署', ['a']),
    sleepStep('c', '检查'),
  ])
  await screen.findByRole('button', { name: /准备/ })
  expect(rowButtons('移除')[0].disabled).toBe(true)
  expect(rowButtons('上移')[1].disabled).toBe(true)
  expect(rowButtons('下移')[0].disabled).toBe(true)
  expect(rowButtons('下移')[1].disabled).toBe(false)
  fireEvent.click(rowButtons('下移')[1])
  expect(rowButtons('移除')[0].disabled).toBe(true)
  expect(rowButtons('下移')[0].disabled).toBe(false)
  fireEvent.click(rowButtons('移除')[2])
  expect(rowButtons('移除')[0].disabled).toBe(false)
})

it('调整步骤顺序时固定原位置标识，依赖不会改指另一条命令', async () => {
  const create = sleepStep('', '建表')
  const read = sleepStep('', '读配置')
  const { step: get } = mount(create, sleepTypes, false, [
    read,
    sleepStep('last', '写数据', ['step-1']),
  ])
  await screen.findByText('写数据')
  expect(rowButtons('移除')[0].disabled).toBe(true)
  fireEvent.click(rowButtons('下移')[0])
  expect(get()).toMatchObject({ key: 'step-2', name: '读配置' })
  expect(get(1)).toMatchObject({ key: 'step-1', name: '建表' })
  expect(get(2).dependsOn).toEqual(['step-1'])
  expect(rowButtons('移除')[1].disabled).toBe(true)
  expect(rowButtons('下移')[1].disabled).toBe(true)
  expect(create.key).toBe('')
  expect(read.key).toBe('')
  fireEvent.click(rowButtons('移除')[0])
  expect(get()).toMatchObject({ key: 'step-1', name: '建表' })
  expect(get(1).dependsOn).toEqual(['step-1'])
})

it('在中间插入步骤时保持原依赖，并避开已占用的标识', async () => {
  const { step: get } = mount(sleepStep('step-4', '检查连接'), sleepTypes, false, [
    sleepStep('', '建表'),
    sleepStep('', '写入', ['step-2']),
  ])
  fireEvent.click(await screen.findByRole('button', { name: /检查连接/ }))
  fireEvent.click(await screen.findByRole('button', { name: /添加步骤/ }))
  fireEvent.click(await screen.findByRole('menuitem', { name: /sleepStep/ }))
  expect(get(1).key).toBe('step-5')
  expect(get(2)).toMatchObject({ name: '建表', key: 'step-2' })
  expect(get(3)).toMatchObject({ name: '写入', key: 'step-3', dependsOn: ['step-2'] })
  expect(rowButtons('移除')[2].disabled).toBe(true)
})
