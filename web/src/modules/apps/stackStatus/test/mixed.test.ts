import { expect, it } from 'vitest'
import { older, project, receipt } from '../model'

const stack = {
  id: 's',
  name: 'sample',
  status: 'succeeded',
  templateId: 't',
  templateVersion: 'v1',
  executionRunId: 'r',
}
const ctx = { stack, id: stack.id, env: 'main', app: 'a', canLink: false }
const members = [
  { memberId: 'one', hostName: 'node-a' },
  { memberId: 'two', hostName: 'node-b' },
]
const statusChecks = ['http', 'process', 'script', 'tcp'].map((id) => ({
  id,
  name: id.toUpperCase(),
  checkType: id,
}))
const before = {
  stackId: 's',
  templateId: 't',
  templateVersion: 'v1',
  bindingState: 'verified',
  checkBinding: 'a'.repeat(64),
  checkSequence: 0,
  checkState: 'none',
  commands: [],
  statusChecks,
  members,
  statusCheckResults: [],
}
const previous = project(before, ctx)!
const at = '2026-10-05T08:01:01.999999999Z'
const lines = members.flatMap(({ memberId, hostName }, i) =>
  statusChecks.map(({ id, name }, j) => ({
    memberId,
    targetHost: hostName,
    checkId: id,
    checkName: name,
    checkType: id,
    ...(i === 1 && j === 3
      ? { verdict: 'unknown' }
      : { verdict: i === 0 ? 'timeout' : 'passed', checkedAt: at }),
  })),
)
const mixed = {
  ...before,
  checkSequence: 1,
  checkState: 'unknown',
  statusCheckResults: lines,
  lastStatusCheckAt: '2026-10-05T08:01:02Z',
  serviceStatus: 'unknown',
  runningStatus: 'unknown',
}
const reply = {
  stackId: 's',
  checkSequence: 1,
  checkState: 'unknown',
  verdict: 'unknown',
  results: lines,
}
const mark = receipt(reply, ctx, previous)!
const get = (change: object = {}) => project({ ...mixed, ...change }, ctx)
const response = (change: object = {}) => receipt({ ...reply, ...change }, ctx, previous)
it('本轮组状态未知，逐行保留七个有效结果，未知项不填时间', () => {
  const view = get({ statusCheckResults: [...lines].reverse() })!
  expect(view.state).toBe('unknown')
  expect(view.stale).toBe(false)
  expect(view.rows.map((r) => [r.verdict, r.at])).toEqual(
    lines.map((r) => [r.verdict, 'checkedAt' in r ? r.checkedAt : undefined]),
  )
  expect(mark).toEqual({
    binding: before.checkBinding,
    sequence: 1,
    state: 'unknown',
    terminal: true,
  })
  expect(older(view, mark)).toBe(false)
})
it('重新发起后逐行替换，不携带上一轮的成功或超时', () => {
  const again = get({
    checkState: 'complete',
    checkSequence: 2,
    statusCheckResults: lines.map((v) => ({ ...v, verdict: 'passed', checkedAt: at })),
  })!
  expect(again.rows.every((r) => r.verdict === 'passed')).toBe(true)
  expect(older(again, mark)).toBe(false)
  expect(older(get()!, again)).toBe(true)
  expect(older(get({ checkState: 'running' })!, mark)).toBe(true)
  expect(older(get({ lastStatusCheckAt: undefined })!, mark)).toBe(true)
  expect(older(previous, mark)).toBe(true)
})
it.each([
  { checkState: 'running' },
  { checkState: 'none' },
  { lastStatusCheckAt: undefined },
  { lastStatusCheckAt: '' },
  { lastStatusCheckAt: 'bad' },
  { lastStatusCheckAt: '0001-01-01T00:00:00Z' },
  { checkSequence: 0 },
  { checkSequence: undefined },
  { checkSequence: '1' },
  { checkSequence: -1 },
  { checkBinding: '' },
  { bindingState: 'unverified' },
  { serviceStatus: 'normal' },
  { runningStatus: 'running' },
  { stackId: 'other' },
  { templateVersion: 'next' },
  { appId: 'b' },
  { envId: 'lab' },
])('进行中或缺少本轮结束依据时不展示旧结果 %#', (patch) => {
  const rows = get(patch)?.rows ?? []
  expect(
    rows.every((v) => !v.at && (!v.verdict || ['unknown', 'running'].includes(v.verdict))),
  ).toBe(true)
})
it.each([
  { checkId: 'bad' },
  { checkName: 'renamed' },
  { checkType: 'tcp' },
  { targetHost: 'node-b' },
  { memberId: 'extra' },
  { stackId: 'other' },
  { envId: 'other' },
  { appId: 'other' },
  { templateVersion: 'v0' },
  { checkSequence: 0 },
  { checkBinding: 'b'.repeat(64) },
  { verdict: 'other' },
  { checkedAt: undefined },
  { checkedAt: 'invalid' },
  { checkedAt: '2026-10-05T08:02:03Z' },
])('无效行不覆盖同轮其余六个实测结果 %#', (patch) => {
  const list = [{ ...lines[0], ...patch }, ...lines.slice(1)]
  const view = get({ statusCheckResults: list })!
  expect(view.stale).toBe(true)
  expect(view.rows[0].at).toBeUndefined()
  expect(view.rows[0].verdict).toBe('unknown')
  expect(view.rows.filter((v) => v.at)).toHaveLength(6)
})
it('未知项不得挪用时间或重复成员结果，回执重复时先读再核', () => {
  const repeated = [...lines, { ...lines[0], verdict: 'passed' }]
  const view = get({ statusCheckResults: repeated })!
  expect(view.rows[0].at).toBeUndefined()
  expect(view.rows[0].verdict).toBe('unknown')
  expect(view.stale).toBe(true)
  expect(response({ results: repeated })).toBeUndefined()
  const extraTime = [...lines.slice(0, 7), { ...lines[7], checkedAt: at }]
  expect(get({ statusCheckResults: extraTime })?.rows[7].at).toBeUndefined()
  expect(response({ results: extraTime })).toBeUndefined()
})
it.each([
  { checkSequence: 0 },
  { checkSequence: 2 },
  { checkSequence: null },
  { checkState: 'running' },
  { verdict: 'passed' },
  { stackId: 'other' },
  { templateVersion: 'v2' },
  { checkBinding: 'b'.repeat(64) },
  { results: [] },
  { results: [...lines.slice(0, 7), lines[0]] },
  { results: [{ ...lines[0], checkSequence: 0 }, ...lines.slice(1)] },
  { results: [{ ...lines[0], targetHost: 'node-b' }, ...lines.slice(1)] },
  { results: [{ ...lines[0], checkedAt: undefined }, ...lines.slice(1)] },
  { results: lines.map((r) => ({ ...r, verdict: 'passed', checkedAt: at })) },
])('不能确认为本轮混合终态的回执不推进序号 %#', (patch) => expect(response(patch)).toBeUndefined())
it('允许真实失败，复用草稿行时不会带出上一轮时间', () => {
  const changed = lines.map((r, i) =>
    i === 2 ? { ...r, verdict: 'failed', checkSequence: 1, checkBinding: before.checkBinding } : r,
  )
  expect(get({ statusCheckResults: changed })?.rows[2].verdict).toBe('failed')
  expect(response({ results: changed })).toEqual(mark)
  const next = receipt(
    {
      ...reply,
      checkSequence: 2,
      results: lines.map((r) => ({ ...r, verdict: 'unknown', checkedAt: undefined })),
    },
    ctx,
    get()!,
  )
  expect(next?.sequence).toBe(2)
})
