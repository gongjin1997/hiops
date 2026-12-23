import type { SaltBinding, SaltFileRule, SaltMaster } from '../api'
import { isValidSaltFilePath, isValidSha256 } from '../util'
import M from './messages.json'

export type Choice = SaltFileRule &
  Pick<SaltBinding, 'masterId' | 'minionId' | 'hostName' | 'hostIp'>
export type Receipt = Omit<Choice, 'source' | 'destination'> & {
  state: keyof typeof M.states
  backupStatus: keyof typeof M.backups
  backupPath?: string
  backupSha256?: string
}
export type Job = {
  jobId: string
  envId: string
  source: string
  destination: string
  backup: boolean
  createdAt: string
  status: keyof typeof M.summary
  items: Receipt[]
}

export const validJobId = (id: string) => typeof id === 'string' && /^[0-9a-f]{32}$/.test(id)
export const maxTargets = 32
export class InvalidJob extends Error {}
const valid = (s: unknown): s is string =>
  typeof s === 'string' && !!s && s === s.trim() && !/[\p{Cc}\p{Cs}]/u.test(s)
const validPath = (path: unknown, prefix: string) =>
  valid(path) && isValidSaltFilePath(path, prefix)
const positive = (n: number) => Number.isSafeInteger(n) && n > 0
const digest = (v: unknown) => valid(v) && isValidSha256(v)
const safeFile = (rule: Pick<Job, 'source' | 'destination'>) =>
  validPath(rule.source, 'salt://file/') && validPath(rule.destination, '/opt/hiops/files/')
const sameFile = (r: SaltFileRule, seed: SaltFileRule) =>
  r.source === seed.source && r.destination === seed.destination && r.sha256 === seed.sha256
export const sameRule = (r: SaltFileRule, original: SaltFileRule) =>
  sameFile(r, original) &&
  r.assetId === original.assetId &&
  r.ruleVersion === original.ruleVersion &&
  r.bindingVersion === original.bindingVersion &&
  r.masterRevision === original.masterRevision

function https(endpoint: string) {
  try {
    const url = new URL(endpoint)
    return url.protocol === 'https:' && !url.username && !url.password && !url.search && !url.hash
  } catch {
    return false
  }
}

function unique<T>(rows: T[], match: (item: T) => boolean) {
  const found = rows.filter(match)
  return found.length === 1 ? found[0] : undefined
}

// 每个资产使用自己的规则号与归属版本。主机名、IP 和文件位置不能代替编号。
export function approved(
  seed: SaltFileRule,
  files: SaltFileRule[],
  bindings: SaltBinding[],
  masters: SaltMaster[],
): Choice[] {
  if (!safeFile(seed) || !digest(seed.sha256)) return []
  const matches = files.filter((r) => sameFile(r, seed))
  const rows: Choice[] = []
  for (const r of matches) {
    if (
      !valid(r.assetId) ||
      !valid(r.ruleVersion) ||
      !valid(r.bindingVersion) ||
      !positive(r.masterRevision) ||
      !unique(matches, (f) => f.assetId === r.assetId)
    )
      continue
    const b = unique(bindings, (item) => item.assetId === r.assetId)
    if (
      !b ||
      !positive(b.masterId) ||
      b.bindingVersion !== r.bindingVersion ||
      !valid(b.minionId) ||
      !valid(b.hostName) ||
      !valid(b.hostIp) ||
      !unique(bindings, (item) => item.masterId === b.masterId && item.minionId === b.minionId)
    )
      continue
    const m = unique(masters, (item) => item.id === b.masterId)
    if (!m || m.revision !== r.masterRevision || !https(m.endpoint)) continue
    rows.push({
      ...r,
      hostName: b.hostName,
      hostIp: b.hostIp,
      masterId: b.masterId,
      minionId: b.minionId,
    })
  }
  return rows.some((row) => sameRule(row, seed)) ? rows : []
}

function target({ assetId, bindingVersion, masterRevision, ruleVersion }: SaltFileRule | Receipt) {
  return { assetId, bindingVersion, masterRevision, ruleVersion }
}
function validSize(rows: { assetId: string }[]) {
  return (
    rows.length > 0 &&
    rows.length <= maxTargets &&
    new Set(rows.map((row) => row.assetId)).size === rows.length
  )
}
export function payload(rows: Choice[], backup: boolean, confirmEnvironment?: string) {
  if (!validSize(rows) || rows.some((r) => !sameFile(r, rows[0]))) throw new InvalidJob(M.countHint)
  return { backup, targets: rows.map(target), ...(confirmEnvironment && { confirmEnvironment }) }
}

// 任务可以乱序回报，除状态与备份回执以外的归属必须一直相同。
export function stamp(
  rows: Receipt[],
  backup: boolean,
  file: Pick<Job, 'source' | 'destination'>,
): string
export function stamp(rows: Choice[], backup: boolean): string
export function stamp(
  rows: (Choice | Receipt)[],
  backup: boolean,
  file?: Pick<Job, 'source' | 'destination'>,
) {
  const { source, destination } = file ?? (rows[0] as Choice)
  const items = rows.map((r) => ({
    ...target(r),
    masterId: r.masterId,
    minionId: r.minionId,
    hostName: r.hostName,
    hostIp: r.hostIp,
    sha256: r.sha256,
  }))
  return JSON.stringify([
    source,
    destination,
    backup,
    items.sort((a, b) => (a.assetId < b.assetId ? -1 : 1)),
  ])
}

// 备份文件来自原目标加 .yyyyMMddHHmmss，后缀不占用登记文件的长度额度。
function validBackup(r: Receipt, job: Job) {
  if (!job.backup)
    return (
      r.backupStatus === 'skipped' && r.backupPath === undefined && r.backupSha256 === undefined
    )
  if (r.backupStatus === 'skipped' || (r.backupSha256 !== undefined && !digest(r.backupSha256)))
    return false
  if (r.backupPath === undefined) return r.backupStatus !== 'succeeded' && !r.backupSha256
  if (!valid(r.backupPath) || !r.backupPath.startsWith(job.destination + '.')) return false
  const suffix = r.backupPath.slice(job.destination.length + 1)
  if (!/^\d{14}$/.test(suffix) || suffix.startsWith('0000')) return false
  const iso = suffix.replace(/^(\d{4})(\d\d)(\d\d)(\d\d)(\d\d)(\d\d)$/, '$1-$2-$3T$4:$5:$6.000Z')
  // Date.parse 会把 2 月 30 日及 24 时进位，须逐项和原后缀比对。
  const parsed = new Date(iso)
  const parts = [
    parsed.getUTCFullYear(),
    parsed.getUTCMonth() + 1,
    parsed.getUTCDate(),
    parsed.getUTCHours(),
    parsed.getUTCMinutes(),
    parsed.getUTCSeconds(),
  ]
  const expected = [Number(suffix.slice(0, 4)), ...suffix.slice(4).match(/../g)!.map(Number)]
  return (
    parts.every((n, i) => n === expected[i]) && (r.backupStatus !== 'succeeded' || !!r.backupSha256)
  )
}

export const terminal = (r: Receipt) => ['succeeded', 'failed', 'unknown'].includes(r.state)
export function readReceipt(
  value: unknown,
  env: string,
  expectedId?: string,
  expectedStamp?: string,
): Job {
  const job = value as Job
  if (
    !job ||
    !validJobId(job.jobId) ||
    job.envId !== env ||
    (expectedId && job.jobId !== expectedId) ||
    !safeFile(job) ||
    typeof job.backup !== 'boolean' ||
    !valid(job.createdAt) ||
    !Number.isFinite(Date.parse(job.createdAt)) ||
    !Array.isArray(job.items) ||
    !job.items.every(
      (r) =>
        r &&
        valid(r.assetId) &&
        valid(r.hostName) &&
        valid(r.hostIp) &&
        positive(r.masterId) &&
        valid(r.minionId) &&
        valid(r.bindingVersion) &&
        positive(r.masterRevision) &&
        valid(r.ruleVersion) &&
        digest(r.sha256) &&
        r.sha256 === job.items[0].sha256 &&
        valid(r.state) &&
        Object.hasOwn(M.states, r.state) &&
        valid(r.backupStatus) &&
        Object.hasOwn(M.backups, r.backupStatus) &&
        validBackup(r, job) &&
        (r.state !== 'succeeded' || r.backupStatus === (job.backup ? 'succeeded' : 'skipped')),
    ) ||
    !validSize(job.items) ||
    (expectedStamp && stamp(job.items, job.backup, job) !== expectedStamp)
  )
    throw new InvalidJob(M.wrongJob)
  const status = job.items.some((r) => !terminal(r))
    ? 'pending'
    : job.items.some((r) => r.state === 'unknown')
      ? 'unknown'
      : job.items.some((r) => r.state === 'failed')
        ? 'failed'
        : 'succeeded'
  if (job.status !== status) throw new InvalidJob(M.wrongJob)
  return job
}
