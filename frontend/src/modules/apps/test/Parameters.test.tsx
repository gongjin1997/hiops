import { deployPage } from '@/testing/deployPage'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { TemplateParam } from '../api'
import { booleanValue, previewParameters, stackValues } from '../parameters'
import { Component } from '../routes'
import { ConfirmProvider } from '@/kit'

const origin = { id: 'c', name: '旧组件', revision: 3, code: 'c-1' }
const step = {
  type: 'startStep',
  key: 'a',
  name: '入口',
  config: { retained: false },
  sourceComponent: origin,
}
const params: TemplateParam[] = [
  {
    key: 'off',
    type: 'bool',
    label: '开关甲',
    defaultValue: 'false',
    description: '保留说明',
    required: true,
  },
  { key: 'on', type: 'bool', defaultValue: 'true' },
  { key: 'unset', type: 'bool' },
  { key: 'text', type: 'string', defaultValue: 'a=b', sensitive: true },
  { key: 'nodes', type: 'host', defaultValue: 'lab1,lab2' },
]
const tpl = {
  id: 't',
  name: '参数样例',
  version: 'v1',
  revision: 'read',
  parameters: params,
  steps: [step],
}
const other = { ...tpl, id: 't2', name: '另一模板' }
const root = '/api/v1/environments/a/deploy'
const detail = root + '/templates/t'
const stack = 'stacks/new?templateId=t'
const editor = 'templates/t/edit'
const sent: { method: string; path: string; body: Record<string, unknown> }[] = []
const json = (body: unknown) => Response.json(body)
const failure = (field: string) =>
  Response.json(
    { error: { message: '校验失败', details: { fields: [{ field, message: '参数值有误' }] } } },
    { status: 422 },
  )
function mount(
  page: string,
  handle?: (path: string, method: string) => Response | Promise<Response> | undefined,
  readonly = false,
  prod = false,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'tester', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [
    { id: 'a', appId: 'app', name: '甲区', class: prod ? 'production' : 'staging' },
  ])
  client.setQueryData(authKeys.navigation('a'), {
    environmentId: 'a',
    permissions: [
      'deploy.template:read',
      ...(readonly ? [] : ['deploy.template:write', 'deploy.stack:execute', 'deploy.stack:read']),
    ],
  })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    const path = url.pathname
    const method = init.method || 'GET'
    if (method !== 'GET') sent.push({ path, method, body: JSON.parse(String(init.body)) })
    if (path === detail + '/versions' || path === detail + '2/versions') {
      const row = path === detail + '/versions' ? tpl : other
      return json({
        templateId: row.id,
        currentVersion: row.version,
        revision: row.revision,
        items: [{ ...row, current: true }],
      })
    }
    const custom = handle?.(path.replace(/\/versions\/v1$/, ''), method)
    if (custom) return custom
    if (path === root + '/step-types')
      return json({
        items: [{ type: 'startStep', displayName: '开始', available: true, inputFields: [] }],
      })
    if (path === root + '/templates')
      return deployPage([tpl, other], Number(url.searchParams.get('pageSize')))
    if (path === detail + '/versions/v1') return json(tpl)
    if (path === detail + '2/versions/v1') return json(other)
    if (path === detail)
      return json(method === 'PUT' ? { id: 't', revision: 'saved', ...sent.at(-1)?.body } : tpl)
    if (path === detail + '2') return json(other)
    if (path === root + '/stacks') return Response.json({ id: 'new-stack' }, { status: 202 })
    return json({ items: [] })
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/apps/*', element: <Component /> },
      { path: '/console/env/:env/apps/stacks/new-stack', element: <span>参数回执</span> },
    ],
    { initialEntries: ['/console/env/a/apps/' + page] },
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
  return router
}

const row = (name: string) => within(screen.getByRole('group', { name }))
const click = async (title: string) =>
  fireEvent.click(await screen.findByRole('button', { name: title }))
const change = (node: HTMLElement, value: string) => fireEvent.change(node, { target: { value } })
const open = async () => {
  await screen.findByDisplayValue('参数样例')
  fireEvent.click(screen.getByRole('tab', { name: /模板参数/ }))
}
const start = () => click('开始部署')
beforeEach(() => {
  sent.length = 0
  const get = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => get(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('布尔只接受严格表达，保留未提供与显式否', () => {
  expect([false, true, 'false', 'true', ' false '].map(booleanValue)).toEqual([
    'false',
    'true',
    'false',
    'true',
    'false',
  ])
  expect([null, undefined, '', ' '].map(booleanValue)).toEqual(Array(4).fill(undefined))
  expect(['yes', 'TRUE', 0, 1, {}, '0'].map(booleanValue)).toEqual(Array(6).fill(null))
})

it('仅提交同名同类型覆盖，保留文本和主机默认值，删除和改型不带旧值', () => {
  const { inputs, rows } = stackValues(
    params,
    new Map([
      ['off', { type: 'bool', value: 'true' }],
      ['on', { type: 'bool', value: 'false' }],
      ['gone', { type: 'string', value: 'prior' }],
      ['nodes', { type: 'bool', value: 'false' }],
    ]),
  )
  expect(inputs).toEqual({ off: 'true', on: 'false' })
  expect(rows.map((r) => r.resolved)).toEqual(['true', 'false', undefined, 'a=b', 'lab1,lab2'])
  expect(rows.filter((r) => r.missing).map((r) => r.param.key)).toEqual(['unset'])
})

it('批量预览按行校验重复、非法布尔、主机和格式，文本保留等号与空格', () => {
  const p = previewParameters('# 说明\noff=no\noff=false\nnodes=x\ninvalid\nNEW= a=b ', params)
  expect(p.lines.filter((r) => r.issue).map((r) => r.line)).toEqual([2, 3, 4, 5])
  expect(p.next.at(-1)).toEqual({ key: 'NEW', type: 'string', defaultValue: ' a=b ' })
  expect(params[0].defaultValue).toBe('false')
})

it('编辑三态、只改参数，保存保留原说明、敏感标记和步骤来源', async () => {
  mount(editor)
  await open()
  expect(row('参数行 1').getByRole('switch').getAttribute('aria-checked')).toBe('false')
  expect(row('参数行 2').getByRole('switch').getAttribute('aria-checked')).toBe('true')
  expect(row('参数行 3').getByText('未设置')).toBeTruthy()
  fireEvent.click(row('参数行 1').getByRole('switch'))
  fireEvent.click(row('参数行 2').getByRole('button', { name: '清除默认值' }))
  fireEvent.click(row('参数行 3').getByRole('button', { name: /否/ }))
  await click('保存模板')
  await click('确认保存')
  await waitFor(() => expect(sent).toHaveLength(1))
  expect(sent[0].body.steps).toEqual([step])
  expect(sent[0].body.parameters).toEqual([
    { ...params[0], defaultValue: 'true' },
    { key: 'on', type: 'bool' },
    { ...params[2], defaultValue: 'false' },
    ...params.slice(3),
  ])
})

it('批量粘贴已有键须明确确认且不抹除其他字段', async () => {
  mount(editor)
  await open()
  await click('批量粘贴')
  const box = within(await screen.findByRole('dialog'))
  change(box.getByRole('textbox'), 'on=false\nnewKey=x=y')
  fireEvent.click(box.getByRole('button', { name: '解析并加入' }))
  expect(screen.getByRole('dialog')).toBeTruthy()
  fireEvent.click(box.getByRole('checkbox'))
  fireEvent.click(box.getByRole('button', { name: '解析并加入' }))
  await click('保存模板')
  await click('确认保存')
  await waitFor(() => expect(sent).toHaveLength(1))
  expect(sent[0].body.parameters).toEqual([
    params[0],
    { ...params[1], defaultValue: 'false' },
    ...params.slice(2),
    { key: 'newKey', type: 'string', defaultValue: 'x=y' },
  ])
})

it('保存拒绝自动回参数行并保留草稿', async () => {
  mount(editor, (path, m) =>
    path === detail && m === 'PUT' ? failure('parameters[2].key') : undefined,
  )
  await open()
  change(row('参数行 3').getByLabelText('参数名'), 'copy')
  fireEvent.click(screen.getByRole('tab', { name: /基础信息/ }))
  await click('保存模板')
  await click('确认保存')
  await screen.findByText(/parameters\[2\].key/)
  expect(row('参数行 3').getByDisplayValue('copy')).toBeTruthy()
})

it('只读成员可查看三态，无编辑和另存入口', async () => {
  mount(editor, undefined, true)
  await open()
  expect(row('参数行 1').getByRole('switch').hasAttribute('disabled')).toBe(true)
  expect(row('参数行 3').queryByRole('button')).toBeNull()
  for (const title of ['新增参数', '保存模板', '批量粘贴', '另存为'])
    expect(screen.queryByText(title)).toBeNull()
})

it('版本模板只能以已存参数另存，另存错误保留字段路径', async () => {
  mount(editor, (path) =>
    path === detail
      ? json({ ...tpl, readOnly: true })
      : path.endsWith('/save-as')
        ? failure('parameters[0].defaultValue')
        : undefined,
  )
  await open()
  expect(screen.queryByText('保存模板')).toBeNull()
  await click('另存为')
  await screen.findByText(/parameters\[0\].defaultValue/)
  expect(sent[0].body).not.toHaveProperty('parameters')
})

function importText(text: () => Promise<string>) {
  fireEvent.change(document.querySelector('input[type=file]')!, { target: { files: [{ text }] } })
}

it('列表导入提取模板内容，不携带文件编号、只读标记和修订，保留后端字段路径', async () => {
  mount('templates', (path) =>
    path.endsWith('/import') ? failure('parameters[0].defaultValue') : undefined,
  )
  const content = {
    name: '新模板',
    version: 'v2',
    steps: [step],
    parameters: [{ key: 'flag', type: 'bool', defaultValue: 'yes' }],
    description: '样例',
  }
  const file = {
    formatVersion: 2,
    template: {
      ...content,
      id: 'source',
      readOnly: true,
      revision: 'old',
      sourceVersionId: 'other',
    },
  }
  importText(async () => '\uFEFF' + JSON.stringify(file))
  await screen.findByText(/parameters\[0\].defaultValue/)
  expect(sent.map((s) => s.body)).toEqual([{ formatVersion: 2, template: content }])
})

it.each([
  '{"formatVersion":2,"template":{"name":"x","steps":[{"type":"startStep","sourceComponent":{"id":"c","name":"组件","revision":9007199254740993}}]}}',
  '{"name":"x","steps":[{"type":"unknown","disable":true}]}',
  '{"name":"x","steps":[{"stepType":"common"}]}',
  '{"name":"x","steps":[]}',
  '{"name":"x","steps":[{"type":"startStep","stepType":"startStep"}]}',
])('列表导入拒绝不完整、类型不支持或会丢精度的文件 %#', async (raw) => {
  mount('templates')
  await act(async () => importText(async () => raw))
  expect(sent).toEqual([])
})

it('离开列表后完成的文件读取不提交', async () => {
  const router = mount('templates')
  let done!: (value: string) => void
  const file = new Promise<string>((resolve) => {
    done = resolve
  })
  importText(() => file)
  await act(() => router.navigate('/console/env/a/apps/templates/t/edit'))
  await act(async () => done(JSON.stringify(tpl)))
  expect(sent).toEqual([])
})

it('必填布尔不静默填否，显式 false 满足必填并覆盖 true', async () => {
  mount(stack, (path) =>
    path === detail
      ? json({ ...tpl, parameters: [...params, { key: 'must', type: 'bool', required: true }] })
      : undefined,
  )
  await screen.findByRole('group', { name: 'must' })
  await start()
  await screen.findByText('请为此必填参数设置值')
  expect(sent).toHaveLength(0)
  // 提交没通过时焦点落在漏填的那一项（DESIGN.md「表单」）；布尔参数没有输入框，落在它的按钮上
  expect(row('must').getAllByRole('button')).toContain(document.activeElement)
  fireEvent.click(row('must').getByRole('button', { name: /否/ }))
  fireEvent.click(row('on').getByRole('switch'))
  await start()
  await waitFor(() => expect(sent).toHaveLength(1))
  expect(sent[0].body.parameters).toEqual({ must: 'false', on: 'false' })
})

it('刷新保留手动覆盖并更新继承值，恢复默认后不发覆盖', async () => {
  let reads = 0
  mount(stack, (path) =>
    path === detail && ++reads > 1
      ? json({ ...tpl, parameters: [{ ...params[0], defaultValue: 'true' }, ...params.slice(1)] })
      : undefined,
  )
  await screen.findByRole('group', { name: 'on' })
  fireEvent.click(row('on').getByRole('switch'))
  await click('刷新参数')
  await waitFor(() =>
    expect(row('off').getByRole('switch').getAttribute('aria-checked')).toBe('true'),
  )
  expect(row('on').getByRole('switch').getAttribute('aria-checked')).toBe('false')
  fireEvent.click(row('on').getByText('恢复默认'))
  await start()
  await waitFor(() => expect(sent).toHaveLength(1))
  expect(sent[0].body.parameters).toEqual({})
})

it('切换模板不沿用相同参数名的手填值', async () => {
  const router = mount(stack)
  await screen.findByRole('group', { name: 'on' })
  fireEvent.click(row('on').getByRole('switch'))
  await click('更换部署模板')
  const target = await screen.findByText('另一模板')
  fireEvent.click(within(target.closest('tr')!).getByRole('button', { name: '选择' }))
  await screen.findByText('已核对版本与修订')
  await click('确认选择')
  const modal = within(await screen.findByRole('dialog'))
  fireEvent.click(modal.getByRole('button', { name: '更换模板' }))
  await waitFor(() => expect(router.state.location.search).toContain('templateId=t2'))
  await waitFor(() =>
    expect(screen.getByRole('link', { name: '编辑模板' }).getAttribute('href')).toContain(
      '/t2/versions/v1',
    ),
  )
  await waitFor(() =>
    expect(row('on').getByRole('switch').getAttribute('aria-checked')).toBe('true'),
  )
  await waitFor(() =>
    expect(screen.getByRole<HTMLButtonElement>('button', { name: '开始部署' }).disabled).toBe(
      false,
    ),
  )
  await start()
  await waitFor(() => expect(sent[0]?.body).toMatchObject({ templateId: 't2', parameters: {} }))
})

it('建栈拒绝按完整键定位，已填值保留', async () => {
  mount(stack, (path) =>
    path === detail
      ? json({ ...tpl, parameters: [{ ...params[1], key: 'a.b' }] })
      : path.endsWith('/stacks')
        ? failure('parameters.a.b')
        : undefined,
  )
  await screen.findByRole('group', { name: 'a.b' })
  fireEvent.click(row('a.b').getByRole('switch'))
  await start()
  await waitFor(() => expect(row('a.b').getByText('参数值有误')).toBeTruthy())
  expect(row('a.b').getByRole('switch').getAttribute('aria-checked')).toBe('false')
})

it('读取失败无法带空参数继续提交', async () => {
  mount(stack, (p) => (p === detail ? new Response(null, { status: 503 }) : undefined))
  await screen.findByText('重试')
  await start()
  expect(sent).toHaveLength(0)
})

it('生产确认连续回车只提交一次，明确 false 不丢', async () => {
  mount(stack, undefined, false, true)
  await screen.findByRole('group', { name: 'on' })
  fireEvent.click(row('on').getByRole('switch'))
  await start()
  const modal = within(await screen.findByRole('dialog'))
  const control = modal.getByRole('textbox')
  change(control, '甲区')
  act(() => {
    for (let i = 0; i < 2; i++) fireEvent.keyDown(control, { key: 'Enter', keyCode: 13 })
  })
  await waitFor(() => expect(sent).toHaveLength(1))
  expect(sent[0].body).toMatchObject({ confirmEnvironment: '甲区', parameters: { on: 'false' } })
})

it('新增参数从文本改为开关，默认未设置，明确选择否才写入 false', async () => {
  mount(editor)
  await open()
  await click('新增参数')
  const added = row('参数行 6')
  change(added.getByLabelText('参数名'), 'newFlag')
  fireEvent.mouseDown(added.getByRole('combobox'))
  fireEvent.click(await screen.findByText('开关', { selector: "[role='option'] *" }))
  expect(added.getByText('未设置')).toBeTruthy()
  fireEvent.click(added.getByRole('button', { name: /否/ }))
  await click('保存模板')
  await click('确认保存')
  await waitFor(() =>
    expect(sent[0]?.body.parameters).toEqual([
      ...params,
      { key: 'newFlag', type: 'bool', defaultValue: 'false' },
    ]),
  )
})

it('只看未配置时，输入文本期间不移除该行', async () => {
  mount(stack, (path) =>
    path === detail ? json({ ...tpl, parameters: [{ key: 'memo', type: 'string' }] }) : undefined,
  )
  fireEvent.click(await screen.findByRole('checkbox', { name: /只看未配置/ }))
  const input = row('memo').getByRole('textbox')
  fireEvent.focus(input)
  change(input, 'a')
  expect(row('memo').getByRole('textbox')).toBe(input)
  change(input, 'a=b')
  fireEvent.blur(input)
  expect(screen.getByText('所有参数均已配置。')).toBeTruthy()
  await start()
  await waitFor(() => expect(sent[0]?.body.parameters).toEqual({ memo: 'a=b' }))
})

it('只读列表没有导入文件控件和另存入口', async () => {
  mount('templates', undefined, true)
  await screen.findByText('参数样例')
  expect(document.querySelector('input[type=file]')).toBeNull()
  expect(screen.queryByText('导入模板')).toBeNull()
  expect(screen.queryByText('另存为')).toBeNull()
  expect(sent).toHaveLength(0)
})
