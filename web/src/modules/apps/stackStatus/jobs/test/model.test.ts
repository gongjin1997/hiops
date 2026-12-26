import { expect, it } from 'vitest'
import { project } from '../../model'
import { accepted, identify, projectJob, stillBound, validJobId, validName } from '../model'

const stack = {
  id: 's',
  name: 'sample',
  status: 'unknown',
  executionRunId: '',
  templateId: 't',
  templateVersion: 'v1',
}
const ctx = { stack, env: 'main', id: stack.id, app: 'a', canLink: false }
const commandName = '应用检查'
const member = { memberId: 's', hostName: 'node-1' }
const cmd = { id: 'command', commandName, scriptStatus: 'approved' }
const context = {
  stackId: 's',
  templateId: 't',
  templateVersion: 'v1',
  bindingState: 'verified',
  members: [member],
  commands: [cmd],
  commandExecutionAvailable: true,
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
  receipt: {
    jobId,
    status: 'queued',
    targetId: 'target-one',
    channel: 'agent',
    hostName: member.hostName,
  },
}
const job = accepted(ack, ctx, view, commandName)!
const dto = {
  jobId,
  stackId: 's',
  templateId: 't',
  templateVersion: 'v1',
  commandName,
  hostName: member.hostName,
  commandId: cmd.id,
  targetId: 'target-one',
  channel: 'agent',
  status: 'success',
  exitCode: 0,
  finishedAt: '2026-10-01T03:02:01Z',
}
it('手动查询与受理均限定到原版唯一已证目标', () => {
  expect(job.jobId).toBe(jobId)
  expect(job.host).toBe(member.hostName)
  expect(identify(ctx, view, commandName, jobId)).toEqual({ ...job, targetId: undefined })
  expect(stillBound(job, ctx, view)).toBe(true)
  expect(identify(ctx, view, 'other', jobId)).toBeUndefined()
  expect(identify(ctx, view, commandName, '')).toBeUndefined()
  expect(identify({ ...ctx, id: 'other' }, view, commandName, jobId)).toBeUndefined()
})
it.each([
  { commands: [{ ...cmd, id: 'new' }] },
  { commands: [] },
  { commandExecutionAvailable: false },
  { bindingState: 'unverified' },
  { members: [{ ...member, hostName: 'other' }] },
  { members: [member, { memberId: 'other', hostName: 'example' }] },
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
    receipt: { ...ack.receipt, outputs: { value: marker } },
  }
  expect(accepted({ ...ack, ...extra }, ctx, view, commandName)).toEqual(job)
  expect(projectJob({ ...dto, ...extra }, ctx, job)).toEqual({
    mode: 'legacy',
    status: 'success',
    channel: 'agent',
    targetId: 'target-one',
    finishedAt: dto.finishedAt,
    exitCode: 0,
  })
  expect(JSON.stringify(projectJob({ ...dto, ...extra }, ctx, job))).not.toContain(marker)
})
it.each([
  { stackId: 'bad' },
  { appId: 'other' },
  { envId: 'other' },
  { environmentId: 'lab' },
  { commandId: 'different' },
  { commandName: 'wrong' },
  { jobId: otherId },
  { hostName: 'different' },
  { memberId: 'other' },
  { templateId: 'old' },
  { templateVersion: 'v2' },
  { channel: 'other' },
  { targetId: undefined },
  { targetId: 'another' },
  { commandId: undefined },
  { channel: 'local' },
  { finishedAt: undefined },
  { finishedAt: null },
  { finishedAt: 'bad' },
  { status: 'queued' },
  { status: 'running' },
  { status: '__proto__' },
  { status: 'not-allowed' },
  { templateVersion: undefined },
  { jobId: undefined },
  { hostName: undefined },
])('缺少可证字段、矛盾状态或错属时不显示结果 %#', (patch) => {
  expect(projectJob({ ...dto, ...patch }, ctx, job)).toBeUndefined()
})
it('无完成证据的排队作业不填成功或退出码', () => {
  const res = projectJob(
    { ...dto, status: 'queued', exitCode: undefined, finishedAt: undefined },
    ctx,
    job,
  )
  expect(res?.status).toBe('queued')
  expect(res).not.toHaveProperty('exitCode')
  expect(res?.finishedAt).toBeUndefined()
})

it.each(['fail', 'canceled', 'success'])(
  '有终态证据且未回报退出码时保持未知不猜测 %s',
  (status) => {
    const res = projectJob({ ...dto, status, exitCode: undefined }, ctx, job)
    expect(res).toEqual({
      mode: 'legacy',
      status,
      targetId: 'target-one',
      channel: 'agent',
      finishedAt: dto.finishedAt,
    })
    expect(res).not.toHaveProperty('exitCode')
  },
)
it.each(['timeout', 'unknown', 'running', 'queued'])('无可信时间时不补时间 %s', (status) => {
  const res = projectJob({ ...dto, status, exitCode: undefined, finishedAt: undefined }, ctx, job)
  expect(res?.status).toBe(status)
  expect(res?.finishedAt).toBeUndefined()
  expect(res).not.toHaveProperty('exitCode')
})
it('仅采信与终态一致的整数退出码（success=0，fail=1..255），拒绝矛盾或非法退出码', () => {
  expect(projectJob({ ...dto, status: 'success', exitCode: 0 }, ctx, job)).toEqual({
    mode: 'legacy',
    status: 'success',
    channel: 'agent',
    targetId: 'target-one',
    finishedAt: dto.finishedAt,
    exitCode: 0,
  })
  expect(projectJob({ ...dto, status: 'fail', exitCode: 127 }, ctx, job)).toEqual({
    mode: 'legacy',
    status: 'fail',
    channel: 'agent',
    targetId: 'target-one',
    finishedAt: dto.finishedAt,
    exitCode: 127,
  })
  expect(projectJob({ ...dto, status: 'fail', exitCode: 255 }, ctx, job)).toEqual({
    mode: 'legacy',
    status: 'fail',
    channel: 'agent',
    targetId: 'target-one',
    finishedAt: dto.finishedAt,
    exitCode: 255,
  })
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
  ]) {
    expect(projectJob({ ...dto, ...bad }, ctx, job)).toBeUndefined()
  }
})
