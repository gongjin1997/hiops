// 资产管理分组的接口（只调用 /api/v1；类型对照 Go 处理函数手写，OpenAPI 里没有结构）。
// 主机资产 internal/cmdb/host/lifecycle.go；业务拓扑、进程、动态分组、资产模型 internal/cmdb/catalog/api_v1.go；
// 区域规则 internal/cmdb/catalog/region_rules.go；基础数据 internal/configcenter/api_v1.go；
// Go Agent 节点 internal/release/catalog.go；接入凭证 internal/node/enroll；Salt internal/node/saltapi；
// 已安装服务 internal/node/installed_services.go；本地服务与 Agent 维护 internal/node/node_lifecycle.go、enroll/agent_install.go。
import { useQuery } from "@tanstack/react-query";
import type {
  DeleteHostsRequest, DeleteHostsResult,
  NodeLifecycleOperationList, NodeLifecycleOperationRequest, PeerProbePermitList, PeerProbePermitRequest, PeerProbeStatusView,
} from "@/api/schema";
import { api, apiUrl, enc, itemsOf, newIdempotencyKey, request } from "@/lib/request/client";
import { envApi } from "@/lib/env";
import { loadTreePages } from "./treePages";
import { isApiError } from "@/lib/request/errors";

// ───────────── 主机资产 ─────────────

export type HostLifecycle = "planned" | "active" | "maintenance" | "retired";
export type HostChannel = "agent" | "salt" | "none";

/** 资源申请（approval_resource_requests）：2026-12-11 起改为“登记使用、归还”（D24）。 */
export interface HostRequest {
  id: string;
  assetId: string;
  assetName: string;
  requester: string;
  requesterName: string;
  purpose: string;
  state: "requested" | "assigned" | "rejected" | "returned" | "withdrawn" | string;
  revision: number;
  reason: string;
  createdAt: string;
  updatedAt: string;
}

export interface Host {
  id: string;
  hostName: string;
  address: string;
  lifecycleStatus: HostLifecycle | string;
  retiredAt?: string;
  retireReason?: string;
  revision: number;
  channelType: HostChannel | string;
  goNodeId?: string;
  goNodeEnvironment?: string;
  goNodeOnline: boolean;
  saltMasterId?: number;
  saltMinionId?: string;
  enterpriseId?: string;
  regionId?: string;
  regionCode?: string;
  regionName?: string;
  securityZoneId?: string;
  securityZoneName?: string;
  businessGroup?: string;
  topologyNode?: string;
  osInfo?: string;
  arch?: string;
  cpu?: number;
  memoryBytes?: number;
  nativeAssetId?: string;
  activeRequest?: HostRequest;
  /** 字段来源：采集、手工、规则（键是字段名） */
  fieldSources?: Record<string, unknown>;
}

export interface HostInput {
  hostName: string;
  address: string;
  lifecycleStatus?: string;
  regionId?: string;
  securityZoneId?: string;
  businessGroup?: string;
  description?: string;
}

export interface HistoryEntry {
  seq: number;
  action: string;
  reason: string;
  revision: number;
  at: string;
  actor: string;
}

export const assetKeys = {
  hosts: (env: string) => [env, "assets", "hosts"] as const,
  host: (env: string, id: string) => [env, "assets", "hosts", id] as const,
  hostRequests: (env: string, id: string) => [env, "assets", "hosts", id, "requests"] as const,
  history: (env: string, id: string) => [env, "assets", "history", id] as const,
  topology: (env: string) => [env, "assets", "topology"] as const,
  masterData: (env: string) => [env, "assets", "master-data"] as const,
  regionRules: (env: string) => [env, "assets", "region-rules"] as const,
  processes: (env: string) => [env, "assets", "processes"] as const,
  groups: (env: string) => [env, "assets", "dynamic-groups"] as const,
  models: (env: string) => [env, "assets", "models"] as const,
  nodes: (env: string) => [env, "assets", "nodes"] as const,
  enrollments: (env: string) => [env, "assets", "enrollments"] as const,
  incidents: (env: string) => [env, "assets", "incidents"] as const,
  saltMasters: (env: string) => [env, "assets", "salt", "masters"] as const,
  saltBindings: (env: string) => [env, "assets", "salt", "bindings"] as const,
  saltFiles: (env: string) => [env, "assets", "salt", "files"] as const,
  hostServices: (env: string) => [env, "assets", "host-services"] as const,
  serviceOps: (env: string, node: string, app: string) => [env, "assets", "host-services", node, app] as const,
  managedFiles: (env: string, node: string) => [env, "assets", "nodes", node, "managed-files"] as const,
  peerPermits: (env: string, node: string) => [env, "assets", "nodes", node, "peer-permits"] as const,
  peerProbe: (env: string, id: string) => [env, "assets", "peer-probes", id] as const,
  nodeLifecycle: (env: string, node: string) => [env, "assets", "nodes", node, "lifecycle"] as const,
  executions: (env: string, object: string) => [env, "assets", "executions", object] as const,
};

export const useHosts = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.hosts(env),
    queryFn: ({ signal }) => api.get<{ items: Host[]; total: number }>(envApi(env, "/hosts"), { signal }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
    staleTime: 15_000,
  });

export const useHost = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: assetKeys.host(env, id ?? ""),
    queryFn: () => api.get<Host>(envApi(env, `/hosts/${enc(id ?? "")}`)),
    enabled: !!id,
  });

export const createHost = (env: string, body: HostInput) => api.post<Host>(envApi(env, "/hosts"), body);

export const setHostLifecycle = (env: string, id: string, status: string, reason: string) =>
  api.put<Host>(envApi(env, `/hosts/${enc(id)}/lifecycle`), { status, reason });

/** 批量删除（P6-09，标记删除，数据保留）：有一台不能删时整批都不删，原因写在 409 里。 */
export const deleteHosts = (env: string, ids: string[]) =>
  api.post<DeleteHostsResult>(envApi(env, "/hosts/batch-delete"), { ids } satisfies DeleteHostsRequest);

export const useHostRequests = (env: string, id: string) =>
  useQuery({
    queryKey: assetKeys.hostRequests(env, id),
    queryFn: () => api.get<{ items: HostRequest[] }>(envApi(env, `/hosts/${enc(id)}/requests`)),
    select: (d) => itemsOf(d),
  });

/** 登记使用：填写用途（D24 起直接生效；后端还在按申请处理时状态显示为待处理）。 */
export const registerHostUse = (env: string, id: string, purpose: string) =>
  api.post<HostRequest>(envApi(env, `/hosts/${enc(id)}/requests`), { purpose, reason: purpose }, { idempotencyKey: newIdempotencyKey() });

/** 归还（已生效登记走直接归还接口；历史待处理登记走撤回命令）。 */
export const closeHostUse = (env: string, hostId: string, req: HostRequest, reason: string) =>
  req.state === "requested"
    ? api.post<{ id: string }>(
        envApi(env, "/inventory/commands"),
        { action: "request.withdraw", id: req.id, revision: req.revision, reason },
        { idempotencyKey: newIdempotencyKey() },
      )
    : api.post<HostRequest>(
        envApi(env, `/hosts/${enc(hostId)}/requests/${enc(req.id)}/return`),
        { reason },
        { idempotencyKey: newIdempotencyKey() },
      );

/** 资产属性的修改历史（来自审计）；没有历史时服务端返回 404，这里当作空列表。 */
export const useObjectHistory = (env: string, id: string) =>
  useQuery({
    queryKey: assetKeys.history(env, id),
    queryFn: async () => {
      try {
        return await api.get<HistoryEntry[]>(envApi(env, `/inventory/${enc(id)}/history`));
      } catch (e) {
        if (isApiError(e) && e.status === 404) return [];
        throw e;
      }
    },
  });

// ───────────── 业务拓扑、基础数据、区域规则 ─────────────

export interface TopologyBranch {
  id?: string;
  instId?: string;
  appid?: string;
  child?: TopologyBranch[];
  name?: string;
  instName?: string;
  objName?: string;
  parentId?: string;
  level?: string;
  hostIds?: string[];
  description?: string;
}

export interface TopologyNode extends TopologyBranch { id: string; name: string }

export const useTopology = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.topology(env), enabled,
    queryFn: ({ signal }) => loadTreePages<TopologyNode>((cursor) =>
      api.get(envApi(env, "/cmdb/topology"), { signal, query: { cursor, limit: 200 } })),
    select: (d) => itemsOf(d),
    staleTime: 60_000,
  });

export const createTopologyNode = (env: string, body: {
  name: string; parentId?: string | null; level?: string | null; hostIds?: string[] | null; description?: string | null;
}) => api.post<unknown>(envApi(env, "/cmdb/topology"), body, { expectedStatus: 201, skipAuthRedirect: true });

export const renameTopologyNode = (env: string, id: string, body: { name: string; expectedName: string }) =>
  api.put<unknown>(envApi(env, `/cmdb/topology/${enc(id)}/name`), body, { expectedStatus: 200, skipAuthRedirect: true });

/** 删除业务拓扑节点：服务端在锁内核对子节点、旧版嵌套数据和主机、业务引用，有的话 409 说明原因。 */
export const deleteTopologyNode = (env: string, id: string) =>
  api.delete<{ deleted: boolean; id: string }>(envApi(env, `/cmdb/topology/${enc(id)}`));

/** 基础数据（企业、区域、安全域）：config_master_data 的 payload。 */
export interface MasterDataItem {
  id: string;
  appId?: string;
  sourceId?: string;
  sourceType?: string;
  sourceName?: string;
  sourceParentId?: string;
  parentId?: string;
  sourceObj?: { data?: unknown };
  code?: string;
  description?: string;
}

export type MasterLevel = "enterprise" | "region" | "zone" | "other";

export function masterLevel(t: string | undefined): MasterLevel {
  switch (typeof t === "string" ? t.trim().toLowerCase() : "") {
    case "enterprise":
    case "tenant":
    case "company":
      return "enterprise";
    case "region":
      return "region";
    case "security_domain":
    case "security_area":
    case "security_zone":
      return "zone";
    default:
      return "other";
  }
}

export const useMasterData = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.masterData(env), enabled,
    queryFn: ({ signal }) => loadTreePages<MasterDataItem>((cursor) =>
      api.get(envApi(env, "/master-data"), { signal, query: { cursor, limit: 200 } })),
    select: (d) => itemsOf(d),
    staleTime: 60_000,
    retry: false,
  });

export interface RegionRule {
  id: string;
  name: string;
  priority: number;
  enabled?: boolean;
  cidrs?: string[];
  hostnamePatterns?: string[];
  labels?: Record<string, string>;
  targetRegion?: string;
  targetSecurityZone?: string;
  targetTopologyNode?: string;
  description?: string;
  updatedBy?: string;
  updatedAt?: string;
}

export type RegionRuleInput = Pick<RegionRule, "name" | "priority" | "enabled" | "cidrs" | "hostnamePatterns" | "targetRegion" | "targetSecurityZone" | "targetTopologyNode" | "description">;

export interface ReclassifyItem {
  hostId: string;
  hostName: string;
  address: string;
  matchedRuleId?: string;
  matchedRuleName?: string;
  before: Record<string, string>;
  after: Record<string, string>;
  changedFields?: string[];
  skippedManualFields?: string[];
  willChange: boolean;
}

export interface ReclassifyReport {
  preview: boolean;
  totalHosts: number;
  matchedHosts: number;
  updatedHosts: number;
  items: ReclassifyItem[];
}

export const useRegionRules = (env: string) =>
  useQuery({
    queryKey: assetKeys.regionRules(env),
    queryFn: () => api.get<{ items: RegionRule[] }>(envApi(env, "/region-rules")),
    select: (d) => itemsOf(d),
  });

export const saveRegionRule = (env: string, id: string | undefined, body: RegionRuleInput) =>
  id ? api.put<RegionRule>(envApi(env, `/region-rules/${enc(id)}`), body) : api.post<RegionRule>(envApi(env, "/region-rules"), body);

export const deleteRegionRule = (env: string, id: string) => api.delete<unknown>(envApi(env, `/region-rules/${enc(id)}`));

export const reclassify = (env: string, apply: boolean, hostIds: string[] = []) =>
  api.post<ReclassifyReport>(envApi(env, `/region-rules/reclassify/${apply ? "apply" : "preview"}`), { hostIds, includeManual: false });

// ───────────── 进程、动态分组、资产模型 ─────────────

export interface ProcessDef {
  id: string;
  name: string;
  processName?: string;
  port?: number;
  workDir?: string;
  hostNames?: string[];
  updatedAt?: string;
  updatedBy?: string;
}

export type ProcessInput = { name: string; processName: string; port: number; workDir: string; hostNames: string[] };

export const useProcesses = (env: string) =>
  useQuery({
    queryKey: assetKeys.processes(env),
    queryFn: () => api.get<{ items: ProcessDef[] }>(envApi(env, "/cmdb/processes")),
    select: (d) => itemsOf(d),
  });

export const saveProcess = (env: string, id: string | undefined, body: ProcessInput) =>
  id ? api.put<ProcessDef>(envApi(env, `/cmdb/processes/${enc(id)}`), body) : api.post<ProcessDef>(envApi(env, "/cmdb/processes"), body);

export const deleteProcess = (env: string, id: string) => api.delete<unknown>(envApi(env, `/cmdb/processes/${enc(id)}`));

export interface DynamicGroup {
  id: string;
  name: string;
  matchField?: string;
  matchPattern?: string;
  description?: string;
  /** 服务端按 Go Agent 节点名称预览命中的主机 */
  matchedHosts?: string[];
}

export type DynamicGroupInput = { name: string; matchField: string; matchPattern: string; description: string };

export const useDynamicGroups = (env: string) =>
  useQuery({
    queryKey: assetKeys.groups(env),
    queryFn: () => api.get<{ items: DynamicGroup[] }>(envApi(env, "/cmdb/dynamic-groups")),
    select: (d) => itemsOf(d),
  });

export const saveDynamicGroup = (env: string, id: string | undefined, body: DynamicGroupInput) =>
  id ? api.put<DynamicGroup>(envApi(env, `/cmdb/dynamic-groups/${enc(id)}`), body) : api.post<DynamicGroup>(envApi(env, "/cmdb/dynamic-groups"), body);

export const deleteDynamicGroup = (env: string, id: string) => api.delete<unknown>(envApi(env, `/cmdb/dynamic-groups/${enc(id)}`));

export interface AssetModel {
  id: string;
  code: string;
  name: string;
  groupName?: string;
  description?: string;
  updatedAt?: string;
  updatedBy?: string;
}

export type AssetModelInput = { code: string; name: string; groupName: string; description: string };

export const useModels = (env: string) =>
  useQuery({
    queryKey: assetKeys.models(env),
    queryFn: () => api.get<{ items: AssetModel[] }>(envApi(env, "/cmdb/models"), { query: { pageSize: 200 } }),
    select: (d) => itemsOf(d),
  });

export const saveModel = (env: string, id: string | undefined, body: AssetModelInput) =>
  id ? api.put<AssetModel>(envApi(env, `/cmdb/models/${enc(id)}`), body) : api.post<AssetModel>(envApi(env, "/cmdb/models"), body);

export const deleteModel = (env: string, id: string) => api.delete<unknown>(envApi(env, `/cmdb/models/${enc(id)}`));

// ───────────── 执行节点：Go Agent ─────────────

export interface AgentNode {
  id: string;
  projectId: string;
  name: string;
  /** 部署目标（如 staging、production） */
  environment: string;
  address: string;
  status: "registered" | "online" | "offline" | string;
  lastSeen?: string | null;
  disabledAt?: string | null;
}

export const useAgentNodes = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.nodes(env),
    queryFn: () => api.get<{ items: AgentNode[] }>(envApi(env, "/nodes")),
    select: (d) => itemsOf(d),
    enabled,
    retry: false,
  });

/** 节点状态：已停用的节点后端也报 offline，这里按 disabledAt 区分。 */
export const agentStatus = (n: AgentNode): string => (n.disabledAt ? "disabled" : n.status);

export const rotateNode = (env: string, id: string) => api.post<AgentNode & { token: string }>(envApi(env, `/nodes/${enc(id)}/rotate`), {});

export const disableNode = (env: string, id: string) => api.post<AgentNode>(envApi(env, `/nodes/${enc(id)}/offline`), {});

/** 节点脚本签名密钥轮换的结果（internal/ops/script_signing_key.go 的 NodeScriptKeyRotationResult）。 */
export interface ScriptKeyRotation { nodeId: string; keyVersion: number; rotatedAt: string }

/** 轮换节点的脚本签名密钥：新密钥由节点下次同步脚本登记时领取一次。接口不收请求体。 */
export const rotateScriptKey = (env: string, id: string) =>
  api.post<ScriptKeyRotation>(envApi(env, `/ops/scripts/nodes/${enc(id)}/rotate-key`));

export const provisionNode = (env: string, id: string, action: "install" | "upgrade" | "uninstall", version: string) =>
  api.post<{ id: string; status: string }>(envApi(env, `/nodes/${enc(id)}/provision`), { action, version });

export const readProvision = (env: string, node: string, id: string) =>
  api.get<{ action: string; status: string; version: string; sha256?: string; observedSha256?: string }>(envApi(env, `/nodes/${enc(node)}/provision/${enc(id)}`));

export interface ManagedNodeFile {
  path?: string;
  destination?: string;
  sha256?: string;
  [k: string]: unknown;
}

export const useManagedNodeFiles = (env: string, node: string | undefined) =>
  useQuery({
    queryKey: assetKeys.managedFiles(env, node ?? ""),
    queryFn: () => api.get<unknown>(envApi(env, `/nodes/${enc(node ?? "")}/managed-files`)),
    enabled: !!node,
  });

// ───────────── 执行节点：节点间连通检查（internal/node/peerprobe） ─────────────

export type { PeerProbePermitItem, PeerProbePermitList, PeerProbeStatusView } from "@/api/schema";

/** 节点还没做完的活（连通检查、本地服务动作）：排队等节点领取、节点执行中。 */
export const nodeWorkPending = (status?: string) => status === "queued" || status === "leased";

export const usePeerPermits = (env: string, node: string | undefined) =>
  useQuery({
    queryKey: assetKeys.peerPermits(env, node ?? ""),
    queryFn: () => api.get<PeerProbePermitList>(envApi(env, `/nodes/${enc(node ?? "")}/peer-permits`)),
    enabled: !!node,
  });

export const grantPeerPermit = (env: string, node: string, body: PeerProbePermitRequest) =>
  api.put<unknown>(envApi(env, `/nodes/${enc(node)}/peer-permits`), body);

export const revokePeerPermit = (env: string, node: string, body: PeerProbePermitRequest) =>
  api.delete<unknown>(envApi(env, `/nodes/${enc(node)}/peer-permits`), { body });

export const startPeerProbe = (env: string, node: string, body: PeerProbePermitRequest) =>
  api.post<PeerProbeStatusView>(envApi(env, `/nodes/${enc(node)}/peer-probes`), body, { expectedStatus: 202 });

/** 读一次探测，没结束时每秒再读；服务端把排队超过 30 秒或租约过期的报为超时，轮询自然停下。 */
export const usePeerProbe = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: assetKeys.peerProbe(env, id ?? ""),
    queryFn: () => api.get<PeerProbeStatusView>(envApi(env, `/peer-probes/${enc(id ?? "")}`)),
    enabled: !!id,
    refetchInterval: (q) => (nodeWorkPending(q.state.data?.status) ? 1000 : false),
  });

// ───────────── 执行节点：本地服务（internal/node/node_lifecycle.go） ─────────────

export type { NodeLifecycleOperationList, NodeLifecycleOperationView } from "@/api/schema";
export type NodeServiceAction = NodeLifecycleOperationRequest["action"];

/** 节点最近 20 次本地服务动作；有没结束的动作时每秒再读，节点回执后自然停下。 */
export const useNodeLifecycle = (env: string, node: string | undefined) =>
  useQuery({
    queryKey: assetKeys.nodeLifecycle(env, node ?? ""),
    queryFn: () => api.get<NodeLifecycleOperationList>(envApi(env, `/nodes/${enc(node ?? "")}/lifecycle`)),
    enabled: !!node,
    refetchInterval: (q) => ((q.state.data?.items ?? []).some((o) => nodeWorkPending(o.status)) ? 1000 : false),
  });

export const submitNodeLifecycle = (env: string, node: string, action: NodeServiceAction) =>
  api.post<{ id: string }>(envApi(env, "/node-lifecycle"), { nodeId: node, action } satisfies NodeLifecycleOperationRequest, { expectedStatus: 202 });

// ───────────── 主机接入 ─────────────

export interface Enrollment {
  id: string;
  nodeId: string;
  name: string;
  address: string;
  environment: string;
  status: "issued" | "claimed" | "online" | "revoked" | "expired" | string;
  expiresAt: string;
  /** 只在签发时返回一次 */
  token?: string;
}

export const useEnrollments = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.enrollments(env),
    queryFn: () => api.get<{ items: Enrollment[] } | Enrollment[]>(envApi(env, "/node-enrollments")),
    select: (d) => itemsOf(d),
    enabled,
    refetchInterval: 5_000,
  });

export const issueEnrollment = (env: string, body: { name: string; address: string; environment: string; nodeId?: string; replaceCredential?: boolean }) =>
  api.post<Enrollment>(envApi(env, "/node-enrollments"), body);

export const revokeEnrollment = (env: string, id: string) => api.post<Enrollment>(envApi(env, `/node-enrollments/${enc(id)}/revoke`), {});

/** Go Agent 发行文件的下载地址（需要登录会话，浏览器直接下载）。 */
export const agentDownloadUrl = (env: string) => apiUrl(envApi(env, "/node-enrollments/agent"));

// ───────────── 告警（节点健康的“告警”档） ─────────────

export interface Incident {
  id: number;
  kind: string;
  sourceId: string;
  name: string;
  state: string;
  sourceResolvedAt?: string | null;
}

/** 未恢复的告警事件；没有查看权限时当作没有。 */
export const useOpenIncidents = (env: string) =>
  useQuery({
    queryKey: assetKeys.incidents(env),
    queryFn: async () => {
      try {
        return await api.get<Incident[]>(envApi(env, "/incidents"));
      } catch (e) {
        if (isApiError(e) && (e.status === 403 || e.status === 404)) return [];
        throw e;
      }
    },
    select: (d) => (Array.isArray(d) ? d : []).filter((i) => !i.sourceResolvedAt && i.state !== "closed" && i.state !== "resolved"),
    staleTime: 30_000,
    retry: false,
  });

// ───────────── Salt ─────────────

export interface SaltMaster {
  id: number;
  endpoint: string;
  address: string;
  username: string;
  hasPassword: boolean;
  status: string;
  running: string;
  revision: number;
  createdAt: string;
  updatedAt: string;
}

export interface SaltBinding {
  assetId: string;
  hostName: string;
  hostIp: string;
  masterId: number;
  masterIp: string;
  minionId: string;
  bindingVersion: string;
  updatedAt: string;
}

export interface SaltFileRule {
  assetId: string;
  source: string;
  destination: string;
  sha256: string;
  bindingVersion: string;
  masterRevision: number;
  ruleVersion: string;
}

export const useSaltMasters = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.saltMasters(env),
    queryFn: ({ signal }) => api.get<{ items: SaltMaster[] }>(envApi(env, "/salt/masters"), { signal }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  });

export const createSaltMaster = (env: string, body: { endpoint: string; address: string; username: string; password: string }) =>
  api.post<SaltMaster>(envApi(env, "/salt/masters"), body);

export const deleteSaltMaster = (env: string, id: number) => api.delete<unknown>(envApi(env, `/salt/masters/${id}`));

export const useSaltBindings = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.saltBindings(env),
    queryFn: ({ signal }) => api.get<{ items: SaltBinding[] }>(envApi(env, "/salt/bindings"), { signal }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  });

export const saveSaltBinding = (env: string, body: { assetId: string; hostName: string; hostIp: string; masterId: number; minionId: string }) =>
  api.put<unknown>(envApi(env, "/salt/bindings"), body);

export const deleteSaltBinding = (env: string, assetId: string) => api.delete<unknown>(envApi(env, "/salt/bindings"), { query: { assetId } });

export const useSaltFiles = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.saltFiles(env),
    queryFn: ({ signal }) => api.get<{ items: SaltFileRule[] }>(envApi(env, "/salt/managed-files"), { signal }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  });

export const saveSaltFile = (env: string, body: { assetId: string; source: string; destination: string; sha256: string }) =>
  api.put<unknown>(envApi(env, "/salt/managed-files"), body);

export const deleteSaltFile = (env: string, assetId: string, ruleVersion: string) =>
  api.delete<unknown>(envApi(env, "/salt/managed-files"), { query: { assetId, ruleVersion } });

/** 巡检（只读）：Go Agent 节点的心跳和 Salt 主控的登记状态。 */
export interface InspectReport {
  envId: string;
  nodeTotal?: number;
  onlineTotal?: number;
  masterTotal?: number;
  nextCursor?: string;
  totalNodes: number;
  onlineNodes: number;
  saltMasters: number;
  saltBindings: number;
  managedFiles: number;
  inspectedAt: string;
  nodeFindings: { nodeId: string; name: string; address: string; targetEnvironment: string; status: string; detail: string }[];
  masterFindings: { id: number; endpoint: string; address: string; status: string; running: string; detail?: string }[];
}

export const runInspection = (env: string, signal: AbortSignal, current: () => boolean, cursor?: string) =>
  request<InspectReport>("POST", envApi(env, "/salt/inspect"), {
    body: cursor ? { cursor } : {}, expectedStatus: 200, signal, get skipAuthRedirect() { return !current(); },
  });

// ───────────── 已安装服务、本地服务动作 ─────────────

export interface InstalledService {
  nodeId: string;
  nodeName: string;
  application: string;
  environment: string;
  releaseId: string;
  taskId: string;
  packageFormat: string;
  version: string;
}

export interface ServiceOperation {
  id: string;
  nodeId: string;
  application: string;
  releaseId: string;
  taskId: string;
  action: string;
  status: string;
  state: string;
  health: string;
  reason: string;
  createdAt: string;
  finishedAt?: string | null;
}

export const useHostServices = (env: string, enabled = true) =>
  useQuery({
    queryKey: assetKeys.hostServices(env),
    queryFn: () => api.get<{ items: InstalledService[] }>(envApi(env, "/host-services")),
    select: (d) => itemsOf(d),
    enabled,
    retry: false,
  });

export const useServiceOperations = (env: string, node: string, app: string, enabled: boolean) =>
  useQuery({
    queryKey: assetKeys.serviceOps(env, node, app),
    queryFn: () => api.get<{ items: ServiceOperation[] }>(envApi(env, `/host-services/${enc(node)}/operations`), { query: { application: app } }),
    select: (d) => itemsOf(d),
    enabled,
    refetchInterval: (q) => ((q.state.data?.items ?? []).some((o) => o.status === "queued" || o.status === "leased") ? 3_000 : false),
  });

export const submitServiceOperation = (env: string, s: InstalledService, action: "start" | "stop" | "restart" | "status") =>
  api.post<{ id: string }>(
    envApi(env, `/host-services/${enc(s.nodeId)}/operations`),
    { application: s.application, releaseId: s.releaseId, taskId: s.taskId, action },
    { idempotencyKey: newIdempotencyKey() },
  );

// ───────────── 执行记录（主机详情的“执行记录”页签） ─────────────

export interface ExecutionRecord {
  id: string;
  type: string;
  typeLabel: string;
  name: string;
  object: string;
  status: string;
  rawStatus: string;
  actor: string;
  summary?: string;
  detailPath: string;
  startedAt: string;
  finishedAt?: string | null;
}

export const useExecutionsFor = (env: string, object: string, enabled: boolean) =>
  useQuery({
    queryKey: assetKeys.executions(env, object),
    queryFn: () => api.get<{ items: ExecutionRecord[]; total: number }>(envApi(env, "/executions"), { query: { object, limit: 20 } }),
    select: (d) => itemsOf(d),
    enabled,
    retry: false,
  });
