import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { StepTypeDescriptor, TemplateParam, TemplateStep } from '../api'
import {
  chooseTarget,
  eligible,
  invalidPolicy,
  registered,
  safeOption,
  scalarParams,
  updateRows,
  valueError,
  type ConfigRow,
  type Item,
} from '../configUpdates'
import M from '../configMessages.json'
import { ComponentEditor } from '../sections/ComponentEditor'
import { TemplateEditorPage } from '../pages/TemplateEditorPage'
import { remainingIssues } from '../stepInputs'
import { ConfirmProvider } from '@/kit'

const schema: StepTypeDescriptor = {
  type: 'updateConfig',
  displayName: '更新配置',
  category: 'config',
  targetsHosts: false,
  available: true,
  inputFields: [{ key: 'configs', required: true, type: 'configUpdates' }],
}
const label = {
  id: 'label',
  name: '当前标签',
  description: '',
  disabled: false,
  disabledReason: '',
}
const a: Item = {
  id: 'a',
  labelId: label.id,
  labelName: label.name,
  name: '参数甲',
  type: 'string',
  key: 'first',
  description: '',
  disabled: false,
  disabledReason: '',
}
const b = { ...a, id: 'b', name: '参数乙', key: 'second' }
const unknown = { ...a, id: 'x', name: '未识别', type: 'unknown' }
const ordinary = { key: 'flag', label: '已声明', type: 'bool' } satisfies TemplateParam
const secret = { ...ordinary, key: 'private', label: '受保护', sensitive: true }
const params: TemplateParam[] = [ordinary, secret, { key: 'nodes', type: 'host' }]
const draft = (): ConfigRow => ({ ...chooseTarget(a), value: crypto.randomUUID(), revision: 0 })
const sourceComponent = { id: 'c', revision: 3, name: '来源', code: 'origin' }
const step = (...configs: ConfigRow[]): TemplateStep => ({
  key: 'one',
  name: '第一步',
  type: schema.type,
  config: { configs },
  sourceComponent,
})
const access = [
  'deploy.template:read',
  'deploy.template:write',
  'config.item:read',
  'config.item:write',
]
const sent: TemplateStep[] = []
const seen: URL[] = []
const page = (items: unknown[], nextCursor?: string) => Response.json({ items, nextCursor })
const error = (status: number) =>
  Response.json(
    {
      error: {
        message: '校验失败',
        details: {
          fields: [{ field: 'steps[0].config.configs[0].revision', message: '核对本行修订' }],
        },
      },
    },
    { status },
  )
type Options = {
  component?: boolean
  permissions?: string[]
  types?: StepTypeDescriptor[]
  readOnly?: boolean
  reply?: (url: URL, method: string) => Response | Promise<Response> | undefined
}
async function open(initial: TemplateStep, opts: Options = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(
    envKeys.list,
    ['main', 'other'].map((id) => ({ id, name: id, class: 'staging' })),
  )
  for (const env of ['main', 'other'])
    client.setQueryData(authKeys.navigation(env), { permissions: opts.permissions ?? access })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://local')
    const path = url.pathname
    const method = init.method || 'GET'
    seen.push(url)
    if (method === 'PUT') sent.push(JSON.parse(String(init.body)).steps[0])
    const reply = opts.reply?.(url, method)
    if (reply) return reply
    if (path.endsWith('/templates/t/versions'))
      return Response.json({
        templateId: 't',
        currentVersion: 'v1',
        revision: 'read',
        items: [{ version: 'v1', revision: 'read', current: true }],
      })
    if (path.endsWith('/step-types')) return page(opts.types ?? [schema])
    if (path.endsWith('/deploy/components/c'))
      return Response.json({ ...sourceComponent, steps: [initial] })
    if (path.endsWith('/deploy/templates/t'))
      return Response.json({
        id: 't',
        name: '配置模板',
        version: 'v1',
        revision: 'read',
        parameters: params,
        steps: [sent.at(-1) ?? initial],
        readOnly: opts.readOnly,
      })
    if (path.endsWith('/labels/candidates')) return page([label])
    if (path.endsWith('/items/candidates')) return page([a, b, unknown])
    return page([])
  })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env/apps/templates/:id/edit',
        element: opts.component ? (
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
  if (!opts.component) await tabs()
  return { client, router }
}
async function tabs() {
  await screen.findByDisplayValue('配置模板')
  fireEvent.click(screen.getByRole('tab', { name: /部署步骤/ }))
}
const row = (i = 1) => within(screen.getByRole('group', { name: '配置行 ' + i }))
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const option = async (name: string) => fireEvent.click(await screen.findByRole('radio', { name }))
const change = (node: HTMLElement, value: string) => fireEvent.change(node, { target: { value } })
const field = '配置行 1 新值'
const rev = '配置行 1 指定修订'
const input = async () => await screen.findByLabelText<HTMLInputElement>(field)
const disabled = (name: string) => screen.getByRole('button', { name }).hasAttribute('disabled')
const writes = async () => waitFor(() => expect(sent.length).toBe(1))
const pick = async (target: Item) => {
  await option(label.name)
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(await dialog.findByText(target.name))
  await click(M.apply)
}
beforeEach(() => {
  sent.length = seen.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('只接受精确可用的单字段声明及完整普通元数据', () => {
  expect(registered(schema)).toBe(true)
  for (const patch of [
    { type: 'common' },
    { targetsHosts: true },
    { available: false },
    { inputFields: [] },
    { inputFields: [{ key: 'configs', required: false, type: 'configUpdates' }] },
  ])
    expect(registered({ ...schema, ...patch })).toBe(false)
  for (const patch of [
    { type: 'pwd' },
    { type: '' },
    { type: 'future' },
    { sensitive: true },
    { disabled: true },
    { disabledReason: '暂停' },
    { key: '' },
    { labelName: '' },
    { labelId: 'other' },
    { name: ' ' },
    { secretValue: null },
    { value: null },
  ]) {
    expect(eligible({ ...a, ...patch }, label.id)).toBe(false)
  }
  expect(safeOption({ ...label, disabled: true })).toBe(false)
  for (const type of ['json', 'hosts', 'string']) expect(eligible({ ...a, type })).toBe(true)
})

it('同目标保留新值与零修订，改选不带出旧内容和服务端额外列', () => {
  const old = draft()
  expect(chooseTarget(a, old) === old).toBe(true)
  const next = chooseTarget(b, old)
  expect(
    next.pid === b.id && next.confId === label.id && !next.value && !('revision' in next),
  ).toBe(true)
  expect(Object.keys(next).sort()).toEqual(['confId', 'key', 'name', 'pid', 'type', 'value'])
  expect(updateRows({ ...step(old), config: { configs: [old], extra: false } }) === undefined).toBe(
    true,
  )
  expect(updateRows(step({ ...old, revision: -1 })) === undefined).toBe(true)
})

it('按字节、声明、引用和对象或主机结构校验，保留零、否与空格', () => {
  const check = (value: ConfigRow['value'], type = 'string', component = false) =>
    !valueError({ ...draft(), type, value }, params, component)
  for (const v of [0, false, '  ' + crypto.randomUUID() + ' ', 'a'.repeat(65536), '${flag}'])
    expect(check(v)).toBe(true)
  for (const v of [
    '',
    ' ',
    '汉'.repeat(22000),
    '${private}',
    'x${flag}',
    '${nodes}',
    '{{x}}',
    '${gone}',
  ])
    expect(check(v)).toBe(false)
  expect(check('${later}', 'string', true)).toBe(true)
  expect(scalarParams([...params, { ...ordinary, sensitive: true }]).length).toBe(0)
  expect(check(JSON.stringify({ enabled: false, n: 0 }), 'json')).toBe(true)
  expect(check('[]', 'json')).toBe(false)
  expect(check(JSON.stringify([{ hostName: crypto.randomUUID(), ip: '127.0.0.1' }]), 'hosts')).toBe(
    true,
  )
  expect(check(JSON.stringify([{}]), 'hosts')).toBe(false)
  expect(invalidPolicy({ ...step(), policy: { retryCount: 1 } })).toBe(true)
})

it('行字段错误按步骤与目标保留，改选或移除清理原定位', () => {
  const v = draft()
  const issue = { field: 'steps[0].config.configs[0].revision', message: '请复核' }
  expect(remainingIssues([issue], [step(v)], [step({ ...v, value: false })])).toHaveLength(1)
  expect(remainingIssues([issue], [step(v)], [step({ ...v, revision: 1 })])).toHaveLength(0)
  expect(remainingIssues([issue], [step(v)], [step({ ...v, pid: b.id })])).toHaveLength(0)
})

it('先选标签再按标签检索参数，游标翻页去重，未知项禁用，仅用候选', async () => {
  await open(step(), {
    reply: (url) => {
      if (url.searchParams.get('labelId') !== label.id) return
      return url.searchParams.has('cursor') ? page([a, b]) : page([a, unknown], 'next')
    },
  })
  await click(M.add)
  expect(screen.queryByLabelText(M.queryItem) === null).toBe(true)
  change(screen.getByLabelText(M.queryLabel), label.name)
  await option(label.name)
  change(await screen.findByLabelText(M.queryItem), '参数')
  expect(
    (await screen.findByText(unknown.name)).closest<HTMLButtonElement>('button')?.disabled,
  ).toBe(true)
  await click(M.more)
  fireEvent.click(await screen.findByText(b.name))
  expect(screen.getAllByRole('radio', { name: /参数甲/ }).length).toBe(1)
  await click(M.apply)
  await input()
  await click('保存模板')
  await screen.findAllByText(M.blank)
  expect(sent.length).toBe(0)
  change(await input(), crypto.randomUUID())
  await click('保存模板')
  await click('确认保存')
  await writes()
  expect(updateRows(sent[0])?.[0]?.pid).toBe(b.id)
  expect(
    seen.some((u) => u.searchParams.get('cursor') === 'next' && u.searchParams.get('q') === '参数'),
  ).toBe(true)
  expect(
    seen
      .filter((u) => u.pathname.includes('/config-center/'))
      .every((u) => u.pathname.endsWith('/candidates')),
  ).toBe(true)
})

it('取消和重选同一项保留草稿，改选须确认并清本行，其他行与组件来源不变', async () => {
  const v = draft()
  await open(step(v, { ...draft(), value: false }))
  await input()
  const edit = () => fireEvent.click(row().getByRole('button', { name: M.change }))
  edit()
  await pick(b)
  await click('取消')
  expect((await input()).value === v.value).toBe(true)
  edit()
  await pick(a)
  expect((await input()).value === v.value).toBe(true)
  edit()
  await pick(b)
  await click(M.replace)
  expect(
    (await input()).value.length === 0 && screen.getByLabelText<HTMLInputElement>(rev).value === '',
  ).toBe(true)
  change(await input(), crypto.randomUUID())
  await click('保存模板')
  await click('确认保存')
  await writes()
  const rows = updateRows(sent[0])
  expect(rows?.[0].pid === b.id && rows[1]?.value === false && rows[1]?.revision === 0).toBe(true)
  expect(sent[0].sourceComponent?.revision).toBe(sourceComponent.revision)
}, 12000)

it('重复项保持原序，保存拒绝可跳修订，修改新值不误清修订错误', async () => {
  const old = draft()
  await open(step(old, { ...draft(), value: 0 }), {
    reply: (_, method) => (method === 'PUT' ? error(422) : undefined),
  })
  await input()
  expect(
    row()
      .getByText(/最终采用/)
      .textContent?.includes('2'),
  ).toBe(true)
  await click('保存模板')
  await click('确认保存')
  await writes()
  const rows = updateRows(sent[0])
  expect(rows?.length === 2 && rows[0].value === old.value && rows[1].value === 0).toBe(true)
  fireEvent.click(await screen.findByRole('button', { name: /configs\[0\]\.revision/ }))
  expect(document.activeElement === screen.getByLabelText(rev)).toBe(true)
  change(await input(), crypto.randomUUID())
  expect(row().queryByText('核对本行修订') !== null).toBe(true)
  change(screen.getByLabelText(rev), '2')
  await waitFor(() => expect(row().queryByText('核对本行修订') === null).toBe(true))
})

it.each([403, 404, 500])('候选回验返回 %i 时隐藏输入并锁保存，重试恢复原稿', async (status) => {
  let failed = true
  const old = draft()
  await open(step(old), {
    reply: (u) => (failed && u.pathname.endsWith('/items/candidates') ? error(status) : undefined),
  })
  await screen.findAllByText(status === 500 ? M.failed : status === 403 ? M.noAccess : M.notFound)
  expect(disabled('保存模板') && screen.queryByLabelText(field) === null).toBe(true)
  failed = false
  await click(M.check)
  expect((await input()).value === old.value).toBe(true)
})

it.each(['config.item:write', 'config.item:read', 'deploy.template:write'])(
  '缺少 %s 不预取候选或展示值',
  async (name) => {
    await open(step(draft()), { permissions: access.filter((p) => p !== name) })
    await screen.findAllByText(M.protected)
    expect(screen.queryByText(M.change) === null && screen.queryByLabelText(field) === null).toBe(
      true,
    )
    expect(!screen.queryByRole('button', { name: '保存模板' }) || disabled('保存模板')).toBe(true)
    expect(seen.some((u) => u.pathname.includes('/config-center/'))).toBe(false)
  },
)

it('旧步骤缺失内容不可改、删或覆盖', async () => {
  await open({ ...step(), config: undefined })
  await screen.findAllByText(M.legacy)
  expect(disabled('保存模板')).toBe(true)
  expect(screen.queryByText(M.add) === null && screen.queryByLabelText(field) === null).toBe(true)
  expect(sent.length).toBe(0)
})

it('撤权前已加载的数据随权限更新隐藏，不能沿用旧成功', async () => {
  const { client } = await open(step(draft()))
  await input()
  await click(M.change)
  await act(async () => {
    client.setQueryData(authKeys.navigation('main'), { permissions: access.slice(0, 3) })
  })
  await screen.findAllByText(M.forbidden)
  expect(
    disabled('保存模板') &&
      screen.queryByRole('dialog') === null &&
      screen.queryByLabelText(field) === null,
  ).toBe(true)
})

it('当前候选身份变更时隐藏值，失效行不能提交', async () => {
  await open(step({ ...draft(), name: '原名称' }))
  await screen.findAllByText(M.unverified)
  await click('保存模板')
  expect(screen.queryByLabelText(field) === null && sent.length === 0).toBe(true)
})

it('切环境后忽略原环境候选迟到结果', async () => {
  let resolve!: (res: Response) => void
  const pending = new Promise<Response>((done) => {
    resolve = done
  })
  const { router } = await open(step(draft()), {
    reply: (u) =>
      u.pathname.endsWith('/items/candidates')
        ? u.pathname.includes('/main/')
          ? pending
          : page([])
        : undefined,
  })
  await screen.findByText(M.busy)
  await act(async () => {
    await router.navigate('/console/env/other/apps/templates/t/edit')
  })
  await tabs()
  await screen.findAllByText(M.unverified)
  await act(async () => {
    resolve(page([a]))
  })
  expect(
    screen.queryByLabelText(field) === null &&
      seen.some((u) => u.pathname.includes('/other/config-center/')),
  ).toBe(true)
})

it('未注册不可覆盖，旧内容不发候选校验请求', async () => {
  await open(step(draft()), { types: [] })
  await screen.findAllByText(M.unavailable)
  expect(disabled('保存模板')).toBe(true)
  expect(!seen.some((u) => u.pathname.includes('/config-center/'))).toBe(true)
})

it('对象编辑取消保留原结构，新增属性后保留嵌套、开关和数字', async () => {
  const original = JSON.stringify({ child: { off: false }, n: 0 })
  const item = { ...a, type: 'json' }
  await open(step({ ...draft(), type: 'json', value: original }), {
    reply: (u) => (u.pathname.endsWith('/items/candidates') ? page([item]) : undefined),
  })
  await click(field)
  await click(M.addProp)
  await click('取消')
  await click(field)
  expect(screen.queryByLabelText(M.property + '3') === null).toBe(true)
  await click(M.addProp)
  change(screen.getByLabelText(M.property + '3'), 'extra')
  const added = crypto.randomUUID()
  change(screen.getByLabelText(M.propValue + '3'), added)
  await click(M.apply)
  await click('保存模板')
  await click('确认保存')
  await writes()
  expect(
    updateRows(sent[0])?.[0].value ===
      JSON.stringify({ child: { off: false }, n: 0, extra: added }),
  ).toBe(true)
})

it('主机列表没有资产读取权时不请求主机，不覆盖既有内容', async () => {
  const old = JSON.stringify([{ hostName: crypto.randomUUID(), ip: '127.0.0.1' }])
  await open(step({ ...draft(), type: 'hosts', value: old }), {
    reply: (u) =>
      u.pathname.endsWith('/items/candidates') ? page([{ ...a, type: 'hosts' }]) : undefined,
  })
  await screen.findByText(M.noHosts)
  await click('保存模板')
  await click('确认保存')
  await writes()
  expect(
    !seen.some((u) => u.pathname.endsWith('/hosts')) && updateRows(sent[0])?.[0].value === old,
  ).toBe(true)
})

it('只允许选择真实主机，以主机名和地址生成列表，不带其他字段', async () => {
  const host = { id: 'h1', hostName: 'host-local', address: '127.0.0.1', lifecycleStatus: 'online' }
  await open(step({ ...draft(), type: 'hosts', value: '' }), {
    permissions: [...access, 'cmdb.asset:read'],
    reply: (u) =>
      u.pathname.endsWith('/items/candidates')
        ? page([{ ...a, type: 'hosts' }])
        : u.pathname.endsWith('/hosts')
          ? page([host])
          : undefined,
  })
  await click(field)
  await click(M.hostEdit)
  fireEvent.click(await screen.findByLabelText('选择 ' + host.hostName))
  await click('确定')
  await click(M.apply)
  await click('保存模板')
  await click('确认保存')
  await writes()
  expect(
    updateRows(sent[0])?.[0].value ===
      JSON.stringify([{ hostName: host.hostName, ip: host.address }]),
  ).toBe(true)
})

it('变量只列非敏感标量，取消替换保留原稿', async () => {
  const old = draft()
  await open(step(old))
  await input()
  const choose = async () => {
    fireEvent.mouseDown(screen.getByLabelText(M.variable + ' · ' + field))
    expect(screen.queryByTitle(secret.label) === null).toBe(true)
    fireEvent.click(await screen.findByTitle(ordinary.label))
  }
  await choose()
  await click('取消')
  expect((await input()).value === old.value).toBe(true)
  await choose()
  await click(M.confirmNew)
  await screen.findByText(M.manual)
  await click('保存模板')
  await click('确认保存')
  await writes()
  expect(updateRows(sent[0])?.[0].value === '${flag}').toBe(true)
})

it('改选时发生撤权，隐藏已填内容并禁止沿用原核对保存', async () => {
  const v = draft()
  await open(step(v), {
    reply: (url) => (url.searchParams.has('labelId') ? error(403) : undefined),
  })
  await input()
  await click(M.change)
  await option(label.name)
  await screen.findByText(M.noAccess)
  expect(
    screen.queryByRole('dialog') === null &&
      screen.queryByLabelText(field) === null &&
      disabled('保存模板'),
  ).toBe(true)
  await click(M.check)
  expect((await input()).value === v.value).toBe(true)
})

it('多目标核对读取后续页，默认不提交修订，同名旧目标不被替换', async () => {
  const v = chooseTarget(b)
  await open(step(draft(), { ...v, value: 0 }), {
    reply: (u) =>
      u.pathname.endsWith('/items/candidates')
        ? u.searchParams.has('cursor')
          ? page([b])
          : page([a], 'second')
        : undefined,
  })
  await input()
  await click('保存模板')
  await click('确认保存')
  await writes()
  expect(
    seen.some(
      (u) => u.searchParams.get('cursor') === 'second' && u.searchParams.get('limit') === '200',
    ),
  ).toBe(true)
  const item = updateRows(sent[0])?.[1]
  expect(!!item && item.pid === b.id && !('revision' in item) && item.value === 0).toBe(true)
})

it('编辑组件仅需原组件和配置权限，保存保留待模板解析的整段引用', async () => {
  const old = { ...draft(), value: '${later}' }
  await open(
    { ...step(old), sourceComponent: undefined },
    {
      component: true,
      permissions: [
        'deploy.template:read',
        'deploy.component:write',
        'config.item:read',
        'config.item:write',
      ],
    },
  )
  await screen.findByText(M.manual)
  await click('保存组件')
  await writes()
  expect(
    updateRows(sent[0])?.[0]?.value === old.value &&
      seen.some((u) => u.pathname.endsWith('/components/c')),
  ).toBe(true)
})
