// 配置中心的标签、配置项和基础数据各只有这一份查询：配置管理、资产管理和部署共用同一个查询键和缓存。
import type { ConfigItemPage, ConfigLabelList, MasterDataItem, MasterDataList } from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api, type Query } from '@/lib/request/client'

/** 标签、配置项和修订的共同前缀：改了配置项，标签上的数量也跟着变，一起刷新。 */
export const configCenterKey = (env: string) => [env, 'config', 'center'] as const
/** 放在资产管理的前缀下：改主机、刷新资产时，基础数据上的主机数也跟着刷新 */
export const masterDataKey = (env: string) => [env, 'assets', 'master-data'] as const

export const configLabelsQuery = (env: string) => ({
  queryKey: [...configCenterKey(env), 'labels'] as const,
  queryFn: ({ signal }: { signal: AbortSignal }) =>
    api.get<ConfigLabelList>(envApi(env, '/config-center/labels'), { signal }),
})

export const readConfigItems = (env: string, query: Query, signal: AbortSignal) =>
  api.get<ConfigItemPage>(envApi(env, '/config-center/items'), { query, signal })

/** 部署的“更新配置”只能选普通配置项。按键或说明搜，一次读一页，游标就是页码。 */
export async function plainItemPage(env: string, q: string, cursor: string, signal: AbortSignal) {
  const page = Number(cursor) || 1
  const pageSize = 20
  const { items, total } = await readConfigItems(
    env,
    { q, sensitive: 'false', page, pageSize },
    signal,
  )
  return {
    // 不同标签里可以有同名的键，所以写上标签和现在的值
    items: items.map(({ id, key, labelName, value }) => ({
      id,
      name: key,
      description: [labelName, value].filter(Boolean).join(' · '),
    })),
    nextCursor: page * pageSize < total ? String(page + 1) : undefined,
  }
}

/** 企业、区域、安全域，整棵树一次读完。 */
export const useMasterData = (env: string, enabled = true) =>
  useQuery({
    queryKey: masterDataKey(env),
    enabled,
    queryFn: ({ signal }) => api.get<MasterDataList>(envApi(env, '/master-data'), { signal }),
    select: (d): MasterDataItem[] => d.items,
    staleTime: 15_000,
  })
