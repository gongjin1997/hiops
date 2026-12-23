// 审计日志分组接口（只调用 /api/v1；对照 internal/audit/query_api.go ListEnvAuditLogs）。
import { useQuery, type QueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { api, type Query } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import L from './messages.json'

export interface EnvAuditEntry {
  id: number
  projectId?: string
  occurredAt: string
  actorType: string
  actorId: string
  actorName: string
  action: string
  resourceType: string
  resourceId: string
  outcome: string
  sourceIp: string
  requestId: string
  detail?: Record<string, unknown>
  signature: string
  signAlgorithm: string
  signKeyId?: string
  verified: boolean
  verificationStatus: 'verified' | 'unsigned' | 'invalid' | string
}

export interface EnvAuditPage {
  items: EnvAuditEntry[]
  hasMore: boolean
  total: number
  totalCapped?: boolean
  /** 原查询的首屏游标，供返回首页和导出时复用同一记录上界。 */
  first?: string
  next?: string
}

export interface Scope {
  env: string
  actor: string
}

export function identity(env: string, me?: Me, nav?: Navigation) {
  if (me?.user?.id && nav?.environmentId === env && nav.permissions.includes('audit.log:read')) {
    return JSON.stringify([env, me.user.id, me.user.subjectType])
  }
}

export function current(client: QueryClient, { env, actor }: Scope) {
  const me = client.getQueryState<Me>(authKeys.me)
  const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
  return (
    me?.status === 'success' &&
    me.fetchStatus === 'idle' &&
    nav?.status === 'success' &&
    nav.fetchStatus === 'idle' &&
    identity(env, me.data, nav.data) === actor
  )
}

export function validatePage(data: EnvAuditPage, env: string, limit: number, before?: string) {
  if (
    !Array.isArray(data?.items) ||
    typeof data.hasMore !== 'boolean' ||
    data.items.length > limit ||
    !Number.isSafeInteger(data.total) ||
    data.total < 0 ||
    (data.totalCapped !== undefined && typeof data.totalCapped !== 'boolean') ||
    (data.hasMore && !data.items.length) ||
    (data.next !== undefined &&
      (!data.hasMore ||
        typeof data.next !== 'string' ||
        !data.next.trim() ||
        data.next === before ||
        data.next === data.first)) ||
    (!before &&
      !data.totalCapped &&
      (data.total < data.items.length || data.hasMore !== data.total > data.items.length))
  ) {
    throw new Error(L.invalid)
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
      throw new Error(L.invalid)
    ids.add(row.id)
  }
  return data
}

export async function readPage(
  client: QueryClient,
  scope: Scope,
  query: Query,
  signal: AbortSignal,
  limit: number,
  before?: string,
  first?: string,
) {
  const from = typeof query.from === 'string' ? Date.parse(query.from) : undefined
  const to = typeof query.to === 'string' ? Date.parse(query.to) : undefined
  if (
    (from !== undefined && !Number.isFinite(from)) ||
    (to !== undefined && !Number.isFinite(to)) ||
    (from !== undefined && to !== undefined && from > to)
  )
    throw new Error(L.badDate)
  const active = () => !signal.aborted && current(client, scope)
  if (!active()) throw new Error(L.denied)
  const data = await api.get<EnvAuditPage>(envApi(scope.env, '/audit-logs'), {
    query: { ...query, limit, before: before || first },
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return !active()
    },
  })
  if (!active()) throw new Error(L.denied)
  if (first && data?.first !== first) throw new Error(L.invalid)
  return validatePage(data, scope.env, limit, before)
}

export function useEnvAuditLogs(
  scope: Scope,
  query: Query,
  before: string,
  generation: number,
  first?: string,
) {
  return useQuery({
    queryKey: [scope.env, 'audit-logs', scope.actor, query, before, generation, first],
    queryFn: ({ client, signal }) =>
      readPage(client, scope, query, signal, 50, before || undefined, first),
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })
}
