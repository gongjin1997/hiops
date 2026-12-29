// 本环境的主机和动态分组各只有这一份查询：资产管理、选主机、总览、采集、部署参数共用同一个缓存。
import { useQuery } from '@tanstack/react-query'
import type {
  CMDBDynamicGroup,
  CMDBDynamicGroupList,
  CMDBGroupMembers,
  HostAssetView,
  HostList,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'

export type Host = HostAssetView
export type DynamicGroup = CMDBDynamicGroup

export const assetKey = (env: string) => [env, 'assets'] as const

export const hostListKey = (env: string) => [...assetKey(env), 'hosts'] as const

export const useHosts = (env: string, enabled = true) =>
  useQuery({
    queryKey: hostListKey(env),
    queryFn: async ({ signal }) => {
      const { items } = await api.get<HostList>(envApi(env, '/hosts'), { signal })
      if (!Array.isArray(items)) throw new TypeError('HostList.items')
      return items
    },
    enabled: enabled && !!env,
    staleTime: 15_000,
  })

export const groupListKey = (env: string) => [...assetKey(env), 'dynamic-groups'] as const

/** 列表只取分组和数量。 */
export const useDynamicGroups = (env: string, enabled = true) =>
  useQuery({
    queryKey: groupListKey(env),
    enabled,
    queryFn: async ({ signal }) =>
      (await api.get<CMDBDynamicGroupList>(envApi(env, '/cmdb/dynamic-groups'), { signal })).items,
    select: (groups) => (enabled ? groups : []),
    staleTime: 15_000,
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
