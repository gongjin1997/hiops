// Salt 通道（internal/node/saltapi）：主控、Minion 归属、受管文件、巡检。
import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api, itemsOf, request } from '@/lib/request/client'
import { assetKeys } from './keys'

export interface SaltMaster {
  id: number
  endpoint: string
  address: string
  username: string
  hasPassword: boolean
  status: string
  running: string
  revision: number
  createdAt: string
  updatedAt: string
}

export interface SaltBinding {
  assetId: string
  hostName: string
  hostIp: string
  masterId: number
  masterIp: string
  minionId: string
  bindingVersion: string
  updatedAt: string
}

export interface SaltFileRule {
  assetId: string
  source: string
  destination: string
  sha256: string
  bindingVersion: string
  masterRevision: number
  ruleVersion: string
}

export const useSaltMasters = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.saltMasters(env),
    queryFn: ({ signal }) =>
      api.get<{ items: SaltMaster[] }>(envApi(env, '/salt/masters'), { signal }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  })

export const createSaltMaster = (
  env: string,
  body: { endpoint: string; address: string; username: string; password: string },
) => api.post<SaltMaster>(envApi(env, '/salt/masters'), body)

export const deleteSaltMaster = (env: string, id: number) =>
  api.delete<unknown>(envApi(env, `/salt/masters/${id}`))

export const useSaltBindings = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.saltBindings(env),
    queryFn: ({ signal }) =>
      api.get<{ items: SaltBinding[] }>(envApi(env, '/salt/bindings'), { signal }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  })

export const saveSaltBinding = (
  env: string,
  body: { assetId: string; hostName: string; hostIp: string; masterId: number; minionId: string },
) => api.put<unknown>(envApi(env, '/salt/bindings'), body)

export const deleteSaltBinding = (env: string, assetId: string) =>
  api.delete<unknown>(envApi(env, '/salt/bindings'), { query: { assetId } })

export const useSaltFiles = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.saltFiles(env),
    queryFn: ({ signal }) =>
      api.get<{ items: SaltFileRule[] }>(envApi(env, '/salt/managed-files'), { signal }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  })

export const saveSaltFile = (
  env: string,
  body: { assetId: string; source: string; destination: string; sha256: string },
) => api.put<unknown>(envApi(env, '/salt/managed-files'), body)

export const deleteSaltFile = (env: string, assetId: string, ruleVersion: string) =>
  api.delete<unknown>(envApi(env, '/salt/managed-files'), { query: { assetId, ruleVersion } })

/** 巡检（只读）：Go Agent 节点的心跳和 Salt 主控的登记状态。 */
export interface InspectReport {
  envId: string
  nodeTotal?: number
  onlineTotal?: number
  masterTotal?: number
  nextCursor?: string
  totalNodes: number
  onlineNodes: number
  saltMasters: number
  saltBindings: number
  managedFiles: number
  inspectedAt: string
  nodeFindings: {
    nodeId: string
    name: string
    address: string
    targetEnvironment: string
    status: string
    detail: string
  }[]
  masterFindings: {
    id: number
    endpoint: string
    address: string
    status: string
    running: string
    detail?: string
  }[]
}

export const runInspection = (
  env: string,
  signal: AbortSignal,
  current: () => boolean,
  cursor?: string,
) =>
  request<InspectReport>('POST', envApi(env, '/salt/inspect'), {
    body: cursor ? { cursor } : {},
    expectedStatus: 200,
    signal,
    get skipAuthRedirect() {
      return !current()
    },
  })
