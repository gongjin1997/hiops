// 业务拓扑、区域规则（backend/internal/cmdb/topology、region）。
import { useQuery } from '@tanstack/react-query'
import type {
  CMDBTopologyNode,
  CMDBTopologyNodeInput,
  CMDBTopologyNodeList,
  CMDBTopologyNodeUpdate,
  ReclassifyReport,
  ReclassifyRequest,
  RegionRule,
  RegionRuleInput,
  RegionRuleList,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { assetKeys } from './keys'

export type TopologyNode = CMDBTopologyNode
export type TopologyNodeInput = Required<CMDBTopologyNodeInput>
export type { RegionRule }

/** 整棵树一次读完。 */
export const useTopology = (env: string) =>
  useQuery({
    queryKey: assetKeys.topology(env),
    queryFn: async ({ signal }) =>
      (await api.get<CMDBTopologyNodeList>(envApi(env, '/cmdb/topology'), { signal })).items,
    staleTime: 60_000,
  })

export const saveTopologyNode = (
  env: string,
  record: TopologyNode | undefined,
  body: TopologyNodeInput,
) =>
  record
    ? api.put<TopologyNode>(envApi(env, `/cmdb/topology/${enc(record.id)}`), {
        ...body,
        expectedUpdatedAt: record.updatedAt,
      } satisfies CMDBTopologyNodeUpdate)
    : api.post<TopologyNode>(envApi(env, '/cmdb/topology'), body)

/** 还有下级、主机、规则或分组用着时服务端返回 409，写明是哪些。 */
export const deleteTopologyNode = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/cmdb/topology/${enc(id)}`))

export const useRegionRules = (env: string) =>
  useQuery({
    queryKey: assetKeys.regionRules(env),
    queryFn: async ({ signal }) =>
      (await api.get<RegionRuleList>(envApi(env, '/region-rules'), { signal })).items,
  })

export const saveRegionRule = (env: string, id: string | undefined, body: RegionRuleInput) =>
  id
    ? api.put<RegionRule>(envApi(env, `/region-rules/${enc(id)}`), body)
    : api.post<RegionRule>(envApi(env, '/region-rules'), body)

export const deleteRegionRule = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/region-rules/${enc(id)}`))

export const reclassify = (env: string, previewId?: string) =>
  previewId === undefined
    ? api.post<ReclassifyReport>(envApi(env, '/region-rules/reclassify/preview'), {})
    : api.post<ReclassifyReport>(envApi(env, '/region-rules/reclassify/apply'), {
        previewId,
      } satisfies ReclassifyRequest)
