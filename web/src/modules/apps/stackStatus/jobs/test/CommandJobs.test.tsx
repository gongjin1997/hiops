import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { appsKeys } from '../../../api'
import { StackOperations } from '../../StackOperations'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const D = msg.apps.stacks.detailPage
const read = 'deploy.stack:read',
  execute = 'deploy.stackops:execute',
  jobRead = 'ops.record:read'
const rights = [read, execute, jobRead]
const stack = {
  id: 'fixed',
  templateId: 'tpl-demo',
  templateVersion: 'v1',
  name: 'demo',
  executionRunId: '',
  status: 'unknown',
}
const commandName = '检查服务'
const hostName = 'host-1'
const jobId = '0123456789abcdef'.repeat(2)
const command = { id: 'cmd', commandName, scriptStatus: 'approved' }
const view = {
  stackId: stack.id,
  templateId: stack.templateId,
  templateVersion: stack.templateVersion,
  members: [{ memberId: stack.id, hostName }],
  commands: [command],
  commandExecutionAvailable: true,
  bindingState: 'verified',
  statusChecks: [],
  statusCheckResults: [],
  checkSequence: 0,
  checkState: 'none',
}
const root = '/api/v1/environments/main/deploy/stacks/fixed/ops'
const path = root + '/commands/' + encodeURIComponent(commandName)
const ack = {
  stackId: stack.id,
  commandName,
  jobId,
  receipt: { channel: 'agent', hostName, jobId, targetId: 'target-one', status: 'queued' },
}
const reply = (body: unknown, status = 200) => Response.json(body, { status })
const delayed = () => {
  let release!: (r: Response) => void
  const response = new Promise<Response>((resolve) => {
    release = resolve
  })
  return { response, release }
}
type Settings = {
  grant?: string[]
  prod?: boolean
  ops?: object
  post?: () => Promise<Response> | Response
  get?: () => Promise<Response> | Response
}
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const run = D.opsRunCmd(commandName)
async function submit(prod = false) {
  await click(run)
  const box = within(await screen.findByRole('dialog'))
  const button = box.getByRole<HTMLButtonElement>('button', { name: run })
  if (prod) {
    expect(button.disabled).toBe(true)
    fireEvent.change(box.getByRole('textbox'), { target: { value: '演示环境' } })
  }
  fireEvent.click(button)
}
async function lookup(id = jobId) {
  await click(L.lookup)
  const d = within(await screen.findByRole('dialog'))
  fireEvent.change(d.getByLabelText(L.job), { target: { value: id } })
  fireEvent.click(d.getByRole('button', { name: L.query }))
}
function mount(settings: Settings = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const grant = (permissions: string[]) =>
    qc.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions })
  grant(settings.grant ?? rights)
  qc.setQueryData(authKeys.me, { user: { id: 'member' } })
  qc.setQueryData(envKeys.list, [
    {
      id: 'main',
      appId: 'a',
      class: settings.prod ? 'production' : 'development',
      name: '演示环境',
    },
  ])
  const record = qc.setQueryData<typeof stack>([...appsKeys.stack('main', stack.id), 'a'], stack)!
  const requests: string[] = [],
    posts: unknown[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    requests.push(init.method + ' ' + url)
    if (init.method === 'GET' && url === root) return reply(settings.ops ?? view)
    if (init.method === 'POST' && url === path + '/run') {
      posts.push(JSON.parse(String(init.body)))
      return settings.post?.() ?? reply(ack)
    }
    if (init.method === 'GET' && url === path + '/jobs/' + jobId)
      return settings.get?.() ?? reply({}, 404)
    throw Error('unexpected request')
  })
  render(
    <TestShell>
      <QueryClientProvider client={qc}>
        <ConfirmProvider>
          <StackOperations env="main" id={stack.id} stack={record} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    requests,
    posts,
    change: (p: string[]) =>
      act(async () => {
        grant(p)
      }),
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
it('已受理后只查询原作业。失败刷新保留编号，不再次提交', async () => {
  const { requests, posts } = mount()
  await submit()
  await screen.findByText(L.denied)
  expect(posts).toEqual([{}])
  expect(screen.getByText(jobId)).toBeTruthy()
  await click(L.refresh)
  await waitFor(() =>
    expect(requests).toEqual([
      'GET ' + root,
      'POST ' + path + '/run',
      'GET ' + path + '/jobs/' + jobId,
      'GET ' + path + '/jobs/' + jobId,
    ]),
  )
})
it('生产确认环境，未授予作业读权只显示受理编号', async () => {
  const { requests, posts } = mount({ prod: true, grant: [read, execute] })
  await submit(true)
  await screen.findByText(L.access)
  expect(posts).toEqual([{ confirmEnvironment: '演示环境' }])
  expect(screen.getByText(jobId)).toBeTruthy()
  expect(screen.queryByText(L.lookup)).toBeNull()
  expect(requests).toEqual(['GET ' + root, 'POST ' + path + '/run'])
})
it('有作业和堆栈读权可查已知作业，普通部署执行权不允许执行运维命令', async () => {
  const { requests, posts } = mount({ grant: [read, jobRead, 'deploy.stack:execute'] })
  await lookup()
  await screen.findByText(L.denied)
  expect(screen.getByRole<HTMLButtonElement>('button', { name: run }).disabled).toBe(true)
  expect(posts).toHaveLength(0)
  expect(requests).toEqual(['GET ' + root, 'GET ' + path + '/jobs/' + jobId])
})
it.each(['../' + jobId, 'https://example.invalid', 'x', jobId + '0', '', jobId.toUpperCase()])(
  '作业号校验失败不发查询 %#',
  async (id) => {
    const { requests } = mount()
    await lookup(id)
    await screen.findByText(L.invalid)
    expect(requests).toEqual(['GET ' + root])
  },
)
it.each([
  { stackId: 'other' },
  { commandName: 'other' },
  { jobId: undefined },
  { jobId: '../invalid' },
  { templateVersion: 'v2' },
  { receipt: { channel: 'agent', hostName: 'other' } },
  { receipt: { channel: 'agent', jobId: 'different' } },
  { receipt: {} },
  { receipt: null },
  { appId: 'wrong' },
  { environmentId: 'lab' },
])('不确切的回执提示人工核对，禁止猜号或自动重发 %#', async (change) => {
  const { requests } = mount({ post: () => reply({ ...ack, ...change }) })
  await submit()
  await screen.findByText(L.unconfirmed)
  expect(screen.queryByText(jobId)).toBeNull()
  expect(requests).toEqual(['GET ' + root, 'POST ' + path + '/run'])
})
it.each([202, 204, 400, 409, 422, 500, 0])('失败或受理不明 %i 不自动重复执行', async (status) => {
  const { requests, posts } = mount({
    post: () =>
      status === 0
        ? Promise.reject(new Error('network'))
        : status === 204
          ? new Response(null, { status })
          : reply({}, status),
  })
  await submit()
  await screen.findByText(
    status === 409 ? L.changed : [400, 422].includes(status) ? L.rejected : L.unconfirmed,
  )
  expect(posts).toHaveLength(1)
  expect(requests.some((v) => v.includes('/jobs/'))).toBe(false)
})
it.each([
  { commandExecutionAvailable: false },
  { bindingState: 'unverified' },
  { members: [] },
  { members: [...view.members, { memberId: 'other', hostName: 'other' }] },
])('不向无证或多成员开放入口 %#', async (patch) => {
  const { requests } = mount({ ops: { ...view, ...patch } })
  expect((await screen.findByRole<HTMLButtonElement>('button', { name: run })).disabled).toBe(true)
  expect(screen.queryByText(L.lookup)).toBeNull()
  expect(requests).toEqual(['GET ' + root])
})
it('停用脚本不可执行', async () => {
  const { requests } = mount({
    ops: { ...view, commands: [{ ...command, scriptStatus: 'revoked' }] },
  })
  expect((await screen.findByRole<HTMLButtonElement>('button', { name: run })).disabled).toBe(true)
  expect(requests).toEqual(['GET ' + root])
})
it('确认前撤权不提交', async () => {
  const { change, posts } = mount()
  await click(run)
  const d = within(await screen.findByRole('dialog'))
  await change([read, jobRead])
  fireEvent.click(d.getByRole('button', { name: run }))
  expect(posts).toEqual([])
})
it('发出后撤权丢弃迟回，不读取作业', async () => {
  const late = delayed()
  const { posts, requests, change } = mount({ post: () => late.response })
  await submit()
  await waitFor(() => expect(posts).toHaveLength(1))
  await change([read])
  await act(async () => late.release(reply(ack)))
  expect(screen.queryByText(jobId)).toBeNull()
  expect(requests.some((v) => v.includes('/jobs/'))).toBe(false)
})
it('已知编号的结果迟回时撤销读取权限，不显示回执信息', async () => {
  const late = delayed()
  const { requests, change } = mount({ get: () => late.response })
  await lookup()
  await waitFor(() => expect(requests).toContain('GET ' + path + '/jobs/' + jobId))
  await change([read, execute])
  await waitFor(() => expect(screen.queryByText(L.lookup)).toBeNull())
  const marker = crypto.randomUUID()
  await act(async () => late.release(reply({ runningLog: marker })))
  expect(!document.body.innerHTML.includes(marker)).toBe(true)
  expect(screen.queryByText(jobId)).toBeNull()
  expect(screen.queryByText(L.lookup)).toBeNull()
})

it('同一编号显式再次查询时重新读取，不重复命令', async () => {
  const { requests, posts } = mount()
  await lookup()
  await screen.findByText(L.denied)
  await lookup()
  await waitFor(() => expect(requests.filter((v) => v.includes('/jobs/'))).toHaveLength(2))
  expect(posts).toEqual([])
})

it('手动查询后换目标拒绝刷新结果，原编号保留', async () => {
  const result = {
    ...ack,
    channel: 'agent',
    hostName,
    templateId: stack.templateId,
    templateVersion: stack.templateVersion,
    commandId: command.id,
    targetId: 'target-one',
    status: 'queued',
  }
  let first = true
  const { posts } = mount({
    get: () => reply(first ? result : { ...result, targetId: 'target-other', status: 'running' }),
  })
  await lookup()
  await screen.findByText(L.statuses.queued)
  first = false
  await click(L.refresh)
  await screen.findByText(L.invalidResult)
  expect(screen.queryByText(L.statuses.running)).toBeNull()
  expect(screen.getByText(jobId)).toBeTruthy()
  expect(posts).toEqual([])
})
it('作业读取中撤权再返回有效同号结果，不串入新权限', async () => {
  const late = delayed()
  const { requests, change } = mount({ get: () => late.response })
  await submit()
  await waitFor(() => expect(requests).toContain('GET ' + path + '/jobs/' + jobId))
  await change([read])
  await waitFor(() => expect(screen.queryByText(L.lookup)).toBeNull())
  await act(async () =>
    late.release(
      reply({
        jobId,
        commandName,
        stackId: stack.id,
        templateId: stack.templateId,
        templateVersion: stack.templateVersion,
        commandId: command.id,
        hostName,
        targetId: 'target-one',
        channel: 'agent',
        status: 'queued',
      }),
    ),
  )
  expect(screen.queryByText(jobId)).toBeNull()
  expect(screen.queryByText(L.statuses.queued)).toBeNull()
})
