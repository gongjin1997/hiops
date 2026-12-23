import type { Context } from '../access'
import type { View } from '../model'
import L from './messages.json'

type Fields = Record<string, unknown>
type Source = Pick<Context, 'env' | 'app' | 'id' | 'stack'>
export type Channel = 'agent' | 'salt'
export type Status = keyof typeof L.statuses
export type TargetSpec = { memberId: string; host: string; channel: Channel }
export type Job = {
  mode: 'legacy' | 'modern'
  jobId: string
  name: string
  commandId: string
  templateId: string
  version: string
  host?: string
  memberId?: string
  channel?: Channel
  targetId?: string
  commandBinding?: string
  targets?: TargetSpec[]
  targetIds?: Record<string, string>
}
export type TargetResult = {
  memberId: string
  targetId: string
  hostName: string
  channel: Channel
  status: Status
  finishedAt?: string
  exitCode?: number
  diagnostic?: string
}
export type JobResult =
  | {
      mode: 'legacy'
      status: Status
      channel: Channel
      finishedAt?: string
      targetId: string
      exitCode?: number
    }
  | {
      mode: 'modern'
      status: Status
      finishedAt?: string
      targets: TargetResult[]
      targetIds: Record<string, string>
    }

const INVALID_EXIT = Symbol('invalid-exit')
const ALLOWED_DIAGNOSTICS = new Set<string>(L.diagnostics)
const object = (v: unknown): v is Fields => !!v && typeof v === 'object' && !Array.isArray(v)
const identifier = (v: unknown): v is string =>
  typeof v === 'string' && v !== '' && v.trim() === v && !/[\p{Cc}\p{Cs}]/u.test(v)
const same = (value: unknown, want: unknown) => value === undefined || value === want
const channel = (v: unknown): v is Channel => v === 'agent' || v === 'salt'
const validBinding = (v: unknown): v is string => typeof v === 'string' && /^[a-f0-9]{64}$/.test(v)
const validTime = (v: unknown): v is string =>
  typeof v === 'string' &&
  /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d/.test(v) &&
  !v.startsWith('0001-') &&
  Number.isFinite(Date.parse(v))
const isTerminal = (status: Status) =>
  status === 'success' || status === 'fail' || status === 'canceled'
export const validJobId = (v: unknown): v is string =>
  typeof v === 'string' && /^[a-f0-9]{32}$/.test(v)
export const validName = (name: string) =>
  !!name &&
  name === name.trim() &&
  name !== '.' &&
  name !== '..' &&
  !/[\p{Cc}\p{Cs}]/u.test(name) &&
  [...name].length <= 64

function parseExitCode(status: Status, raw: unknown): number | undefined | typeof INVALID_EXIT {
  if (raw === undefined) return undefined
  if (typeof raw !== 'number' || !Number.isSafeInteger(raw) || raw < 0 || raw > 255)
    return INVALID_EXIT
  if (status === 'success') return raw === 0 ? 0 : INVALID_EXIT
  if (status === 'fail') return raw >= 1 && raw <= 255 ? raw : INVALID_EXIT
  return INVALID_EXIT
}

function parseDiagnostic(status: Status, raw: unknown): string | undefined {
  if (status === 'queued' || status === 'running' || status === 'success') return undefined
  return typeof raw === 'string' && ALLOWED_DIAGNOSTICS.has(raw) ? raw : undefined
}

function aggregateStatus(targets: TargetResult[]): Status {
  let hasUnknown = false,
    hasRunning = false,
    hasQueued = false,
    hasTimeout = false,
    hasFail = false,
    hasCanceled = false,
    hasSuccess = false
  for (const t of targets) {
    if (t.status === 'unknown') hasUnknown = true
    else if (t.status === 'running') hasRunning = true
    else if (t.status === 'queued') hasQueued = true
    else if (t.status === 'timeout') hasTimeout = true
    else if (t.status === 'fail') hasFail = true
    else if (t.status === 'canceled') hasCanceled = true
    else if (t.status === 'success') hasSuccess = true
    else hasUnknown = true
  }
  if (hasUnknown) return 'unknown'
  if (hasRunning || (hasQueued && (hasSuccess || hasFail || hasCanceled || hasTimeout)))
    return 'running'
  if (hasQueued) return 'queued'
  if (hasTimeout) return 'timeout'
  if (hasFail) return 'fail'
  if (hasCanceled) return 'canceled'
  if (hasSuccess) return 'success'
  return 'unknown'
}

export function identify(ctx: Source, view: View, name: string, id: unknown): Job | undefined {
  const cmd = view.commands.find((c) => c.name === name)
  if (
    !view.commandReady ||
    !cmd ||
    !identifier(cmd.id) ||
    !validName(name) ||
    !validJobId(id) ||
    ctx.id !== ctx.stack.id ||
    !ctx.stack.templateId ||
    ctx.stack.templateVersion !== view.version
  )
    return
  if (view.commandMode === 'legacy') {
    const member = view.commandTarget
    if (!member) return
    return {
      mode: 'legacy',
      jobId: id,
      name,
      commandId: cmd.id,
      host: member.host,
      memberId: member.key,
      templateId: ctx.stack.templateId,
      version: view.version,
      channel: member.channel,
    }
  }
  if (view.commandMode === 'modern') {
    if (
      !validBinding(view.commandBinding) ||
      view.commandTargets.length === 0 ||
      view.commandTargets.some((t) => t.channel !== 'agent')
    )
      return
    return {
      mode: 'modern',
      jobId: id,
      name,
      commandId: cmd.id,
      commandBinding: view.commandBinding,
      targets: view.commandTargets.map((t) => ({
        memberId: t.key,
        host: t.host,
        channel: t.channel,
      })),
      templateId: ctx.stack.templateId,
      version: view.version,
    }
  }
}

function matchesCommon(v: Fields, ctx: Source, job: Job) {
  return (
    same(v.environmentId, ctx.env) &&
    same(v.envId, ctx.env) &&
    same(v.project, ctx.env) &&
    same(v.appId, ctx.app) &&
    same(v.stackId, ctx.id) &&
    same(v.templateId, job.templateId) &&
    same(v.templateVersion, job.version) &&
    same(v.commandId, job.commandId) &&
    same(v.commandName, job.name) &&
    same(v.jobId, job.jobId)
  )
}

function matchesLegacy(v: Fields, ctx: Source, job: Job) {
  return matchesCommon(v, ctx, job) && same(v.hostName, job.host) && same(v.memberId, job.memberId)
}

// 仅保留可核对的作业标识，不能将传输回执当作执行结果或运行链接。
export function accepted(v: unknown, ctx: Source, view: View, name: string): Job | undefined {
  if (!object(v) || v.stackId !== ctx.id || v.commandName !== name) return
  const job = identify(ctx, view, name, v.jobId)
  if (!job || !matchesCommon(v, ctx, job)) return
  if (job.mode === 'legacy') {
    if (
      !object(v.receipt) ||
      v.receipts !== undefined ||
      v.commandBinding !== undefined ||
      !job.host ||
      !job.channel
    )
      return
    if (
      !matchesLegacy(v, ctx, job) ||
      !matchesLegacy(v.receipt, ctx, job) ||
      v.receipt.channel !== job.channel ||
      v.receipt.status !== 'queued' ||
      v.receipt.jobId !== job.jobId ||
      v.receipt.hostName !== job.host ||
      !identifier(v.receipt.targetId)
    )
      return
    return { ...job, targetId: v.receipt.targetId }
  }
  if (
    v.receipt !== undefined ||
    !job.commandBinding ||
    !job.targets ||
    v.commandBinding !== job.commandBinding ||
    !Array.isArray(v.receipts) ||
    v.receipts.length !== job.targets.length
  )
    return
  const expected = new Map(job.targets.map((t) => [t.memberId, t]))
  const seenMembers = new Set<string>()
  const seenTargets = new Set<string>()
  const targetIds: Record<string, string> = {}
  for (const r of v.receipts) {
    if (
      !object(r) ||
      !matchesCommon(r, ctx, job) ||
      !identifier(r.memberId) ||
      seenMembers.has(r.memberId)
    )
      return
    const spec = expected.get(r.memberId)
    if (
      !spec ||
      r.hostName !== spec.host ||
      r.channel !== 'agent' ||
      r.channel !== spec.channel ||
      r.status !== 'queued' ||
      r.jobId !== job.jobId ||
      !identifier(r.targetId) ||
      seenTargets.has(r.targetId)
    )
      return
    seenMembers.add(r.memberId)
    seenTargets.add(r.targetId)
    targetIds[r.memberId] = r.targetId
  }
  if (seenMembers.size !== job.targets.length) return
  return { ...job, targetIds }
}

export function stillBound(job: Job, ctx: Source, view: View) {
  const current = identify(ctx, view, job.name, job.jobId)
  if (
    !current ||
    current.mode !== job.mode ||
    current.commandId !== job.commandId ||
    current.templateId !== job.templateId ||
    current.version !== job.version
  )
    return false
  if (job.mode === 'legacy') {
    return (
      !!job.memberId &&
      !!job.host &&
      !!job.channel &&
      current.memberId === job.memberId &&
      current.channel === job.channel &&
      current.host === job.host
    )
  }
  if (
    !job.commandBinding ||
    !job.targets ||
    !current.targets ||
    current.commandBinding !== job.commandBinding ||
    current.targets.length !== job.targets.length
  )
    return false
  const map = new Map(current.targets.map((t) => [t.memberId, t]))
  return job.targets.every((t) => {
    const m = map.get(t.memberId)
    return !!m && m.host === t.host && m.channel === t.channel
  })
}

// 结果只能来自同一堆栈和命令下按作业号读取的公开投影，不解析原始日志或私有字段。
export function projectJob(v: unknown, ctx: Source, job: Job): JobResult | undefined {
  if (
    !object(v) ||
    !matchesCommon(v, ctx, job) ||
    v.stackId !== ctx.id ||
    v.jobId !== job.jobId ||
    v.commandName !== job.name ||
    v.templateId !== job.templateId ||
    v.templateVersion !== job.version ||
    v.commandId !== job.commandId ||
    typeof v.status !== 'string' ||
    !Object.hasOwn(L.statuses, v.status)
  )
    return
  const status = v.status as Status
  const { finishedAt } = v
  if (finishedAt !== undefined && !validTime(finishedAt)) return
  if (isTerminal(status) !== (finishedAt !== undefined)) return

  if (job.mode === 'legacy') {
    if (
      v.targets !== undefined ||
      !job.host ||
      !job.channel ||
      !matchesLegacy(v, ctx, job) ||
      v.hostName !== job.host ||
      !identifier(v.targetId) ||
      !same(job.targetId, v.targetId) ||
      !channel(v.channel) ||
      v.channel !== job.channel
    )
      return
    const exitCode = parseExitCode(status, v.exitCode)
    if (exitCode === INVALID_EXIT) return
    return {
      mode: 'legacy',
      status,
      channel: v.channel,
      finishedAt,
      targetId: v.targetId,
      ...(exitCode !== undefined ? { exitCode } : {}),
    }
  }

  if (
    !job.targets ||
    v.targetId !== undefined ||
    v.hostName !== undefined ||
    v.channel !== undefined ||
    v.exitCode !== undefined ||
    !Array.isArray(v.targets) ||
    v.targets.length !== job.targets.length
  )
    return
  const expected = new Map(job.targets.map((t) => [t.memberId, t]))
  const seenMembers = new Set<string>()
  const seenTargets = new Set<string>()
  const byMember = new Map<string, TargetResult>()
  const targetIds: Record<string, string> = {}
  for (const raw of v.targets) {
    if (
      !object(raw) ||
      !matchesCommon(raw, ctx, job) ||
      !identifier(raw.memberId) ||
      seenMembers.has(raw.memberId)
    )
      return
    const spec = expected.get(raw.memberId)
    if (
      !spec ||
      raw.hostName !== spec.host ||
      raw.channel !== 'agent' ||
      raw.channel !== spec.channel ||
      !identifier(raw.targetId) ||
      seenTargets.has(raw.targetId) ||
      !same(job.targetIds?.[raw.memberId], raw.targetId) ||
      typeof raw.status !== 'string' ||
      !Object.hasOwn(L.statuses, raw.status)
    )
      return
    const tStatus = raw.status as Status
    const tFin = raw.finishedAt
    if (tFin !== undefined && !validTime(tFin)) return
    if (isTerminal(tStatus) !== (tFin !== undefined)) return
    const tExit = parseExitCode(tStatus, raw.exitCode)
    if (tExit === INVALID_EXIT) return
    const tDiag = parseDiagnostic(tStatus, raw.diagnostic)
    seenMembers.add(raw.memberId)
    seenTargets.add(raw.targetId)
    targetIds[raw.memberId] = raw.targetId
    byMember.set(raw.memberId, {
      memberId: raw.memberId,
      targetId: raw.targetId,
      hostName: raw.hostName,
      channel: raw.channel,
      status: tStatus,
      finishedAt: tFin,
      ...(tExit !== undefined ? { exitCode: tExit } : {}),
      ...(tDiag !== undefined ? { diagnostic: tDiag } : {}),
    })
  }
  if (seenMembers.size !== job.targets.length) return
  const targets = job.targets.map((spec) => byMember.get(spec.memberId)!)
  if (status !== aggregateStatus(targets)) return
  return { mode: 'modern', status, finishedAt, targets, targetIds }
}
