// 主机上装的服务（backend/internal/node/installed_services.go）和涉及这台主机的执行记录。
import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api, enc, itemsOf } from '@/lib/request/client'
import { assetKeys } from './keys'

export interface InstalledService {
  nodeId: string
  nodeName: string
  application: string
  environment: string
  releaseId: string
  taskId: string
  packageFormat: string
  version: string
  lastOperation?: ServiceOperation
}

export type ServiceAction = 'start' | 'stop' | 'restart' | 'status'

export interface ServiceOperation {
  id: string
  nodeId: string
  application: string
  releaseId: string
  taskId: string
  action: string
  status: string
  state: string
  health: string
  reason: string
  createdAt: string
  finishedAt?: string | null
}

export const useHostServices = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.hostServices(env),
    queryFn: () => api.get<{ items: InstalledService[] }>(envApi(env, '/host-services')),
    select: (d) => itemsOf(d),
    enabled,
    retry: false,
    // 有操作在等节点领取或执行时跟着刷新，做完就停
    refetchInterval: (q) =>
      itemsOf(q.state.data).some((s) =>
        ['queued', 'leased'].includes(s.lastOperation?.status ?? ''),
      )
        ? 3_000
        : false,
  })

export const submitServiceOperation = (env: string, s: InstalledService, action: ServiceAction) =>
  api.post<{ id: string }>(
    envApi(env, `/host-services/${enc(s.nodeId)}/operations`),
    { application: s.application, releaseId: s.releaseId, taskId: s.taskId, action },
    { idempotent: true },
  )

// ───────────── 执行记录（主机详情的“执行记录”页签） ─────────────

export interface ExecutionRecord {
  id: string
  type: string
  typeLabel: string
  name: string
  object: string
  status: string
  rawStatus: string
  actor: string
  summary?: string
  detailPath: string
  startedAt: string
  finishedAt?: string | null
}

/** 在这台主机上执行过的记录，host 是主机编号。 */
export const useHostRuns = (env: string, host: string, enabled: boolean) =>
  useQuery({
    queryKey: assetKeys.hostRuns(env, host),
    queryFn: () =>
      api.get<{ items: ExecutionRecord[]; total: number }>(envApi(env, '/executions'), {
        query: { host, limit: 20 },
      }),
    select: (d) => itemsOf(d),
    enabled,
    retry: false,
  })
