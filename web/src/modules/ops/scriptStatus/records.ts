import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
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
type Page = { items: RecordRow[]; nextCursor?: string }
const text = (s: unknown): s is string =>
  typeof s === 'string' && !!s && s.trim() === s && !/[\p{Cc}\p{Cs}]/u.test(s)
const revision = (n: unknown): n is number =>
  typeof n === 'number' && Number.isSafeInteger(n) && n > 0
const record = (r: unknown): r is Record<string, unknown> =>
  !!r && typeof r === 'object' && !Array.isArray(r)
const keys = (r: object, allowed: string[]) => Object.keys(r).every((k) => allowed.includes(k))

export function registration(
  s: OpsScript & {
    revision?: number
    approvedAt?: string
    envId?: string
    approvedSha256?: string
  },
  env: string,
  app: string,
) {
  if (
    s.appId !== app ||
    (s.envId !== undefined && s.envId !== env) ||
    !text(s.id) ||
    /[\\/]/.test(s.id) ||
    s.id === '.' ||
    s.id === '..' ||
    !text(s.scriptName) ||
    s.status !== 'approved' ||
    s.digestMismatch ||
    typeof s.sha256 !== 'string' ||
    !/^[a-f0-9]{64}$/.test(s.sha256) ||
    !revision(s.revision) ||
    (s.approvedSha256 !== undefined && s.approvedSha256 !== s.sha256)
  )
    return
  return {
    id: s.id,
    name: s.scriptName,
    sha256: s.sha256,
    revision: s.revision,
    approvedAt: s.approvedAt,
  }
}

function node(r: unknown, script: Registration): RecordRow {
  if (
    !record(r) ||
    !keys(r, ['nodeId', 'nodeName', 'state', 'syncedAt', 'syncedRevision']) ||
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

export function parsePage(raw: unknown, script: Registration, used: string[]): Page {
  if (
    !record(raw) ||
    raw.scriptId !== script.id ||
    raw.sha256 !== script.sha256 ||
    raw.revision !== script.revision
  )
    throw new Error(L.changed)
  if (
    !keys(raw, ['scriptId', 'sha256', 'revision', 'items', 'nextCursor']) ||
    !Array.isArray(raw.items) ||
    raw.items.length > 20
  )
    throw new Error(L.invalid)
  const items = raw.items.map((r) => node(r, script))
  if (new Set(items.map((item) => item.nodeId)).size !== items.length) throw new Error(L.invalid)
  const nextCursor = raw.nextCursor
  if (nextCursor !== undefined && (!items.length || !text(nextCursor) || used.includes(nextCursor)))
    throw new Error(L.cursor)
  return { items, nextCursor }
}

export async function loadNodes(
  env: string,
  script: Registration,
  q: string,
  history: string[],
  signal: AbortSignal,
  allowed: () => boolean,
) {
  const current = () => !signal.aborted && allowed()
  if (!current()) throw new Error(L.denied)
  const raw = await api
    .get<unknown>(envApi(env, '/ops/scripts/' + enc(script.id) + '/node-status'), {
      signal,
      expectedStatus: 200,
      query: { q, limit: 20, cursor: history.at(-1) },
      headers: { 'Cache-Control': 'no-store' },
      get skipAuthRedirect() {
        return !current()
      },
    })
    .catch((e) => {
      if (isApiError(e)) {
        if ([401, 403, 404].includes(e.status)) throw new Error(L.denied)
        if (e.status === 409 || (e.status === 400 && e.details.field === 'scriptId'))
          throw new Error(L.changed)
        if (e.status === 400 && e.details.field === 'cursor') throw new Error(L.cursor)
        if (e.status === 400 && e.details.field === 'q') throw new Error(L.query)
      }
      throw new Error(L.failed)
    })
  if (!current()) throw new Error(L.denied)
  return parsePage(raw, script, history)
}
