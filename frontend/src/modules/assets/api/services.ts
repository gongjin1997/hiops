// 主机上装的服务（backend/internal/node/installed_services.go）和涉及这台主机的执行记录。
import { useQuery } from '@tanstack/react-query'
import type {
  ExecutionRecordPage,
  InstalledService,
  InstalledServiceList,
  NodeInstalledServiceOperationRequest,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { api, enc, itemsOf } from '@/lib/request/client'
import { assetKeys } from './keys'
import { nodeWorkPending } from './nodes'

export type { InstalledService }
export type ServiceAction = NodeInstalledServiceOperationRequest['action']

export const useHostServices = (env: string, nodeId?: string) =>
  useQuery({
    queryKey: assetKeys.hostServices(env, nodeId),
    queryFn: ({ signal }) =>
      api.get<InstalledServiceList>(envApi(env, '/host-services'), { query: { nodeId }, signal }),
    select: (d) => d.items,
    enabled: !!nodeId,
    retry: false,
    refetchInterval: (q) =>
      q.state.data?.items.some((s) => nodeWorkPending(s.lastOperation?.status)) ? 3_000 : false,
  })

export const submitServiceOperation = (env: string, s: InstalledService, action: ServiceAction) =>
  api.post<{ id: string }>(
    envApi(env, `/host-services/${enc(s.nodeId)}/operations`),
    {
      application: s.application,
      releaseId: s.releaseId,
      taskId: s.taskId,
      action,
    } satisfies NodeInstalledServiceOperationRequest,
    { idempotent: true },
  )

// ───────────── 执行记录（主机详情的“执行记录”页签） ─────────────

/** 在这台主机上执行过的记录，host 是主机编号。 */
export const useHostRuns = (env: string, host: string, enabled: boolean) =>
  useQuery({
    queryKey: assetKeys.hostRuns(env, host),
    queryFn: () =>
      api.get<ExecutionRecordPage>(envApi(env, '/executions'), {
        query: { host, limit: 20 },
      }),
    select: (d) => itemsOf(d),
    enabled,
    retry: false,
  })
