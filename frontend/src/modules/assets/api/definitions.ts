// 进程、动态分组、资产模型（backend/internal/cmdb/definition）。
import { useQuery } from '@tanstack/react-query'
import type {
  CMDBDynamicGroupPreview,
  CMDBDynamicGroupPreviewRequest,
  CMDBDynamicGroupRequest,
  CMDBDynamicGroupResult,
  CMDBGroupCondition,
  CMDBModelItem,
  CMDBModelList,
  CMDBModelResult,
  CMDBProcessHost,
  CMDBProcessRequest,
  CMDBProcessResult,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { groupListQuery } from '@/lib/query/hosts'
import { api, enc, itemsOf } from '@/lib/request/client'
import { assetKeys } from './keys'

export type ProcessDef = CMDBProcessResult
export type ProcessHost = CMDBProcessHost
export type ProcessInput = Required<Omit<CMDBProcessRequest, 'hostNames'>>

export const useProcesses = (env: string) =>
  useQuery({
    queryKey: assetKeys.processes(env),
    queryFn: () => api.get<{ items: ProcessDef[] }>(envApi(env, '/cmdb/processes')),
    select: (d) => itemsOf(d),
  })

export const saveProcess = (env: string, id: string | undefined, body: ProcessInput) =>
  id
    ? api.put<ProcessDef>(envApi(env, `/cmdb/processes/${enc(id)}`), body)
    : api.post<ProcessDef>(envApi(env, '/cmdb/processes'), body)

export const deleteProcess = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/cmdb/processes/${enc(id)}`))

export type DynamicGroup = CMDBDynamicGroupResult
export type GroupCondition = CMDBGroupCondition
export type DynamicGroupInput = Required<
  Pick<CMDBDynamicGroupRequest, 'name' | 'description' | 'conditions'>
>

export const useDynamicGroups = (env: string, enabled = true) =>
  useQuery({ ...groupListQuery(env), select: (d) => itemsOf(d), enabled })

export const saveDynamicGroup = (env: string, id: string | undefined, body: DynamicGroupInput) =>
  id
    ? api.put<DynamicGroup>(envApi(env, `/cmdb/dynamic-groups/${enc(id)}`), body)
    : api.post<DynamicGroup>(envApi(env, '/cmdb/dynamic-groups'), body)

export const deleteDynamicGroup = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/cmdb/dynamic-groups/${enc(id)}`))

/** 还没保存的条件命中哪些主机。由服务端算，和保存以后的结果是同一套规则。 */
export const useGroupPreview = (env: string, conditions: GroupCondition[] | null) =>
  useQuery({
    enabled: !!conditions,
    queryKey: [...assetKeys.all(env), 'group-preview', conditions],
    queryFn: ({ signal }) =>
      api.post<CMDBDynamicGroupPreview>(
        envApi(env, '/cmdb/dynamic-groups/preview'),
        { conditions: conditions ?? [] } satisfies CMDBDynamicGroupPreviewRequest,
        { signal },
      ),
    retry: false,
    placeholderData: (previous) => previous,
  })

export type AssetModel = CMDBModelItem
export type AssetModelInput = { code: string; name: string; groupName: string; description: string }

/** 模型一页最多 200 个，全部读完再给页面。 */
async function allModels(env: string, signal: AbortSignal) {
  const items: AssetModel[] = []
  for (let page = 1; ; page++) {
    const d = await api.get<CMDBModelList>(envApi(env, '/cmdb/models'), {
      signal,
      query: { page, pageSize: 200 },
    })
    const rows = itemsOf(d as { items: AssetModel[] })
    items.push(...rows)
    if (!rows.length || items.length >= d.total) return items
  }
}

export const useModels = (env: string) =>
  useQuery({
    queryKey: assetKeys.models(env),
    queryFn: ({ signal }) => allModels(env, signal),
  })

export const saveModel = (env: string, id: string | undefined, body: AssetModelInput) =>
  id
    ? api.put<CMDBModelResult>(envApi(env, `/cmdb/models/${enc(id)}`), body)
    : api.post<CMDBModelResult>(envApi(env, '/cmdb/models'), body)

export const deleteModel = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/cmdb/models/${enc(id)}`))
