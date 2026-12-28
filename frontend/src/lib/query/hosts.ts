// 本环境的主机和动态分组各只有这一份查询：资产管理、选主机、总览、采集、部署参数共用同一个缓存。
import { useQuery } from '@tanstack/react-query'
import type { CMDBDynamicGroup, CMDBDynamicGroupList, HostAssetView, HostList } from '@/api/schema'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'

export type Host = HostAssetView
export type DynamicGroup = CMDBDynamicGroup

export const hostListKey = (env: string) => [env, 'assets', 'hosts'] as const

export const useHosts = (env: string, enabled = true) =>
  useQuery({
    queryKey: hostListKey(env),
    queryFn: async ({ signal }) =>
      (await api.get<HostList>(envApi(env, '/hosts'), { signal })).items,
    enabled: enabled && !!env,
    staleTime: 15_000,
  })

export const groupListKey = (env: string) => [env, 'assets', 'dynamic-groups'] as const

/** 每个分组带着现在命中的主机，主机一变就跟着变。 */
export const useDynamicGroups = (env: string) =>
  useQuery({
    queryKey: groupListKey(env),
    queryFn: async ({ signal }) =>
      (await api.get<CMDBDynamicGroupList>(envApi(env, '/cmdb/dynamic-groups'), { signal })).items,
    staleTime: 15_000,
  })
