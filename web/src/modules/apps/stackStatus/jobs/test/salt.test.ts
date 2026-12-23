import { expect, it } from 'vitest'
import { project } from '../../model'
import { accepted, identify, projectJob } from '../model'

const detail = {
  id: 'stack-old',
  name: 'stack-old',
  templateId: 'tpl-demo',
  templateVersion: 'v1',
  executionRunId: '',
  status: 'unknown',
}
const ctx = {
  id: detail.id,
  stack: detail,
  env: 'main',
  app: 'app-demo',
  execute: true,
  canLink: true,
}
const target = { memberId: detail.id, hostName: 'host-1', channel: 'salt' }
const command = { id: 'restart-301', commandName: 'restart', scriptStatus: 'approved' }
const ops = {
  stackId: ctx.id,
  hostName: 'host-1',
  templateId: 'tpl-demo',
  templateVersion: 'v1',
  commandExecutionAvailable: true,
  bindingState: 'unverified',
  members: [],
  commandTarget: target,
  commands: [command],
  statusChecks: [{ id: 'tcp', name: 'A TCP', checkType: 'tcp', timeoutSeconds: 5 }],
  checkSequence: 0,
  checkState: 'none',
  statusCheckResults: [],
}
const jobId = 'a1'.repeat(16),
  targetId = 'opaque'
const ack = {
  jobId,
  stackId: detail.id,
  commandName: 'restart',
  receipt: { hostName: 'host-1', channel: 'salt', jobId, targetId, status: 'queued' },
}
const data = {
  jobId,
  stackId: detail.id,
  commandName: 'restart',
  commandId: command.id,
  templateId: 'tpl-demo',
  templateVersion: 'v1',
  hostName: 'host-1',
  channel: 'salt',
  targetId,
  status: 'queued',
}
it('Salt 归属只用于当前单成员命令，不给检查补成员、绑定、时间或发起权限', () => {
  const view = project(ops, ctx)!
  expect(view.commandReady).toBe(true)
  expect(view.commandTarget).toEqual({ key: ctx.id, host: 'host-1', channel: 'salt' })
  expect(view.hasChecks).toBe(true)
  expect(view.ready || view.verified).toBe(false)
  expect(view.rows).toEqual([])
  expect(view.binding).toBe('')
  const job = accepted(ack, ctx, view, 'restart')!
  expect(job.targetId).toBe(targetId)
  expect(projectJob(data, ctx, job)?.status).toBe('queued')
  expect(projectJob({ ...data, targetId: 'other' }, ctx, job)).toBeUndefined()
  expect(projectJob({ ...data, channel: 'agent' }, ctx, job)).toBeUndefined()
})
it.each([
  { commandTarget: undefined },
  { commandTarget: null },
  { commandTarget: [target] },
  { hostName: 'other' },
  { hostName: undefined },
  { bindingState: 'verified' },
  { bindingState: undefined },
  { members: undefined },
  { members: [target] },
  { members: [target, target] },
  { commandExecutionAvailable: false },
  { commandExecutionAvailable: undefined },
  { checkBinding: 'c'.repeat(64) },
  { templateVersion: 'v2' },
  { templateId: 'other' },
  { stackId: 'wrong' },
  { appId: 'other' },
  { environmentId: 'other' },
])('缺证或矛盾时不开放单成员命令 %#', (patch) => {
  expect(project({ ...ops, ...patch }, ctx)?.commandReady).not.toBe(true)
})
it.each([
  { memberId: 'other' },
  { memberId: undefined },
  { hostName: 'other' },
  { channel: 'agent' },
  { channel: 'unknown' },
  { templateVersion: 'v2' },
  { appId: 'other' },
  { stackId: 's' },
  { environmentId: 'test' },
])('拒绝错误目标 %#', (patch) => {
  const view = project({ ...ops, commandTarget: { ...target, ...patch } }, ctx)!
  expect(view.commandReady || view.ready).toBe(false)
  expect(identify(ctx, view, 'restart', jobId)).toBeUndefined()
})
it('撤权后即使返回原目标也不开放命令', () => {
  const view = project(ops, { ...ctx, execute: false })!
  expect(view.commandTarget).toBeUndefined()
  expect(view.commandReady).toBe(false)
  expect(accepted(ack, ctx, view, 'restart')).toBeUndefined()
})
it.each([{ executionRunId: 'new' }, { status: 'running' }, { runGroupId: 'group' }])(
  '不向其他类型推断无运行旧成员 %#',
  (patch) => {
    expect(project(ops, { ...ctx, stack: { ...detail, ...patch } })?.commandReady).not.toBe(true)
  },
)
it.each([
  { status: 'success' },
  { targetId: '' },
  { targetId: undefined },
  { hostName: 'other' },
  { jobId: 'b'.repeat(32) },
  { jobId: undefined },
  { channel: 'agent' },
])('受理字段矛盾不采信编号 %#', (change) => {
  const view = project(ops, ctx)!
  expect(
    accepted({ ...ack, receipt: { ...ack.receipt, ...change } }, ctx, view, 'restart'),
  ).toBeUndefined()
})
