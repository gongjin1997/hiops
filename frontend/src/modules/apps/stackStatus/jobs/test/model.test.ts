import { expect, it } from 'vitest'
import { project } from '../../model'
import { accepted, identify, projectJob, stillBound, validJobId, validName } from '../model'

const stack = {
  id: 's',
  name: 'sample',
  status: 'unknown',
  executionRunId: 'run-1',
  templateId: 't',
  templateVersion: 'v1',
}
const ctx = { stack, env: 'main', id: stack.id, app: 'a', canLink: false }
const commandName = '应用检查'
const member = { memberId: 's', hostName: 'node-1' }
const commandBinding = 'c'.repeat(64)
const cmd = { id: 'command', commandName, scriptStatus: 'approved' }
const context = {
  stackId: 's',
  templateId: 't',
  templateVersion: 'v1',
  bindingState: 'verified',
  members: [member],
  commands: [cmd],
  commandExecutionAvailable: true,
  commandBinding,
  commandTargets: [member],
  statusChecks: [],
  checkSequence: 0,
  checkState: 'none',
  statusCheckResults: [],
}
const view = project(context, ctx)!
const jobId = 'a'.repeat(32),
  otherId = 'b'.repeat(32)
const ack = {
  jobId,
  stackId: 's',
  commandName,
  commandBinding,
  receipts: [{ ...member, jobId, status: 'queued', targetId: 'target-one' }],
}
const job = accepted(ack, ctx, view, commandName)!
const dto = {
  jobId,
  stackId: 's',
  templateId: 't',
  templateVersion: 'v1',
  commandName,
  commandId: cmd.id,
}
type Outcome = { status?: unknown; exitCode?: unknown; finishedAt?: unknown }
const finishedAt = '2026-10-01T03:02:01Z'
const target = { ...member, targetId: 'target-one' }
const done: Outcome = { status: 'success', exitCode: 0, finishedAt }
// 只有一台主机时，整体状态和完成时间与这台主机相同
const answer = (patch: Outcome = {}, one: object = {}, all: object = {}) => {
  const { exitCode, ...rest } = { ...done, ...patch }
  return { ...dto, ...rest, targets: [{ ...target, ...rest, exitCode, ...one }], ...all }
}
const shown = (status: string, one: object = {}) => ({
  status,
  finishedAt,
  targetIds: { s: 'target-one' },
  targets: [{ ...target, status, finishedAt, ...one }],
})
const read = (value: unknown) => projectJob(value, ctx, job)
it('手动查询与受理均限定到已证目标', () => {
  expect(job.jobId).toBe(jobId)
  expect(job.targets).toEqual([{ memberId: 's', host: member.hostName }])
  expect(identify(ctx, view, commandName, jobId)).toEqual({ ...job, targetIds: undefined })
  expect(stillBound(job, ctx, view)).toBe(true)
  expect(identify(ctx, view, 'other', jobId)).toBeUndefined()
  expect(identify(ctx, view, commandName, '')).toBeUndefined()
  expect(identify({ ...ctx, id: 'other' }, view, commandName, jobId)).toBeUndefined()
})
it.each([
  { commands: [{ ...cmd, id: 'new' }] },
  { commands: [] },
  { commandExecutionAvailable: false },
  { commandBinding: 'd'.repeat(64) },
  { commandTargets: [{ ...member, hostName: 'other' }] },
  { commandTargets: [member, { memberId: 'other', hostName: 'example' }] },
])('命令或主机绑定改变后原作业不再显示 %#', (patch) => {
  expect(stillBound(job, ctx, project({ ...context, ...patch }, ctx)!)).toBe(false)
})
it.each(['', '..', '.', ' first', 'a\nb', '\0', 'a'.repeat(65)])(
  '拒绝无效路由命令名 %#',
  (name) => {
    expect(validName(name)).toBe(false)
  },
)
it.each([
  '../' + jobId,
  jobId + '/next',
  jobId + '?q=1',
  jobId + '\n',
  jobId.toUpperCase(),
  jobId + 'a',
  '0',
  42,
  undefined,
])('仅接受服务端生成的作业标识 %#', (id) => expect(validJobId(id)).toBe(false))
it('只保留可核对字段，保留可证退出码且不透传扩展内容', () => {
  const marker = crypto.randomUUID()
  const extra = {
    command: marker,
    content: marker,
    params: { value: marker },
    output: marker,
    address: marker,
    message: marker,
    runningLog: marker,
    detailPath: marker,
  }
  expect(
    accepted(
      { ...ack, ...extra, receipts: [{ ...ack.receipts[0], ...extra }] },
      ctx,
      view,
      commandName,
    ),
  ).toEqual(job)
  const result = read(answer({}, extra, extra))
  expect(result).toEqual(shown('success', { exitCode: 0 }))
  expect(JSON.stringify(result)).not.toContain(marker)
})
it.each([
  { stackId: 'bad' },
  { appId: 'other' },
  { envId: 'other' },
  { environmentId: 'lab' },
  { commandId: 'different' },
  { commandId: undefined },
  { commandName: 'wrong' },
  { jobId: otherId },
  { jobId: undefined },
  { templateId: 'old' },
  { templateVersion: 'v2' },
  { templateVersion: undefined },
  { targets: undefined },
  { targets: [] },
])('错属或缺少可证字段时不显示结果 %#', (all) => {
  expect(read(answer({}, {}, all))).toBeUndefined()
})
it.each([
  { hostName: 'different' },
  { hostName: undefined },
  { memberId: 'other' },
  { targetId: undefined },
  { targetId: 'another' },
  { status: 'fail' },
])('主机结果对不上时不显示结果 %#', (one) => {
  expect(read(answer({}, one))).toBeUndefined()
})
it.each([
  { finishedAt: undefined },
  { finishedAt: null },
  { finishedAt: 'bad' },
  { status: 'queued' },
  { status: 'running' },
  { status: '__proto__' },
  { status: 'not-allowed' },
])('状态与完成时间矛盾时不显示结果 %#', (patch) => {
  expect(read(answer(patch))).toBeUndefined()
})
it.each(['fail', 'canceled', 'success'])('有终态、没报退出码时保持未知 %s', (status) => {
  const res = read(answer({ status, exitCode: undefined }))
  expect(res).toEqual(shown(status))
  expect(res?.targets[0]).not.toHaveProperty('exitCode')
})
it.each(['timeout', 'unknown', 'running', 'queued'])('无可信时间时不补时间 %s', (status) => {
  const res = read(answer({ status, exitCode: undefined, finishedAt: undefined }))
  expect(res?.status).toBe(status)
  expect(res?.finishedAt).toBeUndefined()
  expect(res?.targets[0]).not.toHaveProperty('exitCode')
})
it('仅采信与终态一致的整数退出码（success=0，fail=1..255），拒绝矛盾或非法退出码', () => {
  for (const good of [
    { status: 'success', exitCode: 0 },
    { status: 'fail', exitCode: 127 },
    { status: 'fail', exitCode: 255 },
  ])
    expect(read(answer(good))?.targets[0].exitCode).toBe(good.exitCode)
  for (const bad of [
    { status: 'success', exitCode: 1 },
    { status: 'success', exitCode: '0' },
    { status: 'success', exitCode: 3.6 },
    { status: 'success', exitCode: null },
    { status: 'fail', exitCode: 0 },
    { status: 'fail', exitCode: -1 },
    { status: 'fail', exitCode: 256 },
    { status: 'fail', exitCode: '2' },
    { status: 'canceled', exitCode: 0 },
    { status: 'canceled', exitCode: 1 },
    { status: 'timeout', finishedAt: undefined, exitCode: 0 },
    { status: 'queued', finishedAt: undefined, exitCode: 0 },
  ])
    expect(read(answer(bad))).toBeUndefined()
})
