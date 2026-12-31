// 步骤来源：脚本、SQL、仓库文件、容器清单、数据库连接。都从步骤表单进来，和模板、组件编辑器走同一条路。
import { useState, type ComponentProps } from 'react'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it, vi } from 'vitest'

import type { CodeEditor } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import DB from '@/domain/DatabaseSelect/messages.json'
import DBText from '@/domain/DatabaseSelect/databaseMessages.json'
import type { StepInputField, TemplateParam } from '@/api/schema'
import { mountEnv, refuse } from '@/testing/env'
import { findOption, queryOption } from '@/testing/select'
import { StepFields } from '../../sections/StepFields'
import { replaceSql, type Config, type Issue } from '../../stepInputs'
import M from '../../stepMessages.json'
import B from '../../scripts/messages.json'
import L from '../messages.json'

vi.mock('@/domain/Code/Code', () => ({
  CodeEditor: ({
    value,
    language,
    onChange,
    readOnly,
    ariaLabel,
  }: ComponentProps<typeof CodeEditor>) => (
    <textarea
      data-language={language}
      aria-label={ariaLabel}
      value={value}
      readOnly={readOnly}
      onChange={(e) => onChange?.(e.target.value)}
    />
  ),
  CodeViewer: ({ value }: { value: string }) => <pre>{value}</pre>,
}))

const field = (key: string, type = 'string', more: Partial<StepInputField> = {}) => ({
  key,
  type,
  required: false,
  ...more,
})
const script = {
  id: 's1',
  envId: 'lab',
  scriptName: '清理日志',
  type: 'shell',
  status: 'approved',
  sha256: 'a'.repeat(64),
  content: 'rm -f "$1"',
  paramRules: { DAYS: '^\\d+$', DIR: '.*' },
}
const bound = { ...script, id: 's2', scriptName: '重启', executeUser: 'svc', paramRules: {} }
const account = msg.apps.editor.steps.fields.execUser
const readAll = [
  'ops.record:read',
  'env.settings:read',
  'env.settings:write',
  'delivery.project:read',
  'delivery.param:read',
  'config.file:read',
]

function mount(
  type: string,
  fields: StepInputField[],
  initial: Config,
  o: {
    routes?: Record<string, unknown>
    issues?: Issue[]
    readOnly?: boolean
    perms?: string[]
    params?: TemplateParam[]
  } = {},
) {
  let current = initial
  function Editor() {
    const [config, setConfig] = useState(initial)
    return (
      <StepFields
        env="lab"
        step={{ key: 'a', name: '一', type, config }}
        params={o.params ?? []}
        fields={fields}
        config={config}
        issues={o.issues ?? []}
        readOnly={o.readOnly}
        update={(next) => {
          current = next
          setConfig(next)
        }}
      />
    )
  }
  const page = mountEnv({
    page: Editor,
    at: 'apps/x',
    perms: o.perms ?? readAll,
    routes: {
      '/ops/scripts': { items: [script, bound].map((s) => ({ ...s, content: undefined })) },
      '/ops/scripts/s1': script,
      ...o.routes,
    },
  })
  return { ...page, config: () => current }
}
const combo = (name: string) => screen.getByRole<HTMLInputElement>('combobox', { name })
const open = async (name: string) =>
  fireEvent.mouseDown(await screen.findByRole('combobox', { name }))
const choose = async (label: string, option: string) => {
  await open(label)
  fireEvent.click(await findOption(option))
}
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const radio = (name: string) => fireEvent.click(screen.getByRole('radio', { name }))
const type = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } })

const scriptFields = [
  field('hosts', 'hosts', { required: true }),
  ...['scriptId', 'scriptContent', 'scriptType', 'execUser'].map((key) => field(key)),
  field('params', 'stringMap'),
]

it('选已登记脚本：带出登记的参数输入框和执行账号，换脚本时登记里没有的参数去掉', async () => {
  const { config, calls } = mount('script', scriptFields, { hosts: ['web-01'], execUser: 'ops' })
  await choose(L.registered, '清理日志 (shell)')
  expect(config()).toEqual({
    hosts: ['web-01'],
    execUser: 'ops',
    scriptId: 's1',
    scriptDigest: script.sha256,
    params: {},
  })
  type('DAYS', '7')
  expect(config().params).toEqual({ DAYS: '7' })
  expect(screen.getByText(B.format.replace('{rule}', '^\\d+$'))).toBeTruthy()
  // 清空就是不填，不把空文本写进步骤
  type('DIR', '/tmp')
  type('DIR', '')
  expect(config().params).toEqual({ DAYS: '7' })

  await choose(L.registered, '重启 (shell)')
  expect(config()).toEqual({
    hosts: ['web-01'],
    execUser: 'svc',
    scriptId: 's2',
    scriptDigest: bound.sha256,
    params: {},
  })
  expect(screen.getByText(B.none)).toBeTruthy()
  expect(screen.getByText(B.user.replace('{user}', 'svc'))).toBeTruthy()
  expect(combo(account).disabled).toBe(true)
  expect(calls.every((c) => c.method === 'GET')).toBe(true)
})

it('脚本登记的账号和步骤里的不一样时，只能改成登记的那个', async () => {
  const { config } = mount(
    'script',
    scriptFields,
    { scriptId: 's2', execUser: 'root' },
    {
      routes: {
        '/ops/accounts/candidates': {
          items: [
            { id: 'ops', name: 'ops' },
            { id: 'svc', name: 'svc' },
          ],
        },
      },
    },
  )
  await screen.findByText(B.user.replace('{user}', 'svc'))
  await open(account)
  const other = await findOption('ops')
  expect(within(other).getByText(B.boundOnly.replace('{user}', 'svc'))).toBeTruthy()
  fireEvent.click(await findOption('svc'))
  expect(config().execUser).toBe('svc')
})

it('脚本改过登记：提示旧摘要，按当前登记更新时去掉没有登记的参数', async () => {
  const { config } = mount('script', scriptFields, {
    scriptId: 's1',
    scriptDigest: 'b'.repeat(64),
    params: { DAYS: '7', OLD: 'x' },
  })
  await screen.findByText(L.digestChanged)
  expect(screen.getByText(B.undeclared)).toBeTruthy()
  await click(L.update)
  expect(config()).toEqual({ scriptId: 's1', scriptDigest: script.sha256, params: { DAYS: '7' } })
  expect(screen.queryByText(B.undeclared)).toBeNull()
})

it('没有登记的参数可以单独移除；服务端的报错写在那个参数旁边', async () => {
  const { config } = mount(
    'script',
    scriptFields,
    { scriptId: 's1', params: { DAYS: 'x', OLD: 'x' } },
    { issues: [{ path: 'config.params.DAYS', message: '不符合登记的格式' }] },
  )
  const row = (await screen.findByLabelText('DAYS')).closest('[data-field]')!
  expect(row.textContent).toContain('不符合登记的格式')
  await click(B.remove.replace('{name}', 'OLD'))
  expect(config().params).toEqual({ DAYS: 'x' })
})

it('直接编写：先确认才清掉正文，切语言不动正文', async () => {
  const text = '# 甲\n    # 乙  \n'
  const { config } = mount('script', scriptFields, { scriptId: 's1', hosts: ['web-01'] })
  radio(L.inline)
  await waitFor(() =>
    expect(config()).toEqual({ hosts: ['web-01'], scriptType: 'shell', scriptContent: '' }),
  )
  type(M.scriptContent, text)
  await choose(M.scriptType, 'python')
  expect(screen.getByLabelText(M.scriptContent).dataset.language).toBe('python')
  expect(config().scriptContent).toBe(text)

  radio(L.registered)
  await click(msg.common.cancel)
  expect(config().scriptContent).toBe(text)
  radio(L.registered)
  await click(msg.apps.components.replace)
  await waitFor(() => expect(config()).toEqual({ hosts: ['web-01'] }))
})

it('可以查看已选脚本的正文', async () => {
  const { reads } = mount('script', scriptFields, { scriptId: 's1' })
  await screen.findByRole('button', { name: msg.common.view })
  expect(reads('/ops/scripts/s1')).toBe(0)
  await click(msg.common.view)
  expect((await screen.findByText(script.content)).tagName).toBe('PRE')
  expect(reads('/ops/scripts/s1')).toBe(1)
})
it('脚本读取失败时说明原因，可以重试', async () => {
  const { answer } = mount(
    'script',
    scriptFields,
    { scriptId: 's1' },
    { routes: { '/ops/scripts': refuse(403, '没有脚本读取权限') } },
  )
  await screen.findByText(/没有脚本读取权限/)
  answer('/ops/scripts', { items: [script] })
  await click(msg.common.retry)
  await screen.findByRole('button', { name: msg.common.view })
})

const sqlFields = [
  field('connectionRef', 'string', { required: true }),
  field('sqlContent'),
  field('sqlFile'),
  field('sqlVersion', 'string', { requiredFor: ['sqlFile'] }),
  field('forceExecute', 'boolean'),
]
const sql = { connectionRef: 'main', sqlFile: 'a.sql', sqlVersion: 'v3', forceExecute: true }

it('换环境 SQL 文件时重填版本号，强制执行恢复关闭', async () => {
  const { config } = mount('sqlTool', sqlFields, sql, {
    routes: {
      '/deploy/sql-files/candidates': {
        items: [{ sqlFile: 'b.sql', path: 'init/b.sql', sizeBytes: 0, sha256: 'c'.repeat(64) }],
      },
    },
  })
  expect(screen.getAllByRole('radio')).toHaveLength(2)
  await choose(L.sqlFile, 'init/b.sql')
  expect(config()).toEqual({ connectionRef: 'main', sqlFile: 'b.sql', forceExecute: false })
})

it('SQL 换成直接编写：确认后只留连接和正文，不再要版本号和强制执行', async () => {
  const { config } = mount('sqlTool', sqlFields, sql)
  radio(L.sqlContent)
  await click(msg.common.cancel)
  expect(config()).toEqual(sql)
  radio(L.sqlContent)
  await click(msg.apps.components.replace)
  await waitFor(() => expect(config()).toEqual({ connectionRef: 'main', sqlContent: '' }))
  fireEvent.change(document.querySelector('textarea')!, { target: { value: 'SELECT 1' } })
  expect(config()).toEqual(replaceSql(sql, 'sqlContent', 'SELECT 1'))
  expect(screen.getByText('8 / 2000 字')).toBeTruthy()
  expect(screen.queryByText(msg.apps.editor.steps.fields.sqlVersion)).toBeNull()
  expect(screen.queryByText(M.forceExecute)).toBeNull()
})

it('服务端说明某种 SQL 来源用不了时照原话显示', async () => {
  mount(
    'sqlTool',
    sqlFields.map((f) => (f.key === 'sqlFile' ? { ...f, unavailableReason: '没有交付存储' } : f)),
    {},
  )
  expect(await screen.findByText('没有交付存储')).toBeTruthy()
  expect(screen.queryByRole('combobox', { name: L.sqlFile })).toBeNull()
})

const connection = [field('connectionRef', 'string', { required: true })]
it('数据库连接存名称；一个都没登记时给有权限的人登记入口', async () => {
  const { config, answer } = mount(
    'sqlTool',
    connection,
    {},
    {
      routes: { '/database-connections/candidates': { items: [{ id: 'c1', name: 'order-db' }] } },
    },
  )
  await choose(msg.apps.components.connection, 'order-db')
  expect(config()).toEqual({ connectionRef: 'order-db' })
  answer('/database-connections/candidates', { items: [] })
  await open(msg.apps.components.connection)
  await screen.findByText(new RegExp(DB.noConnection))
  fireEvent.keyDown(screen.getByRole('combobox', { name: msg.apps.components.connection }), {
    key: 'Escape',
  })
  fireEvent.click(screen.getByRole('button', { name: DBText.add }))
  expect(await screen.findByRole('dialog')).toBeTruthy()
  expect(config()).toEqual({ connectionRef: 'order-db' })
})
it('SQL 可先引用唯一的普通文本参数，切回固定值只选已登记的连接', async () => {
  const { config } = mount(
    'sqlTool',
    connection,
    {},
    {
      params: [
        { key: 'DB_REF', label: '订单库', type: 'string' },
        { key: 'bool', type: 'bool' },
        { key: 'node', type: 'host' },
        { key: 'hidden', type: 'string', sensitive: true },
        { key: 'dup', type: 'string' },
        { key: 'dup', type: 'bool' },
      ],
      routes: { '/database-connections/candidates': { items: [{ id: 'c1', name: 'order-db' }] } },
    },
  )
  const source = B.source.replace('{name}', msg.apps.components.connection)
  await open(source)
  for (const name of ['bool', 'node', 'hidden', 'dup']) expect(queryOption(name)).toBeNull()
  fireEvent.click(await findOption('订单库 (DB_REF)'))
  expect(config()).toEqual({ connectionRef: '${DB_REF}' })
  expect(screen.queryByLabelText(msg.apps.components.connection)).toBeNull()
  await choose(source, B.fixed)
  await choose(msg.apps.components.connection, 'order-db')
  expect(config()).toEqual({ connectionRef: 'order-db' })
})
it('没有设置权限的人看不到登记入口', async () => {
  mount('sqlTool', connection, {}, { perms: ['deploy.template:read'] })
  await open(msg.apps.components.connection)
  await screen.findByText(new RegExp(DB.noConnection))
  expect(screen.queryByRole('button', { name: DBText.add })).toBeNull()
})

const repoRoute = '/deploy/software-files/candidates'
const repoFile = {
  id: 'f1',
  name: 'app.conf',
  software: '门户',
  version: '1',
  sizeBytes: 9,
  sha256: 'f'.repeat(64),
}
const repoFields = [field('repositoryFileId'), field('repositoryFileSha256'), field('targetPath')]

it('仓库文件：步骤里只存编号和摘要，分发目标等字段不动', async () => {
  const { config } = mount(
    'sendFile',
    repoFields,
    { targetPath: '/srv/a' },
    {
      routes: { [repoRoute]: { items: [repoFile] } },
    },
  )
  expect(screen.getAllByLabelText(L.file)).toHaveLength(1)
  await open(L.file)
  const option = await findOption(repoFile.name)
  expect(option.textContent).toContain(repoFile.sha256)
  fireEvent.click(option)
  expect(config()).toEqual({
    targetPath: '/srv/a',
    repositoryFileId: repoFile.id,
    repositoryFileSha256: repoFile.sha256,
  })
  expect(screen.getByText(L.sha + ' ' + repoFile.sha256)).toBeTruthy()
})

it.each([
  { items: [{ ...repoFile, sha256: '' }] },
  { items: [{ ...repoFile, content: 'private-marker' }] },
  { items: [repoFile, repoFile] },
  { items: [], nextCursor: 'orphan' },
])('仓库文件：异常候选不允许写入模板，重试后能重新选取 %#', async (page) => {
  const { answer, config } = mount(
    'sendFile',
    repoFields,
    { targetPath: '/srv/a' },
    {
      routes: { [repoRoute]: page },
    },
  )
  await open(L.file)
  await screen.findByText(msg.common.select.failed)
  expect(queryOption(repoFile.name)).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-marker')
  expect(config()).toEqual({ targetPath: '/srv/a' })
  answer(repoRoute, { items: [repoFile] })
  await click(msg.common.retry)
  fireEvent.click(await findOption(repoFile.name))
  expect(config().repositoryFileSha256).toBe(repoFile.sha256)
})

const manifestFields = ['product', 'serviceName', 'manifestRevisionId', 'namespace'].map((key) =>
  field(key),
)
const revision = (n: number, status: string) => ({
  id: 'r' + n,
  revision: n,
  status,
  product: 'erp',
  serviceName: 'web',
  sourceVersion: n === 2 ? 'v1.2' : '',
})
it('容器清单：换服务时用它当前生效的修订，待确认和忽略的修订选不到', async () => {
  const { config } = mount(
    'containerDeploy',
    manifestFields,
    { replicas: 0 },
    {
      routes: {
        '/k8s/manifests': {
          items: [
            {
              product: 'erp',
              serviceName: 'web',
              activeId: 'r2',
              activeNumber: 2,
              pendingCount: 1,
            },
            { product: 'finance', serviceName: 'web', activeId: 'other-web' },
            { product: 'erp', serviceName: 'job' },
          ],
        },
        '/k8s/manifests/finance/web/revisions': {
          items: [{ ...revision(1, 'active'), product: 'finance', id: 'other-web' }],
        },
        '/k8s/manifests/erp/web/revisions': {
          items: [revision(3, 'pending'), revision(2, 'active'), revision(1, 'superseded')],
        },
      },
    },
  )
  await choose(L.service, 'erp / web')
  expect(config()).toEqual({
    replicas: 0,
    product: 'erp',
    serviceName: 'web',
    manifestRevisionId: 'r2',
  })
  await waitFor(() => expect(combo(L.revision).disabled).toBe(false))
  await open(L.revision)
  await waitFor(() => expect(document.querySelectorAll("[role='option']")).toHaveLength(2))
  const old = Array.from(document.querySelectorAll("[role='option']"))[1]
  fireEvent.click(old)
  expect(config().manifestRevisionId).toBe('r1')
  // 没有生效修订的服务，修订留空等人选
  await choose(L.service, 'finance / web')
  expect(config()).toEqual({
    replicas: 0,
    product: 'finance',
    serviceName: 'web',
    manifestRevisionId: 'other-web',
  })
  await choose(L.service, 'erp / job')
  expect(config()).toEqual({ replicas: 0, product: 'erp', serviceName: 'job' })
  expect(queryOption('web')).toBeNull()
})

it('只读时来源都不能改', async () => {
  mount('script', scriptFields, { scriptContent: 'echo 1' }, { readOnly: true })
  expect((await screen.findByLabelText<HTMLTextAreaElement>(M.scriptContent)).readOnly).toBe(true)
  for (const item of screen.getAllByRole<HTMLButtonElement>('radio'))
    expect(item.disabled).toBe(true)
})

it('普通脚本只提示用户能选的参数，平台内置值无须填写，选择模板参数保留引用', async () => {
  const { config } = mount(
    'script',
    scriptFields,
    { scriptId: 's1' },
    {
      params: [
        { key: 'PORT', label: '端口', type: 'string' },
        { key: 'nodes', type: 'host' },
        { key: 'hidden', type: 'string', sensitive: true },
        { key: '3x', type: 'string' },
        { key: 'dup', type: 'string' },
        { key: 'dup', type: 'string' },
      ],
      routes: {
        '/ops/scripts': {
          items: [
            {
              ...script,
              platformParams: ['HIOPS_HOST', 'HIOPS_PORT', 'HIOPS_PRODUCT'],
              paramRules: {
                HIOPS_HOST: '.+',
                HIOPS_PORT: '[0-9]{0,5}',
                HIOPS_PRODUCT: '.*',
                PORT: '[0-9]+',
              },
            },
          ],
        },
      },
    },
  )
  const source = B.source.replace('{name}', 'PORT')
  await open(source)
  for (const name of ['HIOPS_HOST', 'HIOPS_PORT', 'HIOPS_PRODUCT'])
    expect(screen.queryByLabelText(name)).toBeNull()
  expect(queryOption('hidden')).toBeNull()
  expect(queryOption('3x')).toBeNull()
  expect(queryOption('dup')).toBeNull()
  expect(queryOption('nodes')).toBeTruthy()
  fireEvent.click(await findOption('端口 (PORT)'))
  expect(config().params).toEqual({ PORT: '${PORT}' })
  await choose(source, B.fixed)
  type('PORT', '8080')
  expect(config().params).toEqual({ PORT: '8080' })
})

it.each([{ envId: 'other' }, { id: 's2' }, { revision: 99 }, { sha256: 'b'.repeat(64) }])(
  '正文必须与所选登记一致 %#',
  async (change) => {
    mount(
      'script',
      scriptFields,
      { scriptId: 's1' },
      { routes: { '/ops/scripts/s1': { ...script, ...change } } },
    )
    await click(msg.common.view)
    await screen.findByText(/无法核对脚本正文/)
    expect(screen.queryByText(script.content)).toBeNull()
  },
)
