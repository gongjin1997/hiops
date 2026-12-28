import { msg } from '@/i18n'
import type { AuditEntry } from './Audit'

export interface AuditPageData {
  items: AuditEntry[]
  hasMore: boolean
  total: number
  totalCapped?: boolean
  first?: string
  next?: string
}

// 首页提供有上限的总数，续页只按游标确认有无下一批。平台日志不应返回环境记录。
export function validatePage(
  data: AuditPageData,
  env: string | undefined,
  limit: number,
  before?: string,
  first?: string,
) {
  if (
    !Array.isArray(data?.items) ||
    typeof data.hasMore !== 'boolean' ||
    data.items.length > limit ||
    !Number.isSafeInteger(data.total) ||
    data.total < 0 ||
    (data.totalCapped !== undefined && typeof data.totalCapped !== 'boolean') ||
    (first && data.first !== first) ||
    (data.hasMore && !data.items.length) ||
    data.hasMore !== (data.next !== undefined) ||
    (data.next !== undefined &&
      (typeof data.next !== 'string' ||
        !data.next.trim() ||
        data.next === before ||
        data.next === data.first)) ||
    (!before &&
      !data.totalCapped &&
      (data.total < data.items.length || data.hasMore !== data.total > data.items.length))
  ) {
    throw new Error(msg.audit.invalid)
  }
  const ids = new Set<number>()
  for (const row of data.items) {
    if (
      row?.projectId !== env ||
      !Number.isSafeInteger(row.id) ||
      row.id < 1 ||
      ids.has(row.id) ||
      typeof row.occurredAt !== 'string' ||
      !Number.isFinite(Date.parse(row.occurredAt)) ||
      [
        row.actorId,
        row.actorName,
        row.actorType,
        row.action,
        row.resourceType,
        row.resourceId,
        row.outcome,
        row.sourceIp,
        row.verificationStatus,
      ].some((v) => typeof v !== 'string')
    )
      throw new Error(msg.audit.invalid)
    ids.add(row.id)
  }
  return data
}
