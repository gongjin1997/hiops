// 主机资产（internal/cmdb/host）：列表、单台、登记使用、批量改动、修改历史。
import { useQuery } from '@tanstack/react-query'
import type {
  AssignHostsRequest,
  CreateHostRequest,
  DeleteHostsRequest,
  DeleteHostsResult,
  HostAssetView,
  HostBatchResult,
  HostReqView,
  HostsLifecycleRequest,
  InventoryHistoryEntry,
  UpdateHostRequest,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { hostListQuery } from '@/lib/query/hosts'
import { api, enc, itemsOf } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { assetKeys } from './keys'

export type Host = HostAssetView
export type HostInput = CreateHostRequest
export type HostPatch = Omit<UpdateHostRequest, 'revision'>
export type HostAssignment = Omit<AssignHostsRequest, 'ids'>
export type HostLifecycle = HostsLifecycleRequest['status']
export type HostRequest = HostReqView
export type HistoryEntry = InventoryHistoryEntry

/** 批量接口一次最多这么多台（服务端同样限制）。 */
export const HOST_BATCH_MAX = 100

export const useHosts = (env: string, enabled = true) =>
  useQuery({
    ...hostListQuery<Host>(env),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  })

export const useHost = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: assetKeys.host(env, id ?? ''),
    queryFn: () => api.get<Host>(envApi(env, `/hosts/${enc(id ?? '')}`)),
    enabled: !!id,
  })

export const createHost = (env: string, body: HostInput) =>
  api.post<Host>(envApi(env, '/hosts'), body)

/** 只传改了的字段；空串是清空。修订过期时服务端返回冲突。 */
export const updateHost = (env: string, host: Host, patch: HostPatch) =>
  api.put<Host>(envApi(env, `/hosts/${enc(host.id)}`), {
    ...patch,
    revision: host.revision,
  } satisfies UpdateHostRequest)

export const setHostLifecycle = (
  env: string,
  id: string,
  status: string,
  reason: string,
  revision: number,
) => api.put<Host>(envApi(env, `/hosts/${enc(id)}/lifecycle`), { status, reason, revision })

// 三个批量接口都是整批成功或整批不动；有一台不行时返回 409，写明是哪台、为什么。
export const assignHosts = (env: string, ids: string[], to: HostAssignment) =>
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
  api.post<DeleteHostsResult>(envApi(env, '/hosts/batch-delete'), {
    ids,
  } satisfies DeleteHostsRequest)

export const useHostRequests = (env: string, id: string) =>
  useQuery({
    queryKey: assetKeys.hostRequests(env, id),
    queryFn: () => api.get<{ items: HostRequest[] }>(envApi(env, `/hosts/${enc(id)}/requests`)),
    select: (d) => itemsOf(d),
  })

export const registerHostUse = (env: string, id: string, purpose: string) =>
  api.post<HostRequest>(
    envApi(env, `/hosts/${enc(id)}/requests`),
    { purpose, reason: purpose },
    { idempotent: true },
  )

/** 归还登记；历史上还没处理的登记也走这里，效果是撤回。 */
export const closeHostUse = (env: string, hostId: string, req: HostRequest, reason: string) =>
  api.post<HostRequest>(
    envApi(env, `/hosts/${enc(hostId)}/requests/${enc(req.id)}/return`),
    { reason },
    { idempotent: true },
  )

/** 修改历史来自审计，没有历史时服务端返回 404，当作空列表。 */
export const useObjectHistory = (env: string, id: string) =>
  useQuery({
    queryKey: assetKeys.history(env, id),
    queryFn: async () => {
      try {
        return await api.get<HistoryEntry[]>(envApi(env, `/inventory/${enc(id)}/history`))
      } catch (e) {
        if (isApiError(e) && e.status === 404) return []
        throw e
      }
    },
  })
