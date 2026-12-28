import { validRunId } from '@/lib/executions/links'
import { apiUrl } from '@/lib/request/client'
import { collectionPath, type KernelRun, type KernelRunTarget } from './api'

export const legacyCollectionLimit = 8 * 1024 * 1024
export const collectionLimit = 1024 * 1024 * 1024
const root = '/opt/hiops/files/'
const bytes = new TextEncoder()

// 文件名不设限：隐藏文件、冒号、方括号都是普通名字。只核对是一条规范路径。
export function validCollectionPath(path: string) {
  return (
    path.startsWith(root) &&
    bytes.encode(path).length <= 1024 &&
    !/[\p{Cc}\p{Cs}\\]/u.test(path) &&
    path
      .slice(root.length)
      .split('/')
      .every((part) => !!part && part !== '.' && part !== '..' && part.trim() === part)
  )
}

export function validRelativeFile(path: string) {
  return validCollectionPath(root + path)
}

const accountName = /^[A-Za-z_][A-Za-z0-9_.-]{0,63}$/

export function validHosts(hosts: string[]) {
  return (
    hosts.length > 0 &&
    hosts.length <= 200 &&
    new Set(hosts).size === hosts.length &&
    hosts.every(
      (h) =>
        typeof h === 'string' &&
        h !== '' &&
        h.trim() === h &&
        bytes.encode(h).length <= 128 &&
        !/[\0\r\n]/.test(h),
    )
  )
}

export function validDirectory(id: unknown, revision: unknown) {
  return (
    typeof id === 'string' &&
    /^[a-f0-9]{32}$/i.test(id) &&
    typeof revision === 'number' &&
    Number.isSafeInteger(revision) &&
    revision > 0
  )
}

function validTail(n: unknown): n is number {
  return typeof n === 'number' && Number.isSafeInteger(n) && n >= 1 && n <= collectionLimit
}

/** 末尾片段的单位；接口只认字节，提交前换算 */
export const tailUnits = { MiB: 1024 ** 2, KiB: 1024, B: 1 }
export type TailUnit = keyof typeof tailUnits

export function parseTail(value: string, unit: TailUnit) {
  const n = Number(value) * tailUnits[unit]
  return /^[0-9]+$/.test(value) && validTail(n) ? n : undefined
}

type FileRange = { sourceSize: number; offset: number; length: number } & (
  { mode: 'full' } | { mode: 'tail'; tailBytes: number }
)

export interface FileReceipt {
  size: number
  sha256: string
  expiresAt: string
  range?: FileRange
  // 节点程序读文件用的账号，root 也可以。旧回执没有这一项。
  nodeUser?: string
}

function record(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

// 只用可精确表示的字节数。源文件可大于传输上限，实际返回长度受限。
function verifiedRange(value: unknown, size: number, plan: unknown): FileRange | undefined {
  if (!record(value)) return
  const { mode, sourceSize, offset, length, tailBytes } = value
  if (
    typeof sourceSize !== 'number' ||
    !Number.isSafeInteger(sourceSize) ||
    sourceSize < size ||
    length !== size ||
    offset !== sourceSize - size
  )
    return
  if (plan !== undefined) {
    if (!record(plan) || plan.tailBytes !== tailBytes) return
    if ('directoryId' in plan || 'directoryRevision' in plan || mode === 'full') {
      if (!validDirectory(plan.directoryId, plan.directoryRevision)) return
    }
  }
  if (mode === 'full' && !('tailBytes' in value) && offset === 0)
    return { mode, sourceSize, offset, length }
  if (mode === 'tail' && validTail(tailBytes) && length === Math.min(sourceSize, tailBytes)) {
    return { mode, sourceSize, offset, length, tailBytes }
  }
}

const validId = (id: string) => typeof id === 'string' && validRunId(id)

function validExpiry(value: string) {
  if (
    !/^\d{4}-\d\d-\d\dT(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$/.test(
      value,
    )
  )
    return false
  // 单独核对原始日历日期，避免时区换日或 Date.parse 将越界日期顺延至下月。
  const day = new Date(value.slice(0, 10)).getUTCDate()
  return Number.isFinite(Date.parse(value)) && day === Number(value.slice(8, 10))
}

// 仅比较回执地址，实际请求始终由本地路径拼装。
function receipt(
  env: string,
  run: string,
  target: KernelRunTarget,
  plan: unknown,
): FileReceipt | undefined {
  const file = target.output
  if (target.status !== 'succeeded' || !file || typeof file !== 'object') return
  if (
    !('size' in file) ||
    typeof file.size !== 'number' ||
    !Number.isSafeInteger(file.size) ||
    file.size <= 0 ||
    file.size > collectionLimit
  )
    return
  if (!('sha256' in file) || typeof file.sha256 !== 'string' || !/^[a-f0-9]{64}$/.test(file.sha256))
    return
  if (!('expiresAt' in file) || typeof file.expiresAt !== 'string' || !validExpiry(file.expiresAt))
    return
  if (!('download' in file) || file.download !== apiUrl(collectionPath(env, run, target.id))) return
  const result: FileReceipt = { size: file.size, sha256: file.sha256, expiresAt: file.expiresAt }
  if ('nodeUser' in file && typeof file.nodeUser === 'string' && accountName.test(file.nodeUser))
    result.nodeUser = file.nodeUser
  // 只有旧工作区整份收集可以没有 range，不能把无效范围当作旧回执。
  if (!('range' in file) && plan === undefined) return result
  const range = verifiedRange('range' in file ? file.range : undefined, file.size, plan)
  if (range) return { ...result, range }
}

export function isCollection(run: KernelRun) {
  return (
    run.kind === 'ops_job' &&
    run.steps?.some((s) => s.stepKey === 'file-collect' || s.executorType === 'opsFileCollect')
  )
}

export function collectionRows(env: string, id: string, run: KernelRun) {
  if (
    !env ||
    env === '.' ||
    env === '..' ||
    run.envId !== env ||
    run.id !== id ||
    !validId(id) ||
    run.kind !== 'ops_job' ||
    run.steps?.length !== 1
  )
    return []
  const step = run.steps[0]
  const hosts = step.input?.hosts
  const targets = step.targets
  if (
    step.runId !== id ||
    !validId(step.id) ||
    step.stepKey !== 'file-collect' ||
    step.executorType !== 'opsFileCollect' ||
    !Array.isArray(hosts) ||
    !validHosts(hosts) ||
    !Array.isArray(targets) ||
    targets.length !== hosts.length
  )
    return []

  const remaining = new Set(hosts)
  const ids = new Set<string>()
  for (const t of targets) {
    if (
      !t ||
      !validId(t.id) ||
      ids.has(t.id) ||
      t.runId !== id ||
      t.stepId !== step.id ||
      t.targetKind !== 'host' ||
      !remaining.delete(t.targetKey)
    )
      return []
    ids.add(t.id)
  }
  const plan = step.input && 'collection' in step.input ? step.input.collection : undefined
  return targets.map((target) => ({ target, file: receipt(env, id, target, plan) }))
}
