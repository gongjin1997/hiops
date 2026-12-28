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
export type HostPlaces = Omit<AssignHostsRequest, 'hosts'>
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

// 保留确认时的修订，任一主机改变就取消整批。
const revisions = (rows: Host[]) => rows.map(({ id, revision }) => ({ id, revision }))
export const assignHosts = (env: string, hosts: Host[], to: HostPlaces) =>
  api.post<HostBatchResult>(envApi(env, '/hosts/batch-assign'), {
    hosts: revisions(hosts),
    ...to,
  } satisfies AssignHostsRequest)

export const setHostsLifecycle = (
  env: string,
  hosts: Host[],
  status: HostLifecycle,
  reason: string,
) =>
  api.post<HostBatchResult>(envApi(env, '/hosts/batch-lifecycle'), {
    hosts: revisions(hosts),
    status,
    reason,
  } satisfies HostsLifecycleRequest)

export const deleteHosts = (env: string, hosts: Host[]) =>
  api.post<HostBatchResult>(envApi(env, '/hosts/batch-delete'), {
    hosts: revisions(hosts),
  } satisfies HostsRequest)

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
