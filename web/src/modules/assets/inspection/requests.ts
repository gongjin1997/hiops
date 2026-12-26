import { envApi } from '@/lib/env'
import { request } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { batchSize } from './batches'
import type { Target } from './scope'
import { fileResults, responses, type FileResult, type ResponseCode, type Row } from './results'
import L from './messages.json'
import { internalError } from '@/kit'

export type FileCheck = { path: string; sha256: string }
export type Context = { env: string; signal: AbortSignal; current: () => boolean }
type Answer = {
  assetId: string
  hostName: string
  hostIp: string
  nodeId?: string
  binding?: string
  blockedReason?: string
  status?: ResponseCode
  fileStatus?: FileResult
  reason?: string
}
type Page = {
  envId: string
  inspectedAt: string
  items: Answer[]
  total: number
  nextCursor?: string
}
export class InvalidReport extends Error {}

export function invalidates(e: unknown) {
  return e instanceof InvalidReport || (isApiError(e) && [401, 403, 404, 409].includes(e.status))
}
export function failure(e: unknown) {
  if (e instanceof InvalidReport) return e.message
  if (isApiError(e)) {
    if (e.status === 409) return L.chooseAgain
    if ([401, 403, 404].includes(e.status)) return L.lost
    if (e.status === 400) return L.badCursor
    const fields = e.details.fields
    if (Array.isArray(fields)) {
      if (fields.some((f) => f?.field === 'file.path')) return L.pathError
      if (fields.some((f) => f?.field === 'file.sha256')) return L.shaError
    }
    if (e.status === 422) return L.validation
  }
  return internalError(e)?.text ?? L.failed
}

const text = (s: unknown): s is string =>
  typeof s === 'string' && !!s.trim() && !/[\p{Cc}\p{Cs}]/u.test(s)
function target(item: Answer): Target {
  if (
    !item ||
    !text(item.assetId) ||
    typeof item.hostName !== 'string' ||
    typeof item.hostIp !== 'string' ||
    (item.nodeId !== undefined && !text(item.nodeId)) ||
    (item.blockedReason !== undefined
      ? !text(item.blockedReason) || item.binding !== undefined
      : !text(item.binding) || !/^[a-f0-9]{64}$/.test(item.binding))
  )
    throw new InvalidReport(L.invalid)
  return {
    id: item.assetId,
    name: item.hostName || item.assetId,
    address: item.hostIp,
    nodeId: item.nodeId,
    binding: item.binding,
    blocked: item.blockedReason,
  }
}

async function read(ctx: Context, body: object) {
  if (!ctx.current()) throw new InvalidReport(L.lost)
  const page = await request<Page>('POST', envApi(ctx.env, '/nodes/inspect'), {
    body,
    signal: ctx.signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return !ctx.current()
    },
  })
  if (!ctx.current() || page?.envId !== ctx.env) throw new InvalidReport(L.lost)
  if (
    !Array.isArray(page.items) ||
    !Number.isSafeInteger(page.total) ||
    page.total < 0 ||
    !text(page.inspectedAt) ||
    !Number.isFinite(Date.parse(page.inspectedAt))
  )
    throw new InvalidReport(L.invalid)
  return page
}

// 只跟随同一环境返回的原游标。缺页、重复或总量变化时不使用已取的局部范围。
export async function candidates(ctx: Context, progress: (n: number, total: number) => void) {
  const hosts = new Map<string, Target>()
  const cursors = new Set<string>()
  let cursor: string | undefined
  let total: number | undefined
  do {
    const data = await read(ctx, { mode: 'candidates', limit: 200, cursor })
    total ??= data.total
    if (data.items.length > 200 || total !== data.total) throw new InvalidReport(L.partialScope)
    for (const item of data.items) {
      const host = target(item)
      if (hosts.has(host.id)) throw new InvalidReport(L.partialScope)
      hosts.set(host.id, host)
    }
    cursor = data.nextCursor
    if (cursor !== undefined) {
      if (!text(cursor) || !data.items.length || hosts.size >= total || cursors.has(cursor))
        throw new InvalidReport(L.badCursor)
      cursors.add(cursor)
    }
    progress(hosts.size, total)
  } while (cursor)
  if (hosts.size !== total) throw new InvalidReport(L.partialScope)
  return [...hosts.values()]
}

export async function check(ctx: Context, batch: Target[], file?: FileCheck): Promise<Row[]> {
  if (
    !batch.length ||
    batch.length > batchSize ||
    new Set(batch.map((h) => h.id)).size !== batch.length ||
    batch.some((h) => !h.binding || h.blocked)
  )
    throw new InvalidReport(L.invalid)
  const targets = batch.map(({ id, binding }) => ({ assetId: id, binding }))
  const data = await read(ctx, { mode: 'check', targets, file })
  if (
    data.nextCursor !== undefined ||
    data.total !== batch.length ||
    data.items.length !== batch.length
  )
    throw new InvalidReport(L.unexpected)
  return data.items.map((item, i) => {
    const actual = target(item)
    const h = batch[i]
    if (
      actual.id !== h.id ||
      actual.binding !== h.binding ||
      actual.name !== h.name ||
      actual.address !== h.address ||
      actual.nodeId !== h.nodeId ||
      !item.status ||
      !responses.includes(item.status) ||
      !item.fileStatus ||
      !fileResults.includes(item.fileStatus) ||
      (item.fileStatus !== 'unchecked' && (!file || item.status !== 'ok'))
    )
      throw new InvalidReport(L.unexpected)
    return {
      ...h,
      outcome: item.status,
      checkedAt: data.inspectedAt,
      reason: text(item.reason) ? item.reason : undefined,
      file: file ? item.fileStatus : undefined,
    }
  })
}
