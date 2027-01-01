import { it, expect, vi } from 'vitest'
import { screen, fireEvent, waitFor, within } from '@testing-library/react'
import type {
  FoundationCatalog,
  FoundationPlan,
  FoundationInstance,
  ScriptSummary,
} from '@/api/schema'
import { mountEnv, list, accepted } from '@/testing/env'
import { findOption } from '@/testing/select'
import { Component } from '../../routes'
import T from '../messages.json'

vi.mock('@/domain/Code/Code', () => import('@/testing/code'))

const inputs = [
  { key: 'REDIS_HOST', defaultValue: '127.0.0.1', type: 'string' as const, required: true },
  { key: 'REDIS_PORT', defaultValue: '6379', type: 'string' as const, required: true },
]
const plan: FoundationPlan = {
  id: 'redis',
  name: 'Redis',
  version: '7.4.12',
  available: true,
  description: '单机练习',
  installRevision: 'a',
  checkRevision: 'b',
  installUser: 'agent',
  checkUser: 'worker',
  checkVersion: '7.4.12.check',
  installInputs: [...inputs, { key: 'INSTALL_DIR', type: 'string', required: true }],
  checkInputs: inputs,
  outputs: ['REDIS_HOST', 'REDIS_PORT'],
  localOnly: true,
  preset: 'redis-local-7.4',
}
const instance: FoundationInstance = {
  id: 'one',
  name: 'cache-east',
  planId: plan.id,
  software: plan.name,
  host: 'first',
  version: plan.version,
  localOnly: true,
  source: 'existing',
  status: 'succeeded',
  stackId: 's1',
  checkedAt: '2026-04-03T00:30:00Z',
  values: { REDIS_HOST: '127.0.0.1', REDIS_PORT: '6379' },
}
const preset = {
  code: 'redis-local-7.4',
  name: 'Redis 单机',
  version: plan.version,
  description: '本地演练',
  outputs: plan.outputs,
  localOnly: true,
}
const access = [
  'deploy.template:read',
  'deploy.template:write',
  'deploy.record:read',
  'deploy.stack:execute',
  'ops.record:read',
  'ops.script:write',
  'delivery.param:read',
  'cmdb.asset:read',
]
const mount = (
  options: {
    perms?: string[]
    plans?: FoundationPlan[]
    instances?: FoundationInstance[]
    prod?: boolean
  } = {},
) => {
  const catalog: FoundationCatalog = {
    presets: [preset],
    plans: options.plans ?? [plan],
    instances: options.instances ?? [],
  }
  const path = '/deploy/foundations'
  return mountEnv({
    page: Component,
    at: 'apps/templates/software',
    perms: options.perms ?? access,
    env: { class: options.prod ? 'production' : 'staging', name: '华东' },
    routes: {
      [path]: () => catalog,
      ['POST ' + path + '/instances']: () => {
        catalog.instances = [instance]
        return accepted({ id: 's1' })
      },
      '/hosts': () =>
        list([
          {
            id: 'h1',
            address: '192.0.2.8',
            hostName: 'first',
            nodeId: 'node',
            nodeOnline: true,
            lifecycleStatus: 'maintenance',
          },
          {
            id: 'h2',
            address: '192.0.2.9',
            hostName: 'gone',
            nodeId: 'gone',
            nodeDisabled: true,
            lifecycleStatus: 'active',
          },
        ]),
    },
  })
}
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
async function choose(label: string, option: string) {
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: label }))
  fireEvent.click(await findOption(option))
}
const fill = (label: string, value: string) =>
  fireEvent.change(screen.getByRole('textbox', { name: label }), { target: { value } })

it('只读用户可辨别内置软件和完整的模板页签，无写入口', async () => {
  const env = mount({ perms: ['deploy.template:read'], plans: [] })
  expect(await screen.findByText('Redis 单机')).toBeTruthy()
  expect(screen.getByText('方案版本')).toBeTruthy()
  for (const tab of ['部署模板', '基础软件', '步骤组件', '组合模板'])
    expect(screen.getAllByText(tab).length).toBeGreaterThan(0)
  for (const name of [T.custom, T.setup, T.install, T.existing])
    expect(screen.queryByRole('button', { name })).toBeNull()
  expect(env.writes()).toEqual([])
})

it('按产品查到采用参数的实例，详情列出产品、服务和仍保留来源的字段', async () => {
  const env = mount({
    instances: [
      { ...instance, uses: [{ product: 'orders', service: 'order-api', keys: ['REDIS_PORT'] }] },
    ],
  })
  fireEvent.click(await screen.findByRole('radio', { name: '已登记实例' }))
  const input = await screen.findByRole('searchbox')
  fireEvent.change(input, { target: { value: 'orders' } })
  await click('查询')
  await click('cache-east')
  const d = within(await screen.findByRole('dialog'))
  expect(d.getByText('软件方案')).toBeTruthy()
  expect(d.getByText('Redis 7.4.12')).toBeTruthy()
  expect(d.getByText(T.copies)).toBeTruthy()
  expect(d.getByText(/orders.*order-api/)).toBeTruthy()
  expect(d.getAllByText('REDIS_PORT')).toHaveLength(2)
  expect(env.writes()).toEqual([])
})

it('已有服务只传检查参数，维护主机仍可选，端口校验后可查记录和重新检查', async () => {
  const env = mount()
  await click(T.existing)
  expect(screen.queryByLabelText('INSTALL_DIR')).toBeNull()
  expect(screen.getByText(/核对现场服务的实际版本/)).toBeTruthy()
  expect(screen.getByText('127.0.0.1')).toBeTruthy()
  fill(T.instanceName, 'cache-east')
  await choose(T.host, 'first · 192.0.2.8')
  expect(await screen.findByText(/维护/)).toBeTruthy()
  fill(T.redisPort, '65536')
  const dialog = within(screen.getByRole('dialog'))
  const submit = dialog.getByRole('button', { name: T.existing }) as HTMLButtonElement
  expect(submit.disabled).toBe(true)
  fill(T.redisPort, '6379')
  fireEvent.click(submit)
  await waitFor(() => expect(env.writes()).toHaveLength(1))
  expect(env.writes()[0]?.body).toEqual({
    action: 'existing',
    planId: 'redis',
    name: 'cache-east',
    host: 'first',
    parameters: instance.values,
  })
  expect(await screen.findByText('cache-east')).toBeTruthy()
  expect(env.at()).toBe('apps/templates/software?view=instances')
  expect(screen.getByRole('link', { name: T.record }).getAttribute('href')).toBe(
    '/console/env/lab/apps/records/stacks/s1',
  )
  await click(T.recheck)
  const again = within(await screen.findByRole('dialog'))
  expect(again.queryByRole('textbox')).toBeNull()
  fireEvent.click(again.getByRole('button', { name: T.recheck }))
  await waitFor(() =>
    expect(env.writes()[1]?.body).toEqual({
      action: 'recheck',
      planId: 'redis',
      previousStackId: 's1',
    }),
  )
})

it.each([true, false])('启用内置软件后接着选主机安装，没有执行权限时只启用 %s', async (execute) => {
  const env = mount({
    plans: [],
    perms: execute ? access : access.filter((p) => p !== 'deploy.stack:execute'),
  })
  env.answer('POST /deploy/foundations', plan)
  env.answer('/ops/accounts/candidates', list([{ id: 'agent', name: '安装账号' }]))
  await click(T.setup)
  const dialog = within(await screen.findByRole('dialog'))
  const submit = dialog.getByRole('button', { name: execute ? T.setupNext : T.setup })
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: T.account }))
  fireEvent.click(await findOption('安装账号 (agent)'))
  fireEvent.click(submit)
  await waitFor(() => expect(env.writes()).toHaveLength(1))
  if (execute) expect(await screen.findByRole('combobox', { name: T.host })).toBeTruthy()
  else await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(env.writes()).toHaveLength(1)
})

it('生产安装必须核对本环境名称', async () => {
  const env = mount({ prod: true })
  await click(T.install)
  fill(T.instanceName, 'primary')
  fill('INSTALL_DIR', '/data')
  await choose(T.host, 'first · 192.0.2.8')
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: T.install }))
  const confirm = await screen.findByLabelText(/输入环境名称/)
  const submit = screen.getByRole('button', { name: T.install }) as HTMLButtonElement
  fireEvent.change(confirm, { target: { value: '另一个环境' } })
  expect(submit.disabled).toBe(true)
  expect(env.writes()).toEqual([])
  fireEvent.change(confirm, { target: { value: '华东' } })
  fireEvent.click(submit)
  await waitFor(() => expect(env.writes()[0]?.body.confirmEnvironment).toBe('华东'))
  expect(env.writes()[0]?.body.parameters.INSTALL_DIR).toBe('/data')
})

it('新增方案仅提交登记脚本的修订号和选定输出，安装参数不作候选', async () => {
  const env = mount()
  const script: ScriptSummary = {
    id: 'i',
    envId: 'lab',
    scriptName: 'init',
    revision: 2,
    scriptDesc: '',
    type: 'shell',
    sha256: 'a'.repeat(64),
    grade: 'ordinary',
    status: 'approved',
    statusLabel: '',
    executeUser: 'agent',
    paramRules: { DATA_DIR: '.+' },
  }
  env.answer(
    '/ops/scripts',
    list([
      script,
      {
        ...script,
        id: 'c',
        scriptName: 'ping',
        revision: 5,
        sha256: 'b'.repeat(64),
        paramRules: { MQ_HOST: '.+' },
      },
    ]),
  )
  await click(T.custom)
  fill(T.name, 'MQ')
  await choose('安装脚本', 'init (shell)')
  await choose('就绪检查脚本', 'ping (shell)')
  expect(screen.queryByRole('checkbox', { name: 'DATA_DIR' })).toBeNull()
  fireEvent.click(await screen.findByRole('checkbox', { name: 'MQ_HOST' }))
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: T.custom }))
  await waitFor(() => expect(env.writes().at(-1)?.path).toBe('/deploy/foundations'))
  expect(env.writes().at(-1)?.body).toEqual({
    name: 'MQ',
    version: '1.0.0',
    description: '',
    localOnly: true,
    executeUser: '',
    installScriptId: 'i',
    installRevision: 2,
    checkScriptId: 'c',
    checkRevision: 5,
    outputs: ['MQ_HOST'],
  })
})
