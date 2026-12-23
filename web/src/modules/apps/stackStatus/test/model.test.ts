import { expect, it } from 'vitest'
import { older, project, receipt, stateOf } from '../model'
import L from '../messages.json'

const stack = {
  id: 'stack-new',
  name: 'demo',
  status: 'done',
  executionRunId: 'run',
  templateId: 'tpl-demo',
  templateVersion: 'v1',
}
const ctx = { id: stack.id, stack, env: 'main', app: 'a', canLink: true }
const checkBinding = 'a'.repeat(64)
const members = [
  { memberId: 'target-1', hostName: 'host-1' },
  { memberId: 'target-2', hostName: 'host-2' },
]
const statusChecks = ['tcp', 'process', 'http', 'script'].map((t) => ({
  id: t,
  name: t.toUpperCase(),
  checkType: t,
}))
const checks = members.flatMap(({ memberId, hostName }) =>
  statusChecks.map((c, i) => ({
    memberId,
    targetHost: hostName,
    checkId: c.id,
    checkName: c.name,
    checkType: c.checkType,
    checkedAt: '2026-10-05T08:01:00Z',
    verdict: ['passed', 'failed', 'timeout', 'unknown'][i],
  })),
)
const data = {
  stackId: stack.id,
  templateId: 'tpl-demo',
  templateVersion: 'v1',
  members,
  statusChecks,
  checkBinding,
  bindingState: 'verified',
  checkState: 'none',
  checkSequence: 0,
  commands: [],
  statusCheckResults: [],
}
const done = { ...data, checkState: 'complete', checkSequence: 1, statusCheckResults: checks }
it('两成员四项按编号和主机交叉核对，结果顺序不影响显示', () => {
  const view = project({ ...done, statusCheckResults: [...checks].reverse() }, ctx)!
  expect(view.rows.map((r) => [r.member, r.host, r.name, r.at, r.verdict])).toEqual(
    checks.map((c) => [c.memberId, c.targetHost, c.checkName, c.checkedAt, c.verdict]),
  )
  expect(view.rows.slice(0, 4).map((r) => stateOf(r).label)).toEqual([
    L.passed,
    L.failed,
    L.timeout,
    L.unknown,
  ])
  expect(view.ready && !view.stale && !view.commandReady).toBe(true)
  expect(project(data, ctx)?.rows.every((r) => stateOf(r).label === L.missing)).toBe(true)
})
it.each([
  { stackId: 'other' },
  { environmentId: 'lab' },
  { envId: 'lab' },
  { appId: 'b' },
  { templateId: 'x' },
  { templateVersion: 'v2' },
  { templateRevision: 'other' },
  { statusChecks: [statusChecks[0], statusChecks[0]] },
  { statusChecks: [{ ...statusChecks[0], templateVersion: 'v2' }] },
  { commands: [{ commandName: 'old', templateId: 'other' }] },
  { statusChecks: null },
  { statusCheckResults: {} },
])('错属或结构不符拒绝操作 %#', (patch) =>
  expect(project({ ...done, ...patch }, ctx)).toBeUndefined(),
)
it.each([
  { memberId: 'target-2' },
  { targetHost: 'host-2' },
  { checkId: 'script' },
  { checkName: 'old' },
  { checkType: 'http' },
  { envId: 'lab' },
  { templateVersion: 'old' },
  { stackId: 'other' },
  { checkSequence: 0 },
  { checkBinding: 'b'.repeat(64) },
])('不按名称或行号猜测结果 %#', (patch) => {
  const view = project({ ...done, statusCheckResults: [{ ...checks[0], ...patch }] }, ctx)!
  expect(view.stale).toBe(true)
  expect(view.rows.every((r) => stateOf(r).label === L.missing)).toBe(true)
})
it('同一成员同项重复结果无法裁决，原文、参数及错误详情均不进入视图', () => {
  const marker = crypto.randomUUID()
  const view = project(
    {
      ...done,
      statusChecks: statusChecks.map((c) => ({ ...c, config: { text: marker } })),
      statusCheckResults: [...checks, { ...checks[0], message: marker, detail: { body: marker } }],
    },
    ctx,
  )!
  expect(view.rows[0].verdict).toBeUndefined()
  expect(view.stale).toBe(true)
  expect(JSON.stringify(view).includes(marker)).toBe(false)
})
it.each([
  { members: [] },
  { members: [members[0], members[0]] },
  { members: [members[0], { ...members[1], hostName: 'host-1' }] },
  { members: [{ ...members[0], appId: 'b' }] },
  { bindingState: 'unverified' },
  { bindingState: undefined },
  { checkBinding: 'bad' },
  { checkSequence: -1 },
  { checkSequence: 1.1 },
  { checkSequence: 2 ** 53 },
  { checkSequence: '2' },
  { checkState: 'bad' },
])('不完整成员或无效检查条件不得发起 %#', (patch) =>
  expect(project({ ...data, ...patch }, ctx)?.ready).toBe(false),
)
it('进行中和未知状态不回显旧轮成功结果', () => {
  const running = project({ ...done, checkState: 'running' }, ctx)!
  expect(running.rows.every((r) => !r.at && stateOf(r).label === L.running)).toBe(true)
  expect(
    project({ ...done, checkState: 'unknown' }, ctx)?.rows.every(
      (r) => !r.at && stateOf(r).label === L.unknown,
    ),
  ).toBe(true)
})
it('无检查时只链接已证同版，缺权限或归属时保留提示', () => {
  const noChecks = { ...data, statusChecks: [] }
  expect(project(noChecks, ctx)?.link).toBe(
    '/console/env/main/apps/templates/tpl-demo/versions/v1?tab=ops',
  )
  expect(project(noChecks, { ...ctx, canLink: false })?.link).toBeUndefined()
  expect(project({ ...noChecks, bindingState: 'unverified' }, ctx)?.link).toBeUndefined()
  expect(
    project(noChecks, { ...ctx, stack: { ...stack, templateVersion: undefined } }),
  ).toBeUndefined()
})
it('现代堆栈只采信独立 commandBinding 与整组 Go Agent commandTargets，绝不借用检查成员', () => {
  const command = { id: 'cmd', commandName: 'demo', scriptStatus: 'approved' }
  const cmdBinding = 'b'.repeat(64)
  const cmdTargets = members.map((m) => ({ ...m, channel: 'agent' }))
  const one = { ...data, members: members.slice(0, 1), commands: [command], statusChecks: [] }
  expect(project(one, ctx)?.commandReady).toBe(false)
  // 即使 commandExecutionAvailable=true 且 members 只有 1 个，缺独立 commandBinding/commandTargets 也不能借用检查成员
  expect(project({ ...one, commandExecutionAvailable: true }, ctx)?.commandReady).toBe(false)
  const modernReady = project(
    {
      ...one,
      commandExecutionAvailable: true,
      commandBinding: cmdBinding,
      commandTargets: cmdTargets,
    },
    ctx,
  )!
  expect(modernReady.commandReady).toBe(true)
  expect(modernReady.commandMode).toBe('modern')
  expect(modernReady.commandBinding).toBe(cmdBinding)
  expect(modernReady.commandTargets).toEqual(
    members.map((m) => ({ key: m.memberId, host: m.hostName, channel: 'agent' })),
  )
  // 含 Salt 通道或混合组整组不可用，并保留闭集原因
  const saltReason = L.unavailableReasons[0]
  const mixed = project(
    {
      ...one,
      commandExecutionAvailable: true,
      commandBinding: cmdBinding,
      commandTargets: [
        { ...members[0], channel: 'agent' },
        { ...members[1], channel: 'salt' },
      ],
      commandUnavailableReason: saltReason,
    },
    ctx,
  )!
  expect(mixed.commandReady).toBe(false)
  expect(mixed.commandUnavailableReason).toBe(saltReason)
  expect(
    project({ ...one, commands: [{ ...command, scriptStatus: 'revoked' }] }, ctx)?.commands[0]
      .approved,
  ).toBe(false)
})
it('只接收同栈递增序号，旧轮和同轮回退均失效', () => {
  const accepted = {
    stackId: stack.id,
    checkSequence: 1,
    checkState: 'complete',
    verdict: 'failed',
    results: checks,
  }
  const previous = project(data, ctx)!
  const mark = receipt(accepted, ctx, previous)!
  expect(mark.sequence).toBe(1)
  for (const patch of [
    { stackId: 'other' },
    { checkSequence: 0 },
    { checkSequence: null },
    { checkState: 'running' },
    { templateVersion: 'old' },
  ]) {
    expect(receipt({ ...accepted, ...patch }, ctx, previous)).toBeUndefined()
  }
  expect(older(previous, mark)).toBe(true)
  expect(older({ ...mark, state: 'running' }, mark)).toBe(true)
  expect(older({ ...mark, sequence: 2 }, mark)).toBe(false)
  expect(older(mark, mark)).toBe(false)
})
