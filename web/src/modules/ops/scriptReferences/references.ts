import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import type { OpsScript } from '../api'
import L from './messages.json'

const limit = 20
const positions = ['step', 'command', 'check'] as const
type Kind = (typeof positions)[number]
export type Reference = {
  templateId: string
  templateName: string
  templateVersion: string
  kinds: Kind[]
}
type Page = { items: Reference[]; nextCursor?: string }
export const rowKey = (r: Reference) => JSON.stringify([r.templateId, r.templateVersion])

const printable = (s: unknown): s is string => typeof s === 'string' && !/[\p{Cc}\p{Cs}]/u.test(s)
const text = (s: unknown): s is string => printable(s) && !!s && s.trim() === s
const record = (x: unknown): x is Record<string, unknown> =>
  !!x && typeof x === 'object' && !Array.isArray(x)
const only = (r: object, fields: string[]) => Object.keys(r).every((k) => fields.includes(k))

// 只保留定位登记所需的信息。引用关系由服务端按编号查询，不根据同名或摘要补推。
export function selection(
  s: OpsScript & { revision?: number; envId?: string; environmentId?: string },
  env: string,
  app: string,
) {
  if (
    s.appId !== app ||
    (s.envId !== undefined && s.envId !== env) ||
    (s.environmentId !== undefined && s.environmentId !== env) ||
    !text(s.scriptName) ||
    !text(s.id) ||
    Array.from(s.id).length > 128 ||
    /[\\/]/.test(s.id) ||
    s.id === '.' ||
    s.id === '..'
  )
    return
  const stamp = JSON.stringify([
    s.id,
    s.scriptName,
    s.status,
    s.revision,
    s.sha256,
    s.digestMismatch,
    s.updatedAt,
  ])
  return { id: s.id, name: s.scriptName, stamp }
}

function reference(raw: unknown): Reference {
  if (!record(raw) || !only(raw, ['templateId', 'templateName', 'templateVersion', 'kinds']))
    throw new Error(L.invalid)
  const { templateId, templateName, templateVersion, kinds } = raw
  if (
    !text(templateId) ||
    !printable(templateName) ||
    !text(templateVersion) ||
    templateVersion === '.' ||
    templateVersion === '..' ||
    Array.from(templateVersion).length > 64 ||
    /[\\/?#]/.test(templateVersion) ||
    !Array.isArray(kinds) ||
    !kinds.length ||
    kinds.length > positions.length
  )
    throw new Error(L.invalid)
  const known = positions.filter((k) => kinds.includes(k))
  if (known.length !== kinds.length || known.some((k, i) => kinds[i] !== k))
    throw new Error(L.invalid)
  return { templateId, templateName: templateName.trim(), templateVersion, kinds: known }
}

export function parsePage(raw: unknown, scriptId: string, history: string[]): Page {
  if (!record(raw) || raw.scriptId !== scriptId) throw new Error(L.changed)
  if (
    !only(raw, ['scriptId', 'items', 'nextCursor']) ||
    !Array.isArray(raw.items) ||
    raw.items.length > limit
  )
    throw new Error(L.invalid)
  const items = raw.items.map(reference)
  if (new Set(items.map(rowKey)).size !== items.length) throw new Error(L.invalid)
  const nextCursor = raw.nextCursor
  if (
    nextCursor !== undefined &&
    (!items.length ||
      !text(nextCursor) ||
      nextCursor.length > 32768 ||
      history.includes(nextCursor))
  )
    throw new Error(L.cursor)
  return { items, nextCursor }
}

export async function loadReferences(
  env: string,
  scriptId: string,
  q: string,
  history: string[],
  signal: AbortSignal,
  allowed: () => boolean,
) {
  const current = () => !signal.aborted && allowed()
  if (!current()) throw new Error(L.denied)
  const raw = await api
    .get<unknown>(envApi(env, '/ops/scripts/' + enc(scriptId) + '/template-references'), {
      signal,
      query: { q, limit, cursor: history.at(-1) },
      expectedStatus: 200,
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
        if (e.status === 400 && e.details.field === 'limit') throw new Error(L.limit)
      }
      throw new Error(L.failed)
    })
  if (!current()) throw new Error(L.denied)
  return parsePage(raw, scriptId, history)
}
