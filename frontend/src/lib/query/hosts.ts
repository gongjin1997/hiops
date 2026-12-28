// 主机、动态分组和选中分组的成员各用一份缓存。
import { useQuery } from '@tanstack/react-query'
import type { CMDBDynamicGroupList, CMDBGroupMembers } from '@/api/schema'
import { envApi } from '@/lib/env'
import { api, enc, itemsOf } from '@/lib/request/client'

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

export const useDynamicGroups = (env: string) =>
  useQuery({
    queryKey: groupListKey(env),
    queryFn: ({ signal }) =>
      api.get<CMDBDynamicGroupList>(envApi(env, '/cmdb/dynamic-groups'), { signal }),
    select: (d) => itemsOf(d),
    staleTime: 15_000,
    retry: false,
  })

/** 仅展开选中的分组，切换期间不复用上一组的主机。 */
export const useGroupMembers = (env: string, id?: string) =>
  useQuery({
    queryKey: [...groupListKey(env), id, 'members'],
    enabled: !!id,
    queryFn: ({ signal }) =>
      api.get<CMDBGroupMembers>(envApi(env, `/cmdb/dynamic-groups/${enc(id ?? '')}/members`), {
        signal,
      }),
    select: (d) => d.items,
    retry: false,
  })
