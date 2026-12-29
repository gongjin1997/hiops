import { identity, only, pageRows, record, text } from '../scriptDetails/page'
import type { OpsScript } from '../api'
import L from './messages.json'

export type Registration = {
  id: string
  name: string
  sha256: string
  revision: number
  approvedAt?: string
}
type State = 'included' | 'missing' | 'stale' | 'unknown'
export type RecordRow = {
  nodeId: string
  nodeName: string
  state: State
  syncedAt?: string
  syncedRevision?: number
}
const revision = (n: unknown): n is number =>
  typeof n === 'number' && Number.isSafeInteger(n) && n > 0
export function registration(s: OpsScript, env: string) {
  const key = identity(s, env)
  if (
    !key ||
    s.status !== 'approved' ||
    s.digestMismatch ||
    typeof s.sha256 !== 'string' ||
    !/^[a-f0-9]{64}$/.test(s.sha256) ||
    !revision(s.revision) ||
    (s.approvedSha256 !== undefined && s.approvedSha256 !== s.sha256)
  )
    return
  return {
    ...key,
    sha256: s.sha256,
    revision: s.revision,
    approvedAt: s.approvedAt,
  }
}

function node(r: unknown, script: Registration): RecordRow {
  if (
    !record(r) ||
    !only(r, ['nodeId', 'nodeName', 'state', 'syncedAt', 'syncedRevision']) ||
    !text(r.nodeId) ||
    !text(r.nodeName)
  )
    throw new Error(L.invalid)
  const { nodeId, nodeName, state, syncedRevision, syncedAt } = r
  // 登记包修订可以高于单个脚本修订。缺证或较旧的确认不能标为包含当前摘要。
  if (
    (state !== 'included' && state !== 'missing' && state !== 'stale') ||
    !revision(syncedRevision) ||
    !text(syncedAt) ||
    !/^\d{4}-\d\d-\d\dT(?:[01]\d|2[0-3]):\d\d:\d\d(?:\.\d+)?Z$/.test(syncedAt) ||
    !Number.isFinite(Date.parse(syncedAt)) ||
    new Date(syncedAt).getUTCDate() !== Number(syncedAt.slice(8, 10))
  )
    return { nodeId, nodeName, state: 'unknown' }
  const stale =
    syncedRevision < script.revision ||
    (script.approvedAt && Date.parse(syncedAt) < Date.parse(script.approvedAt))
  return { nodeId, nodeName, state: stale ? 'stale' : state, syncedAt, syncedRevision }
}

export function parsePage(raw: unknown, script: Registration, used: string[]) {
  if (
    !record(raw) ||
    raw.scriptId !== script.id ||
    raw.sha256 !== script.sha256 ||
    raw.revision !== script.revision
  )
    throw new Error(L.changed)
  return pageRows(
    raw,
    ['sha256', 'revision'],
    used,
    (item) => node(item, script),
    (item) => item.nodeId,
    L,
  )
}
