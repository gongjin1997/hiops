// 执行节点（backend/internal/node）：hiops-agent 节点、连通检查、本地服务动作、主机接入。
import { useQuery } from '@tanstack/react-query'
import type {
  AgentBuild,
  AgentBuildList,
  AgentRuntimeReport,
  CatalogNode,
  CatalogNodeList,
  CatalogNodeCredential,
  NodeAgentMaintenance,
  NodeLifecycleOperationList,
  NodeLifecycleOperationRequest,
  NodeManagedFileList,
  NodeProvisionRequest,
  PeerProbePermitList,
  PeerProbePermitRequest,
  PeerProbeStatusView,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { api, apiUrl, enc, itemsOf } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { assetKeys } from './keys'

/** 执行节点。status 只有在线、离线、已登记未上报三种，停用看 disabledAt。 */
export type AgentNode = CatalogNode

export const useAgentNodes = (env: string, nodeId?: string, enabled = true) =>
  useQuery({
    queryKey: [...assetKeys.nodes(env), nodeId],
    queryFn: ({ signal }) =>
      api.get<CatalogNodeList>(envApi(env, '/nodes'), { signal, query: { nodeId } }),
    select: (d) => d.items.filter((n) => n.projectId === env),
    enabled,
    retry: false,
  })

/** 节点状态：已停用的节点后端也报 offline，这里按 disabledAt 区分。 */
export const agentStatus = (n: AgentNode): string => (n.disabledAt ? 'disabled' : n.status)

/** 签发新凭据，旧凭据随即失效。停用的节点也靠它重新启用。 */
export const rotateNode = (env: string, id: string) =>
  api.post<CatalogNodeCredential>(envApi(env, `/nodes/${enc(id)}/rotate`), {})

export const disableNode = (env: string, id: string) =>
  api.post<AgentNode>(envApi(env, `/nodes/${enc(id)}/offline`), {})

/** 节点脚本签名密钥轮换的结果（backend/internal/ops/script_signing_key.go 的 NodeScriptKeyRotationResult）。 */
export interface ScriptKeyRotation {
  nodeId: string
  keyVersion: number
  rotatedAt: string
}

/** 轮换节点的脚本签名密钥：新密钥由节点下次同步脚本登记时领取一次。接口不收请求体。 */
export const rotateScriptKey = (env: string, id: string) =>
  api.post<ScriptKeyRotation>(envApi(env, `/ops/scripts/nodes/${enc(id)}/rotate-key`))

/** 节点最近一次轮询时自报的版本、提交和协议；太久没轮询就不再给出。 */
export const useNodeRuntime = (env: string, node: string) =>
  useQuery({
    queryKey: assetKeys.nodeRuntime(env, node),
    queryFn: () => api.get<AgentRuntimeReport>(envApi(env, `/nodes/${enc(node)}/runtime`)),
  })

// ───────────── 执行节点：Agent 维护（backend/internal/node/enroll） ─────────────

export type { NodeAgentCandidateView, NodeAgentMaintenanceView } from '@/api/schema'
export type NodeMaintenanceAction = NodeProvisionRequest['action']

/** 可以装的版本和最近 20 次维护；有没结束的就跟着刷新。 */
export const useNodeMaintenance = (env: string, node: string) =>
  useQuery({
    queryKey: assetKeys.nodeMaintenance(env, node),
    queryFn: () => api.get<NodeAgentMaintenance>(envApi(env, `/nodes/${enc(node)}/provision`)),
    refetchInterval: (q) =>
      (q.state.data?.items ?? []).some((o) => nodeWorkPending(o.status)) ? 2000 : false,
  })

/** 卸载不能带版本，安装和升级带要装的版本。 */
export const maintainNode = (env: string, id: string, body: NodeProvisionRequest) =>
  api.post<{ id: string; status: string }>(envApi(env, `/nodes/${enc(id)}/provision`), body, {
    expectedStatus: 202,
  })

/** 平台装在这台节点上的文件；节点 5 分钟没上报就没有，接口回 404。 */
export const useManagedNodeFiles = (env: string, node: string) =>
  useQuery({
    queryKey: assetKeys.managedFiles(env, node),
    queryFn: async () => {
      try {
        const list = await api.get<NodeManagedFileList>(
          envApi(env, `/nodes/${enc(node)}/managed-files`),
        )
        return { reported: true, files: list.managedFiles }
      } catch (error) {
        if (isApiError(error) && error.status === 404) return { reported: false, files: [] }
        throw error
      }
    },
  })

// ───────────── 执行节点：节点间连通检查（backend/internal/node/peerprobe） ─────────────

export type { PeerProbePermitItem, PeerProbePermitList, PeerProbeStatusView } from '@/api/schema'

/** 节点还没做完的活（连通检查、本地服务动作）：排队等节点领取、节点执行中。 */
export const nodeWorkPending = (status?: string) => status === 'queued' || status === 'leased'

export const usePeerPermits = (env: string, node: string | undefined) =>
  useQuery({
    queryKey: assetKeys.peerPermits(env, node ?? ''),
    queryFn: () =>
      api.get<PeerProbePermitList>(envApi(env, `/nodes/${enc(node ?? '')}/peer-permits`)),
    enabled: !!node,
  })

export const grantPeerPermit = (env: string, node: string, body: PeerProbePermitRequest) =>
  api.put<unknown>(envApi(env, `/nodes/${enc(node)}/peer-permits`), body)

export const revokePeerPermit = (env: string, node: string, body: PeerProbePermitRequest) =>
  api.delete<unknown>(envApi(env, `/nodes/${enc(node)}/peer-permits`), { body })

export const startPeerProbe = (env: string, node: string, body: PeerProbePermitRequest) =>
  api.post<PeerProbeStatusView>(envApi(env, `/nodes/${enc(node)}/peer-probes`), body, {
    expectedStatus: 202,
  })

/** 读一次探测，没结束时每秒再读；服务端把排队超过 30 秒或租约过期的报为超时，轮询自然停下。 */
export const usePeerProbe = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: assetKeys.peerProbe(env, id ?? ''),
    queryFn: () => api.get<PeerProbeStatusView>(envApi(env, `/peer-probes/${enc(id ?? '')}`)),
    enabled: !!id,
    refetchInterval: (q) => (nodeWorkPending(q.state.data?.status) ? 1000 : false),
  })

// ───────────── 执行节点：本地服务（backend/internal/node/node_lifecycle.go） ─────────────

export type { NodeLifecycleOperationList, NodeLifecycleOperationView } from '@/api/schema'
export type NodeServiceAction = NodeLifecycleOperationRequest['action']

/** 节点最近 20 次本地服务动作；有没结束的动作时每秒再读，节点回执后自然停下。 */
export const useNodeLifecycle = (env: string, node: string | undefined) =>
  useQuery({
    queryKey: assetKeys.nodeLifecycle(env, node ?? ''),
    queryFn: () =>
      api.get<NodeLifecycleOperationList>(envApi(env, `/nodes/${enc(node ?? '')}/lifecycle`)),
    enabled: !!node,
    refetchInterval: (q) =>
      (q.state.data?.items ?? []).some((o) => nodeWorkPending(o.status)) ? 1000 : false,
  })

export const submitNodeLifecycle = (env: string, node: string, action: NodeServiceAction) =>
  api.post<{ id: string }>(
    envApi(env, '/node-lifecycle'),
    { nodeId: node, action } satisfies NodeLifecycleOperationRequest,
    { expectedStatus: 202 },
  )

// ───────────── 主机接入 ─────────────

export interface Enrollment {
  id: string
  nodeId: string
  name: string
  address: string
  status: 'issued' | 'claimed' | 'online' | 'revoked' | 'expired' | string
  expiresAt: string
  /** 只在签发时返回一次 */
  token?: string
}

export const useEnrollments = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.enrollments(env),
    queryFn: () =>
      api.get<{ items: Enrollment[] } | Enrollment[]>(envApi(env, '/node-enrollments')),
    select: (d) => itemsOf(d),
    enabled,
    refetchInterval: 5_000,
  })

export const issueEnrollment = (
  env: string,
  body: {
    name: string
    address: string
    arch?: AgentArch
    nodeId?: string
    replaceCredential?: boolean
  },
) => api.post<Enrollment>(envApi(env, '/node-enrollments'), body)

export const revokeEnrollment = (env: string, id: string) =>
  api.post<Enrollment>(envApi(env, `/node-enrollments/${enc(id)}/revoke`), {})

export type AgentArch = AgentBuild['arch']

/** 平台能下载到的 hiops-agent，每种 CPU 架构一份。 */
export const useAgentBuilds = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.agentBuilds(env),
    queryFn: () => api.get<AgentBuildList>(envApi(env, '/node-enrollments/agent/builds')),
    select: (d) => d.items,
    enabled,
    retry: false,
  })

/** hiops-agent 的下载地址（需要登录会话，浏览器直接下载）。 */
export const agentDownloadUrl = (env: string, arch: AgentArch) =>
  apiUrl(envApi(env, `/node-enrollments/agent?arch=${arch}`))
