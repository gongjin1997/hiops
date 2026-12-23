import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { appsKeys } from '../../../api'
import { StackOperations } from '../../StackOperations'
import { project } from '../../model'
import S from '../../messages.json'
import { accepted, identify, projectJob, stillBound } from '../model'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const D = msg.apps.stacks.detailPage
const read = 'deploy.stack:read'
const execute = 'deploy.stackops:execute'
const jobRead = 'ops.record:read'
const rights = [read, execute, jobRead]

const stack = {
  id: 'stack-modern',
  name: 'modern-app',
  templateId: 'tpl-modern',
  templateVersion: 'v2',
  templateRevision: 'rev-2',
  executionRunId: 'run-modern-1',
  status: 'succeeded',
}
const commandName = '滚动检查'
const command = { id: 'cmd-modern-1', commandName, scriptStatus: 'approved' }
const binding1 = 'a1'.repeat(32)
const binding2 = 'b2'.repeat(32)
const jobId = '0123456789abcdef'.repeat(2)
const commandTargets = [
  { memberId: 'm-1', hostName: 'node-a', channel: 'agent' },
  { memberId: 'm-2', hostName: 'node-b', channel: 'agent' },
]
const opsView = {
  stackId: stack.id,
  templateId: stack.templateId,
  templateVersion: stack.templateVersion,
  bindingState: 'verified',
  members: commandTargets.map(({ memberId, hostName }) => ({ memberId, hostName })),
  checkBinding: 'c3'.repeat(32),
  checkSequence: 0,
  checkState: 'none',
  statusChecks: [],
  statusCheckResults: [],
  commands: [command],
  commandExecutionAvailable: true,
  commandBinding: binding1,
  commandTargets,
}
const ctx = { id: stack.id, stack, env: 'main', app: 'app-1', execute: true, canLink: false }
const ack = {
  jobId,
  stackId: stack.id,
  commandName,
  commandBinding: binding1,
  receipts: [
    {
      memberId: 'm-1',
      jobId,
      targetId: 'tgt-1',
      hostName: 'node-a',
      channel: 'agent',
      status: 'queued',
    },
    {
      memberId: 'm-2',
      jobId,
      targetId: 'tgt-2',
      hostName: 'node-b',
      channel: 'agent',
      status: 'queued',
    },
  ],
}
const jobDone = {
  jobId,
  stackId: stack.id,
  templateId: stack.templateId,
  templateVersion: stack.templateVersion,
  commandId: command.id,
  commandName,
  status: 'fail',
  finishedAt: '2026-12-18T02:05:00Z',
  targets: [
    {
      memberId: 'm-1',
      targetId: 'tgt-1',
      hostName: 'node-a',
      channel: 'agent',
      status: 'success',
      finishedAt: '2026-12-18T02:04:00Z',
      exitCode: 0,
    },
    {
      memberId: 'm-2',
      targetId: 'tgt-2',
      hostName: 'node-b',
      channel: 'agent',
      status: 'fail',
      finishedAt: '2026-12-18T02:05:00Z',
      exitCode: 2,
      diagnostic: '已登记脚本非零退出',
    },
  ],
}

const root = `/api/v1/environments/main/deploy/stacks/${stack.id}/ops`
const cmdPath = `${root}/commands/${encodeURIComponent(commandName)}`
const reply = (body: unknown, status = 200) => Response.json(body, { status })
const delayed = () => {
  let release!: (r: Response) => void
  const response = new Promise<Response>((resolve) => {
    release = resolve
  })
  return { response, release }
}

type Setup = {
  grant?: string[]
  prod?: boolean
  ops?: (n: number) => Promise<Response> | Response
  post?: (n: number) => Promise<Response> | Response
  get?: (n: number) => Promise<Response> | Response
}

function mount(setup: Setup = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const grant = (permissions: string[]) =>
    qc.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions })
  grant(setup.grant ?? rights)
  qc.setQueryData(authKeys.me, { user: { id: 'operator-1' } })
  qc.setQueryData(envKeys.list, [
    {
      id: 'main',
      appId: 'app-1',
      class: setup.prod ? 'production' : 'development',
      name: '生产集群',
    },
  ])
  const record = qc.setQueryData<typeof stack>(
    [...appsKeys.stack('main', stack.id), 'app-1'],
    stack,
  )!
  const requests: string[] = []
  const posts: unknown[] = []
  let opsCount = 0
  let postCount = 0
  let getCount = 0
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    requests.push(`${init.method} ${url}`)
    if (init.method === 'GET' && url === root) {
      opsCount += 1
      return setup.ops ? setup.ops(opsCount) : reply(opsView)
    }
    if (init.method === 'POST' && url === `${cmdPath}/run`) {
      postCount += 1
      posts.push(JSON.parse(String(init.body)))
      return setup.post ? setup.post(postCount) : reply(ack)
    }
    if (init.method === 'GET' && url === `${cmdPath}/jobs/${jobId}`) {
      getCount += 1
      return setup.get ? setup.get(getCount) : reply(jobDone)
    }
    throw new Error(`unexpected request: ${init.method} ${url}`)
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

const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const runLabel = D.opsRunCmd(commandName)

async function confirmRun(prod = false) {
  await click(runLabel)
  const dialog = within(await screen.findByRole('dialog'))
  expect(dialog.getByText(/node-a、node-b/)).toBeTruthy()
  const btn = dialog.getByRole<HTMLButtonElement>('button', { name: runLabel })
  if (prod) {
    expect(btn.disabled).toBe(true)
    fireEvent.change(dialog.getByRole('textbox'), { target: { value: '生产集群' } })
  }
  fireEvent.click(btn)
}

async function lookupJob(id = jobId) {
  await click(L.lookup)
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.change(dialog.getByLabelText(L.job), { target: { value: id } })
  fireEvent.click(dialog.getByRole('button', { name: L.query }))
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

it('现代整栈命令仅采信独立 commandBinding 与整组 Go Agent，不依赖 checkBinding 且拒绝 Salt/混合/错属', () => {
  // 独立于 checkBinding 和 members：无状态检查、无 checkBinding、members 为空时仍可按 commandTargets 启用命令
  const view = project(
    { ...opsView, checkBinding: undefined, members: [], bindingState: 'unverified' },
    ctx,
  )!
  expect(view.commandReady).toBe(true)
  expect(view.commandMode).toBe('modern')
  expect(view.commandBinding).toBe(binding1)
  expect(view.ready).toBe(false)

  // 现代 Salt 或混合组整组不可用，保留闭集原因，拒绝未审核原因文本
  const saltReason = S.unavailableReasons[0]
  const saltView = project(
    {
      ...opsView,
      commandExecutionAvailable: false,
      commandBinding: undefined,
      commandTargets: [],
      commandUnavailableReason: saltReason,
    },
    ctx,
  )!
  expect(saltView.commandReady).toBe(false)
  expect(saltView.commandUnavailableReason).toBe(saltReason)

  const untrusted = project(
    {
      ...opsView,
      commandExecutionAvailable: false,
      commandBinding: undefined,
      commandTargets: [],
      commandUnavailableReason: 'raw-server-secret',
    },
    ctx,
  )!
  expect(untrusted.commandReady).toBe(false)
  expect(untrusted.commandUnavailableReason).toBeUndefined()

  for (const bad of [
    { commandBinding: undefined },
    { commandBinding: 'A'.repeat(64) },
    { commandBinding: 'short' },
    { commandTargets: [] },
    { commandTargets: [commandTargets[0], { ...commandTargets[1], channel: 'salt' }] },
    { commandTargets: [commandTargets[0], commandTargets[0]] },
    { commandTargets: [commandTargets[0], { ...commandTargets[1], hostName: 'node-a' }] },
    { commandTargets: [{ ...commandTargets[0], appId: 'other' }] },
    { commandTarget: { memberId: stack.id, hostName: 'node-a', channel: 'salt' } },
  ]) {
    expect(project({ ...opsView, ...bad }, ctx)?.commandReady).toBe(false)
  }
})

it('现代受理与逐机投影核对绑定、目标集合、汇总状态、可信退出码与闭集安全诊断', () => {
  const view = project(opsView, ctx)!
  const job = accepted(ack, ctx, view, commandName)!
  expect(job.mode).toBe('modern')
  expect(job.commandBinding).toBe(binding1)
  expect(job.targetIds).toEqual({ 'm-1': 'tgt-1', 'm-2': 'tgt-2' })
  expect(stillBound(job, ctx, view)).toBe(true)
  expect(stillBound(job, ctx, project({ ...opsView, commandBinding: binding2 }, ctx)!)).toBe(false)
  expect(
    stillBound(job, ctx, project({ ...opsView, commandTargets: [commandTargets[0]] }, ctx)!),
  ).toBe(false)

  // 受理缺机、错绑定、Salt 通道或混用单机 receipt 一律拒绝
  for (const badAck of [
    { commandBinding: binding2 },
    { receipts: ack.receipts.slice(0, 1) },
    { receipts: [{ ...ack.receipts[0], channel: 'salt' }, ack.receipts[1]] },
    { receipts: [{ ...ack.receipts[0], targetId: 'tgt-2' }, ack.receipts[1]] },
    { receipt: ack.receipts[0] },
  ]) {
    expect(accepted({ ...ack, ...badAck }, ctx, view, commandName)).toBeUndefined()
  }

  // 逆序回传按视图成员顺序稳定输出，且丢弃原始敏感字段与非闭集诊断
  const secret = crypto.randomUUID()
  const parsed = projectJob(
    {
      ...jobDone,
      message: secret,
      stdout: secret,
      stderr: secret,
      params: { token: secret },
      targets: [
        { ...jobDone.targets[1], message: secret, output: secret, script: secret },
        { ...jobDone.targets[0], diagnostic: secret, credentials: secret },
      ],
    },
    ctx,
    job,
  )!
  expect(parsed.mode).toBe('modern')
  if (parsed.mode === 'modern') {
    expect(parsed.targets.map((t) => [t.memberId, t.status, t.exitCode, t.diagnostic])).toEqual([
      ['m-1', 'success', 0, undefined],
      ['m-2', 'fail', 2, '已登记脚本非零退出'],
    ])
  }
  expect(JSON.stringify(parsed)).not.toContain(secret)

  // 未知退出码保持未知（不猜 0/1），非闭集诊断文本丢弃，闭集 python3 诊断保留
  const unknownCodes = projectJob(
    {
      ...jobDone,
      targets: [
        { ...jobDone.targets[0], exitCode: undefined },
        {
          ...jobDone.targets[1],
          exitCode: undefined,
          diagnostic: '目标节点受限环境缺少 /usr/bin/python3',
        },
      ],
    },
    ctx,
    job,
  )!
  expect(unknownCodes.mode).toBe('modern')
  if (unknownCodes.mode === 'modern') {
    expect(unknownCodes.targets[0]).not.toHaveProperty('exitCode')
    expect(unknownCodes.targets[1]).not.toHaveProperty('exitCode')
    expect(unknownCodes.targets[1].diagnostic).toBe('目标节点受限环境缺少 /usr/bin/python3')
  }

  // 篡改汇总状态、矛盾退出码、缺机、多机、换目标、非法时间一律拒绝
  for (const badJob of [
    { status: 'success' },
    { finishedAt: undefined },
    { targetId: 'tgt-1' },
    { targets: jobDone.targets.slice(0, 1) },
    { targets: [{ ...jobDone.targets[0], targetId: 'tgt-drifted' }, jobDone.targets[1]] },
    { targets: [{ ...jobDone.targets[0], exitCode: 1 }, jobDone.targets[1]] },
    { targets: [jobDone.targets[0], { ...jobDone.targets[1], exitCode: 0 }] },
    { targets: [jobDone.targets[0], { ...jobDone.targets[1], exitCode: 256 }] },
    { targets: [jobDone.targets[0], { ...jobDone.targets[1], exitCode: '2' }] },
    {
      status: 'timeout',
      finishedAt: undefined,
      targets: [
        jobDone.targets[0],
        { ...jobDone.targets[1], status: 'timeout', finishedAt: undefined, exitCode: 1 },
      ],
    },
  ]) {
    expect(projectJob({ ...jobDone, ...badJob }, ctx, job)).toBeUndefined()
  }
  expect(identify(ctx, view, commandName, jobId)?.targetIds).toBeUndefined()
})

it('整栈命令一次确认带 expectedBinding 与生产确认，展示逐机状态、可信退出码和安全诊断且不泄露原始输出', async () => {
  const secret = crypto.randomUUID()
  const { posts, requests } = mount({
    prod: true,
    get: () =>
      reply({
        ...jobDone,
        stdout: secret,
        targets: [
          { ...jobDone.targets[0], exitCode: undefined, message: secret },
          { ...jobDone.targets[1], diagnostic: '已登记脚本非零退出', stderr: secret },
        ],
      }),
  })
  await confirmRun(true)
  await screen.findByText('已登记脚本非零退出')
  expect(posts).toEqual([{ expectedBinding: binding1, confirmEnvironment: '生产集群' }])
  expect(requests).toEqual([`GET ${root}`, `POST ${cmdPath}/run`, `GET ${cmdPath}/jobs/${jobId}`])
  expect(screen.getByText(jobId)).toBeTruthy()
  expect(screen.getByText('node-a')).toBeTruthy()
  expect(screen.getByText('node-b')).toBeTruthy()
  expect(screen.getByText('2')).toBeTruthy()
  expect(screen.getByText(L.noOutputModern)).toBeTruthy()
  expect(document.body.innerHTML).not.toContain(secret)
})

it('409 绑定漂移不自动重试，刷新后需按新 commandBinding 重新确认', async () => {
  let stage = 0
  const { posts, requests } = mount({
    ops: (n) => reply(n === 1 ? opsView : { ...opsView, commandBinding: binding2 }),
    post: () => {
      stage += 1
      if (stage === 1) return reply({ error: { message: 'binding drifted' } }, 409)
      return reply({ ...ack, commandBinding: binding2 })
    },
  })
  await confirmRun()
  await screen.findByText(L.changed)
  expect(posts).toEqual([{ expectedBinding: binding1 }])
  expect(requests.filter((r) => r === `GET ${root}`)).toHaveLength(2)
  expect(screen.queryByText(jobId)).toBeNull()

  // 重新确认后使用刷新到的新 commandBinding
  await confirmRun()
  await screen.findByText('已登记脚本非零退出')
  expect(posts).toEqual([{ expectedBinding: binding1 }, { expectedBinding: binding2 }])
})

it('现代 Salt/混合组不可用时显示闭集原因并禁用命令与查询入口', async () => {
  const saltReason = S.unavailableReasons[0]
  mount({
    ops: () =>
      reply({
        ...opsView,
        commandExecutionAvailable: false,
        commandBinding: undefined,
        commandTargets: [],
        commandUnavailableReason: saltReason,
      }),
  })
  await screen.findByText(saltReason)
  expect(screen.getByRole<HTMLButtonElement>('button', { name: runLabel }).disabled).toBe(true)
  expect(screen.queryByText(L.lookup)).toBeNull()
})

it('按号手查首读固定逐机 targetId，刷新漂移拒绝并保留原号；缺作业读权或撤权不泄露结果', async () => {
  let first = true
  const { posts } = mount({
    get: () =>
      reply(
        first
          ? jobDone
          : {
              ...jobDone,
              targets: [{ ...jobDone.targets[0], targetId: 'tgt-swapped' }, jobDone.targets[1]],
            },
      ),
  })
  await lookupJob()
  await screen.findByText('已登记脚本非零退出')
  first = false
  await click(L.refresh)
  await screen.findByText(L.invalidResult)
  expect(screen.getByText(jobId)).toBeTruthy()
  expect(posts).toEqual([])

  cleanup()
  const late = delayed()
  const { change, requests } = mount({ get: () => late.response })
  await lookupJob()
  await waitFor(() => expect(requests).toContain(`GET ${cmdPath}/jobs/${jobId}`))
  await change([read, execute])
  await waitFor(() => expect(screen.queryByText(L.lookup)).toBeNull())
  await act(async () => late.release(reply(jobDone)))
  expect(screen.queryByText('已登记脚本非零退出')).toBeNull()
  expect(screen.queryByText(jobId)).toBeNull()
})

it('整栈逐机结果紧凑列直显主机与成员、状态、退出码和安全诊断，展开行可查看完整成员编号、通道与完成时间且不泄露原始输出', async () => {
  const secret = crypto.randomUUID()
  mount({
    get: () =>
      reply({
        ...jobDone,
        stdout: secret,
        targets: [
          { ...jobDone.targets[0], exitCode: 0, message: secret },
          {
            ...jobDone.targets[1],
            exitCode: 42,
            diagnostic: '目标节点受限环境缺少 /usr/bin/python3',
            stderr: secret,
          },
        ],
      }),
  })
  await lookupJob()
  await screen.findByText('目标节点受限环境缺少 /usr/bin/python3')

  // 主表仅保留 4 个业务列（展开图标列 + 主机与成员 / 状态 / 退出码 / 安全诊断）适配 1280 窄栏无横向滚动
  const hostHeader = screen.getByRole('columnheader', { name: L.hostMember })
  const targetTable = hostHeader.closest('table')!
  expect(within(targetTable).getByRole('columnheader', { name: S.state })).toBeTruthy()
  expect(within(targetTable).getByRole('columnheader', { name: L.exit })).toBeTruthy()
  expect(within(targetTable).getByRole('columnheader', { name: L.diagnostic })).toBeTruthy()
  expect(within(targetTable).queryByRole('columnheader', { name: L.channel })).toBeNull()
  expect(within(targetTable).queryByRole('columnheader', { name: L.finished })).toBeNull()

  // 每台主机与成员归属、退出码、闭集诊断直接可见
  expect(screen.getByText('node-a')).toBeTruthy()
  expect(screen.getByText('m-1')).toBeTruthy()
  expect(screen.getByText('node-b')).toBeTruthy()
  expect(screen.getByText('m-2')).toBeTruthy()
  expect(screen.getByText('0')).toBeTruthy()
  expect(screen.getByText('42')).toBeTruthy()

  // 展开次要详情查看完整成员编号、执行通道、完成时间、状态、退出码与诊断
  const expandBtn = screen.getByRole('button', { name: `${L.showTarget} · node-b · m-2` })
  expect(expandBtn.getAttribute('aria-expanded')).toBe('false')
  fireEvent.click(expandBtn)
  const group = await screen.findByRole('group', { name: `${L.targetDetail} · node-b · m-2` })
  expect(within(group).getByText('node-b')).toBeTruthy()
  expect(within(group).getByText('m-2')).toBeTruthy()
  expect(within(group).getByText(L.agent)).toBeTruthy()
  expect(within(group).getByText('42')).toBeTruthy()
  expect(within(group).getByText('目标节点受限环境缺少 /usr/bin/python3')).toBeTruthy()
  expect(within(group).getByText(L.finished)).toBeTruthy()
  expect(document.body.innerHTML).not.toContain(secret)

  // 收起详情
  fireEvent.click(screen.getByRole('button', { name: `${L.hideTarget} · node-b · m-2` }))
  await waitFor(() =>
    expect(screen.queryByRole('group', { name: `${L.targetDetail} · node-b · m-2` })).toBeNull(),
  )
})

it('32 位成员编号在逐机表单元格中段省略且展开详情保留完整复制值，未证明目标保持未知无退出码', async () => {
  const m1Hex = '046e5b7896ae3c9c9bc1ee6cce85404c'
  const m2Hex = '9118840c4ff82399d972ec85bbe8e61a'
  const hexTargets = [
    { memberId: m1Hex, hostName: 'p608-agent-1', channel: 'agent' },
    { memberId: m2Hex, hostName: 'p608-agent-2', channel: 'agent' },
  ]
  mount({
    ops: () =>
      reply({
        ...opsView,
        members: hexTargets.map(({ memberId, hostName }) => ({ memberId, hostName })),
        commandTargets: hexTargets,
      }),
    get: () =>
      reply({
        jobId,
        stackId: stack.id,
        templateId: stack.templateId,
        templateVersion: stack.templateVersion,
        commandId: command.id,
        commandName,
        status: 'unknown',
        targets: [
          {
            memberId: m1Hex,
            targetId: 'tgt-hex-1',
            hostName: 'p608-agent-1',
            channel: 'agent',
            status: 'unknown',
            diagnostic: '未收到可核验的节点执行回执',
          },
          {
            memberId: m2Hex,
            targetId: 'tgt-hex-2',
            hostName: 'p608-agent-2',
            channel: 'agent',
            status: 'fail',
            finishedAt: '2026-12-20T13:16:30.738824Z',
            exitCode: 42,
            diagnostic: '已登记脚本非零退出',
          },
        ],
      }),
  })
  await lookupJob()
  await screen.findByText('未收到可核验的节点执行回执')
  expect(screen.getByText('046e5b78…404c')).toBeTruthy()
  expect(screen.getByText('9118840c…e61a')).toBeTruthy()
  expect(screen.queryByText(m1Hex)).toBeNull()
  expect(screen.getByText('42')).toBeTruthy()

  fireEvent.click(screen.getByRole('button', { name: `${L.showTarget} · p608-agent-1 · ${m1Hex}` }))
  const group = await screen.findByRole('group', {
    name: `${L.targetDetail} · p608-agent-1 · ${m1Hex}`,
  })
  expect(within(group).getByText(m1Hex)).toBeTruthy()
})
