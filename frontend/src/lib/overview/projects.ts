import { useQuery, useQueryClient } from '@tanstack/react-query'
import type {
  DeliveryProjectItem,
  DeliveryProjectOverview,
  DeliveryProjectPage,
} from '@/api/schema'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envApi } from '@/lib/env'
import type { ListState } from '@/lib/list'
import { api } from '@/lib/request/client'
import { readAllPages } from '@/lib/request/pages'
import L from './summary.json'

export const inProgress = (status: string) => status === 'running' || status === 'verifying'

const validProject = (env: string, row: DeliveryProjectItem) =>
  row?.envId === env && typeof row.status === 'string' && !!row.status

const validRows = (env: string, items: DeliveryProjectItem[]) =>
  items.every((row) => validProject(env, row) && typeof row.id === 'string' && row.id.trim()) &&
  new Set(items.map((row) => row.id)).size === items.length

export const projectListKey = (env: string) => [env, 'delivery', 'projects'] as const

type ProjectSearch =
  | { page: number; pageSize: number; q: string; sort?: string; scenario?: string; status?: string }
  | { limit: number; cursor?: string; q?: string; precheckId?: string }

function projectRequest(signal: AbortSignal, current?: () => boolean, query?: ProjectSearch) {
  return {
    query,
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted || current?.() === false
    },
  }
}

export function readProjectPage(
  env: string,
  query: ProjectSearch,
  signal: AbortSignal,
  current?: () => boolean,
) {
  return api.get<DeliveryProjectPage>(
    envApi(env, '/delivery/projects'),
    projectRequest(signal, current, query),
  )
}

export function readPrecheckProjects(
  env: string,
  precheckId: string,
  signal: AbortSignal,
  current: () => boolean,
) {
  return readAllPages<DeliveryProjectItem>(
    (query) => readProjectPage(env, { ...query, precheckId }, signal, current),
    () => !!precheckId.trim() && !signal.aborted && current(),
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
      nav.permissions.includes('delivery.project:execute'),
    ])
  )
}

// 两个视图共用权限范围和刷新条件，摘要与工程分页分别缓存。
function useProjectQuery<T>(
  env: string,
  view: ProjectSearch | 'overview',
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
    queryKey: [...projectListKey(env), view, key],
    enabled: !!key,
    gcTime: 0,
    staleTime: 0,
    retry: false,
    queryFn: ({ signal }) => load(signal, current),
    refetchInterval: (q) =>
      !q.state.error && q.state.data && running(q.state.data) ? 15_000 : false,
  })
}

export function useProjects(env: string, list: ListState) {
  const { scenario, status } = list.filters
  const query = {
    q: list.q.trim(),
    scenario,
    status,
    page: list.page,
    pageSize: list.pageSize,
    sort: list.sort || undefined,
  }
  return useProjectQuery(
    env,
    query,
    async (signal, current) => {
      const data = await readProjectPage(env, query, signal, current)
      const { items, total } = data
      if (
        signal.aborted ||
        !current() ||
        !Array.isArray(items) ||
        typeof total !== 'number' ||
        !Number.isSafeInteger(total) ||
        total < 0 ||
        items.length !==
          Math.min(list.pageSize, Math.max(0, total - (list.page - 1) * list.pageSize)) ||
        !validRows(env, items)
      )
        throw new Error(L.invalid)
      return data
    },
    (page) => page.items.some((p) => inProgress(p.status)),
  )
}

export function useProjectOverview(env: string) {
  return useProjectQuery(
    env,
    'overview',
    async (signal, current) => {
      const data = await api.get<DeliveryProjectOverview>(
        envApi(env, '/delivery/project-overview'),
        projectRequest(signal, current),
      )
      if (signal.aborted || !current() || !Array.isArray(data?.items)) throw new Error(L.invalid)
      const { items, total, active, stopped } = data
      if (
        ![total, active, stopped].every((n) => Number.isSafeInteger(n) && n >= 0) ||
        active + stopped > total ||
        items.length !== Math.min(total, 8) ||
        !validRows(env, items)
      )
        throw new Error(L.invalid)
      return data
    },
    (view) => view.active > 0,
  )
}
