import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { Component } from '../routes'
import { appsKeys } from '../api'
import L from '../versions/messages.json'
import Picker from '../templatePicker/messages.json'
import Param from '../parameterMessages.json'
import { FormNavigation } from '@/kit'

const root = '/console/env/a/apps/'
const tpl = '/templates/t'
const edit = 'templates/t/edit'
const history = 'templates/t/versions/v1'
const access = [
  'deploy.template:read',
  'deploy.template:write',
  'deploy.record:read',
  'deploy.stack:execute',
]
const data = (version: string, revision: string, name: string) => ({
  id: 't',
  version,
  revision,
  name,
  description: name + '说明',
  parameters: [
    { key: 'flag', label: name + '选项', type: 'bool', defaultValue: 'false' },
    { key: 'mode', label: name + '模式', type: 'string', defaultValue: version },
  ],
  steps: [
    {
      key: 'one',
      type: 'startStep',
      name: name + '启动',
      config: { kept: 0 },
      sourceComponent: { id: 'origin', name: '来源', code: 'src', revision: 2 },
    },
  ],
})
const original = data('v1', 'rev-first', '第一版')
const current = data('v2', 'rev-read', '第二版')
const frozen = data('v2', 'rev-old', '原始修订')
const binding = {
  templateId: 't',
  templateVersion: 'v2',
  templateName: frozen.name,
  templateRevision: frozen.revision,
}
const stack = { id: 's', name: '样例栈', status: 'succeeded', executionRunId: 'run' }
const json = (body: unknown, status = 200) => Response.json(body, { status })
const fail = (status: number, message = '无法读取指定版本', field?: string) =>
  json({ error: { message, details: { fields: field ? [{ field, message }] : [] } } }, status)
type Request = {
  url: URL
  method: string
  path: string
  key: string | null
  body: Record<string, unknown>
}
type Reply = (r: Request) => Promise<Response> | Response | undefined
const calls: Request[] = []
function delayedResponse() {
  let resolve!: (r: Response) => void
  let reject!: (error: Error) => void
  const promise = new Promise<Response>((ok, fail) => {
    resolve = ok
    reject = fail
  })
  return { promise, resolve, reject }
}
const writes = () => calls.filter((r) => r.method !== 'GET')
const read = (path: string) => calls.filter((r) => r.method === 'GET' && r.path === path)
function mount(entry = edit, reply?: Reply, permissions = access, head: typeof current = current) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  qc.setQueryData(authKeys.me, { user: { id: 'tester', subjectType: 'user' } })
  qc.setQueryData(envKeys.list, [{ id: 'a', name: '甲区', class: 'staging' }])
  qc.setQueryData(authKeys.navigation('a'), { environmentId: 'a', permissions })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    const path = url.pathname.replace('/api/v1/environments/a/deploy', '')
    const request = {
      url,
      method: init.method ?? 'GET',
      path,
      key: new Headers(init.headers).get('Idempotency-Key'),
      body: JSON.parse(String(init.body ?? '{}')),
    }
    calls.push(request)
    const handled = reply?.(request)
    if (handled) return handled
    if (request.method !== 'GET') return fail(500)
    if (path === '/step-types')
      return json({ items: [{ type: 'startStep', available: true, displayName: '启动' }] })
    if (path === '/templates') {
      const { id, name, version, revision } = head
      return json({
        items: [
          {
            id,
            name,
            version,
            revision,
            stepCount: head.steps.length,
            parameterCount: head.parameters.length,
            runnable: true,
          },
        ],
      })
    }
    if (path === tpl + '/versions')
      return json({
        templateId: 't',
        currentVersion: head.version,
        revision: head.revision,
        items: [original, head].map((row) => ({
          ...row,
          current: row === head,
          stepCount: 1,
          deployCount: 17,
          runGroups: row === head ? [] : [{ id: 'group', name: '灰度组', version: 'g1' }],
          updatedBy: '维护员',
          updatedAt: '2026-12-11T10:00:00Z',
        })),
      })
    if (path === tpl || path === tpl + '/versions/v2')
      return json(url.searchParams.has('revision') ? frozen : head)
    if (path === tpl + '/versions/v1') return json(original)
    if (path.startsWith(tpl + '/versions/')) return fail(404)
    if (path === '/stacks/s') return json({ ...stack, ...binding })
    if (path === tpl + '/stack-ops')
      return json({
        templateId: 't',
        revision: 'ops-1',
        templateVersion: url.searchParams.get('version'),
        commands: [],
        statusChecks: [],
      })
    return json({ items: [] })
  })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env/apps/*',
        element: (
          <FormNavigation>
            <Component />
          </FormNavigation>
        ),
      },
    ],
    { initialEntries: [root + entry] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { qc, router }
}
const button = (name: string) => screen.findByRole('button', { name })
const click = async (name: string) => fireEvent.click(await button(name))
const change = (el: HTMLElement, value: string) => fireEvent.change(el, { target: { value } })
const field = (value: string) => screen.findByDisplayValue<HTMLInputElement>(value)
const tab = async (name: RegExp) => fireEvent.click(await screen.findByRole('tab', { name }))
const choose = async (name: string, option: string) => {
  fireEvent.mouseDown(await screen.findByRole('combobox', { name }))
  fireEvent.click(await screen.findByText(option, { selector: "[role='option'] *" }))
}
const save = async () => {
  await click('保存模板')
  await click('确认保存')
}
const branch = async (version: string) => {
  await click('另存为新版本')
  const d = within(await screen.findByRole('dialog'))
  change(d.getByLabelText('新版本号'), version)
  fireEvent.click(d.getByRole('button', { name: '保存并切换' }))
  return d
}
beforeEach(() => {
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('按真实版本列出引用、计数和更新人，历史只读，按版本读运维', async () => {
  mount()
  await field(current.name)
  await tab(/^版本/)
  expect(screen.getByText(/灰度组/).textContent).toContain('g1')
  expect(screen.getAllByText('17')).toHaveLength(2)
  expect(screen.getAllByText('维护员')).toHaveLength(2)
  await click('展开版本明细 · v1')
  expect(screen.getAllByText(/灰度组 · g1/)).toHaveLength(2)
  expect(screen.getByText(original.revision)).toBeTruthy()
  await click('收起版本明细 · v1')
  expect(
    screen.getByRole('button', { name: '展开版本明细 · v1' }).getAttribute('aria-expanded'),
  ).toBe('false')
  await choose('选择模板版本', 'v1')
  expect((await field(original.name)).disabled).toBe(true)
  expect(screen.queryByText('保存模板')).toBeNull()
  await tab(/堆栈运维/)
  expect(read(tpl + '/stack-ops').map((c) => c.url.searchParams.get('version'))).toEqual([
    'v2',
    'v1',
  ])
  expect(writes()).toEqual([])
})
it('切版和离开均确认，取消保留基础信息，确认后丢弃旧草稿', async () => {
  mount()
  change(await field(current.name), '未保存的名称')
  await choose('选择模板版本', 'v1')
  await click('继续编辑')
  await field('未保存的名称')
  await click('返回列表')
  await click('继续编辑')
  await field('未保存的名称')
  await choose('选择模板版本', 'v1')
  await click('离开')
  await field(original.name)
  expect(writes()).toEqual([])
})
it('同号覆盖使用首次读取的摘要，刷新不推进并发凭据，成功才接收新摘要', async () => {
  let head = current
  const { qc } = mount(edit, (r) => {
    if (r.path !== tpl) return
    if (r.method === 'PUT') head = { ...head, ...r.body, revision: 'rev-saved' }
    return json(head)
  })
  change(await field(current.name), '修改后')
  head = data('v2', 'rev-background', '后台内容')
  await act(async () => {
    await qc.invalidateQueries({ queryKey: appsKeys.template('a', 't') })
  })
  await click('保存模板')
  await click('取消')
  expect(writes()).toHaveLength(0)
  await save()
  await screen.findByText('模板已保存')
  expect(writes()[0].body).toMatchObject({
    name: '修改后',
    version: 'v2',
    expectedRevision: current.revision,
    steps: current.steps,
    parameters: current.parameters,
  })
  change(await field('修改后'), '再修改')
  await save()
  await waitFor(() => expect(writes()).toHaveLength(2))
  expect(writes()[1].body.expectedRevision).toBe('rev-saved')
})
it('历史另存同时核对当前修订和历史来源修订，成功跳新号，不产生覆盖', async () => {
  const next = data('v3', 'rev-new', original.name)
  const { router } = mount(history, (r) => {
    if (r.method === 'POST' && r.path === tpl + '/versions') return json(next, 201)
    if (r.path === tpl + '/versions/v3') return json(next)
  })
  await field(original.name)
  await branch('v3')
  await waitFor(() => expect(router.state.location.pathname).toContain('/versions/v3'))
  expect(writes()).toHaveLength(1)
  expect(writes()[0]).toMatchObject({
    method: 'POST',
    path: tpl + '/versions',
    body: {
      version: 'v3',
      baseVersion: 'v1',
      baseRevision: original.revision,
      expectedRevision: current.revision,
      description: original.description,
      steps: original.steps,
      parameters: original.parameters,
    },
  })
  expect(writes()[0].key).toBeTruthy()
})
it('重复号在本地拦截，后端拒绝时保留新号和原草稿', async () => {
  mount(edit, (r) => (r.method === 'POST' ? fail(422, '请换一个版本号', 'version') : undefined))
  change(await field(current.description), '草稿说明')
  const dialog = await branch('v1')
  await dialog.findByText(/版本号已存在/)
  expect(writes()).toHaveLength(0)
  change(dialog.getByLabelText('新版本号'), 'v3')
  fireEvent.click(dialog.getByRole('button', { name: '保存并切换' }))
  await dialog.findAllByText('请换一个版本号')
  expect(dialog.getByDisplayValue('v3')).toBeTruthy()
  expect(writes()[0].body.description).toBe('草稿说明')
  expect(screen.getAllByDisplayValue('草稿说明').length).toBeGreaterThan(1)
})
it.each([409, 422, 500, 0])('保存失败 %i 保留草稿，不重试，不误报成功', async (status) => {
  mount(edit, (r) => {
    if (r.method !== 'PUT') return
    if (!status) throw new TypeError()
    return fail(status, '写入被拒绝', status === 422 ? 'description' : undefined)
  })
  change(await field(current.description), '保留我')
  await save()
  if (status === 500) {
    await screen.findAllByText(msg.common.errors.internal)
    expect(screen.queryByText(/写入被拒绝/)).toBeNull()
    expect(screen.queryByRole('button', { name: msg.common.errors.copyRequestId })).toBeNull()
  } else {
    await screen.findAllByText(status ? '写入被拒绝' : msg.common.errors.network)
  }
  await field('保留我')
  expect(screen.queryByText('模板已保存')).toBeNull()
  expect(writes()).toHaveLength(1)
})
it('保存返回 500 时显示请求短号，隐藏内部原因并保留草稿', async () => {
  const requestId = 'req_1234567890abcdef12345678'
  mount(edit, (r) =>
    r.method === 'PUT'
      ? json(
          {
            error: { code: 'INTERNAL_ERROR', message: '内部写入原因', details: { requestId } },
          },
          500,
        )
      : undefined,
  )
  change(await field(current.description), '失败后的草稿')
  await save()
  await screen.findByText(msg.common.errors.requestFailed('12345678'))
  expect(screen.getByRole('button', { name: msg.common.errors.copyRequestId })).toBeTruthy()
  expect(screen.queryByText(/内部写入原因/)).toBeNull()
  await field('失败后的草稿')
  expect(screen.queryByText('模板已保存')).toBeNull()
  expect(writes()).toHaveLength(1)
})
it('历史模板另存独立副本，精确指定源版本及修订', async () => {
  mount(history, (r) => (r.method === 'POST' ? fail(409, '未复制') : undefined))
  await field(original.name)
  await click('另存为')
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0].path).toBe(tpl + '/save-as')
  expect(writes()[0].url.searchParams.get('version')).toBe('v1')
  expect(writes()[0].url.searchParams.get('revision')).toBe(original.revision)
})
it('无写权不显示新版本与副本入口', async () => {
  mount(history, undefined, ['deploy.template:read'])
  await field(original.name)
  expect(screen.queryByRole('button', { name: /^保存|另存/ })).toBeNull()
})
it('显式版本缺失不取默认详情', async () => {
  mount('templates/t/versions/missing')
  await screen.findByText('无法读取指定版本')
  expect(read(tpl)).toHaveLength(0)
  expect(screen.queryByText('保存模板')).toBeNull()
})
it('迟到的历史详情不会污染另一版本草稿', async () => {
  const pending = delayedResponse()
  const { router } = mount(history, (r) =>
    r.path === tpl + '/versions/v1' ? pending.promise : undefined,
  )
  await waitFor(() => expect(read(tpl + '/versions/v1')).toHaveLength(1))
  await act(() => router.navigate(root + edit))
  change(await field(current.name), '当前草稿')
  await act(async () => {
    pending.resolve(json(original))
  })
  await field('当前草稿')
})

it('栈只读链接固定同号旧修订，禁止修改原件', async () => {
  mount('records/stacks/s')
  const link = await screen.findByRole('link', { name: /原始修订.*v2/ })
  fireEvent.click(link)
  expect((await field(frozen.name)).disabled).toBe(true)
  expect(read(tpl + '/versions/v2')[0].url.searchParams.get('revision')).toBe('rev-old')
  expect(screen.queryByText('保存模板')).toBeNull()
  expect(read(tpl)).toHaveLength(0)
})
it('组栈逐成员呈现冻结修订，只有栈读权时不取模板', async () => {
  mount(
    'records/stacks/s',
    (r) =>
      r.path === '/stacks/s'
        ? json({
            ...stack,
            runGroupId: 'group',
            members: [
              { ...binding, key: 'm1' },
              { ...binding, key: 'm2', templateVersion: 'v1', templateRevision: 'rev-first' },
            ],
          })
        : undefined,
    ['deploy.record:read'],
  )
  await screen.findByText('rev-old')
  await screen.findByText('rev-first')
  expect(screen.queryByRole('link')).toBeNull()
  expect(calls.some((c) => c.path.startsWith('/templates'))).toBe(false)
})
it('再次部署的关联服务是可修改的，按当前模板读取参数', async () => {
  mount('records/new?templateId=t&templateVersion=v1&serviceName=orders-api')
  await field('v1')
  const input = await screen.findByDisplayValue('orders-api')
  change(input, 'stock-api')
  expect(screen.getByDisplayValue('stock-api')).toBe(input)
})

it('建栈按所选版本读取参数，防连点，网络不明时同意图复用幂等键', async () => {
  const pending = delayedResponse()
  mount('records/new?templateId=t', (r) =>
    r.path === '/stacks' && r.method === 'POST' ? pending.promise : undefined,
  )
  await field('v2')
  await choose('选择模板版本', 'v1')
  change(await field('v1'), '覆盖值')
  const submit = await button('开始部署')
  fireEvent.click(submit)
  fireEvent.click(submit)
  await waitFor(() => expect(writes()).toHaveLength(1))
  await act(async () => {
    pending.reject(new TypeError())
  })
  await screen.findByText(msg.common.errors.network)
  await click('开始部署')
  await waitFor(() => expect(writes()).toHaveLength(2))
  expect(writes()[0].key).toBeTruthy()
  expect(writes()[1].key).toBe(writes()[0].key)
  expect(writes()[0].body).toMatchObject({
    templateId: 't',
    templateVersion: 'v1',
    templateRevision: original.revision,
    parameters: { mode: '覆盖值' },
  })
})
it.each([
  'templateVersion=',
  'sourceRevision=r',
  'templateVersion=v1&sourceRevision=',
  'templateVersion=v1&sourceRevision=r&sourceRevision=r2',
  'templateVersion=v1&templateVersion=v2',
  'templateId=t&templateVersion=v1',
])('建栈版本选择有歧义时拒绝自动套用 %s', async (search) => {
  const { router } = mount('records/new?templateId=t&' + search)
  await screen.findByText(L.unavailable)
  expect((await button('开始部署')).hasAttribute('disabled')).toBe(true)
  expect(
    read(tpl).length + read(tpl + '/versions/v1').length + read(tpl + '/versions/v2').length,
  ).toBe(0)
  expect(router.state.location.search).toBe('?templateId=t&' + search)
  expect(writes()).toHaveLength(0)
})
it('建栈仅未指定版本时选当前版本，随后锁定地址', async () => {
  const { router } = mount('records/new?templateId=t')
  await field('v2')
  expect(router.state.location.search).toBe('?templateId=t&templateVersion=v2')
  expect(read(tpl)).toHaveLength(0)
})
it.each([
  ['records/new?templateId=t&templateVersion=v1', { ...original, id: 'wrong' }],
  ['records/new?templateId=t&templateVersion=v1', current],
  ['templates/t/versions/v1/revisions/rev-old', original],
] as const)('详情与请求不一致时不能操作 %s', async (entry, response) => {
  mount(entry, (r) => (r.path === tpl + '/versions/v1' ? json(response) : undefined))
  await screen.findByText(L.unavailable)
  expect(screen.queryByRole('link', { name: '编辑模板' })).toBeNull()
  expect(screen.queryByRole('button', { name: '保存模板' })).toBeNull()
  expect(screen.queryByText(response.name + '启动')).toBeNull()
  expect(writes()).toHaveLength(0)
})
it('建栈按地址切换版本保留名称并清除旧版覆盖', async () => {
  const { router } = mount('records/new?templateId=t&templateVersion=v1')
  change(await field('v1'), '临时选项')
  change(screen.getByLabelText('部署名称'), '门户-演练')
  await act(async () => {
    await router.navigate(root + 'records/new?templateId=t&templateVersion=v2')
  })
  await field('v2')
  expect(screen.queryByDisplayValue('临时选项')).toBeNull()
  expect(screen.getByDisplayValue('门户-演练')).toBeTruthy()
  expect(writes()).toHaveLength(0)
})
it('建栈显式未知版本禁止提交', async () => {
  mount('records/new?templateId=t&templateVersion=gone')
  await screen.findByText('无法读取指定版本')
  expect((await button('开始部署')).hasAttribute('disabled')).toBe(true)
  expect(read(tpl)).toHaveLength(0)
})
const groupDeploy = {
  revision: 'resolved',
  members: [
    {
      key: 'a',
      templateId: 't',
      templateName: '甲模板',
      templateVersion: 'v1',
      templateRevision: 'rev',
    },
  ],
  parameters: [],
  parameterMembers: {},
  steps: [{ key: 'a:start', name: '第一版启动', type: 'startStep', disable: false }],
}
it('成员引用的版本不存在时写明，不拿别的版本顶替', async () => {
  const group = { id: 'g', name: '组合模板甲', version: 'g1', revision: 'r1' }
  mount('templates/groups', (r) => {
    if (r.path === '/run-groups') return json({ items: [{ ...group, memberCount: 2 }] })
    if (r.path === '/run-groups/g')
      return json({
        ...group,
        deployment: { ...groupDeploy, issues: ['找不到成员模板，请刷新后重新选择'] },
        members: [
          { key: 'a', templateId: 't', templateVersion: 'v1' },
          { key: 'c', templateId: 't', templateVersion: 'gone' },
        ],
      })
  })
  await click('组合模板甲')
  await screen.findByText('第一版启动')
  await screen.findByText(/找不到成员模板/)
  expect(screen.queryByText('第二版启动')).toBeNull()
  expect(writes()).toEqual([])
})

it.each(['', ' ', '.', '..', 'a/b', 'a#b', 'x'.repeat(65)])(
  '版本号不合法时不写入 %#',
  async (value) => {
    mount()
    await field(current.name)
    const d = await branch(value)
    await d.findByText(/1 至 64/)
    expect(writes()).toHaveLength(0)
  },
)
it('409 新版本重复后修改版号可继续，过期凭据不随刷新改变', async () => {
  let changed = false
  const { qc } = mount(history, (r) => {
    if (r.method === 'POST')
      return fail(409, writes().length === 1 ? '该模板版本号已存在，请使用新版本号' : '已过期')
    if (changed && r.path === tpl + '/versions')
      return json({
        templateId: 't',
        revision: 'replacement',
        currentVersion: 'v2',
        items: [
          { ...original, current: false },
          { ...current, revision: 'replacement', current: true },
        ],
      })
  })
  await field(original.name)
  changed = true
  await act(async () => {
    await qc.invalidateQueries({ queryKey: appsKeys.template('a', 't') })
  })
  const d = await branch('v3')
  await d.findByText(/该模板版本号已存在/)
  change(d.getByLabelText('新版本号'), 'v4')
  fireEvent.click(d.getByRole('button', { name: '保存并切换' }))
  await d.findByText('已过期')
  expect(writes().map((c) => c.body.expectedRevision)).toEqual([current.revision, current.revision])
  expect(writes().map((c) => c.body.version)).toEqual(['v3', 'v4'])
  expect(writes()[0].key).not.toBe(writes()[1].key)
})
it('读取版本记录失败后可以重试，失败时不允许覆盖', async () => {
  let denied = true
  mount(edit, (r) =>
    denied && r.path === tpl + '/versions' ? fail(500, '暂时无法读取') : undefined,
  )
  await field(current.name)
  expect(screen.queryByText('保存模板')).toBeNull()
  denied = false
  await click('重新读取版本')
  await button('保存模板')
  expect(read(tpl + '/versions')).toHaveLength(2)
  expect(writes()).toHaveLength(0)
})
it('版本列表为空或未返回摘要时不开放保存和建版', async () => {
  mount(edit, (r) =>
    r.path === tpl + '/versions' ? json({ templateId: 't', items: [] }) : undefined,
  )
  await field(current.name)
  await tab(/^版本/)
  await screen.findByText('没有版本记录')
  expect(screen.queryByText('另存为新版本') || screen.queryByText('保存模板')).toBeNull()
})
it('存在运维草稿时取消切版不丢字段，不能直接生成新号', async () => {
  mount()
  await field(current.name)
  await tab(/堆栈运维/)
  await click('添加命令')
  change(screen.getAllByRole('textbox')[0], '草稿命令')
  await choose('选择模板版本', 'v1')
  await click('继续编辑')
  await field('草稿命令')
  await click('另存为新版本')
  await screen.findByText(/请先保存或放弃修改/)
  expect(writes()).toEqual([])
})
it('指定版本建栈失败恢复参数，换版取消保留、确认清空', async () => {
  mount('records/new?templateId=t&templateVersion=v1', (r) =>
    r.method === 'POST' ? fail(422, '请检查参数') : undefined,
  )
  change(await field('v1'), '手填值')
  await click('开始部署')
  await screen.findByText('请检查参数')
  await field('手填值')
  await choose('选择模板版本', 'v2 · 当前')
  fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: '取消' }))
  await field('手填值')
  await choose('选择模板版本', 'v2 · 当前')
  await click('更换模板')
  await field('v2')
  expect(screen.queryByDisplayValue('手填值')).toBeNull()
  expect(writes()).toHaveLength(1)
})
it.each([edit + '?version=v1', history + '?revision=rev-first'])(
  '编辑只按路径读取版本，拒绝混用查询参数 %s',
  async (entry) => {
    mount(entry)
    await screen.findByText(L.unavailable)
    expect(calls.some((r) => r.path.startsWith(tpl))).toBe(false)
  },
)
it('基础软件的执行修订只读，不显示复制、切换版本或运维维护入口', async () => {
  mount('templates/t/versions/v2/revisions/rev-old', (r) =>
    r.path === tpl + '/versions/v2' ? json({ ...frozen, foundation: true }) : undefined,
  )
  expect((await field(frozen.name)).disabled).toBe(true)
  expect(read(tpl + '/versions')).toHaveLength(0)
  expect(screen.queryByRole('button', { name: /另存|前往部署|保存模板/ })).toBeNull()
  expect(screen.queryByRole('tab', { name: /堆栈运维|版本/ })).toBeNull()
})

it('冻结修订可另存环境副本，保留原始版本与修订', async () => {
  const { router } = mount('templates/t/versions/v2/revisions/rev-old', (r) => {
    if (r.path === tpl + '/save-as') return json({ ...frozen, id: 'new', name: '独立模板' }, 201)
    if (r.path === '/templates/new') return json({ ...frozen, id: 'new', name: '独立模板' })
  })
  await field(frozen.name)
  await click('另存为')
  await waitFor(() => expect(router.state.location.pathname).toContain('/new/edit'))
  expect(writes()).toHaveLength(1)
  expect(writes()[0].url.searchParams.get('revision')).toBe('rev-old')
  expect(writes()[0].path).toBe('/templates/t/save-as')
  expect(writes()[0].body).not.toHaveProperty('steps')
})
it('权限在确认前收回时不写入', async () => {
  const { qc } = mount()
  await field(current.name)
  await click('保存模板')
  await act(async () => {
    qc.setQueryData(authKeys.navigation('a'), {
      environmentId: 'a',
      permissions: ['deploy.template:read'],
    })
  })
  await waitFor(() => expect(screen.queryByText('保存模板')).toBeNull())
  await click('确认保存')
  await act(async () => {
    await Promise.resolve()
  })
  expect(writes()).toHaveLength(0)
})

it('当前草稿另存新号不重复确认，参数和步骤与修改一并提交', async () => {
  const { router } = mount(edit, (r) => {
    if (r.method === 'POST' || r.path.endsWith('/versions/v3'))
      return json(
        { ...current, name: '新名称', version: 'v3', revision: 'new' },
        r.method === 'POST' ? 201 : 200,
      )
  })
  change(await field(current.name), '新名称')
  await branch('v3')
  await waitFor(() => expect(router.state.location.pathname).toContain('/versions/v3'))
  expect(screen.queryByText('离开此页？')).toBeNull()
  expect(writes()).toHaveLength(1)
  expect(writes()[0].body).toMatchObject({
    name: '新名称',
    steps: current.steps,
    parameters: current.parameters,
    version: 'v3',
    expectedRevision: current.revision,
    baseVersion: 'v2',
  })
})
it('组合模板提交选定组版本，失败保留输入', async () => {
  const group = { id: 'g', name: '指定组合模板', version: 'g1', revision: 'r1' }
  mount('templates/groups', (r) => {
    if (r.method === 'POST') return fail(409, '组合模板已更改')
    if (r.path === '/run-groups') return json({ items: [{ ...group, memberCount: 1 }] })
    if (r.path === '/run-groups/g')
      return json({
        ...group,
        deployment: groupDeploy,
        members: [{ key: 'a', templateId: 't', templateVersion: 'v1' }],
      })
  })
  await click('部署')
  await waitFor(() =>
    expect((screen.getByRole('button', { name: '开始部署' }) as HTMLButtonElement).disabled).toBe(
      false,
    ),
  )
  change(screen.getByLabelText('部署名称'), '不重复执行')
  await click('开始部署')
  await screen.findByText(/配置或模板已经变化/)
  expect(screen.getByDisplayValue('不重复执行')).toBeTruthy()
  expect(writes()).toHaveLength(1)
  expect(writes()[0].body).toEqual({
    templateKind: 'group',
    templateId: 'g',
    templateVersion: 'g1',
    templateRevision: 'resolved',
    name: '不重复执行',
    parameters: {},
  })
  expect(writes()[0].key).toBeTruthy()
})
it('已确认的覆盖遇到 409，只有主动确认丢弃才重新读取当前版', async () => {
  let other = false
  mount(edit, (r) => {
    if (r.method === 'PUT') return fail(409, '修订过期')
    if (r.path === tpl && other) return json({ ...current, description: '外部编辑的说明' })
  })
  change(await field(current.description), '我的修改')
  await save()
  await screen.findByText('修订过期')
  other = true
  await click('重新读取版本')
  await click('继续编辑')
  await field('我的修改')
  await click('重新读取版本')
  await click('放弃修改并重读')
  await field('外部编辑的说明')
  expect(writes()).toHaveLength(1)
})
it('模板列表的部署带明确版号，切到历史版后摘要与参数使用同一份详情', async () => {
  const { router } = mount('templates')
  await click('部署')
  await waitFor(() => expect(router.state.location.search).toContain('templateVersion=v2'))
  await field('v2')
  await choose('选择模板版本', 'v1')
  await field('v1')
  expect(screen.getByRole('link', { name: '编辑模板' }).getAttribute('href')).toContain(
    '/t/versions/v1',
  )
  expect(screen.getByText('第一版启动')).toBeTruthy()
  expect(screen.queryByText('第二版启动')).toBeNull()
})
it('同号已改写时强制按冻结修订读取，404 不查当前详情也不读运维', async () => {
  mount('templates/t/versions/v2/revisions/gone', (r) =>
    r.path.endsWith('/versions/v2') ? fail(404) : undefined,
  )
  await screen.findByText('无法读取指定版本')
  expect(read(tpl + '/versions/v2').map((r) => r.url.search)).toEqual(['?revision=gone'])
  expect(read(tpl).length + read(tpl + '/stack-ops').length).toBe(0)
})

const zero = data('v0', 'rev-zero', '零版')
function mountVersions(refuse: { value: boolean }) {
  let rows = [zero, original, current]
  return mount(edit, (r) => {
    if (r.method === 'GET' && r.path === tpl + '/versions')
      return json({
        templateId: 't',
        currentVersion: 'v2',
        revision: current.revision,
        items: rows.map((row) => ({
          ...row,
          current: row === current,
          stepCount: 1,
          deployCount: 3,
          updatedBy: '维护员',
          updatedAt: '2026-12-11T10:00:00Z',
          runGroups: row === original ? [{ id: 'group', name: '灰度组', version: 'g1' }] : [],
        })),
      })
    if (r.method !== 'DELETE') return undefined
    if (refuse.value) return fail(409, '模板或组合模板已更改，请刷新后重试')
    rows = rows.filter((row) => row !== zero)
    return json({ deleted: true, version: 'v0' })
  })
}
const versionRow = async (version: string) =>
  within(
    (await screen.findByRole('button', { name: '展开版本明细 · ' + version })).closest(
      'tr',
    ) as HTMLElement,
  )
const openMore = async (version: string) =>
  fireEvent.click((await versionRow(version)).getByRole('button', { name: /更多/ }))

it('版本页签删除：当前版本和被组合模板引用的版本禁用并写明原因；历史版本确认后带修订删除，失败留在确认框', async () => {
  const refuse = { value: true }
  mountVersions(refuse)
  await field(current.name)
  await tab(/^版本/)
  expect((await versionRow('v0')).queryByRole('button', { name: '删除' })).toBeNull()
  await openMore('v2')
  const currentItem = (await screen.findAllByRole('menuitem')).find((i) =>
    i.textContent?.includes('当前版本不能删除'),
  )
  expect(currentItem?.getAttribute('aria-disabled')).toBe('true')
  await openMore('v1')
  await waitFor(() =>
    expect(
      screen
        .getAllByRole('menuitem')
        .find((i) => i.textContent?.includes('被组合模板引用：灰度组 · g1'))
        ?.getAttribute('aria-disabled'),
    ).toBe('true'),
  )
  await openMore('v0')
  fireEvent.click(await screen.findByRole('menuitem', { name: '删除' }))
  const ask = within(await screen.findByRole('dialog'))
  expect(ask.getByText('删除模板版本 v0')).toBeTruthy()
  expect(ask.getByText(/仍能查看创建时的修订/)).toBeTruthy()
  expect(ask.queryByRole('textbox')).toBeNull()
  fireEvent.click(ask.getByRole('button', { name: '删除' }))
  expect(await ask.findByText('模板或组合模板已更改，请刷新后重试')).toBeTruthy()
  refuse.value = false
  fireEvent.click(ask.getByRole('button', { name: '删除' }))
  expect(await screen.findByText('版本已删除')).toBeTruthy()
  await waitFor(() =>
    expect(screen.queryByRole('button', { name: '展开版本明细 · v0' })).toBeNull(),
  )
  expect(writes().map((w) => [w.method, w.path, w.url.search])).toEqual([
    ['DELETE', tpl + '/versions/v0', '?revision=rev-zero'],
    ['DELETE', tpl + '/versions/v0', '?revision=rev-zero'],
  ])
})

it('生产环境删除版本要输入版本号', async () => {
  const { qc } = mountVersions({ value: false })
  act(() => qc.setQueryData(envKeys.list, [{ id: 'a', name: '甲区', class: 'production' }]))
  await field(current.name)
  await tab(/^版本/)
  await openMore('v0')
  fireEvent.click(await screen.findByRole('menuitem', { name: '删除' }))
  const ask = within(await screen.findByRole('dialog'))
  expect(ask.getByText('删除模板版本 v0')).toBeTruthy()
  const ok = ask.getByRole<HTMLButtonElement>('button', { name: '删除' })
  expect(ok.disabled).toBe(true)
  change(ask.getByRole('textbox'), 'v0')
  expect(ok.disabled).toBe(false)
  fireEvent.click(ok)
  expect(await screen.findByText('版本已删除')).toBeTruthy()
  expect(writes().map((w) => w.url.search)).toEqual(['?revision=rev-zero'])
})

it('没有模板写权限时版本行只有查看和导出', async () => {
  mount(edit, undefined, ['deploy.template:read', 'deploy.record:read'])
  await field(current.name)
  await tab(/^版本/)
  const row = await versionRow('v1')
  expect(row.getByRole('button', { name: '查看' })).toBeTruthy()
  expect(row.getByRole('button', { name: '导出' })).toBeTruthy()
  expect(row.queryByRole('button', { name: /更多/ })).toBeNull()
})

it('从保存过的模板直接进入部署，保留所选修订，只在表单确认后执行', async () => {
  const { router } = mount()
  await click(L.deploy)
  await field(current.version)
  expect(router.state.location.search).toBe(
    '?templateId=t&templateVersion=v2&sourceRevision=rev-read',
  )
  expect(writes()).toEqual([])
})
it('修改未保存的步骤不能跳过保存直接部署', async () => {
  mount()
  change(await field(current.name), '未保存')
  expect(screen.queryByRole('button', { name: L.deploy })).toBeNull()
})
it('所选版本被别人改过时必须先读取新修订，不能按有变化的内容直接执行', async () => {
  const { router } = mount('records/new?templateId=t&templateVersion=v2&sourceRevision=before')
  await screen.findByText(Picker.changed)
  expect((await button('开始部署')).hasAttribute('disabled')).toBe(true)
  expect(screen.queryByText(current.steps[0].name)).toBeNull()
  await click(Picker.loadRevision)
  await field(current.version)
  expect(router.state.location.search).toContain('sourceRevision=rev-read')
  expect(writes()).toEqual([])
})

it('刷新时所选修订已变化，先确认再清除手填值和切换修订', async () => {
  let modified = false
  const { router } = mount(
    'records/new?templateId=t&templateVersion=v2&sourceRevision=rev-read',
    (r) =>
      modified && r.path === tpl + '/versions/v2'
        ? json({ ...current, revision: 'rev-changed' })
        : undefined,
  )
  change(await field('v2'), '手工设置')
  modified = true
  await click(Param.refresh)
  await screen.findByText(Picker.changed)
  await click(Picker.loadRevision)
  const d = within(await screen.findByRole('dialog'))
  expect(d.getByText(Param.replace)).toBeTruthy()
  expect(router.state.location.search).toContain('sourceRevision=rev-read')
  fireEvent.click(d.getByRole('button', { name: Param.switchTemplate }))
  await field('v2')
  expect(router.state.location.search).toContain('sourceRevision=rev-changed')
  expect(writes()).toEqual([])
})
