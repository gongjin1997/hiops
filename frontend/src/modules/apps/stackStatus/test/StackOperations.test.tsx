import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { Component } from '../../routes'
import { statusOf } from '@/lib/status'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const D = msg.apps.stacks.detailPage
const root = '/console/env/main/apps/'
const rights = [
  'deploy.stack:read',
  'deploy.stackops:execute',
  'deploy.template:read',
  'deploy.template:write',
]
const templateId = 'tpl-demo',
  templateVersion = 'v1'
const record = {
  id: 's',
  name: 'demo',
  templateId,
  templateVersion,
  templateRevision: 'r1',
  status: 'succeeded',
  executionRunId: 'run',
}
const members = [
  { memberId: 'target-1', hostName: 'host-1' },
  { memberId: 'target-2', hostName: 'host-2' },
]
const checkBinding = 'a'.repeat(64)
const start = {
  stackId: 's',
  templateId,
  templateVersion,
  bindingState: 'verified',
  checkBinding,
  checkSequence: 0,
  checkState: 'none',
  members,
  commands: [],
  statusChecks: [{ id: 'tcp', name: 'port', checkType: 'tcp' }],
  statusCheckResults: [],
}
const results = members.map((m, i) => ({
  memberId: m.memberId,
  targetHost: m.hostName,
  checkId: 'tcp',
  checkName: 'port',
  checkType: 'tcp',
  verdict: i ? 'timeout' : 'passed',
  checkedAt: '2026-10-05T08:01:00Z',
}))
const done = { ...start, checkState: 'complete', checkSequence: 1, statusCheckResults: results }
const reply = { stackId: 's', checkSequence: 1, checkState: 'complete', verdict: 'failed', results }
const json = (data: unknown, status = 200) => Response.json(data, { status })
const ops = '/api/v1/environments/main/deploy/stacks/s/ops'
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const enter = async () => fireEvent.click(await screen.findByRole('tab', { name: D.tabs.ops }))
const delayed = () => {
  let resolve!: (res: Response) => void
  const promise = new Promise<Response>((ok) => {
    resolve = ok
  })
  return { resolve, promise }
}
type Setup = {
  entry?: string
  get?: (n: number) => Promise<Response> | Response
  post?: () => Promise<Response> | Response
  permissions?: string[]
  production?: boolean
  stack?: object
}
function mount(options: Setup = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const grant = (permissions: string[]) =>
    qc.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions })
  grant(options.permissions ?? rights)
  qc.setQueryData(authKeys.me, { user: { id: 'user' } })
  qc.setQueryData(envKeys.list, [
    {
      id: 'main',
      appId: 'a',
      name: '演示区',
      class: options.production ? 'production' : 'development',
    },
  ])
  const calls: string[] = [],
    posts: unknown[] = []
  const tpl = {
    id: templateId,
    steps: [],
    parameters: [],
    description: '',
    name: 'old',
    version: 'v1',
    revision: 'r1',
  }
  const head = { ...tpl, name: 'head', version: 'v2', revision: 'r2', current: true }
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    calls.push(init.method + ' ' + url)
    if (init.method === 'POST' && url === ops + '/status/check') {
      posts.push(JSON.parse(String(init.body)))
      return options.post?.() ?? json(reply)
    }
    if (init.method !== 'GET') throw Error('unexpected request')
    if (url === ops)
      return (
        options.get?.(calls.filter((c) => c === 'GET ' + ops).length) ??
        json(posts.length ? done : start)
      )
    const u = new URL(url, 'http://localhost'),
      path = u.pathname.replace('/api/v1/environments/main/deploy/', '')
    if (path === 'stacks/s') return json(options.stack ?? record)
    if (path === 'stacks/group') return json({ ...record, id: 'group', runGroupId: 'g' })
    if (path === 'stacks/other') return json({ ...record, id: 'other' })
    if (path === 'stacks/other/ops')
      return json({
        ...start,
        stackId: 'other',
        members: [{ memberId: 'other', hostName: 'other-host' }],
      })
    if (path === 'templates/tpl-demo/versions')
      return json({ templateId, currentVersion: 'v2', revision: 'r2', items: [tpl, head] })
    if (path === 'templates/tpl-demo/versions/v1') return json(tpl)
    if (path === 'templates/tpl-demo/versions/v2' || path === 'templates/tpl-demo')
      return json(head)
    if (path === 'templates/tpl-demo/stack-ops')
      return json({
        templateId,
        templateVersion: u.searchParams.get('version'),
        commands: [],
        statusChecks: [],
      })
    return json({ items: [] })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    { initialEntries: [root + (options.entry ?? 'stacks/s')] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={qc}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    posts,
    router,
    calls,
    grant: (p: string[]) =>
      act(async () => {
        grant(p)
      }),
    reads: () => calls.filter((c) => c === 'GET ' + ops).length,
  }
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
it('按需读取，两成员同一次只提交一次，刷新以后仍按 GET 回读', async () => {
  const d = delayed()
  const { posts, reads } = mount({ post: () => d.promise })
  await screen.findByRole('tab', { name: D.tabs.ops })
  expect(reads()).toBe(0)
  await enter()
  await screen.findByText('host-1')
  expect(screen.getAllByText(L.missing)).toHaveLength(2)
  const button = await screen.findByRole('button', { name: D.opsCheckNow })
  fireEvent.click(button)
  fireEvent.click(button)
  await waitFor(() =>
    expect(posts).toEqual([{ expectedBinding: checkBinding, expectedCheckSequence: 0 }]),
  )
  await act(async () => d.resolve(json({ ...reply, results: [] })))
  await screen.findByText(statusOf('stackCheck', 'passed').label)
  await screen.findByText(statusOf('stackCheck', 'timeout').label)
  await click(L.refresh)
  await waitFor(() => expect(reads()).toBe(3))
  await screen.findByText(statusOf('stackCheck', 'passed').label)
  expect(posts).toHaveLength(1)
})
it('普通部署执行权不能执行运维检查或命令', async () => {
  const { posts } = mount({
    permissions: ['deploy.stack:read', 'deploy.stack:execute'],
    get: () =>
      json({
        ...start,
        commandBinding: 'b'.repeat(64),
        commandTargets: members,
        commands: [{ id: 'one', commandName: 'sample', scriptStatus: 'approved' }],
        commandExecutionAvailable: true,
      }),
  })
  await enter()
  const btn = await screen.findByRole<HTMLButtonElement>('button', { name: D.opsRunCmd('sample') })
  expect(btn.disabled).toBe(true)
  expect(screen.queryByText(D.opsCheckNow)).toBeNull()
  expect(posts).toEqual([])
})
it('仅有命令时仍可返回原版运维页签，历史版本只读', async () => {
  const { router, calls } = mount({
    get: () =>
      json({
        ...start,
        statusChecks: [],
        commandBinding: 'b'.repeat(64),
        commandTargets: members,
        commands: [{ id: 'one', commandName: 'sample', scriptStatus: 'approved' }],
        commandExecutionAvailable: true,
      }),
  })
  await enter()
  await screen.findByText(L.empty)
  expect(screen.queryByText(D.opsCheckNow)).toBeNull()
  expect(screen.getByText(D.opsRunCmd('sample'))).toBeTruthy()
  fireEvent.click(await screen.findByRole('link', { name: L.open }))
  await screen.findByText(msg.apps.editor.ops.checksTitle)
  expect(router.state.location.pathname + router.state.location.search).toBe(
    root + 'templates/tpl-demo/versions/v1?tab=ops',
  )
  expect(calls.some((c) => c.endsWith('/stack-ops?version=v1'))).toBe(true)
  expect(screen.queryByText(msg.apps.editor.ops.saveOps)).toBeNull()
})
it('无模板读取权没有配置入口', async () => {
  mount({ permissions: rights.slice(0, 2), get: () => json({ ...start, statusChecks: [] }) })
  await enter()
  await screen.findByText(L.empty)
  expect(screen.queryByText(L.open)).toBeNull()
})
it.each([
  'edit?tab=ops',
  'versions/v2',
  'versions/v2?tab=other',
  'versions/v2?tab=ops&tab=ops',
  'versions/v2/revisions/r2?tab=ops',
])('保留原默认页签 %s', async (entry) => {
  mount({ entry: 'templates/tpl-demo/' + entry })
  await screen.findByDisplayValue('head')
  expect(
    (await screen.findByRole('tab', { name: msg.apps.editor.tabs.basic })).getAttribute(
      'aria-selected',
    ),
  ).toBe('true')
})
it('查询参数改变不重置当前草稿', async () => {
  const entry = 'templates/tpl-demo/versions/v2'
  const { router } = mount({ entry: entry + '?tab=ops' })
  await click(msg.apps.editor.ops.addCheck)
  fireEvent.change(await screen.findByLabelText(msg.apps.editor.ops.checkName), {
    target: { value: 'keep' },
  })
  await act(async () => {
    await router.navigate(root + entry + '?tab=other')
  })
  await screen.findByDisplayValue('keep')
})
it('切换期间迟回的检查不能写入新堆栈', async () => {
  const d = delayed()
  const { router, posts, reads } = mount({ post: () => d.promise })
  await enter()
  await click(D.opsCheckNow)
  await waitFor(() => expect(posts).toHaveLength(1))
  await act(async () => {
    await router.navigate(root + 'stacks/other')
  })
  await screen.findByText('other-host')
  await act(async () => d.resolve(json(reply)))
  expect(reads()).toBe(1)
  expect(screen.queryByText('target-1')).toBeNull()
  expect(screen.queryByText(statusOf('stackCheck', 'passed').label)).toBeNull()
})
it('从应用运维切到运行组时回到执行，再打开另一应用时只保留运维页签', async () => {
  const { router, calls } = mount()
  await enter()
  await screen.findByText('host-1')
  await act(async () => {
    await router.navigate(root + 'stacks/group')
  })
  const execution = await screen.findByRole('tab', { name: D.tabs.execution })
  expect(execution.getAttribute('aria-selected')).toBe('true')
  expect(screen.queryByRole('tab', { name: D.tabs.ops })).toBeNull()
  expect(calls.some((c) => c.includes('/stacks/group/ops'))).toBe(false)
  await act(async () => {
    await router.navigate(root + 'stacks/other')
  })
  await screen.findByText('other-host')
  expect(screen.queryByText('host-1')).toBeNull()
})
it('撤权后旧列表不得覆盖只读的新回读', async () => {
  const d = delayed()
  const { grant, reads } = mount({ get: (n) => (n === 1 ? d.promise : json(start)) })
  await enter()
  await waitFor(() => expect(reads()).toBe(1))
  await grant([rights[0]])
  await screen.findByText('host-1')
  await act(async () => d.resolve(json(done)))
  expect(screen.queryByText(statusOf('stackCheck', 'passed').label)).toBeNull()
  expect(screen.queryByText(D.opsCheckNow)).toBeNull()
})
it('生产确认尚未完成时撤权，不能提交', async () => {
  const { grant, posts } = mount({ production: true })
  await enter()
  await click(D.opsCheckNow)
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: '演示区' } })
  await grant([rights[0]])
  await waitFor(() => expect(screen.getAllByText(D.opsCheckNow)).toHaveLength(1))
  fireEvent.click(dialog.getByRole('button', { name: D.opsCheckNow }))
  expect(posts).toEqual([])
})
it('生产必须确认环境，传原始绑定及序号', async () => {
  const { posts } = mount({ production: true })
  await enter()
  await click(D.opsCheckNow)
  const dialog = within(await screen.findByRole('dialog'))
  const button = dialog.getByRole<HTMLButtonElement>('button', { name: D.opsCheckNow })
  expect(button.disabled).toBe(true)
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: '演示区' } })
  fireEvent.click(button)
  await waitFor(() =>
    expect(posts).toEqual([
      { expectedBinding: checkBinding, expectedCheckSequence: 0, confirmEnvironment: '演示区' },
    ]),
  )
})
it.each([409, 422, 500, 202])('异常响应 %i 先查结果，不重发', async (status) => {
  const { reads, posts } = mount({ post: () => json({}, status), get: () => json(start) })
  await enter()
  await click(D.opsCheckNow)
  await screen.findByText(status === 409 ? L.changed : status === 422 ? L.rejected : L.ambiguous)
  await waitFor(() => expect(reads()).toBe(2))
  expect(posts).toHaveLength(1)
  if (status === 500 || status === 202) {
    await click(L.verify)
    await waitFor(() => expect(reads()).toBe(3))
    expect(posts).toHaveLength(1)
  }
})
it('旧序号或同轮倒退不能覆盖新轮结果', async () => {
  const { posts } = mount({ get: (n) => json(n === 2 ? start : done) })
  await enter()
  await screen.findByText(statusOf('stackCheck', 'timeout').label)
  await click(L.refresh)
  await screen.findByText(L.changed)
  expect(screen.queryByText(L.missing)).toBeNull()
  await click(L.refresh)
  await screen.findByText(statusOf('stackCheck', 'timeout').label)
  expect(posts).toHaveLength(0)
})

it('写入被拒后不保留操作入口，不自动重发', async () => {
  const { posts } = mount({ post: () => json({ error: { message: 'denied' } }, 403) })
  await enter()
  await click(D.opsCheckNow)
  await waitFor(() => expect(screen.queryByText(D.opsCheckNow)).toBeNull())
  expect(posts).toHaveLength(1)
})
it('确认后撤权，已发请求的迟回不得提示成功或触发旧会话回读', async () => {
  const d = delayed()
  const { posts, grant, reads } = mount({ get: () => json(start), post: () => d.promise })
  await enter()
  await click(D.opsCheckNow)
  await waitFor(() => expect(posts).toHaveLength(1))
  await grant([rights[0]])
  await waitFor(() => expect(reads()).toBe(2))
  await act(async () => d.resolve(json(reply)))
  expect(reads()).toBe(2)
  expect(screen.queryByText(D.opsCheckNow)).toBeNull()
  expect(screen.queryByText(statusOf('stackCheck', 'passed').label)).toBeNull()
})
it('失去堆栈读权时不读运维', async () => {
  const { reads } = mount({ permissions: [rights[1]] })
  await act(async () => {})
  expect(reads()).toBe(0)
  expect(screen.queryByText(D.tabs.ops)).toBeNull()
})
it('已有运行组的堆栈不出现应用运维页签', async () => {
  const { reads } = mount({ stack: { ...record, runGroupId: 'group' } })
  await screen.findByRole('tab', { name: D.tabs.execution })
  expect(screen.queryByRole('tab', { name: D.tabs.ops })).toBeNull()
  expect(reads()).toBe(0)
})
it('状态检查表在窄栏收敛为四列单行，保留主机成员、检查项类型与完整检查时间', async () => {
  mount({ get: () => json(done) })
  await enter()
  await screen.findByText('host-1')
  const headers = [...document.querySelectorAll('thead th')].map((th) => th.textContent?.trim())
  expect(headers).toEqual([L.hostMember, L.check, L.state, L.time])
  expect(screen.getByText('target-1')).toBeTruthy()
  expect(screen.getByText('host-2')).toBeTruthy()
  expect(screen.getByText('target-2')).toBeTruthy()
  const tcpLabel = msg.apps.editor.ops.checkTypes.tcp
  expect(screen.getAllByText(tcpLabel)).toHaveLength(2)
  // 表格单元格不使用纵排双行容器（DESIGN.md「表格」）
  expect(document.querySelectorAll('tbody td .ant-flex-vertical')).toHaveLength(0)
})

it('状态检查表对 32 位十六进制成员编号自动中段省略，悬停保留完整编号', async () => {
  const hexId = '046e5b7896ae3c9c9bc1ee6cce85404c'
  mount({
    get: () =>
      json({
        ...start,
        checkState: 'complete',
        checkSequence: 1,
        members: [{ memberId: hexId, hostName: 'p608-agent-1' }],
        statusCheckResults: [
          {
            memberId: hexId,
            targetHost: 'p608-agent-1',
            checkId: 'tcp',
            checkName: 'TCP端口检查',
            checkType: 'tcp',
            verdict: 'passed',
            checkedAt: '2026-12-20T13:16:30Z',
          },
        ],
      }),
  })
  await enter()
  await screen.findByText('p608-agent-1')
  expect(screen.getByText('046e5b78…404c')).toBeTruthy()
  expect(screen.queryByText(hexId)).toBeNull()
  expect(screen.getByTitle(`p608-agent-1 (${hexId})`)).toBeTruthy()
})
