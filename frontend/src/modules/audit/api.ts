// 审计日志分组接口（只调用 /api/v1；对照 backend/internal/audit/query_api.go ListEnvAuditLogs）。
import { useQuery, type QueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { api, type Query } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import { validatePage, type AuditPageData } from '@/domain/Audit/page'
import L from './messages.json'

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
  const data = await api.get<AuditPageData>(envApi(scope.env, '/audit-logs'), {
    query: { ...query, limit, before: before || first },
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return !active()
    },
  })
  if (!active()) throw new Error(L.denied)
  return validatePage(data, scope.env, limit, before, first)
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
