// 运维总览分组接口（只调用 /api/v1；按有效权限按需拉取，不产生意外 403）。
import type { AttentionItem, OverviewAttention, ExecutionRecordView } from '@/api/schema'
import { taskKinds } from './taskTypes'
export { useHomeIncidents, type HomeIncident } from '@/lib/overview/health'
import { msg } from '@/i18n'
import { useInfiniteQuery } from '@tanstack/react-query'
import { api } from '@/lib/request/client'
import { readRevisions } from '@/domain/Manifests/requests'
import { envApi } from '@/lib/env'

export type HomeExecution = Pick<
  ExecutionRecordView,
  | 'id'
  | 'detailPath'
  | 'type'
  | 'typeLabel'
  | 'name'
  | 'object'
  | 'status'
  | 'reason'
  | 'startedAt'
  | 'stackId'
>

export const homeKeys = {
  executions: (env: string) => [env, 'home', 'executions'] as const,
}

export interface ExecutionPage {
  items: HomeExecution[]
  total: number
}

export function useHomeAttentionExecutions(env: string, enabled: boolean, actor: string) {
  return useInfiniteQuery({
    queryKey: [...homeKeys.executions(env), actor],
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      api.get<ExecutionPage>(envApi(env, '/executions'), {
        query: {
          status: 'unconfirmed,manual_intervention',
          limit: pageParam ? 50 : 10,
          offset: pageParam,
        },
        signal,
      }),
    getNextPageParam: (last, _, offset) => {
      const next = offset + last.items.length
      return last.items.length && next < last.total ? next : undefined
    },
    enabled,
    gcTime: 0,
  })
}

export async function readTasks(env: string, cursor: string, limit: number, signal: AbortSignal) {
  const page = await api.get<OverviewAttention>(envApi(env, '/overview/attention'), {
    query: { limit, cursor },
    signal,
    get skipAuthRedirect() {
      return signal.aborted
    },
  })
  const counts = taskKinds.map((key) => page?.countsByType?.[key])
  if (
    page?.envId !== env ||
    !Array.isArray(page.items) ||
    !Number.isSafeInteger(page.total) ||
    counts.some((n) => !Number.isSafeInteger(n) || n < 0) ||
    page.total !== counts.reduce((sum, n) => sum + n, 0) ||
    page.items.length > Math.min(limit, page.total) ||
    page.items.some((item) => !taskKinds.includes(item?.type)) ||
    typeof page.nextCursor !== 'string' ||
    (page.nextCursor && (!page.items.length || page.nextCursor === cursor))
  )
    throw new Error(msg.home.attention.invalid)
  return page
}

export function useHomeTasks(env: string, enabled: boolean, actor: string) {
  return useInfiniteQuery({
    queryKey: [env, 'home', 'attention', actor],
    initialPageParam: '',
    queryFn: ({ pageParam, signal }) => readTasks(env, pageParam, pageParam ? 50 : 5, signal),
    getNextPageParam: (last) => last.nextCursor || undefined,
    enabled,
    gcTime: 0,
  })
}

// 从首页跳到清单时复核已存提议。只比对身份和状态，不把修订正文放进首页缓存。
export async function pendingRevision(env: string, item: AttentionItem, signal: AbortSignal) {
  if (!item.product) return false
  const data = await readRevisions(
    env,
    { product: item.product, serviceName: item.serviceName },
    signal,
  )
  return data.items.some(
    (r) =>
      r.id === item.revisionId &&
      r.envId === env &&
      r.product === item.product &&
      r.serviceName === item.serviceName &&
      r.status === 'pending',
  )
}
