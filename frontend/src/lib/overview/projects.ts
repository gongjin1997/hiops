import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { DeliveryProjectItem, DeliveryProjectPage, ScenarioDefinition } from '@/api/schema'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import L from './summary.json'

export const inProgress = (status: string) => status === 'running' || status === 'verifying'

export { projectStageLabel, projectStageProgress, projectStepName } from './projectStage'

export const scenarioKey = (env: string) => [env, 'delivery', 'scenarios'] as const

/** 交付场景的定义：各阶段的名称从这里来 */
export const useScenarios = (env: string, enabled = true) =>
  useQuery({
    queryKey: scenarioKey(env),
    queryFn: ({ signal }) =>
      api.get<{ items: ScenarioDefinition[] }>(envApi(env, '/delivery/scenarios'), { signal }),
    select: (d) => d.items,
    staleTime: 60_000,
    enabled,
  })

function updatedTimeParts(value?: string): { ms: number; tail: string } {
  if (typeof value !== 'string' || !value.trim()) return { ms: -Infinity, tail: '' }
  const ms = Date.parse(value)
  if (!Number.isFinite(ms)) return { ms: -Infinity, tail: '' }
  // PostgreSQL 微秒在 Date.parse 中会被截断；毫秒相同时继续比较余下小数秒。
  const tail = (/\.(\d+)/.exec(value)?.[1] ?? '').padEnd(9, '0').slice(3, 9)
  return { ms, tail }
}

/**
 * 不改变共用缓存数组，按更新时间倒序截取最近工程；
 * 同一毫秒按小数秒倒序，完全相等时保留原接口顺序（created_at DESC, id DESC）。
 */
export function recentProjects<T extends { id: string; updatedAt?: string }>(
  rows: readonly T[],
  limit = 8,
): T[] {
  return rows
    .map((row, index) => ({ row, index, time: updatedTimeParts(row.updatedAt) }))
    .sort((a, b) => {
      if (a.time.ms !== b.time.ms) return b.time.ms - a.time.ms
      const sub = b.time.tail.localeCompare(a.time.tail)
      if (sub !== 0) return sub
      return a.index - b.index
    })
    .slice(0, limit)
    .map((x) => x.row)
}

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

export async function readProjects(env: string, signal: AbortSignal, current: () => boolean) {
  const rows = new Map<string, DeliveryProjectItem>()
  const seen = new Set<string>()
  let cursor: string | undefined
  do {
    if (signal.aborted || !current()) throw new Error(L.invalid)
    const page: DeliveryProjectPage = await readProjectPage(
      env,
      { limit: 200, cursor },
      signal,
      current,
    )
    if (signal.aborted || !current() || !Array.isArray(page?.items) || page.items.length > 200)
      throw new Error(L.invalid)
    for (const row of page.items) {
      if (
        row?.envId !== env ||
        typeof row.id !== 'string' ||
        !row.id.trim() ||
        rows.has(row.id) ||
        typeof row.status !== 'string' ||
        !row.status
      )
        throw new Error(L.invalid)
      rows.set(row.id, row)
    }
    cursor = page.nextCursor
    if (cursor !== undefined) {
      if (typeof cursor !== 'string' || !cursor.trim() || !page.items.length || seen.has(cursor))
        throw new Error(L.invalid)
      seen.add(cursor)
    }
  } while (cursor)
  return Array.from(rows.values())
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

// 与工程列表共用同一批数据。近期卡片只在完整读取之后截取展示行。
export function useProjectIndex(env: string, base: readonly string[]) {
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
    queryFn: ({ signal }) => readProjects(env, signal, current),
    refetchInterval: (q) =>
      !q.state.error && q.state.data?.some((p) => inProgress(p.status)) ? 15_000 : false,
  })
}
