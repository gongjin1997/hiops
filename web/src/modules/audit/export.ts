import type { QueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { api, type Query } from '@/lib/request/client'
import type { Me, Navigation } from '@/lib/auth'
import { current, identity, readPage, type EnvAuditEntry, type Scope } from './api'
import L from './messages.json'

const T = msg.audit
const header = [
  L.count,
  T.cols.time,
  L.actorType,
  T.cols.actor,
  T.cols.action,
  L.resourceType,
  T.cols.object,
  T.cols.outcome,
  T.cols.source,
  T.sign,
]

function cell(value: string) {
  const text = value.replace(/[\r\n\t\0]/g, ' ')
  const escaped = /^[\s\u200B-\u200F]*[=+@\-＝＋＠－]/u.test(text) ? "'" + text : text
  return '"' + escaped.replaceAll('"', '""') + '"'
}

// 仅导出列表字段和校验状态。保留服务端时间的完整精度。
export function csvLine(row: EnvAuditEntry) {
  return [
    String(row.id),
    row.occurredAt,
    row.actorType,
    row.actorName || row.actorId,
    row.action,
    row.resourceType,
    row.resourceId,
    row.outcome,
    row.sourceIp,
    row.verificationStatus,
  ]
    .map(cell)
    .join(',')
}

export async function collect(
  client: QueryClient,
  scope: Scope,
  query: Query,
  signal: AbortSignal,
  progress: (n: number) => void,
  first: string,
) {
  if (!first.trim()) throw new Error(L.invalid)
  const lines = [header.map(cell).join(',')]
  const ids = new Set<number>()
  const cursors = new Set<string>()
  let before: string | undefined
  let total = 0,
    capped = false
  do {
    const page = await readPage(client, scope, query, signal, 300, before, first)
    if (!before) {
      total = page.total
      capped = !!page.totalCapped
    }
    if (page.hasMore && !page.next) throw new Error(L.legacy)
    if (before && !page.items.length) throw new Error(L.invalid)
    for (const row of page.items) {
      if (ids.has(row.id)) throw new Error(L.invalid)
      ids.add(row.id)
      lines.push(csvLine(row))
    }
    progress(ids.size)
    before = page.next
    if (before) {
      if (cursors.has(before) || (!capped && ids.size >= total)) throw new Error(L.invalid)
      cursors.add(before)
    }
  } while (before)
  if (!ids.size || (capped ? ids.size <= total : ids.size !== total)) throw new Error(L.invalid)
  // 完成前再核服务器当前主体及环境授权，失效时丢弃整份结果。
  const options = { signal, expectedStatus: 200, skipAuthRedirect: true }
  const me = await api.get<Me>('/me', options)
  if (
    signal.aborted ||
    !current(client, scope) ||
    !me?.user?.id ||
    JSON.stringify([scope.env, me.user.id, me.user.subjectType]) !== scope.actor
  )
    throw new Error(L.denied)
  const nav = await api.get<Navigation>('/me/navigation', {
    ...options,
    query: { environment: scope.env },
  })
  if (signal.aborted || !current(client, scope) || identity(scope.env, me, nav) !== scope.actor)
    throw new Error(L.denied)
  return { csv: '\uFEFF' + lines.join('\r\n') + '\r\n', count: ids.size }
}

export function download(csv: string) {
  const url = URL.createObjectURL(new Blob([csv], { type: 'text/csv;charset=utf-8' }))
  try {
    const link = document.createElement('a')
    link.href = url
    link.download = L.file + '.csv'
    link.click()
  } finally {
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  }
}
