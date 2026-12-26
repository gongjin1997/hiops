// 节点心跳的一次快照，服务端按节点名称分页。
import { envApi } from '@/lib/env'
import { request } from '@/lib/request/client'

export interface InspectReport {
  envId: string
  inspectedAt: string
  nodeTotal: number
  onlineTotal: number
  nextCursor?: string
  totalNodes: number
  onlineNodes: number
  nodeFindings: {
    nodeId: string
    name: string
    address: string
    targetEnvironment: string
    status: string
    detail: string
  }[]
}

export const runInspection = (
  env: string,
  signal: AbortSignal,
  current: () => boolean,
  cursor?: string,
) =>
  request<InspectReport>('POST', envApi(env, '/nodes/inspect'), {
    body: cursor ? { cursor } : {},
    expectedStatus: 200,
    signal,
    get skipAuthRedirect() {
      return !current()
    },
  })
