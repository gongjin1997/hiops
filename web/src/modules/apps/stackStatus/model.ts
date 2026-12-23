import { statusOf, type StatusInfo } from '@/lib/status'
import { validVersion, versionHref } from '../versions/requests'
import type { Context } from './access'
import L from './messages.json'

type RecordValue = Record<string, unknown>
type Binding = Pick<Context, 'env' | 'id' | 'app' | 'stack' | 'canLink'> & { execute?: boolean }
type Check = { id: string; name: string; type: string }
type Member = { key: string; host: string }
export type CommandTarget = Member & { channel: 'agent' | 'salt' }
export type CommandMode = 'legacy' | 'modern' | 'none'
export type Row = {
  key: string
  member: string
  host: string
  name: string
  type: string
  verdict?: string
  at?: string
}
export type Sequence = { binding: string; sequence: number; state: string; terminal: boolean }
export type View = Sequence & {
  version: string
  newer: boolean
  link?: string
  ready: boolean
  commandReady: boolean
  commandMode: CommandMode
  commandBinding: string
  commandTargets: CommandTarget[]
  commandUnavailableReason?: string
  stale: boolean
  verified: boolean
  hasChecks: boolean
  rows: Row[]
  commandTarget?: CommandTarget
  commands: { id?: string; name: string; approved: boolean }[]
}
const UNAVAILABLE_REASONS = new Set<string>(L.unavailableReasons)
const record = (v: unknown): v is RecordValue => !!v && typeof v === 'object' && !Array.isArray(v)
const text = (v: unknown): v is string =>
  typeof v === 'string' && v.trim() !== '' && !/[\p{Cc}\p{Cs}]/u.test(v)
const segment = (v: unknown): v is string =>
  text(v) && v === v.trim() && v !== '.' && v !== '..' && !/[\\/?#]/.test(v)
const strictBinding = (v: unknown): v is string => typeof v === 'string' && /^[a-f0-9]{64}$/.test(v)
const isModernStack = (stack: Binding['stack']) => stack.executionRunId !== '' || !!stack.run
const time = (v: unknown): v is string =>
  text(v) &&
  /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d/.test(v) &&
  !v.startsWith('0001-') &&
  Number.isFinite(Date.parse(v))
const matches = (value: unknown, want: unknown) => value === undefined || value === want

function belongs(v: RecordValue, { env, id, app, stack }: Binding) {
  return (
    matches(v.envId, env) &&
    matches(v.environmentId, env) &&
    matches(v.appId, app) &&
    matches(v.stackId, id) &&
    matches(v.templateId, stack.templateId) &&
    matches(v.templateVersion, stack.templateVersion) &&
    matches(v.templateRevision, stack.templateRevision)
  )
}

export function stateOf(row: Row): StatusInfo {
  const key =
    row.verdict === undefined
      ? 'missing'
      : row.verdict === 'running' ||
          row.verdict === 'passed' ||
          row.verdict === 'failed' ||
          row.verdict === 'timeout'
        ? row.verdict
        : 'unknown'
  return statusOf('stackCheck', key)
}

function members(data: RecordValue, ctx: Binding): Member[] {
  const seen = new Set<string>()
  const hosts = new Set<string>()
  const targets: Member[] = []
  if (data.bindingState !== 'verified' || !Array.isArray(data.members)) return []
  for (const m of data.members) {
    if (
      !record(m) ||
      !belongs(m, ctx) ||
      !text(m.memberId) ||
      !text(m.hostName) ||
      seen.has(m.memberId) ||
      hosts.has(m.hostName)
    )
      return []
    seen.add(m.memberId)
    hosts.add(m.hostName)
    targets.push({ key: m.memberId, host: m.hostName })
  }
  // 原持久单成员的 memberId 就是堆栈编号，不能借用其他堆栈或多成员的运维结果。
  if (
    ctx.stack.executionRunId === '' &&
    !ctx.stack.run &&
    (targets.length !== 1 || targets[0].key !== ctx.id || !matches(data.hostName, targets[0].host))
  )
    return []
  return targets
}

// 原 Agent 单成员沿用已验证成员。Salt 只使用服务端单独证明的命令目标，绝不补进检查成员。
function commandTarget(
  data: RecordValue,
  ctx: Binding,
  targets: Member[],
): CommandTarget | undefined {
  if (
    data.commandExecutionAvailable !== true ||
    data.commandBinding !== undefined ||
    data.commandTargets !== undefined
  )
    return
  const single = data.commandTarget
  if (single === undefined)
    return targets.length === 1 ? { ...targets[0], channel: 'agent' } : undefined
  if (
    !ctx.execute ||
    isModernStack(ctx.stack) ||
    ctx.stack.status !== 'unknown' ||
    data.bindingState !== 'unverified' ||
    !Array.isArray(data.members) ||
    data.members.length ||
    data.checkBinding !== undefined ||
    !record(single) ||
    !belongs(single, ctx) ||
    single.channel !== 'salt' ||
    single.memberId !== ctx.id ||
    !text(single.hostName) ||
    single.hostName !== data.hostName
  )
    return
  return { key: ctx.id, host: single.hostName, channel: 'salt' }
}

// 现代堆栈运维命令只采信服务端独立证明的整组 Go Agent 目标与 commandBinding，绝不借用检查成员或污染 checkBinding。
function modernCommand(
  data: RecordValue,
  ctx: Binding,
  bound: boolean,
): {
  mode: CommandMode
  binding: string
  targets: CommandTarget[]
  reason?: string
} {
  const reason =
    typeof data.commandUnavailableReason === 'string' &&
    UNAVAILABLE_REASONS.has(data.commandUnavailableReason)
      ? data.commandUnavailableReason
      : undefined
  if (
    !bound ||
    data.commandExecutionAvailable !== true ||
    data.commandTarget !== undefined ||
    !strictBinding(data.commandBinding) ||
    !Array.isArray(data.commandTargets) ||
    data.commandTargets.length === 0
  ) {
    return { mode: 'none', binding: '', targets: [], reason }
  }
  const seen = new Set<string>()
  const hosts = new Set<string>()
  const targets: CommandTarget[] = []
  for (const item of data.commandTargets) {
    if (
      !record(item) ||
      !belongs(item, ctx) ||
      !text(item.memberId) ||
      !text(item.hostName) ||
      item.channel !== 'agent' ||
      seen.has(item.memberId) ||
      hosts.has(item.hostName)
    ) {
      return { mode: 'none', binding: '', targets: [], reason }
    }
    seen.add(item.memberId)
    hosts.add(item.hostName)
    targets.push({ key: item.memberId, host: item.hostName, channel: 'agent' })
  }
  return { mode: 'modern', binding: data.commandBinding, targets, reason: undefined }
}

const rowKey = (member: string, id: string) => JSON.stringify([member, id])
function expectedRows(checks: Check[], targets: Member[]): Row[] {
  return targets.flatMap((m) =>
    checks.map((c) => ({
      key: rowKey(m.key, c.id),
      member: m.key,
      host: m.host,
      name: c.name,
      type: c.type,
    })),
  )
}

// GET 和 POST 使用相同的成员与检查项身份。POST 只校验回执，不用它覆盖 GET 的展示。
function results(
  items: unknown[],
  expected: Row[],
  ctx: Binding,
  stamp: Sequence,
  finishedAt?: string,
) {
  const fallback = stamp.state === 'running' || stamp.state === 'unknown' ? stamp.state : undefined
  const all = new Map<string, Row>()
  for (const { key, member, host, name, type } of expected) {
    all.set(key, { key, member, host, name, type, verdict: fallback })
  }
  let stale = false
  const seen = new Set<string>()
  for (const r of items) {
    if (!stamp.terminal || !record(r) || !text(r.memberId) || !text(r.checkId)) {
      stale = true
      continue
    }
    const k = rowKey(r.memberId, r.checkId)
    const row = all.get(k)
    if (!row) {
      stale = true
      continue
    }
    const duplicate = seen.has(k)
    seen.add(k)
    if (
      duplicate ||
      !belongs(r, ctx) ||
      !matches(r.checkSequence, stamp.sequence) ||
      !matches(r.checkBinding, stamp.binding) ||
      row.host !== r.targetHost ||
      row.name !== r.checkName ||
      row.type !== r.checkType
    ) {
      row.verdict = fallback
      delete row.at
      stale = true
      continue
    }
    const verdict = r.verdict
    const known = verdict === 'passed' || verdict === 'failed' || verdict === 'timeout'
    if (stamp.state === 'unknown') {
      // 服务端对无有效回执的单项只返回 unknown，不为其补组结束时间。
      if (verdict === 'unknown' && r.checkedAt === undefined) continue
      if (
        !known ||
        !time(r.checkedAt) ||
        (finishedAt && Date.parse(r.checkedAt) > Date.parse(finishedAt) + 60_000)
      ) {
        stale = true
        continue
      }
    }
    row.verdict = known ? verdict : 'unknown'
    if (time(r.checkedAt)) row.at = r.checkedAt
  }
  if (stamp.terminal && seen.size !== all.size) stale = true
  return { rows: Array.from(all.values()), stale }
}

export function project(data: unknown, ctx: Binding): View | undefined {
  const { env, id, app, stack, canLink } = ctx
  if (
    !env ||
    !app ||
    !segment(id) ||
    stack.id !== id ||
    stack.runGroupId ||
    !record(data) ||
    data.stackId !== id ||
    !belongs(data, ctx) ||
    !Array.isArray(data.commands) ||
    !Array.isArray(data.statusChecks)
  )
    return
  const { templateId, templateVersion } = stack
  const bound =
    segment(templateId) &&
    data.templateId === templateId &&
    text(templateVersion) &&
    data.templateVersion === templateVersion &&
    validVersion(templateVersion)
  if (!bound && (data.commands.length || data.statusChecks.length || templateId || templateVersion))
    return
  const checks: Check[] = []
  const ids = new Set<string>()
  for (const c of data.statusChecks) {
    if (
      !record(c) ||
      !belongs(c, ctx) ||
      !text(c.id) ||
      ids.has(c.id) ||
      !text(c.name) ||
      !text(c.checkType) ||
      !['process', 'tcp', 'http', 'script'].includes(c.checkType)
    )
      return
    ids.add(c.id)
    checks.push({ id: c.id, name: c.name, type: c.checkType })
  }
  const commands: View['commands'] = []
  for (const cmd of data.commands) {
    if (
      !record(cmd) ||
      !belongs(cmd, ctx) ||
      !text(cmd.commandName) ||
      commands.some((c) => c.name === cmd.commandName)
    )
      return
    commands.push({
      id: text(cmd.id) ? cmd.id : undefined,
      name: cmd.commandName,
      approved: cmd.scriptStatus === 'approved',
    })
  }
  const targets = members(data, ctx)
  const items = data.statusCheckResults ?? []
  if (!Array.isArray(items)) return
  const binding =
    text(data.checkBinding) && /^[a-f0-9]{64}$/i.test(data.checkBinding) ? data.checkBinding : ''
  const sequence =
    typeof data.checkSequence === 'number' &&
    Number.isSafeInteger(data.checkSequence) &&
    data.checkSequence >= 0
      ? data.checkSequence
      : -1
  const state = text(data.checkState) ? data.checkState : ''
  const verified = bound && !!targets.length
  const ready =
    verified &&
    !!binding &&
    sequence >= 0 &&
    ['none', 'running', 'complete', 'unknown'].includes(state)
  // 超过截止时间的 running 也会以 unknown 返回，只有已经投影结束的本轮结果才有结束时间。
  const finishedAt = time(data.lastStatusCheckAt) ? data.lastStatusCheckAt : undefined
  const terminal =
    ready &&
    (state === 'complete' ||
      (state === 'unknown' &&
        sequence > 0 &&
        !!finishedAt &&
        matches(data.serviceStatus, 'unknown') &&
        matches(data.runningStatus, 'unknown')))
  const stamp = { binding, sequence, state, terminal }
  const summary = results(items, expectedRows(checks, ready ? targets : []), ctx, stamp, finishedAt)
  const modern = isModernStack(ctx.stack)
  const modernState = modern ? modernCommand(data, ctx, bound) : undefined
  const target = !modern && bound ? commandTarget(data, ctx, targets) : undefined
  const commandMode: CommandMode = modern
    ? (modernState?.mode ?? 'none')
    : target
      ? 'legacy'
      : 'none'
  const commandBinding = modernState?.binding ?? ''
  const commandTargets = modern ? (modernState?.targets ?? []) : target ? [target] : []
  const commandUnavailableReason = modern ? modernState?.reason : undefined
  return {
    ...summary,
    ...stamp,
    ready,
    verified,
    commandReady: commandMode !== 'none',
    commandMode,
    commandBinding,
    commandTargets,
    commandUnavailableReason,
    commandTarget: target,
    commands,
    hasChecks: !!checks.length,
    newer: data.hasNewerOpsConfig === true,
    version: templateVersion ?? '',
    link:
      canLink && verified ? versionHref(env, templateId, templateVersion) + '?tab=ops' : undefined,
  }
}

export function receipt(data: unknown, ctx: Binding, previous: View): Sequence | undefined {
  if (
    !record(data) ||
    data.stackId !== ctx.id ||
    !belongs(data, ctx) ||
    !matches(data.checkBinding, previous.binding) ||
    typeof data.checkSequence !== 'number' ||
    !Number.isSafeInteger(data.checkSequence) ||
    !previous.ready ||
    !previous.hasChecks ||
    data.checkSequence !== previous.sequence + 1 ||
    (data.checkState !== 'complete' && data.checkState !== 'unknown') ||
    !text(data.verdict) ||
    !Array.isArray(data.results)
  )
    return
  const stamp = {
    binding: previous.binding,
    sequence: data.checkSequence,
    state: data.checkState,
    terminal: true,
  }
  if (stamp.state === 'unknown') {
    if (data.verdict !== 'unknown' || data.results.length !== previous.rows.length) return
    const summary = results(data.results, previous.rows, ctx, stamp)
    if (summary.stale || !summary.rows.some((r) => r.verdict === 'unknown')) return
  }
  return stamp
}

// 同一绑定只接纳最近发起的检查。完成后也不能退回同序号的进行中状态。
export function older(next: Sequence, prior?: Sequence) {
  return (
    !!prior &&
    !!next.binding &&
    next.binding === prior.binding &&
    (next.sequence < prior.sequence ||
      (next.sequence === prior.sequence &&
        prior.terminal &&
        (!next.terminal || next.state !== prior.state)))
  )
}
