// 主机资产（backend/internal/cmdb/host）：单台、使用登记、批量改动、变更历史。主机列表在 lib/query/hosts。
import { useQuery, queryOptions } from '@tanstack/react-query'
import type {
  AssignHostsRequest,
  CreateHostRequest,
  HistoryEntry,
  HistoryList,
  HostBatchResult,
  HostsLifecycleRequest,
  HostsRequest,
  HostUse,
  HostUseList,
  UpdateHostRequest,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import type { Host } from '@/lib/query/hosts'
import { api, enc } from '@/lib/request/client'
import { assetKeys } from './keys'

export { type Host, useHosts } from '@/lib/query/hosts'
export type HostInput = CreateHostRequest
export type HostPatch = Omit<UpdateHostRequest, 'revision'>
export type HostPlaces = Omit<AssignHostsRequest, 'ids'>
export type HostLifecycle = HostsLifecycleRequest['status']
export type { HistoryEntry, HostUse }

/** 批量接口一次最多这么多台（服务端同样限制）。 */
export const HOST_BATCH_MAX = 100

const at = (env: string, id: string, rest = '') => envApi(env, `/hosts/${enc(id)}${rest}`)

export const hostQuery = (env: string, id: string) =>
  queryOptions({
    queryKey: assetKeys.host(env, id),
    queryFn: ({ signal }) => api.get<Host>(at(env, id), { signal }),
  })
export const useHost = (env: string, id: string) => useQuery(hostQuery(env, id))

export const createHost = (env: string, body: HostInput) =>
  api.post<Host>(envApi(env, '/hosts'), body)

/** 只传改了的字段；空串是清空。修订过期时服务端返回冲突。 */
export const updateHost = (env: string, host: Host, patch: HostPatch) =>
  api.put<Host>(at(env, host.id), {
    ...patch,
    revision: host.revision,
  } satisfies UpdateHostRequest)

// 三个批量接口都是整批成功或整批不动；有一台不行时返回 409，写明是哪台、为什么。
export const assignHosts = (env: string, ids: string[], to: HostPlaces) =>
  api.post<HostBatchResult>(envApi(env, '/hosts/batch-assign'), {
    ids,
    ...to,
  } satisfies AssignHostsRequest)

export const setHostsLifecycle = (
  env: string,
  ids: string[],
  status: HostLifecycle,
  reason: string,
) =>
  api.post<HostBatchResult>(envApi(env, '/hosts/batch-lifecycle'), {
    ids,
    status,
    reason,
  } satisfies HostsLifecycleRequest)

export const deleteHosts = (env: string, ids: string[]) =>
  api.post<HostBatchResult>(envApi(env, '/hosts/batch-delete'), { ids } satisfies HostsRequest)

export const useHostUses = (env: string, id: string) =>
  useQuery({
    queryKey: assetKeys.hostUses(env, id),
    queryFn: async ({ signal }) =>
      (await api.get<HostUseList>(at(env, id, '/uses'), { signal })).items,
  })

export const startHostUse = (env: string, id: string, purpose: string) =>
  api.post<HostUse>(at(env, id, '/uses'), { purpose })

export const returnHostUse = (env: string, id: string, use: string, note: string) =>
  api.post<HostUse>(at(env, id, `/uses/${enc(use)}/return`), { note })

/** 变更历史来自审计，新的在前。 */
export const useHostHistory = (env: string, id: string) =>
  useQuery({
    queryKey: assetKeys.history(env, id),
    queryFn: async ({ signal }) =>
      (await api.get<HistoryList>(at(env, id, '/history'), { signal })).items,
  })
