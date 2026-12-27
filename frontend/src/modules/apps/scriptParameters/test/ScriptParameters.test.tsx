import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { appsKeys } from '../../api'
import { StepFields } from '../../sections/StepFields'
import M from '../../stepMessages.json'
import type { Config } from '../../stepInputs'
import { applyParams, issues, options, readParams, selection } from '../model'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const sha = 'a'.repeat(64)
const row = {
  id: 's',
  appId: 'app',
  status: 'approved',
  name: '登记脚本',
  scriptName: '登记脚本',
  type: 'shell',
  approvedSha256: sha,
  sha256: sha,
  paramRules: { zone: 'a', region: '(?i)b', flag: '.*' },
}
const base = { scriptId: 's', scriptDigest: sha, execUser: 'bound', hosts: ['h'], extra: 0 }
const config = { ...base, params: { zone: 'demo' } }
const granted = ['deploy.template:read', 'deploy.template:write', 'ops.record:read']
const fields = [
  { key: 'scriptId', type: 'string', choice: 'source', required: false },
  { key: 'scriptContent', type: 'string', choice: 'source', required: false },
  { key: 'params', type: 'stringMap', required: false },
]
const route = '/console/env/main/apps/templates/t/edit'
const cache = (items: object[]) => ({ items })
function mount(current: Config = config, perms = granted, readOnly = false, path = route) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const nav = (permissions: string[]) =>
    client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions })
  const scripts = (items: object[]) => client.setQueryData(appsKeys.scripts('main'), cache(items))
  nav(perms)
  scripts([row])
  client.setQueryData(envKeys.list, [{ id: 'main', appId: 'app' }])
  client.setQueryData(authKeys.me, { user: { id: 'viewer' } })
  const fetch = vi.fn(async () => {
    throw Error('unexpected call')
  })
  vi.stubGlobal('fetch', fetch)
  const update = vi.fn()
  const view = (cfg: Config) => (
    <MemoryRouter initialEntries={[path]}>
      <TestShell>
        <QueryClientProvider client={client}>
          <ConfirmProvider>
            <StepFields
              step={{ type: 'script', key: 's', name: '示例', config: cfg }}
              env="main"
              fields={fields}
              params={[]}
              config={cfg}
              readOnly={readOnly}
              update={update}
              issues={[]}
            />
          </ConfirmProvider>
        </QueryClientProvider>
      </TestShell>
    </MemoryRouter>
  )
  const { rerender } = render(view(current))
  return { client, nav, scripts, update, fetch, change: (cfg: Config) => rerender(view(cfg)) }
}
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const panel = () => within(screen.getByRole('dialog'))
const select = async (i: number, key: string) => {
  fireEvent.mouseDown(panel().getByRole('combobox', { name: L.name + ' ' + i }))
  fireEvent.click(await screen.findByText(key, { selector: "[role='option'] *" }))
}
const input = (i: number, v: string) =>
  fireEvent.change(panel().getByLabelText(L.value + ' ' + i), { target: { value: v } })

it('只提供未用键，按原映射写入文本，保留摘要、主机及账号', async () => {
  const { fetch, update } = mount()
  await click(L.choose)
  await click(L.add)
  await select(2, 'flag')
  input(2, 'false')
  await click(L.apply)
  expect(update).toHaveBeenCalledWith({ ...config, params: { zone: 'demo', flag: 'false' } })
  expect(fetch).not.toHaveBeenCalled()
})
it('未固定摘要也可按选中登记稿选择，不自行固定', async () => {
  const { update } = mount({ scriptId: 's' })
  await click(L.choose)
  await click(L.add)
  await select(1, 'region')
  input(1, ' 123 ')
  await click(L.apply)
  expect(update).toHaveBeenCalledWith({ scriptId: 's', params: { region: ' 123 ' } })
})
it('旧数组只更新原行且保留旧行其他字段', async () => {
  const old = { ...base, scriptParams: [{ key: 'zone', value: 'old', index: 4 }] }
  const { update } = mount(old)
  await click(L.choose)
  await select(1, 'flag')
  input(1, '0')
  await click(L.apply)
  expect(update).toHaveBeenCalledWith({
    ...old,
    scriptParams: [{ key: 'flag', value: '0', index: 4 }],
  })
})
it('失效名称不可确认，改选时保留当前文字', async () => {
  const { update } = mount({ ...base, params: { old: 'demo' } })
  await click(L.choose)
  await screen.findByText(L.unknown)
  await click(L.apply)
  expect(update).not.toHaveBeenCalled()
  await select(1, 'region')
  await click(L.apply)
  expect(update).toHaveBeenCalledWith({ ...base, params: { region: 'demo' } })
})
it('旧行重复时须修正或删除，删除不改写为映射', async () => {
  const a = { key: 'zone', value: 'A' }
  const { update } = mount({ ...base, scriptParams: [a, { ...a, value: 'B' }] })
  await click(L.choose)
  await screen.findByText(L.duplicate)
  await click(L.apply)
  expect(update).not.toHaveBeenCalled()
  await click(L.remove + ' 2')
  await click(L.apply)
  expect(update).toHaveBeenCalledWith({ ...base, scriptParams: [a] })
})
it('取消保留原值，新增未选项不能确认', async () => {
  const { update } = mount()
  await click(L.choose)
  input(1, 'next')
  await click(L.add)
  await click(L.apply)
  await screen.findByText(L.required)
  await click(msg.common.cancel)
  await click(msg.common.continueEditing)
  expect(screen.getByDisplayValue('next')).toBeTruthy()
  await click(msg.common.cancel)
  await click(msg.common.leave)
  await waitFor(() => expect(screen.queryByDisplayValue('next')).toBeNull())
  expect(screen.getByLabelText<HTMLInputElement>(L.value + ' 1').value).toBe('demo')
  expect(update).not.toHaveBeenCalled()
})
it.each(['权限', '环境', '主体', '脚本', '规则', '摘要', '只读状态的导航'])(
  '%s 变化后不能提交旧参数',
  async (kind) => {
    const { client, nav, scripts, update, change } = mount()
    await click(L.choose)
    input(1, 'old')
    await act(async () => {
      if (kind === '权限') nav(granted.slice(0, 2))
      if (kind === '环境') client.setQueryData(envKeys.list, [{ id: 'main', appId: 'other' }])
      if (kind === '主体') client.setQueryData(authKeys.me, { user: { id: 'new' } })
      if (kind === '脚本') change({ ...config, scriptId: 'next' })
      if (kind === '规则') scripts([{ ...row, paramRules: { extra: '.*' } }])
      if (kind === '摘要') scripts([{ ...row, sha256: 'b'.repeat(64) }])
      if (kind === '只读状态的导航') nav(['deploy.template:read', 'ops.record:read'])
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(update).not.toHaveBeenCalled()
  },
)
it.each([{ perms: granted.slice(0, 2) }, { perms: granted.slice(2) }])(
  '缺权隐藏入口 %#',
  ({ perms }) => {
    const { fetch } = mount(config, perms)
    expect(screen.queryByText(L.choose)).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
  },
)
it('只读展示原值，组件保留原表格', () => {
  mount(config, granted, true)
  expect(screen.getByLabelText<HTMLTextAreaElement>(L.value + ' 1').value).toBe('demo')
  expect(screen.queryByText(L.choose)).toBeNull()
  cleanup()
  mount(config, granted, false, '/console/env/main/apps/components')
  expect(screen.getByText(M.editParams)).toBeTruthy()
  expect(screen.queryByText(L.choose)).toBeNull()
})
it.each([
  { status: 'revoked' },
  { digestMismatch: true },
  { appId: 'wrong' },
  { appId: undefined },
  { id: 'foreign' },
  { environmentId: 'wrong' },
  { approvedSha256: 'b'.repeat(64) },
  { paramRules: undefined },
  { paramRules: { 'x-y': 'x' } },
  { paramRules: { x: '' } },
  { paramRules: [] },
  { paramRules: { x: 'x'.repeat(257) } },
  { paramRules: { x: 1 } },
])('拒绝错误的登记或声明 %#', (patch) => {
  expect(selection('main', 'app', config, [{ ...row, ...patch } as typeof row])).toBeUndefined()
})
it.each([
  { params: null },
  { params: { x: false } },
  { scriptParams: 'x' },
  { scriptParams: [{ key: 'x', value: 5 }] },
  { params: {}, scriptParams: [] },
])('不自动修复混源或未知数据 %#', (patch) => {
  const cfg = { ...base, ...patch }
  expect(readParams(cfg)).toBeUndefined()
  expect(applyParams(cfg, [], [])).toBeUndefined()
})
it('仅保留未用键，特殊键用自有属性提交，空声明只能移除', () => {
  const rows = [
    { key: '__proto__', value: 'false' },
    { key: 'constructor', value: '' },
  ]
  const names = ['constructor', 'zone', '__proto__']
  expect(options(names, rows, -1)).toEqual(['zone'])
  expect(options(names, rows, 1)).toEqual(['constructor', 'zone'])
  expect(JSON.stringify(applyParams(base, rows, names)?.params)).toBe(
    '{"__proto__":"false","constructor":""}',
  )
  expect(applyParams(config, rows, [])).toBeUndefined()
  expect(applyParams(config, [], [])).toEqual({ ...base, params: {} })
})
it('64 项与 2048 UTF-8 字节边界，拒绝换行和空字符', () => {
  const list = Array.from({ length: 65 }, (_, i) => ({ key: 'k' + i, value: '' })),
    names = list.map((v) => v.key)
  expect(applyParams(base, list, names)).toBeUndefined()
  expect(applyParams(base, list.slice(1), names.slice(1))).toBeDefined()
  const max = '界'.repeat(682) + 'xy'
  for (const value of [max + 'x', 'a\n', '\r', '\0'])
    expect(issues([{ key: 'k', value }], ['k'])[0].value).toBe(L.invalid)
  expect(issues([{ key: 'k', value: max }], ['k'])[0].value).toBeUndefined()
})

it('空声明只允许清除旧参数，不能新增', async () => {
  const { scripts, update } = mount()
  await act(async () => {
    scripts([{ ...row, paramRules: {} }])
  })
  await screen.findByText(L.none)
  await click(L.choose)
  expect(panel().getByRole<HTMLButtonElement>('button', { name: L.add }).disabled).toBe(true)
  await click(L.remove + ' 1')
  await click(L.apply)
  expect(update).toHaveBeenCalledWith({ ...config, params: {} })
})
it('混存旧值不进入选择器，不写回任何格式', () => {
  const { update } = mount({ ...config, scriptParams: [] })
  expect(screen.getByText(L.format)).toBeTruthy()
  expect(screen.queryByText(L.choose)).toBeNull()
  expect(update).not.toHaveBeenCalled()
})
it('F1 模板变量按文本原样保存不自行展开，抽屉明确提示建栈期按登记规则校验', async () => {
  const { fetch, update } = mount({ ...base, params: { zone: 'demo' } })
  await click(L.choose)
  expect(panel().getByText(L.hint)).toBeTruthy()
  input(1, '${envTag}-v1')
  await click(L.apply)
  expect(update).toHaveBeenCalledWith({ ...base, params: { zone: '${envTag}-v1' } })
  expect(fetch).not.toHaveBeenCalled()
})
