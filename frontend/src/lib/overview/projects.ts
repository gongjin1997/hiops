import { useQuery, useQueryClient } from '@tanstack/react-query'
import type {
  DeliveryProjectItem,
  DeliveryProjectOverview,
  DeliveryProjectPage,
} from '@/api/schema'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { readAllPages } from '@/lib/request/pages'
import L from './summary.json'

export const inProgress = (status: string) => status === 'running' || status === 'verifying'

const validProject = (env: string, row: DeliveryProjectItem) =>
  row?.envId === env && typeof row.status === 'string' && !!row.status

export function readProjectPage(
  env: string,
  query: { limit: number; cursor?: string; q?: string },
  signal: AbortSignal,
  current?: () => boolean,
) {
  return api.get<DeliveryProjectPage>(envApi(env, '/delivery/projects'), {
    query,
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted || current?.() === false
    },
  })
}

export function readProjects(env: string, signal: AbortSignal, current: () => boolean) {
  return readAllPages<DeliveryProjectItem>(
    (query) => readProjectPage(env, query, signal, current),
    () => !signal.aborted && current(),
    (row) => validProject(env, row),
    L.invalid,
  )
}

function scope(env: string, me?: Me, nav?: Navigation) {
  return (
    me?.user?.id &&
    nav?.environmentId === env &&
    nav.permissions.includes('delivery.project:read') &&
    JSON.stringify([
      me.user.id,
      me.user.subjectType,
      nav.permissions.includes('delivery.project:write'),
    ])
  )
}

// 两个视图共用权限范围和刷新条件，摘要与全量列表分别缓存。
function useProjectQuery<T>(
  env: string,
  base: readonly string[],
  load: (signal: AbortSignal, current: () => boolean) => Promise<T>,
  running: (data: T) => boolean,
) {
  const client = useQueryClient()
  const me = useMe()
  const nav = useNavigation(env)
  const key = !me.error && !nav.error && !nav.isFetching && scope(env, me.data, nav.data)
  const current = () => {
    const actor = client.getQueryState<Me>(authKeys.me)
    const access = client.getQueryState<Navigation>(authKeys.navigation(env))
    return (
      !!key &&
      actor?.status === 'success' &&
      access?.status === 'success' &&
      access.fetchStatus === 'idle' &&
      scope(env, actor.data, access.data) === key
    )
  }
  return useQuery({
    queryKey: [...base, key],
    enabled: !!key,
    gcTime: 0,
    staleTime: 0,
    retry: false,
    queryFn: ({ signal }) => load(signal, current),
    refetchInterval: (q) =>
      !q.state.error && q.state.data && running(q.state.data) ? 15_000 : false,
  })
}

export function useProjectIndex(env: string, base: readonly string[]) {
  return useProjectQuery(
    env,
    base,
    (signal, current) => readProjects(env, signal, current),
    (rows) => rows.some((p) => inProgress(p.status)),
  )
}

export function useProjectOverview(env: string) {
  return useProjectQuery(
    env,
    [env, 'delivery', 'projects', 'overview'],
    async (signal, current) => {
      const data = await api.get<DeliveryProjectOverview>(
        envApi(env, '/delivery/project-overview'),
        {
          signal,
          expectedStatus: 200,
          get skipAuthRedirect() {
            return signal.aborted || !current()
          },
        },
      )
      if (signal.aborted || !current() || !Array.isArray(data?.items)) throw new Error(L.invalid)
      const { items, total, active, stopped } = data
      if (
        ![total, active, stopped].every((n) => Number.isSafeInteger(n) && n >= 0) ||
        active + stopped > total ||
        items.length !== Math.min(total, 8) ||
        items.some((p) => !validProject(env, p) || typeof p.id !== 'string' || !p.id.trim()) ||
        new Set(items.map((p) => p.id)).size !== items.length
      )
        throw new Error(L.invalid)
      return data
    },
    (view) => view.active > 0,
  )
}
