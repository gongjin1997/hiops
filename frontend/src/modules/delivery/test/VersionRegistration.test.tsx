import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { msg } from '@/i18n'
import * as sizing from '@/lib/compat/useElementWidth'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { deliveryKeys, type ParamDefinition } from '../api'
import { VersionsPage } from '../pages/VersionsPage'
import { VersionDetailPage } from '../pages/VersionDetailPage'
import R from '../registrationMessages.json'

const root = '/console/env/a/delivery/versions'
const imp = '/api/v1/system/product-versions/import'
const env = '/api/v1/environments/a'
const scriptPath = env + '/product-versions/v/scripts'
const permissions = ['ops.record:read', 'ops.script:write', 'system.integration:write']
const account = { name: '合成账号', id: 'qa-svc', disabled: false }
const other = { ...account, id: 'qa-svc2' }
const script = { name: 'setup', service: 'svc', sha256: 'aa', type: 'shell', path: 'setup.sh' }
const item = { ...script, scriptName: script.name, status: 'unregistered', executeUser: '' }
const pending = { versionId: 'v', allApproved: false, items: [item] }
const bound = {
  ...item,
  status: 'approved',
  opsScriptName: 'repo-name',
  executeUser: 'qa-actual',
  executeUserSource: 'registered',
}
const list = (items: (typeof account)[], nextCursor = '') => Response.json({ items, nextCursor })
const fail = (status: number, message: string, field?: string) =>
  Response.json({ error: { message, details: { field } } }, { status })
const posts: { path: string; body: Record<string, unknown> }[] = []
const calls: URL[] = []
function mount(
  options: {
    detail?: boolean
    parameters?: ParamDefinition[]
    artifact?: { type: string; image_digest?: string; size?: number }
    emptyScripts?: boolean
    permissions?: string[]
    stale?: boolean
    read?: (url: URL, signal: AbortSignal) => Response | Promise<Response>
    scripts?: () => Response
    write?: () => Response
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'a', name: '甲区' },
    { id: 'b', name: '乙区' },
  ])
  for (const id of ['a', 'b']) {
    client.setQueryData(authKeys.navigation(id), {
      permissions: options.permissions ?? permissions,
    })
    client.setQueryData(deliveryKeys.versionPage(id), { items: [] })
  }
  if (options.stale)
    client.setQueryData(deliveryKeys.versionScripts('a', 'v'), { ...pending, items: [bound] })
  client.setQueryData(deliveryKeys.version('v'), {
    id: 'v',
    product: 'qa',
    version: '1',
    scripts: options.emptyScripts ? [] : [script],
    parameters: options.parameters,
    artifacts: options.artifact
      ? [
          {
            id: 'dist',
            service_name: 'svc',
            name: 'qa.jar',
            version: '1',
            checksum_sha256: 'd'.repeat(64),
            size: 128,
            ...options.artifact,
          },
        ]
      : [],
  })
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const u = new URL(path, 'http://localhost')
    calls.push(u)
    if (init.method === 'POST') {
      posts.push({ path, body: JSON.parse(String(init.body)) })
      return options.write?.() ?? Response.json({ id: 'v' })
    }
    if (u.pathname.endsWith('/product-versions/sources')) return Response.json({ items: [] })
    if (u.pathname.endsWith('/ops/accounts/candidates'))
      return options.read?.(u, init.signal!) ?? list([account])
    if (u.pathname.endsWith('/scripts')) return options.scripts?.() ?? Response.json(pending)
    if (u.pathname.endsWith('/product-versions')) return list([])
    throw new Error(path)
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/delivery/versions', element: <VersionsPage /> },
      { path: '/console/env/:env/delivery/versions/:id', element: <VersionDetailPage /> },
      { path: '/console/env/:env/delivery/versions/:id/:tab', element: <VersionDetailPage /> },
    ],
    {
      initialEntries: [
        root +
          (options.artifact
            ? '/v/artifacts'
            : options.parameters
              ? '/v/params'
              : options.detail
                ? '/v/scripts'
                : ''),
      ],
    },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return router
}

const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
const open = () => {
  click('引入版本')
  fireEvent.change(screen.getByLabelText('交付目录或清单'), {
    target: { value: ' demo/manifest.json ' },
  })
}
const register = async () => fireEvent.click(await screen.findByText('一键登记全部脚本'))
const specify = () => fireEvent.click(screen.getByText(R.choose))
const combo = () => screen.getByRole('combobox', { name: R.account })
async function select() {
  specify()
  fireEvent.mouseDown(combo())
  fireEvent.click(await screen.findByText('合成账号 (qa-svc)'))
}
const candidates = () => calls.filter((u) => u.pathname.endsWith('/candidates'))
beforeEach(() => {
  posts.length = calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it.each([
  { type: 'package', write: true, show: true },
  { type: 'release', write: true, show: true },
  { type: 'package', write: false, show: false },
  { type: 'image', write: true, show: false },
])('登记软件按制品和权限显示，$type $write', async ({ type, write, show }) => {
  mount({
    artifact: { type },
    permissions: write ? ['ops.software:write'] : ['ops.script:write'],
    write: () => Response.json({ items: [{ reused: false }], total: 1 }),
  })
  expect(screen.getByText('qa.jar')).toBeTruthy()
  const button = screen.queryByRole('button', { name: msg.delivery.artifacts.registerArtifacts })
  expect(!!button).toBe(show)
  if (button) {
    fireEvent.click(button)
    await waitFor(() =>
      expect(posts).toEqual([{ path: env + '/product-versions/v/register-artifacts', body: {} }]),
    )
  }
  expect(calls.some((u) => u.pathname.includes('/scripts'))).toBe(false)
})

it('镜像清单摘要和入库的文件摘要分别展示', () => {
  mount({ artifact: { type: 'image', image_digest: 'sha256:' + 'b'.repeat(64), size: 146658008 } })
  expect(screen.getByText(msg.delivery.versions.artifactCols.file)).toBeTruthy()
  expect(screen.getByText(/^sha256:bbb/)).toBeTruthy()
  expect(screen.getByText(/^ddddd/)).toBeTruthy()
  const table = screen.getByText('139.9 MiB').closest('table')!
  expect(parseFloat(table.style.minWidth)).toBeLessThanOrEqual(693)
  expect(
    parseFloat(table.querySelector<HTMLTableColElement>('col:last-child')!.style.width),
  ).toBeGreaterThanOrEqual(104)
})

it('版本只展示清单支持的参数类型', () => {
  const types = ['string', 'int', 'bool', 'port', 'host_list', 'secret', 'jdbc'] as const
  const labels = msg.delivery.versions.paramType
  expect(Object.keys(labels).sort()).toEqual([...types].sort())
  mount({
    parameters: types.map((type) => ({
      key: type.toUpperCase(),
      scope: 'environment',
      required: false,
      type,
    })),
  })
  for (const type of types) {
    const row = screen.getByText(type.toUpperCase()).closest('tr')!
    expect(within(row).getByText(labels[type])).toBeTruthy()
  }
})

it('密文默认值只认服务端设置状态，错误返回的内容不展示也不作已设置', () => {
  const common = { scope: 'environment', required: false, type: 'string' } as const
  mount({
    parameters: [
      {
        ...common,
        key: 'A_KEY',
        type: ' Secret ' as ParamDefinition['type'],
        defaultValue: 'old-type-value',
      },
      { ...common, key: 'B_KEY', sensitive: true, defaultValue: 'old-flag-value' },
      { ...common, key: 'C_KEY', sensitive: true, hasDefault: true },
      { ...common, key: 'D_KEY', sensitive: true },
      { ...common, key: 'E_KEY', defaultValue: 'ordinary' },
    ],
  })
  for (const key of ['A_KEY', 'B_KEY', 'C_KEY', 'D_KEY']) {
    const row = screen.getByText(key).closest('tr')!
    const p = msg.delivery.params
    expect(within(row).getByText(key === 'C_KEY' ? p.sensitive : p.notSet)).toBeTruthy()
  }
  expect(screen.queryByText(/old-(type|flag)-value/)).toBeNull()
  const table = screen.getByText('密文').closest('table')!
  expect(parseInt(table.style.minWidth, 10)).toBeLessThanOrEqual(690)
  expect(screen.getByText('ordinary')).toBeTruthy()
})

it('引入保留验签，成功后打开该版本，不选择执行环境和账号', async () => {
  const router = mount()
  open()
  expect(screen.getByText(R.importHelp)).toBeTruthy()
  expect(screen.queryByText(R.choose)).toBeNull()
  fireEvent.change(screen.getByLabelText('签名公钥'), { target: { value: ' abc ' } })
  fireEvent.click(screen.getByText('必须带有效签名'))
  click('开始引入')
  await waitFor(() =>
    expect(posts).toEqual([
      {
        path: imp,
        body: {
          sourcePath: 'demo/manifest.json',
          requireSignature: true,
          publicKeyBase64: 'abc',
        },
      },
    ]),
  )
  await waitFor(() => expect(router.state.location.pathname).toBe(root + '/v'))
  expect(router.state.historyAction).toBe('PUSH')
  expect(candidates()).toHaveLength(0)
})

it('指定模式不得暗选，清空后仍阻断，主动恢复默认才省略', async () => {
  mount({ detail: true })
  await register()
  await select()
  fireEvent.click(document.querySelector("[data-select] button[aria-label='清除']")!)
  click(R.register)
  await screen.findByText(R.required)
  expect(posts).toHaveLength(0)
  fireEvent.click(screen.getByText(R.defaultRegister))
  click(R.register)
  await waitFor(() => expect(posts).toHaveLength(1))
  expect(posts[0]).toEqual({ path: scriptPath + '/register', body: {} })
})

it('复核遍历模糊命中和游标，只发地址中的环境与候选用户名', async () => {
  mount({
    detail: true,
    read: (url) => (url.searchParams.has('cursor') ? list([account]) : list([other], 'r+/=')),
  })
  await register()
  specify()
  expect(combo().getAttribute('value')).toBe('')
  fireEvent.mouseDown(combo())
  fireEvent.click(await screen.findByText('加载更多'))
  fireEvent.click(await screen.findByText('合成账号 (qa-svc)'))
  click(R.register)
  await waitFor(() =>
    expect(posts).toEqual([
      {
        path: scriptPath + '/register',
        body: { executeUser: 'qa-svc' },
      },
    ]),
  )
  expect(
    candidates().map((u) => [u.pathname, u.searchParams.get('q'), u.searchParams.get('cursor')]),
  ).toEqual(
    [
      [null, null],
      [null, 'r+/='],
      ['qa-svc', null],
      ['qa-svc', 'r+/='],
    ].map((args) => [env + '/ops/accounts/candidates', ...args]),
  )
})

it.each(['deleted', 'disabled', 'denied', 'failed', 'loop'])(
  '失效复核 %s 不扩大登记范围',
  async (reason) => {
    mount({
      detail: true,
      read: (url) =>
        !url.searchParams.has('q')
          ? list([account])
          : reason === 'disabled'
            ? list([{ ...account, disabled: true }])
            : reason === 'denied'
              ? fail(403, 'private')
              : reason === 'failed'
                ? fail(500, 'private')
                : list([other], reason === 'loop' ? 'loop' : ''),
    })
    await register()
    await select()
    click(R.register)
    await screen.findAllByText(/原账号已失效|没有读取本环境|无法读取执行账号/)
    expect(screen.queryByText('private')).toBeNull()
    expect(posts).toHaveLength(0)
    expect(combo()).toBeTruthy()
  },
)

it('切环境中断已开始的选项复核，旧表单消失', async () => {
  let finish: (r: Response) => void = () => {}
  let signal: AbortSignal | undefined
  const router = mount({
    detail: true,
    read: (url, s) => {
      if (!url.searchParams.has('q')) return list([account])
      signal = s
      return new Promise((resolve) => {
        finish = resolve
      })
    },
  })
  await register()
  await select()
  click(R.register)
  await waitFor(() => expect(signal).toBeDefined())
  await act(async () => {
    await router.navigate(root.replace('/a/', '/b/'))
  })
  await waitFor(() => expect(signal?.aborted).toBe(true))
  finish(list([account]))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  open()
  expect(screen.queryByRole('combobox', { name: R.account })).toBeNull()
  expect(screen.getByRole('combobox', { name: '交付目录或清单' })).toBeTruthy()
  expect(posts).toHaveLength(0)
})

it.each([['system.integration:write'], ['system.integration:write', 'ops.record:read']])(
  '平台引入权不能替代环境脚本写入权 %s',
  (...allowed) => {
    mount({ permissions: allowed })
    open()
    expect(screen.queryByText(R.choose)).toBeNull()
    expect(candidates()).toHaveLength(0)
  },
)

it('服务端引入字段错误位于交付目录或清单下，保留表单', async () => {
  mount({ write: () => fail(422, '请核对清单', 'sourcePath') })
  open()
  click('开始引入')
  await waitFor(() =>
    expect(document.querySelector('[data-field-error]')?.textContent).toBe('请核对清单'),
  )
  expect(screen.getAllByText('请核对清单')).toHaveLength(1)
  expect(screen.getByDisplayValue('demo/manifest.json')).toBeTruthy()
  expect(posts).toHaveLength(1)
})

it.each([true, false])('手工登记指定模式 %s 只发当前环境，显示真实回读身份', async (explicit) => {
  mount({
    detail: true,
    scripts: () =>
      Response.json(posts.length ? { ...pending, allApproved: true, items: [bound] } : pending),
  })
  fireEvent.click(await screen.findByText('一键登记全部脚本'))
  if (explicit) await select()
  click(R.register)
  await screen.findByText('qa-actual')
  expect(screen.getByText('repo-name')).toBeTruthy()
  expect(posts).toEqual([
    { path: scriptPath + '/register', body: explicit ? { executeUser: account.id } : {} },
  ])
  expect(screen.queryByText('一键登记全部脚本')).toBeNull()
})

it('手工登记冲突后重读，不把提交身份显示为登记结果', async () => {
  mount({ detail: true, write: () => fail(409, '登记冲突') })
  fireEvent.click(await screen.findByText('一键登记全部脚本'))
  await select()
  click(R.register)
  await screen.findByText('登记冲突')
  expect(calls.filter((u) => u.pathname === scriptPath)).toHaveLength(2)
  for (const table of screen.getAllByRole('table', { hidden: true }))
    expect(within(table).queryByText('qa-svc')).toBeNull()
})

it.each([
  { row: { ...bound, executeUser: '', executeUserSource: 'agent_process' }, text: R.unknownRights },
  { row: { ...bound, executeUser: '', executeUserSource: undefined }, text: R.unknown },
  { row: { ...bound, executeUserSource: 'agent_process' }, text: R.unknown },
  { row: { ...bound, status: 'unregistered' }, text: '未登记' },
  { row: { ...bound, sha256: 'another' }, text: R.statusUnknown },
])('只读按实际登记与来源区分 $text', async ({ row, text }) => {
  mount({
    detail: true,
    permissions: ['ops.record:read'],
    scripts: () => Response.json({ ...pending, items: [row] }),
  })
  await screen.findByText(text)
  expect(screen.queryByText('qa-actual')).toBeNull()
  expect(screen.queryByText('一键登记全部脚本')).toBeNull()
  expect(candidates()).toHaveLength(0)
})

it('失去查看权限不展示旧缓存，版本列表仅脚本写入权不能引入', async () => {
  const router = mount({ detail: true, stale: true, permissions: ['ops.script:write'] })
  expect(screen.getByText(R.noRead)).toBeTruthy()
  expect(screen.queryByText('qa-actual')).toBeNull()
  await act(async () => {
    await router.navigate(root)
  })
  await screen.findByText('版本库里还没有产品版本')
  expect(screen.queryByText('引入版本')).toBeNull()
  expect(calls).toHaveLength(0)
})

it('重新查询失败后不继续显示上次成功账号', async () => {
  mount({ detail: true, stale: true, scripts: () => fail(500, '无法读取登记信息') })
  await screen.findByText(msg.common.errors.internal)
  expect(screen.queryByText('无法读取登记信息')).toBeNull()
  expect(screen.queryByText('qa-actual')).toBeNull()
  expect(screen.queryByText('一键登记全部脚本')).toBeNull()
})

it('候选禁用、空值和越界用户名不可选，32 位用户名和 UID 可选', async () => {
  const max = 'a'.repeat(32)
  const ids = ['disabled', '', max + 'a', 'a/b', max, '1002']
  mount({
    detail: true,
    read: () => list(ids.map((id) => ({ id, name: id, disabled: id === 'disabled' }))),
  })
  await register()
  specify()
  fireEvent.mouseDown(combo())
  await screen.findByText(max)
  expect(document.querySelectorAll("[role='option']")).toHaveLength(5)
  for (const id of ids.filter(Boolean)) {
    const option = screen
      .getByText(id, { selector: "[role='option'] *" })
      .closest("[role='option']")
    expect(option?.hasAttribute('aria-disabled')).toBe(id !== max && id !== '1002')
  }
  fireEvent.click(screen.getByText('1002'))
  click(R.register)
  await waitFor(() => expect(posts[0]?.body).toEqual({ executeUser: '1002' }))
})

it('手工登记 422 按 executeUser 定位，保留明确选择', async () => {
  mount({ detail: true, write: () => fail(422, '无法使用该用户名', 'executeUser') })
  fireEvent.click(await screen.findByText('一键登记全部脚本'))
  await select()
  click(R.register)
  await waitFor(() =>
    expect(document.querySelector('[data-field-error]')?.textContent).toBe('无法使用该用户名'),
  )
  expect(screen.getAllByText('无法使用该用户名')).toHaveLength(1)
  expect(combo()).toBeTruthy()
  expect(posts).toHaveLength(1)
})

it('相同名称和不同摘要不关联身份，也不开放登记', async () => {
  mount({
    detail: true,
    scripts: () => Response.json({ ...pending, items: [{ ...bound, sha256: 'wrong' }] }),
  })
  await waitFor(() => expect(calls.some((u) => u.pathname === scriptPath)).toBe(true))
  await screen.findByText(R.statusUnknown)
  expect(screen.queryByText('qa-actual')).toBeNull()
  expect(screen.queryByText('一键登记全部脚本')).toBeNull()
})

it('关闭再打开引入表单不复用签名', async () => {
  mount()
  open()
  fireEvent.change(screen.getByLabelText('签名公钥'), { target: { value: ' abc ' } })
  click('取消')
  await screen.findByText(msg.common.leaveTitle)
  click(msg.common.leave)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  open()
  click('开始引入')
  await waitFor(() => expect(posts).toHaveLength(1))
  expect(posts[0].body).toEqual({ sourcePath: 'demo/manifest.json', requireSignature: false })
})

it.each([
  { name: '只读', permissions: ['ops.record:read'], row: bound, text: 'qa-actual' },
  { name: '摘要不一致', permissions, row: { ...bound, sha256: 'changed' }, text: R.statusUnknown },
  { name: '状态不一致', permissions, row: item, text: '未登记' },
])('$name 时不能自动登记', async ({ permissions, row, text }) => {
  mount({
    detail: true,
    permissions,
    scripts: () => Response.json({ ...pending, allApproved: true, items: [row] }),
  })
  await screen.findByText(text)
  expect(screen.queryByText('一键登记全部脚本')).toBeNull()
  expect(posts).toHaveLength(0)
})

it.each([
  { name: '已登记但汇总未更新', row: bound, text: 'qa-actual' },
  { name: '旧待审批状态', row: { ...item, status: 'pending_approval' }, text: R.statusUnknown },
  { name: '旧驳回状态', row: { ...item, status: 'rejected' }, text: R.statusUnknown },
  { name: '未知状态', row: { ...item, status: 'other' }, text: R.statusUnknown },
  { name: '脚本类型与清单不同', row: { ...item, type: 'python' }, text: R.statusUnknown },
])('$name 时不能重复登记', async ({ row, text }) => {
  mount({ detail: true, scripts: () => Response.json({ ...pending, items: [row] }) })
  await screen.findByText(text)
  expect(screen.queryByText('一键登记全部脚本')).toBeNull()
  expect(posts).toHaveLength(0)
  expect(candidates()).toHaveLength(0)
})

it('登记状态包含重复的脚本名称时不选取最后一条', async () => {
  mount({ detail: true, scripts: () => Response.json({ ...pending, items: [item, bound] }) })
  await screen.findByText(R.mismatch)
  expect(screen.queryByText('qa-actual')).toBeNull()
  expect(screen.queryByText('一键登记全部脚本')).toBeNull()
  expect(posts).toHaveLength(0)
})

it('1280 宽版本详情的默认脚本列放在可用宽度内', async () => {
  const width = vi.spyOn(sizing, 'useElementWidth').mockReturnValue(690)
  mount({
    detail: true,
    scripts: () => Response.json({ ...pending, allApproved: true, items: [bound] }),
  })
  const table = (await screen.findByText('qa-actual')).closest('table')!
  expect(within(table).getByText(R.account)).toBeTruthy()
  expect(parseInt(table.style.minWidth, 10)).toBeLessThanOrEqual(690)
  width.mockRestore()
})

it.each([true, false])('脚本为空时明确提示且不显示账号说明，可写权限 %s', async (writable) => {
  mount({
    detail: true,
    emptyScripts: true,
    permissions: writable ? permissions : ['ops.record:read'],
    scripts: () => Response.json({ ...pending, allApproved: true, items: [] }),
  })
  await screen.findByText('这个版本没有脚本')
  expect(screen.queryByText(R.intro, { exact: false })).toBeNull()
})
