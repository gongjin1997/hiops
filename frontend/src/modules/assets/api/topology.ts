// 业务拓扑、基础数据、区域规则（backend/internal/cmdb/topology、region，backend/internal/configcenter）。
import { useQuery } from '@tanstack/react-query'
import type {
  CMDBTopologyNodeResult,
  CMDBTopologyUpdateRequest,
  CMDBTopologyUpdateResult,
  ReclassifyHostDiff,
  ReclassifyReport,
  RegionRuleInput,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { api, enc, itemsOf } from '@/lib/request/client'
import { loadTreePages } from '../treePages'
import { assetKeys } from './keys'

export interface TopologyBranch {
  id?: string
  instId?: string
  appid?: string
  child?: TopologyBranch[]
  name?: string
  instName?: string
  objName?: string
  parentId?: string
  level?: string
  hostIds?: string[]
  description?: string
}

export interface TopologyNode extends TopologyBranch {
  id: string
  name: string
  /** 能不能改名、移动、删除；旧版内嵌的、内置的、归别的应用的不能 */
  editable?: boolean
  updatedAt?: string
}

/** 空的 parentId 是最上层 */
export interface TopologyNodeInput {
  name: string
  parentId: string
  level: string
  description: string
}

export const useTopology = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.topology(env),
    enabled,
    queryFn: ({ signal }) =>
      loadTreePages<TopologyNode>((cursor) =>
        api.get(envApi(env, '/cmdb/topology'), { signal, query: { cursor, limit: 200 } }),
      ),
    select: (d) => itemsOf(d),
    staleTime: 60_000,
  })

export const createTopologyNode = (env: string, body: TopologyNodeInput) =>
  api.post<CMDBTopologyNodeResult>(envApi(env, '/cmdb/topology'), body)

/** 一次改名称、上级、层级和说明；expectedName 是打开时看到的名称，已经被别人改了就不保存。 */
export const updateTopologyNode = (
  env: string,
  id: string,
  expectedName: string,
  body: TopologyNodeInput,
) =>
  api.put<CMDBTopologyUpdateResult>(envApi(env, `/cmdb/topology/${enc(id)}`), {
    ...body,
    expectedName,
  } satisfies CMDBTopologyUpdateRequest)

/** 删除业务拓扑节点：服务端在锁内核对子节点、旧版嵌套数据和主机、业务引用，有的话 409 说明原因。 */
export const deleteTopologyNode = (env: string, id: string) =>
  api.delete<{ deleted: boolean; id: string }>(envApi(env, `/cmdb/topology/${enc(id)}`))

/** 基础数据（企业、区域、安全域）：config_master_data 的 payload。 */
export interface MasterDataItem {
  id: string
  appId?: string
  sourceId?: string
  sourceType?: string
  sourceName?: string
  sourceParentId?: string
  parentId?: string
  sourceObj?: { data?: unknown }
  code?: string
  description?: string
}

export type MasterLevel = 'enterprise' | 'region' | 'zone' | 'other'

export function masterLevel(t: string | undefined): MasterLevel {
  switch (typeof t === 'string' ? t.trim().toLowerCase() : '') {
    case 'enterprise':
    case 'tenant':
    case 'company':
      return 'enterprise'
    case 'region':
      return 'region'
    case 'security_domain':
    case 'security_area':
    case 'security_zone':
      return 'zone'
    default:
      return 'other'
  }
}

export const useMasterData = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.masterData(env),
    enabled,
    queryFn: ({ signal }) =>
      loadTreePages<MasterDataItem>((cursor) =>
        api.get(envApi(env, '/master-data'), { signal, query: { cursor, limit: 200 } }),
      ),
    select: (d) => itemsOf(d),
    staleTime: 60_000,
    retry: false,
  })

export interface RegionRule {
  id: string
  name: string
  priority: number
  enabled?: boolean
  cidrs?: string[]
  hostnamePatterns?: string[]
  labels?: Record<string, string>
  targetRegion?: string
  targetSecurityZone?: string
  targetTopologyNode?: string
  description?: string
  updatedBy?: string
  updatedAt?: string
}

export type ReclassifyItem = ReclassifyHostDiff
export type { ReclassifyReport }

export const useRegionRules = (env: string) =>
  useQuery({
    queryKey: assetKeys.regionRules(env),
    queryFn: () => api.get<{ items: RegionRule[] }>(envApi(env, '/region-rules')),
    select: (d) => itemsOf(d),
  })

export const saveRegionRule = (env: string, id: string | undefined, body: RegionRuleInput) =>
  id
    ? api.put<RegionRule>(envApi(env, `/region-rules/${enc(id)}`), body)
    : api.post<RegionRule>(envApi(env, '/region-rules'), body)

export const deleteRegionRule = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/region-rules/${enc(id)}`))

export const reclassify = (env: string, apply: boolean, hostIds: string[] = []) =>
  api.post<ReclassifyReport>(
    envApi(env, `/region-rules/reclassify/${apply ? 'apply' : 'preview'}`),
    { hostIds, includeManual: false },
  )
