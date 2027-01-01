import type { DeliveryProjectItem } from '@/api/schema'
import { readProjectPage } from '@/lib/overview/projects'
import { validId, validSegment } from '@/lib/request/identifiers'
import { statusOf } from '@/lib/status'
import M from './messages.json'

export const label = (row: DeliveryProjectItem) =>
  [
    row.name,
    row.productName || row.product,
    row.targetVersion,
    statusOf('project', row.status).label,
    row.id,
  ]
    .filter(Boolean)
    .join(' · ')

export async function page(
  env: string,
  q: string,
  cursor: string,
  signal: AbortSignal,
  current: () => boolean,
) {
  const result = await readProjectPage(env, { q: q.trim(), limit: 100, cursor }, signal, current)
  if (!current() || !Array.isArray(result?.items) || result.items.length > 100)
    throw new Error(M.failure)
  const seen = new Set<string>()
  for (const { id, envId, name, product, targetVersion, status } of result.items) {
    if (
      env !== envId ||
      !validSegment(id) ||
      !validId(status) ||
      seen.has(id) ||
      typeof name !== 'string' ||
      typeof product !== 'string' ||
      (targetVersion != null && typeof targetVersion !== 'string')
    )
      throw new Error(M.failure)
    seen.add(id)
  }
  const { items: rows, nextCursor: next } = result
  if (next !== undefined && (!validId(next) || !rows.length || next === cursor))
    throw new Error(M.expired)
  return { items: rows, nextCursor: next }
}
