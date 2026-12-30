// 配置中心的标签、配置项和基础数据各只有这一份查询：配置中心、资产管理和部署共用同一个查询键和缓存。
import type { ConfigItemPage, ConfigLabelList, MasterDataItem, MasterDataList } from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { assetKey } from './hosts'
import { envApi } from '@/lib/env'
import { api, type Query } from '@/lib/request/client'

/** 标签、配置项和修订的共同前缀：改了配置项，标签上的数量也跟着变，一起刷新。 */
export const configCenterKey = (env: string) => [env, 'config', 'center'] as const

export const configChangeKeys = (env: string) =>
  [configCenterKey(env), [env, 'delivery', 'site-plan']] as const

export const configScopeName = ({
  labelName,
  serviceName,
}: {
  labelName: string
  serviceName?: string
}) => (serviceName ? [labelName, serviceName].join(' · ') : labelName)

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
    // 区分同名的服务参数、环境参数与标签
    items: items.map(({ id, key, labelName, serviceName, value }) => ({
      id,
      name: key,
      description: [configScopeName({ labelName, serviceName }), value].filter(Boolean).join(' · '),
    })),
    nextCursor: page * pageSize < total ? String(page + 1) : undefined,
  }
}

/** 企业、区域、安全域，整棵树一次读完。 */
export const useMasterData = (env: string, enabled = true) =>
  useQuery({
    queryKey: [...assetKey(env), 'master-data'],
    enabled,
    queryFn: ({ signal }) => api.get<MasterDataList>(envApi(env, '/master-data'), { signal }),
    select: (d): MasterDataItem[] => d.items,
    staleTime: 15_000,
  })
