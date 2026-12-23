// 运维总览分组接口（只调用 /api/v1；按有效权限按需拉取，不产生意外 403）。
import { counts, type AttentionItem, type OverviewAttention } from './taskTypes'
import L from '@/lib/overview/summary.json'
import type { HomeHost } from '@/lib/overview/health'
export { useHomeIncidents, type HomeIncident } from '@/lib/overview/health'
import { msg } from '@/i18n'
import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import { api, enc } from '@/lib/request/client'
import { envApi } from '@/lib/env'

export interface FailedPrecheckItem {
  projectId?: string
  id: string
  envId: string
  product: string
  versionId: string
  failedCount: number
  createdAt: string
}

export interface EnvBusinessMetrics {
  pendingExecutions: number
  runningExecutions: number
  unconfirmedCount: number
  manualInterventionCount: number
  failedPrecheckCount: number
  openIncidentsCount: number
  failedPrechecks?: FailedPrecheckItem[]
}

export interface HomeProject {
  id: string
  envId: string
  name: string
  product: string
  scenario: string
  scenarioLabel: string
  stageCount: number
  targetVersion: string
  status: string
  currentStep: string
  updatedAt: string
}

export interface HomeExecution {
  detailPath: string
  id: string
  type: string
  typeLabel: string
  name: string
  object: string
  status: string
  startedAt: string
}

export const homeKeys = {
  business: (env: string) => [env, 'home', 'business'] as const,
  executions: (env: string) => [env, 'home', 'executions'] as const,
  hosts: (env: string) => [env, 'home', 'hosts'] as const,
}

export function useHomeBusiness(env: string, enabled: boolean, actor: string) {
  return useQuery({
    queryKey: [...homeKeys.business(env), actor],
    gcTime: 0,
    queryFn: ({ signal }) =>
      api.get<EnvBusinessMetrics>(envApi(env, '/metrics/business'), { signal }),
    enabled,
    staleTime: 20_000,
  })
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
  if (
    page?.envId !== env ||
    !page.countsByType ||
    !Array.isArray(page.items) ||
    counts(page).some((n) => !Number.isSafeInteger(n) || n < 0) ||
    page.total !== counts(page).reduce((sum, n) => sum + n, 0) ||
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

// 从首页跳到清单时复核已存提议。只取身份和状态，不把修订正文放进首页缓存。
export async function pendingRevision(env: string, item: AttentionItem, signal: AbortSignal) {
  const path = `/k8s/manifests/${enc(item.serviceName ?? '')}/revisions`
  const data = await api.get<{
    items: { id: string; envId: string; serviceName: string; status: string }[]
  }>(envApi(env, path), { signal })
  return data.items.some(
    (r) =>
      r.id === item.revisionId &&
      r.envId === env &&
      r.serviceName === item.serviceName &&
      r.status === 'pending',
  )
}

export function useHomeHosts(env: string, enabled: boolean, actor: string) {
  return useQuery({
    queryKey: [...homeKeys.hosts(env), actor],
    queryFn: async ({ signal }) => {
      const result = await api.get<{ items: HomeHost[]; total?: number }>(envApi(env, '/hosts'), {
        signal,
        get skipAuthRedirect() {
          return signal.aborted
        },
      })
      const items = result?.items
      if (
        !Array.isArray(items) ||
        (result.total !== undefined && items.length !== result.total) ||
        items.some((h) => !h?.id || typeof h.hostName !== 'string') ||
        new Set(items.map((h) => h.id)).size !== items.length
      )
        throw new Error(L.hostsFailure)
      return items
    },
    enabled,
    gcTime: 0,
    staleTime: 0,
    retry: false,
  })
}
