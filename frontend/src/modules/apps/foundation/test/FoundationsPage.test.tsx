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
  {
    key: 'REDIS_HOST',
    label: '本机地址',
    defaultValue: '127.0.0.1',
    type: 'string' as const,
    required: true,
  },
  {
    key: 'REDIS_PORT',
    label: '服务端口',
    defaultValue: '6379',
    type: 'string' as const,
    required: true,
  },
]
const plan: FoundationPlan = {
  id: 'redis',
  name: 'Redis',
  version: '7.4.12',
  available: true,
  requiresMedia: false,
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
    presets?: FoundationCatalog['presets']
    instances?: FoundationInstance[]
    prod?: boolean
  } = {},
) => {
  const catalog: FoundationCatalog = {
    presets: options.presets ?? [preset],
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
      [path + '/redis/readiness']: () => ({ ready: true }),
      [path + '/pg/readiness']: () => ({ ready: true }),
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

it('内置数据库沿用模板说明、固定本机地址并校验自己的端口', async () => {
  const fields = [
    { ...inputs[0]!, key: 'PG_HOST' },
    { ...inputs[1]!, key: 'PG_PORT', defaultValue: '5432' },
    {
      key: 'PG_USER',
      type: 'string' as const,
      label: '数据库账号',
      defaultValue: 'postgres',
      description: '用于连接 postgres 库',
    },
    { key: 'SERVICE_DIR', type: 'string' as const, label: '实例目录' },
  ]
  const pg = {
    ...plan,
    name: 'PostgreSQL 单机',
    version: '16.16',
    preset: 'postgresql-local-16',
    id: 'pg',
    checkInputs: fields,
    outputs: ['PG_HOST', 'PG_PORT'],
  }
  const env = mount({ plans: [pg] })
  await click(T.existing)
  expect(screen.getByText('127.0.0.1')).toBeTruthy()
  expect(screen.queryByRole('textbox', { name: '本机地址' })).toBeNull()
  expect(screen.getByText('用于连接 postgres 库')).toBeTruthy()
  fill(T.instanceName, 'orders')
  await choose(T.host, 'first · 192.0.2.8')
  const submit = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.existing,
  }) as HTMLButtonElement
  for (const key of ['01234', '1023', '65536']) {
    fill('服务端口', key)
    expect(submit.disabled).toBe(true)
    expect(screen.getByText(T.portError)).toBeTruthy()
  }
  fill('服务端口', '65535')
  await waitFor(() => expect(submit.disabled).toBe(false))
  fireEvent.click(submit)
  await waitFor(() =>
    expect(env.writes()[0]?.body).toEqual({
      action: 'existing',
      planId: 'pg',
      host: 'first',
      name: 'orders',
      parameters: { PG_HOST: '127.0.0.1', PG_PORT: '65535', PG_USER: 'postgres', SERVICE_DIR: '' },
    }),
  )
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
  fill('服务端口', '65536')
  const dialog = within(screen.getByRole('dialog'))
  const submit = dialog.getByRole('button', { name: T.existing }) as HTMLButtonElement
  expect(submit.disabled).toBe(true)
  fill('服务端口', '6379')
  await waitFor(() => expect(submit.disabled).toBe(false))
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
  const retry = again.getByRole('button', { name: T.recheck }) as HTMLButtonElement
  await waitFor(() => expect(retry.disabled).toBe(false))
  expect(env.lastQuery('/deploy/foundations/redis/readiness')).toEqual({
    host: instance.host,
    action: 'recheck',
  })
  fireEvent.click(retry)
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
  const run = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.install,
  }) as HTMLButtonElement
  await waitFor(() => expect(run.disabled).toBe(false))
  fireEvent.click(run)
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
    sizeBytes: 10,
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
const debian = { id: 'debian', version: '12' }
const packageFile = {
  id: 'first-file',
  name: 'database.tar.gz',
  software: 'database',
  version: '16.6',
  sizeBytes: 4294967297,
  sha256: '1'.repeat(64),
}
const dep = { ...packageFile, id: 'second-file', name: 'libs.tar', sha256: '2'.repeat(64) }
const media = { id: 'set-01', arch: 'amd64', distribution: debian, files: [packageFile, dep] }
const offline = { ...plan, requiresMedia: true, media: [media] }
const targets = list([
  {
    id: 'd1',
    hostName: 'db1',
    nodeId: 'nx',
    nodeOnline: true,
    arch: 'amd64',
    distribution: debian,
    lifecycleStatus: 'active',
  },
  {
    id: 'd2',
    hostName: 'db2',
    nodeId: 'na',
    nodeOnline: true,
    arch: 'arm64',
    distribution: debian,
    lifecycleStatus: 'active',
  },
  {
    id: 'd3',
    hostName: 'db3',
    nodeId: 'nc',
    nodeOnline: true,
    arch: 'arm64',
    lifecycleStatus: 'active',
  },
])
it('登记介质可以从主机填写平台，主包和依赖只提交仓库编号及摘要', async () => {
  const env = mount({ plans: [{ ...offline, media: [] }] })
  env.answer('/hosts', targets)
  env.answer('/deploy/software-files/candidates', { items: [packageFile, dep] })
  env.answer('POST /deploy/foundations/redis/media', media)
  await click(T.media)
  await choose(T.mediaHost, 'db1 · debian 12 · amd64')
  expect((screen.getByLabelText(T.mediaDistro) as HTMLInputElement).value).toBe('debian')
  await choose(T.mediaFiles, packageFile.name)
  fireEvent.click(await findOption(dep.name))
  fireEvent.keyDown(screen.getByRole('combobox', { name: T.mediaFiles }), { key: 'Escape' })
  await click(T.mediaAdd)
  await waitFor(() => expect(env.writes()).toHaveLength(1))
  expect(env.writes()[0]?.body).toEqual({
    arch: 'amd64',
    distribution: debian,
    files: media.files.map(({ id, sha256 }) => ({ id, sha256 })),
  })
})
it('启用需要介质的方案后先备包，安装页带入刚才核对的主机及介质，提交前没有部署', async () => {
  const created = { ...offline, media: [] }
  const env = mount({ plans: [] })
  env.answer('POST /deploy/foundations', created)
  env.answer('/ops/accounts/candidates', list([{ id: 'agent', name: '安装账号' }]))
  env.answer('/hosts', targets)
  env.answer('/deploy/software-files/candidates', { items: [packageFile, dep] })
  env.answer('POST /deploy/foundations/redis/media', media)
  await click(T.setup)
  await choose(T.account, '安装账号 (agent)')
  env.answer('/deploy/foundations', { presets: [], plans: [created], instances: [] })
  await click(T.setupNext)
  await choose(T.mediaHost, 'db1 · debian 12 · amd64')
  await choose(T.mediaFiles, packageFile.name)
  fireEvent.click(await findOption(dep.name))
  fireEvent.keyDown(screen.getByRole('combobox', { name: T.mediaFiles }), { key: 'Escape' })
  env.answer('/deploy/foundations', { presets: [], plans: [offline], instances: [] })
  await click(T.mediaNext)
  expect(await screen.findByText(dep.sha256)).toBeTruthy()
  fill(T.instanceName, 'from-setup')
  fill('INSTALL_DIR', '/data')
  const install = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.install,
  }) as HTMLButtonElement
  await waitFor(() => expect(install.disabled).toBe(false))
  expect(env.writes()).toHaveLength(2)
  fireEvent.click(install)
  await waitFor(() =>
    expect(env.writes()[2]?.body).toMatchObject({ host: 'db1', mediaId: media.id }),
  )
})

it('主机平台变化时清除旧选择，检查主机信息缺失、架构不足和完整的安装请求', async () => {
  const env = mount({ plans: [offline] })
  env.answer('/hosts', targets)
  await click(T.install)
  fill(T.instanceName, 'new')
  fill('INSTALL_DIR', '/data')
  const button = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.install,
  }) as HTMLButtonElement
  await choose(T.host, 'db1')
  await waitFor(() => expect(button.disabled).toBe(false))
  expect(screen.getByText(dep.sha256)).toBeTruthy()
  await choose(T.host, 'db2')
  expect(button.disabled).toBe(true)
  expect(screen.getByText(T.mediaMissing)).toBeTruthy()
  expect(screen.queryByText(dep.sha256)).toBeNull()
  await choose(T.host, 'db3')
  expect(button.disabled).toBe(true)
  expect(screen.getByText(T.mediaUnknown)).toBeTruthy()
  await choose(T.host, 'db1')
  await waitFor(() => expect(button.disabled).toBe(false))
  fireEvent.click(button)
  await waitFor(() => expect(env.writes()).toHaveLength(1))
  expect(env.writes()[0]?.body).toEqual({
    planId: plan.id,
    action: 'install',
    name: 'new',
    host: 'db1',
    mediaId: media.id,
    parameters: { ...instance.values, INSTALL_DIR: '/data' },
  })
})
it('安装时按目标主机补登记缺少的介质，取消或登记后保留实例和参数，仍需确认执行', async () => {
  const env = mount({ plans: [offline] })
  const arm = { ...media, id: 'arm', arch: 'arm64', files: [packageFile] }
  env.answer('/hosts', targets)
  env.answer('/deploy/software-files/candidates', { items: [packageFile] })
  env.answer('POST /deploy/foundations/redis/media', arm)
  await click(T.install)
  fill(T.instanceName, 'new')
  fill('INSTALL_DIR', '/data')
  await choose(T.host, 'db2')
  await click(T.supply)
  expect(await screen.findByText('debian 12 · arm64')).toBeTruthy()
  expect(screen.queryByLabelText(T.mediaDistro)).toBeNull()
  expect(screen.queryByText(T.discard)).toBeNull()
  await click('取消')
  expect(await screen.findByDisplayValue('/data')).toBeTruthy()
  expect(env.writes()).toHaveLength(0)
  await click(T.supply)
  await choose(T.mediaFiles, packageFile.name)
  fireEvent.keyDown(screen.getByRole('combobox', { name: T.mediaFiles }), { key: 'Escape' })
  env.answer('/deploy/foundations', {
    presets: [],
    plans: [{ ...offline, media: [media, arm] }],
    instances: [],
  })
  await click(T.returnToInstall)
  expect(await screen.findByText(packageFile.sha256)).toBeTruthy()
  expect(screen.getByDisplayValue('new')).toBeTruthy()
  expect(screen.getByDisplayValue('/data')).toBeTruthy()
  expect(env.writes()).toHaveLength(1)
  expect(env.writes()[0]?.body).toEqual({
    arch: 'arm64',
    distribution: debian,
    files: [{ id: packageFile.id, sha256: packageFile.sha256 }],
  })
  const run = within(screen.getByRole('dialog')).getByRole('button', { name: T.install })
  await waitFor(() => expect((run as HTMLButtonElement).disabled).toBe(false))
  fireEvent.click(run)
  await waitFor(() =>
    expect(env.writes()[1]?.body).toMatchObject({
      name: 'new',
      host: 'db2',
      mediaId: arm.id,
      parameters: { INSTALL_DIR: '/data' },
    }),
  )
})

it('只有执行权限的成员在缺少介质时看不到登记入口', async () => {
  const env = mount({
    plans: [offline],
    perms: access.filter((p) => p !== 'deploy.template:write'),
  })
  env.answer('/hosts', targets)
  await click(T.install)
  await choose(T.host, 'db2')
  expect(await screen.findByText(T.mediaMissing)).toBeTruthy()
  expect(screen.queryByText(T.supply)).toBeNull()
  expect(env.writes()).toHaveLength(0)
})

it('不允许重叠登记，移出一套介质须确认，对应的仓库文件不会删除', async () => {
  const env = mount({ plans: [offline] })
  env.answer('/hosts', targets)
  env.answer('DELETE /deploy/foundations/redis/media/set-01', { archived: true })
  await click(T.media)
  await choose(T.mediaHost, 'db1 · debian 12 · amd64')
  expect(screen.getByText(T.mediaConflict)).toBeTruthy()
  await click(T.discard)
  expect(await screen.findByText(T.mediaRemoveHint)).toBeTruthy()
  expect(env.writes()).toEqual([])
  fireEvent.click(screen.getAllByRole('button', { name: T.discard }).at(-1)!)
  await waitFor(() => expect(env.writes()[0]?.path).toBe('/deploy/foundations/redis/media/set-01'))
})
it('没有读取仓库权限时不能配置介质和安装，已有实例仍能接入', async () => {
  const env = mount({
    plans: [{ ...offline, media: undefined }],
    perms: access.filter((p) => p !== 'ops.record:read'),
  })
  await click(T.existing)
  expect(screen.queryByText(T.media)).toBeNull()
  fill(T.instanceName, 'reuse')
  await choose(T.host, 'first · 192.0.2.8')
  const run = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.existing,
  }) as HTMLButtonElement
  await waitFor(() => expect(run.disabled).toBe(false))
  fireEvent.click(run)
  await waitFor(() =>
    expect(env.writes()[0]?.body).toEqual({
      action: 'existing',
      planId: 'redis',
      name: 'reuse',
      host: 'first',
      parameters: instance.values,
    }),
  )
})

it('主机资产尚未关联节点时仍可手工备包，提供登记入口', async () => {
  const env = mount({ plans: [{ ...offline, media: [] }] })
  env.answer('/hosts', list([]))
  await click(T.media)
  expect((await screen.findByRole('link', { name: T.assetLink })).getAttribute('href')).toBe(
    '/console/env/lab/assets/hosts',
  )
  fill(T.mediaDistro, 'Ubuntu')
  fill(T.mediaRelease, '24.04')
  await choose(T.mediaArch, 'ARM64 (aarch64)')
  expect((screen.getByLabelText(T.mediaDistro) as HTMLInputElement).value).toBe('ubuntu')
  expect(env.writes()).toEqual([])
})
it('已选介质带平台约束，换架构须重选，不能混入同名依赖', async () => {
  const env = mount({ plans: [{ ...offline, media: [] }] })
  env.answer('/hosts', targets)
  env.answer('/deploy/software-files/candidates', {
    items: [
      { ...packageFile, platform: { arch: 'amd64', distribution: debian } },
      { ...dep, name: packageFile.name },
    ],
  })
  await click(T.media)
  await choose(T.mediaHost, 'db1 · debian 12 · amd64')
  await choose(T.mediaFiles, packageFile.name)
  expect(await screen.findByText(T.mediaDuplicate)).toBeTruthy()
  fireEvent.keyDown(screen.getByRole('combobox', { name: T.mediaFiles }), { key: 'Escape' })
  await choose(T.mediaHost, 'db2 · debian 12 · arm64')
  expect(await screen.findByText(T.mediaIncompatible)).toBeTruthy()
  expect((screen.getByRole('button', { name: T.mediaAdd }) as HTMLButtonElement).disabled).toBe(
    true,
  )
  expect(env.writes()).toEqual([])
})

it('限定执行账号的方案不能选择普通账号', async () => {
  const env = mount({ plans: [], presets: [{ ...preset, requiredUser: 'root' }] })
  env.answer(
    '/ops/accounts/candidates',
    list([
      { id: 'agent', name: '普通账号' },
      { id: 'root', name: '系统账号' },
    ]),
  )
  await click(T.setup)
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: T.account }))
  expect((await findOption('普通账号 (agent)')).getAttribute('aria-disabled')).toBe('true')
  fireEvent.click(await findOption('系统账号 (root)'))
  expect(
    within(screen.getByRole('dialog')).getByRole<HTMLButtonElement>('button', { name: T.setupNext })
      .disabled,
  ).toBe(false)
})

it('带出控制面主机的地址，允许改成实际网卡地址', async () => {
  const cluster = {
    ...plan,
    name: 'Kubernetes 单控制面',
    version: '1.37.4',
    preset: 'kubeadm-1.37',
    localOnly: false,
    checkInputs: [
      { key: 'KUBE_HOST', label: '控制面地址', type: 'string' as const, required: true },
      {
        key: 'KUBE_PORT',
        label: 'API 端口',
        type: 'string' as const,
        required: true,
        defaultValue: '6443',
      },
    ],
    outputs: ['KUBE_HOST', 'KUBE_PORT'],
  }
  const env = mount({ plans: [cluster] })
  await click(T.existing)
  fill(T.instanceName, 'cluster')
  await choose(T.host, 'first · 192.0.2.8')
  expect(screen.getByLabelText<HTMLInputElement>('控制面地址').value).toBe('192.0.2.8')
  fill('控制面地址', '10.42.0.11')
  const run = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.existing,
  }) as HTMLButtonElement
  await waitFor(() => expect(run.disabled).toBe(false))
  fireEvent.click(run)
  await waitFor(() =>
    expect(env.writes()[0]?.body).toMatchObject({
      host: 'first',
      parameters: { KUBE_HOST: '10.42.0.11', KUBE_PORT: '6443' },
    }),
  )
})

it('节点同步完成后保留输入并允许确认，等待和重新核对都不发起部署', async () => {
  const env = mount()
  const route = '/deploy/foundations/redis/readiness'
  env.answer(route, { ready: false, reason: '执行节点尚未同步检查脚本' })
  await click(T.install)
  fill(T.instanceName, 'cache-west')
  await choose(T.host, 'first · 192.0.2.8')
  expect(await screen.findByText(/尚未同步检查脚本/)).toBeTruthy()
  expect(env.lastQuery(route)).toEqual({ host: 'first', action: 'install' })
  fill('服务端口', '6380')
  fill('INSTALL_DIR', '/data')
  const submit = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.install,
  }) as HTMLButtonElement
  expect(submit.disabled).toBe(true)
  env.answer(route, { ready: true })
  await click(T.checkNode)
  await waitFor(() => expect(submit.disabled).toBe(false))
  expect(screen.queryByText(/尚未同步检查脚本/)).toBeNull()
  expect(screen.getByLabelText<HTMLInputElement>(T.instanceName).value).toBe('cache-west')
  expect(screen.getByLabelText<HTMLInputElement>('服务端口').value).toBe('6380')
  expect(env.writes()).toEqual([])
})

it('等待同步时更换执行节点，只能使用当前主机的核对结果', async () => {
  const env = mount()
  const route = '/deploy/foundations/redis/readiness'
  env.answer('/hosts', targets)
  env.answer(route, { ready: false, reason: '等待第一台主机' })
  await click(T.existing)
  fill(T.instanceName, 'cache-host')
  await choose(T.host, 'db1')
  expect(await screen.findByText(/等待第一台主机/)).toBeTruthy()
  const run = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.existing,
  }) as HTMLButtonElement
  expect(run.disabled).toBe(true)
  env.answer(route, { ready: true })
  await choose(T.host, 'db2')
  await waitFor(() => expect(run.disabled).toBe(false))
  expect(env.lastQuery(route)).toEqual({ host: 'db2', action: 'existing' })
  expect(screen.queryByText(/等待第一台主机/)).toBeNull()
  env.answer(route, { ready: false, reason: '节点离线' })
  await choose(T.host, 'db1')
  expect(await screen.findByText(/节点离线/)).toBeTruthy()
  expect(run.disabled).toBe(true)
  expect(env.lastQuery(route)).toEqual({ host: 'db1', action: 'existing' })
  expect(env.writes()).toEqual([])
})

const imageA = 'hiops.local/team/register:1.0@sha256:' + 'a'.repeat(64)
const imageB = 'hiops.local/team/other:1.0@sha256:' + 'b'.repeat(64)
const imageArm = 'hiops.local/team/register:1.0@sha256:' + 'c'.repeat(64)
const imageInput = [
  { key: 'IMAGE_REF', label: T.imageRef, type: 'string' as const, required: true },
]
const images: FoundationPlan = {
  ...offline,
  preset: 'oci-image',
  name: '离线容器镜像',
  installInputs: imageInput,
  checkInputs: imageInput,
  outputs: ['IMAGE_REF'],
  media: [
    { ...media, id: 'register', imageRef: imageA, files: [packageFile] },
    { ...media, id: 'other', imageRef: imageB, files: [dep] },
    { ...media, id: 'arm', imageRef: imageArm, arch: 'arm64', files: [dep] },
  ],
}
const imageEnv = () => {
  const e = mount({ plans: [images], presets: [] })
  e.answer('/hosts', targets)
  return e
}
it('按平台和标签选择离线镜像，换架构时重新固定摘要和介质', async () => {
  const e = imageEnv()
  await click(T.install)
  fill(T.instanceName, 'new')
  await choose(T.host, 'db1')
  const button = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.install,
  }) as HTMLButtonElement
  expect(button.disabled).toBe(true)
  expect(screen.queryByText(T.mediaMissing)).toBeNull()
  await choose(T.imageRef, 'hiops.local/team/register:1.0')
  expect(await screen.findByText(imageA)).toBeTruthy()
  expect(screen.getByText(packageFile.sha256)).toBeTruthy()
  await choose(T.host, 'db2')
  await waitFor(() => expect(button.disabled).toBe(false))
  expect(screen.getByText(imageArm)).toBeTruthy()
  expect(screen.getByText(dep.sha256)).toBeTruthy()
  expect(screen.queryByText(imageA)).toBeNull()
  fireEvent.click(button)
  await waitFor(() => expect(e.writes()).toHaveLength(1))
  expect(e.writes()[0]?.body).toMatchObject({
    host: 'db2',
    mediaId: 'arm',
    parameters: { IMAGE_REF: imageArm },
  })
})

it('同一平台的多个镜像分别选择，切换平台不自动更换产品', async () => {
  imageEnv()
  await click(T.install)
  fill(T.instanceName, 'new')
  await choose(T.host, 'db1')
  await choose(T.imageRef, 'hiops.local/team/other:1.0')
  expect(await screen.findByText(imageB)).toBeTruthy()
  await choose(T.host, 'db2')
  expect(screen.queryByText(imageArm)).toBeNull()
  expect(screen.queryByText(imageB)).toBeNull()
  expect(screen.getByText(T.imageChoose)).toBeTruthy()
  await choose(T.imageRef, 'hiops.local/team/register:1.0')
  expect(await screen.findByText(imageArm)).toBeTruthy()
})
it('镜像登记每次选择一份归档，拒绝同平台同标签及不完整的摘要', async () => {
  const e = imageEnv()
  e.answer('/deploy/software-files/candidates', { items: [packageFile, dep] })
  e.answer('POST /deploy/foundations/redis/media', {
    ...media,
    id: 'another',
    imageRef: imageB,
    files: [packageFile],
  })
  await click(T.media)
  await choose(T.mediaHost, 'db2 · debian 12 · arm64')
  await choose(T.mediaFiles, packageFile.name)
  const button = within(screen.getByRole('dialog')).getByRole('button', {
    name: T.mediaAdd,
  }) as HTMLButtonElement
  fill(T.imageRef, imageA.slice(0, -2))
  expect(screen.getByText(T.imageInvalid)).toBeTruthy()
  expect(button.disabled).toBe(true)
  fill(T.imageRef, imageA)
  expect(screen.getByText(T.imageConflict)).toBeTruthy()
  expect(button.disabled).toBe(true)
  fill(T.imageRef, imageB)
  await waitFor(() => expect(button.disabled).toBe(false))
  fireEvent.click(button)
  await waitFor(() =>
    expect(e.writes()[0]?.body).toEqual({
      arch: 'arm64',
      distribution: debian,
      imageRef: imageB,
      files: [{ id: packageFile.id, sha256: packageFile.sha256 }],
    }),
  )
})
it('只有一套镜像时选择主机直接带入摘要', async () => {
  imageEnv()
  await click(T.install)
  await choose(T.host, 'db2')
  expect(await screen.findByText(imageArm)).toBeTruthy()
  expect(screen.getByText(dep.sha256)).toBeTruthy()
})
