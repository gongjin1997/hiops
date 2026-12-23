import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { TemplateEditorPage } from '../../../pages/TemplateEditorPage'
import { ComponentEditor } from '../../../sections/ComponentEditor'
import L from '../../messages.json'
import J from '../messages.json'
import { ConfirmProvider } from '@/kit'

vi.mock('@/domain/Code/Code', () => ({
  CodeEditor: ({
    value,
    onChange,
    language,
    ariaLabel,
  }: {
    value: string
    onChange: (v: string) => void
    language: string
    ariaLabel: string
  }) => (
    <textarea
      aria-label={ariaLabel}
      lang={language}
      value={value}
      onChange={(e) => onChange(e.target.value)}
    />
  ),
}))

const env = '/api/v1/environments/main'
const grants = ['deploy.template:read', 'deploy.template:write', 'env.settings:read']
const rule = {
  id: 'a',
  name: '演示规则',
  appId: 'app',
  httpsPrefix: 'https://demo.invalid/fixture',
  authType: 'none',
  hasCredentials: false,
}
const base = {
  execMachine: 'local',
  apiType: 'POST',
  apiUrl: rule.httpsPrefix,
  ruleId: 'a',
  authType: 'none',
  bodyFormat: 'json',
  timeoutSeconds: 13,
  successCode: '201',
  header: [{ key: 'X-Mode', value: 'demo' }],
}
const keys = [
  'execMachine',
  'apiUrl',
  'apiType',
  'ruleId',
  'authType',
  'header',
  'receiveParams',
  'bodyFormat',
  'bodyFields',
  'body',
  'timeoutSeconds',
  'successCode',
  'successTexts',
]
const kinds: Record<string, string> = {
  header: 'headers',
  receiveParams: 'params',
  bodyFields: 'bodyFields',
  timeoutSeconds: 'integer',
  successTexts: 'stringList',
}
const inputs = keys.map((key) => ({
  key,
  type: kinds[key] ?? 'string',
  required: ['apiUrl', 'apiType'].includes(key),
}))
const table = { bodyFields: [{ key: 'active', type: 'boolean', value: false }] }
const text = '[{"active":false,"id":9007199254740993}, [1,2]]'
const marker = 'fixture-hidden'
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const editor = () => screen.findByRole<HTMLTextAreaElement>('textbox', { name: J.open })
const type = async (value: string) => fireEvent.change(await editor(), { target: { value } })
const save = async () => {
  await click('保存模板')
  await click('确认保存')
}
interface Options {
  perms?: string[]
  denied?: boolean
  reject?: boolean
  component?: boolean
  readOnly?: boolean
}
async function mount(patch: object, options: Options = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const nav = (permissions: string[]) =>
    client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions })
  nav(options.perms ?? (options.component ? [...grants, 'deploy.component:write'] : grants))
  client.setQueryData(envKeys.list, [{ id: 'main', appId: 'app' }])
  const writes: Record<string, unknown>[] = []
  const calls: string[] = []
  const path = env + (options.component ? '/deploy/components/c' : '/deploy/templates/t')
  const record = {
    id: options.component ? 'c' : 't',
    code: 'demo',
    name: '普通模板',
    version: 'v1',
    revision: options.component ? 1 : 'rev',
    parameters: [],
    readOnly: !!options.readOnly,
    steps: [{ key: 's', type: 'sendAPI', name: '接口示例', config: { ...base, ...patch } }],
  }
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const p = new URL(url, 'http://localhost').pathname
    calls.push(p)
    if (init.method === 'PUT' && p === env + '/deploy/templates/t') {
      const body = JSON.parse(String(init.body))
      writes.push(body.steps[0].config)
      if (options.reject)
        return Response.json(
          {
            error: {
              message: marker,
              details: {
                fields: [{ field: 'steps[0].config.body', message: marker }],
              },
            },
          },
          { status: 422 },
        )
      record.steps = body.steps
    } else if (init.method !== 'GET' || !p.startsWith(env)) throw Error('Unexpected request')
    if (p === path) return Response.json(record)
    if (p === path + '/versions')
      return Response.json({
        templateId: 't',
        currentVersion: 'v1',
        revision: 'rev',
        items: [{ version: 'v1', revision: 'rev', current: true }],
      })
    if (p.endsWith('/step-types'))
      return Response.json({
        items: [
          {
            type: 'sendAPI',
            displayName: L.api,
            category: 'external',
            available: true,
            targetsHosts: false,
            requires: ['api_call_rule'],
            inputFields: inputs,
          },
        ],
      })
    if (p.endsWith('/api-call-rules'))
      return Response.json({
        items: options.denied
          ? [
              { ...rule, authType: 'bearer' },
              { ...rule, id: 'other', httpsPrefix: 'https://other.invalid' },
            ]
          : [rule],
      })
    return Response.json({ items: [] })
  })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env/apps/templates/:id/edit',
        element: options.component ? (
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
  if (!options.component) {
    await screen.findByDisplayValue('普通模板')
    fireEvent.click(screen.getByRole('tab', { name: /部署步骤/ }))
  }
  return { writes, calls, nav }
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

it('确认后只保留正文，表格不可写，内存提交和重开保留完整字符及配置', async () => {
  const { writes } = await mount(table)
  await click(J.open)
  expect((await editor()).lang).toBe('json')
  await screen.findByText(J.replace)
  await type(text)
  await click(J.apply)
  expect(
    (await screen.findByRole<HTMLButtonElement>('button', { name: L.add + L.fields })).disabled,
  ).toBe(true)
  await save()
  await waitFor(() => expect(writes).toEqual([{ ...base, body: text }]))
  cleanup()
  await mount(writes[0])
  await click(J.edit)
  expect((await editor()).value).toBe(text)
})

it('取消切换后保留表格原布尔值', async () => {
  const { writes } = await mount(table)
  await click(J.open)
  await editor()
  await click('取消')
  await save()
  await waitFor(() => expect(writes).toEqual([{ ...base, ...table }]))
})

it('改回表格需确认。取消保持原始 JSON，再确认时清除正文', async () => {
  const { writes } = await mount({ body: text })
  await click(J.table)
  await click(L.keep)
  await screen.findByText(J.edit)
  await click(J.table)
  await click(L.confirm)
  await screen.findByText(J.open)
  await save()
  await waitFor(() => expect(writes).toEqual([base]))
})

it('改用 GET 取消无损，确认后没有任何正文来源', async () => {
  const { writes } = await mount({ body: text })
  const get = async () => {
    fireEvent.mouseDown(await screen.findByLabelText(L.method))
    fireEvent.click(await screen.findByTitle('GET'))
    await screen.findByText(J.clear)
  }
  await get()
  await click(L.keep)
  await screen.findByText(J.edit)
  await get()
  await click(L.confirm)
  await waitFor(() => expect(screen.queryByText(J.edit)).toBeNull())
  await save()
  await waitFor(() => expect(writes).toEqual([{ ...base, apiType: 'GET', bodyFormat: 'none' }]))
})

it('错误和敏感粘贴不能应用，修正后可提交', async () => {
  const { writes } = await mount({})
  await click(J.open)
  for (const [value, problem] of [
    ['{"n":1,"n":2}', J.duplicate],
    ['["${a}"]', J.dynamic],
    ['[', J.invalid],
    ['{"clientSecret":"' + marker + '"}', L.protected],
  ]) {
    await type(value)
    await click(J.apply)
    await screen.findByText(problem)
    expect(document.body.innerHTML.includes(marker)).toBe(false)
    expect(writes).toHaveLength(0)
  }
  await type(text)
  await click(J.apply)
  await save()
  await waitFor(() => expect(writes).toEqual([{ ...base, body: text }]))
})

it('撤权时退出编辑，不写入未确认草稿', async () => {
  const { nav, writes } = await mount({ body: text })
  await click(J.edit)
  await type('[]')
  await act(async () => {
    nav(grants.slice(0, 2))
  })
  await screen.findAllByText(L.denied)
  expect(screen.queryByRole('dialog')).toBeNull()
  await act(async () => {
    nav(grants)
  })
  await click(J.edit)
  expect((await editor()).value).toBe(text)
  expect(writes).toHaveLength(0)
})

it('规则缺少认证配置，其他规则可用也不允许打开正文', async () => {
  const { writes } = await mount({ body: text }, { denied: true })
  const btn = await screen.findByRole<HTMLButtonElement>('button', { name: J.edit })
  expect(btn.disabled).toBe(true)
  await click('保存模板')
  await screen.findAllByText(L.missingCred)
  expect(writes).toHaveLength(0)
})

it('提交被拒仅显示本地提示，重新打开保留原始文字', async () => {
  const { writes } = await mount({}, { reject: true })
  await click(J.open)
  await type(text)
  await click(J.apply)
  await save()
  await screen.findAllByText(L.badBody)
  await click(J.edit)
  expect((await editor()).value).toBe(text)
  expect(document.body.innerHTML.includes(marker)).toBe(false)
  expect(writes).toHaveLength(1)
})

it.each([{ component: true }, { perms: grants.slice(0, 2) }, { readOnly: true }])(
  '非普通可写入口不显示或提交正文 %#',
  async (options) => {
    const { calls, writes } = await mount({ body: '{"x":"' + marker + '"}' }, options)
    await screen.findAllByText(
      options.component ? L.legacy : options.readOnly ? L.readonly : L.denied,
    )
    expect(screen.queryByText(J.edit)).toBeNull()
    expect(document.body.innerHTML.includes(marker)).toBe(false)
    if (!options.component) expect(calls.some((c) => c.endsWith('/api-call-rules'))).toBe(false)
    expect(writes).toHaveLength(0)
  },
)

it('组件表格继续沿用原入口', async () => {
  await mount(table, { component: true })
  await screen.findByLabelText(L.url)
  expect(screen.queryByText(J.open)).toBeNull()
})

it('改动单个值保留旧稿的混合换行', async () => {
  const before = '{\r\n "x": [1,\r 2]\n}\r\n'
  const { writes } = await mount({ body: before })
  await click(J.edit)
  await type('{\n "x": [1,\n 23]\n}\n')
  await click(J.apply)
  await save()
  await waitFor(() => expect(writes).toEqual([{ ...base, body: before.replace('2', '23') }]))
})
