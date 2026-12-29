// 进程、动态分组、资产模型（backend/internal/cmdb/definition）。动态分组的列表在 lib/query/hosts。
import { skipToken, useQuery } from '@tanstack/react-query'
import type {
  CMDBDynamicGroupInput,
  CMDBGroupMembers,
  CMDBDynamicGroupPreviewRequest,
  CMDBGroupCondition,
  CMDBModel,
  CMDBModelList,
  CMDBProcess,
  CMDBProcessHost,
  CMDBProcessInput,
  CMDBProcessList,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import type { DynamicGroup } from '@/lib/query/hosts'
import { api, enc, type Query } from '@/lib/request/client'
import { assetKeys } from './keys'

export type ProcessDef = CMDBProcess
export type ProcessHost = CMDBProcessHost
export type ProcessInput = Required<CMDBProcessInput>

export const useProcesses = (env: string, query: Query) =>
  useQuery({
    queryKey: [...assetKeys.processes(env), query],
    queryFn: ({ signal }) =>
      api.get<CMDBProcessList>(envApi(env, '/cmdb/processes'), { query, signal }),
  })

export const saveProcess = (env: string, id: string | undefined, body: ProcessInput) =>
  id
    ? api.put<ProcessDef>(envApi(env, `/cmdb/processes/${enc(id)}`), body)
    : api.post<ProcessDef>(envApi(env, '/cmdb/processes'), body)

export const deleteProcess = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/cmdb/processes/${enc(id)}`))

export { type DynamicGroup, useDynamicGroups } from '@/lib/query/hosts'
export type GroupCondition = CMDBGroupCondition
export type DynamicGroupInput = Required<CMDBDynamicGroupInput>

export const saveDynamicGroup = (env: string, id: string | undefined, body: DynamicGroupInput) =>
  id
    ? api.put<DynamicGroup>(envApi(env, `/cmdb/dynamic-groups/${enc(id)}`), body)
    : api.post<DynamicGroup>(envApi(env, '/cmdb/dynamic-groups'), body)

export const deleteDynamicGroup = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/cmdb/dynamic-groups/${enc(id)}`))

/** 还没保存的条件命中哪些主机。由服务端算，和保存以后的结果是同一套规则。 */
export const useGroupPreview = (env: string, conditions: GroupCondition[] | null) =>
  useQuery({
    queryKey: [...assetKeys.all(env), 'group-preview', conditions],
    queryFn:
      conditions === null
        ? skipToken
        : async ({ signal }) =>
            (
              await api.post<CMDBGroupMembers>(
                envApi(env, '/cmdb/dynamic-groups/preview'),
                { conditions } satisfies CMDBDynamicGroupPreviewRequest,
                { signal },
              )
            ).items,
    retry: false,
    gcTime: 0,
  })

export type AssetModel = CMDBModel

export const useModels = (env: string) =>
  useQuery({
    queryKey: assetKeys.models(env),
    queryFn: async ({ signal }) =>
      (await api.get<CMDBModelList>(envApi(env, '/cmdb/models'), { signal })).items,
  })
