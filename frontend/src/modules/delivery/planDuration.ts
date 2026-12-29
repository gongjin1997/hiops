import { isInstant } from '@/lib/format'
import type { PlanItem } from './api'
import { checkEntries } from './util'

type Timing = { since: string } | { seconds: number | null }
const empty = { seconds: null }

/** 部署读取执行回执。调测单独从本轮发起算起，不能沿用部署耗时或把单个探针的延迟相加。 */
export function planDuration(row: PlanItem, checking: boolean, projectStatus: string): Timing {
  if (row.action === 'skip') return empty
  if (checking) {
    const details = row.checkDetails
    if (row.action === 'remove' || !isInstant(details?.startedAt)) return empty
    const total = details.totalChecks ?? 0
    // 一个探针失败会立即标成失败。其他探针仍可能在执行。
    const active = projectStatus === 'verifying' && !row.waived
    if (
      active &&
      (row.checkStatus === 'running' ||
        (row.checkStatus === 'failed' &&
          Number.isSafeInteger(total) &&
          total > checkEntries(row).length))
    ) {
      return { since: details.startedAt }
    }
    if (!['passed', 'failed', 'waived'].includes(row.checkStatus)) return empty
    if (!isInstant(details.checkedAt)) return empty
    return completed(details.startedAt, details.checkedAt)
  }
  if (row.executionStatus === 'running') {
    return projectStatus === 'running' && isInstant(row.startedAt) && !row.finishedAt
      ? { since: row.startedAt }
      : empty
  }
  if (
    ![
      'succeeded',
      'succeeded_with_warnings',
      'failed',
      'unconfirmed',
      'manual_intervention',
      'cancelled',
    ].includes(row.executionStatus)
  )
    return empty
  if (Number.isFinite(row.durationMs) && row.durationMs > 0)
    return { seconds: row.durationMs / 1000 }
  if (!isInstant(row.startedAt) || !isInstant(row.finishedAt)) return empty
  return completed(row.startedAt, row.finishedAt)
}

function completed(start: string, end: string): Timing {
  const ms = Date.parse(end) - Date.parse(start)
  return ms >= 0 ? { seconds: ms / 1000 } : empty
}
