// 本环境的主机和动态分组各只有这一份查询：资产管理、主机选择器、部署参数共用同一个查询键和缓存，
// 缓存里放的都是接口原样返回的结果。
import type { CMDBDynamicGroupResult } from '@/api/schema'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'

export const hostListKey = (env: string) => [env, 'assets', 'hosts'] as const

export function hostListQuery<T>(env: string) {
  return {
    queryKey: hostListKey(env),
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      api.get<{ items: T[] | null; total: number }>(envApi(env, '/hosts'), { signal }),
    staleTime: 15_000,
  }
}

export const groupListKey = (env: string) => [env, 'assets', 'dynamic-groups'] as const

/** 每个分组带着现在命中的主机，主机一变就跟着变。 */
export const groupListQuery = (env: string) => ({
  queryKey: groupListKey(env),
  queryFn: ({ signal }: { signal: AbortSignal }) =>
    api.get<{ items: CMDBDynamicGroupResult[] | null }>(envApi(env, '/cmdb/dynamic-groups'), {
      signal,
    }),
  staleTime: 15_000,
})
