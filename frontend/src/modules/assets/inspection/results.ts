import type { HexGroup } from '@/domain/Hex/HexGrid'
import { statusOf } from '@/lib/status'
import { msg } from '@/i18n'
import type { Target } from './scope'
import L from './messages.json'

export const responses = ['ok', 'timeout', 'unregistered', 'disabled'] as const
export type ResponseCode = (typeof responses)[number]
/** 服务端给的结论，加上页面自己的进度：没轮到、检查中、本批读取失败、停止后没返回、归属未确认没送检。 */
export type Outcome = ResponseCode | 'pending' | 'working' | 'failed' | 'missing' | 'unchecked'
export const fileResults = ['match', 'mismatch', 'missing', 'unchecked'] as const
export type FileResult = (typeof fileResults)[number]
export type Row = Target & {
  outcome: Outcome
  file?: FileResult
  checkedAt?: string
  reason?: string
}
export const categories = ['ok', 'timeouts', 'registration', 'different'] as const
export type Category = (typeof categories)[number]

export function category(row: Row): Category | undefined {
  switch (row.outcome) {
    case 'ok':
      if (row.file === 'mismatch' || row.file === 'missing') return 'different'
      return row.file === 'unchecked' ? undefined : 'ok'
    case 'timeout':
      return 'timeouts'
    case 'unregistered':
    case 'disabled':
      return 'registration'
  }
}

export const status = (row: Row) => L.statusText[row.outcome]
export const tone = (row: Row) => statusOf('inspectionOutcome', row.outcome).tone
export const fileLabel = (r: Row) => (r.file ? L.fileText[r.file] : msg.common.empty)

export function advice(row: Row) {
  if (row.reason || row.blocked) return row.reason || row.blocked!
  if (row.outcome !== 'ok') return L.advice[row.outcome]
  return row.file && row.file !== 'match' ? L.fileAdvice[row.file] : msg.common.empty
}

export function gridState(r: Row) {
  if (category(r) === 'different') return 'err'
  if (r.outcome === 'failed' || (r.outcome === 'ok' && category(r) !== 'ok')) return 'idle'
  const t = tone(r)
  return t === 'success' ? 'ok' : t === 'warning' ? 'warn' : t === 'error' ? 'err' : 'idle'
}

/** 蜂窝图按结论分组，有问题的排在前面。 */
export function groupHosts(rows: Row[]) {
  const groups = new Map<string, HexGroup>()
  const counts = { ok: 0, warn: 0, err: 0, idle: 0 }
  const order = ['timeouts', 'different', 'registration', 'rest', 'ok'] as const
  for (const key of order)
    groups.set(key, { key, name: key === 'rest' ? L.unfinished : L[key], items: [] })
  for (const r of rows) {
    const state = gridState(r)
    counts[state]++
    groups.get(category(r) ?? 'rest')!.items.push({
      id: r.id,
      name: r.name,
      ip: r.address,
      state,
      why: [status(r), fileLabel(r), advice(r)].filter((x) => x !== msg.common.empty).join(' · '),
    })
  }
  return { groups: [...groups.values()].filter((g) => g.items.length), counts }
}

export function statistics(rows: Row[]) {
  const counts = { ok: 0, timeouts: 0, registration: 0, different: 0 }
  const reasons = new Map<string, number>()
  let files = 0
  let absent = 0
  for (const row of rows) {
    const key = category(row)
    if (key) counts[key]++
    if (key === 'registration') reasons.set(status(row), (reasons.get(status(row)) ?? 0) + 1)
    if (row.file && row.file !== 'unchecked') files++
    if (row.file === 'missing') absent++
  }
  return { counts, files, absent, reasons }
}
