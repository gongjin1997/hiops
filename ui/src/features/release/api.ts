// 发布与编排分组 API 与 React Query 封装（直连后端 /api/v1/environments/{env}/{releases,changes,workflows,schedules}）。
import { useQuery } from "@tanstack/react-query";
import { api, enc, itemsOf, newIdempotencyKey } from "@/lib/request/client";
import { envApi } from "@/lib/env";

export const releaseKeys = {
  releases: (env: string) => [env, "release", "releases"] as const,
  release: (env: string, id: string) => [env, "release", "release", id] as const,
  changes: (env: string) => [env, "release", "changes"] as const,
  change: (env: string, id: string) => [env, "release", "change", id] as const,
  workflows: (env: string) => [env, "release", "workflows"] as const,
  workflowRun: (env: string, id: string) => [env, "release", "workflow-run", id] as const,
  schedules: (env: string) => [env, "release", "schedules"] as const,
  schedule: (env: string, id: string) => [env, "release", "schedule", id] as const,
  nodes: (env: string) => [env, "release", "nodes"] as const,
  artifacts: (env: string) => [env, "release", "artifacts"] as const,
  configs: (env: string) => [env, "release", "configs"] as const,
  configVersions: (env: string, cfgId: string) => [env, "release", "config-versions", cfgId] as const,
  deliveryProjects: (env: string) => [env, "release", "delivery-projects"] as const,
};

// ───────────── 共享选项读取 ─────────────

export interface NodeOpt {
  id: string;
  name: string;
  address: string;
  environment: string;
  status: string;
  disabledAt?: string | null;
}

export interface ArtifactOpt {
  id: string;
  name: string;
  version: string;
  filename?: string;
}

export interface ConfigOpt {
  id: string;
  name: string;
}

export interface ConfigVersionOpt {
  id: string;
  version: number;
  sha256?: string;
  createdAt?: string;
}

export const useNodeOptions = (env: string) =>
  useQuery({
    queryKey: releaseKeys.nodes(env),
    queryFn: () => api.get<{ items: NodeOpt[] } | NodeOpt[]>(envApi(env, "/nodes")),
    select: (d) => itemsOf(d).filter((n) => !n.disabledAt),
    retry: false,
  });

export const useArtifactOptions = (env: string) =>
  useQuery({
    queryKey: releaseKeys.artifacts(env),
    queryFn: () => api.get<{ items: ArtifactOpt[] } | ArtifactOpt[]>(envApi(env, "/artifacts")),
    select: (d) => itemsOf(d),
    retry: false,
  });

export const useConfigOptions = (env: string) =>
  useQuery({
    queryKey: releaseKeys.configs(env),
    queryFn: () => api.get<{ items: ConfigOpt[] } | ConfigOpt[]>(envApi(env, "/configs")),
    select: (d) => itemsOf(d),
    retry: false,
  });

export const useConfigVersionOptions = (env: string, configId: string | undefined) =>
  useQuery({
    queryKey: releaseKeys.configVersions(env, configId ?? ""),
    queryFn: () => api.get<{ items: ConfigVersionOpt[] } | ConfigVersionOpt[]>(envApi(env, `/configs/${enc(configId ?? "")}/versions`)),
    select: (d) => itemsOf(d),
    enabled: !!configId,
    retry: false,
  });

export interface WorkflowProject {
  id: string;
  envId: string;
  name: string;
  product: string;
  targetVersion?: string;
}

export const readWorkflowProjects = (env: string, q: string, cursor: string, signal: AbortSignal) =>
  api.get<{ items: WorkflowProject[]; nextCursor?: string }>(envApi(env, "/delivery/projects"), {
    query: { q: q.trim(), limit: 100, cursor }, signal, expectedStatus: 200,
    get skipAuthRedirect() { return signal.aborted; },
  });

// ───────────── 发布记录 ─────────────

export interface ReleaseInput {
  packageFormat?: "generic-tar" | "executable" | "elasticsearch-tar";
  /** 选填，留空时服务端按“应用标识 制品版本”命名 */
  name?: string;
  application: string;
  environment: string;
  artifactId: string;
  /** 选填，留空时沿用上次成功发布的配置 */
  configVersionId?: string;
  nodeIds: string[];
  maxConcurrentDownloads?: number;
  maxConcurrentInstalls?: number;
  confirmEnvironment?: string;
}

export interface ReleaseNodeTask {
  id: string;
  nodeId: string;
  nodeName: string;
  status: string;
  attempt: number;
  progress: number;
  message: string;
  resultUncertain: boolean;
  updatedAt: string;
}

export interface ReleaseEvent {
  seq: string;
  taskId?: string;
  nodeId?: string;
  kind: string;
  status: string;
  progress: number;
  message: string;
  createdAt: string;
}

export interface ReleaseRecord {
  id: string;
  projectId: string;
  name: string;
  application: string;
  environment: string;
  artifactId: string;
  artifactName: string;
  artifactVersion: string;
  configVersionId: string;
  status: string;
  operation: string;
  sourceReleaseId?: string;
  cancelRequested: boolean;
  maxConcurrentDownloads?: number;
  maxConcurrentInstalls?: number;
  nodeCount: number;
  nodes: ReleaseNodeTask[];
  events: ReleaseEvent[];
  createdAt: string;
  updatedAt: string;
}

export const useReleases = (env: string) =>
  useQuery({
    queryKey: releaseKeys.releases(env),
    queryFn: () => api.get<{ items: ReleaseRecord[] } | ReleaseRecord[]>(envApi(env, "/releases")),
    select: (d) => itemsOf(d),
  });

export const useRelease = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: releaseKeys.release(env, id ?? ""),
    queryFn: () => api.get<ReleaseRecord>(envApi(env, `/releases/${enc(id ?? "")}`)),
    enabled: !!id,
    refetchInterval: (q) => (q.state.data?.status === "queued" || q.state.data?.status === "running" ? 3_000 : false),
  });

export const createRelease = (env: string, body: ReleaseInput) =>
  api.post<ReleaseRecord>(envApi(env, "/releases"), body, { idempotencyKey: newIdempotencyKey() });

export const releaseAction = (env: string, id: string, action: "cancel" | "retry" | "rollback", body: { confirmEnvironment?: string; nodeIds?: string[] } = {}) =>
  api.post<ReleaseRecord>(envApi(env, `/releases/${enc(id)}/${action}`), body, { idempotencyKey: newIdempotencyKey() });

// ───────────── 分批变更管理 ─────────────

export interface ChangeSpec {
  name: string;
  application: string;
  environment: string;
  artifactId: string;
  configVersionId: string;
  rationale: string;
  acceptance: string;
  batches: string[][];
}

export interface ChangePlan {
  id: string;
  requester: string;
  requesterName: string;
  state: string;
  revision: number;
  nextBatch: number;
  activeRelease?: string;
  activeStatus?: string;
  planKind: string;
  spec: ChangeSpec;
  createdAt: string;
}

export interface ChangeDecision {
  action: string;
  actor: string;
  reason: string;
  revision: number;
  at: string;
}

export interface ChangeBatch {
  index: number;
  releaseId: string;
  state: string;
}

export interface ChangeDetail {
  plan: ChangePlan;
  history: ChangeDecision[];
  batches: ChangeBatch[];
}

export const useChanges = (env: string) =>
  useQuery({
    queryKey: releaseKeys.changes(env),
    queryFn: () => api.get<ChangePlan[] | { items: ChangePlan[] }>(envApi(env, "/changes")),
    select: (d) => itemsOf(d),
  });

export const useChange = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: releaseKeys.change(env, id ?? ""),
    queryFn: () => api.get<ChangeDetail>(envApi(env, `/changes/${enc(id ?? "")}`)),
    enabled: !!id,
    refetchInterval: (q) => (q.state.data?.plan.state === "running" ? 3_000 : false),
  });

// ───────────── 编排流程 ─────────────

export interface FlowNode {
  key: string;
  kind: "deploy" | "delivery_plan" | "checkpoint" | "change" | string;
  after: string[];
  release?: ReleaseInput;
  deliveryProjectId?: string;
}

export interface FlowSpec {
  name: string;
  steps: FlowNode[];
}

export interface FlowTemplateRow {
  id: string;
  name: string;
  revision: number;
  spec: FlowSpec;
  createdAt: string;
}

export interface FlowRunRow {
  id: string;
  name: string;
  template: string;
  revision: number;
  state: string;
  owner: string;
  createdAt: string;
  endedAt?: string | null;
}

export interface FlowStepRow {
  key: string;
  kind: string;
  state: string;
  releaseId?: string | null;
  changeId?: string | null;
  reason: string;
}

export interface FlowEventRow {
  seq: number;
  step: string;
  action: string;
  actor: string;
  reason: string;
  at: string;
}

export interface FlowRunDetail {
  run: { id: string; owner: string; state: string; revision: number; spec: FlowSpec; createdAt: string };
  steps: FlowStepRow[];
  events: FlowEventRow[];
}

export const useWorkflows = (env: string, session?: string) =>
  useQuery({
    queryKey: session ? [...releaseKeys.workflows(env), session] : releaseKeys.workflows(env),
    ...(session && { gcTime: 0, staleTime: 0, refetchOnMount: "always" as const }),
    queryFn: ({ signal }) => api.get<{ templates: FlowTemplateRow[]; runs: FlowRunRow[] }>(envApi(env, "/workflows"), { signal }),
  });

export const useWorkflowRun = (env: string, id: string, session: string, paused: boolean) =>
  useQuery({
    queryKey: [...releaseKeys.workflowRun(env, id), session],
    queryFn: ({ signal }) => api.get<FlowRunDetail>(envApi(env, `/workflows/runs/${enc(id)}`), {
      signal, expectedStatus: 200, headers: { "Cache-Control": "no-store" },
      get skipAuthRedirect() { return signal.aborted; },
    }),
    enabled: !!id && !!session, retry: false, gcTime: 0, staleTime: 0, refetchOnMount: "always",
    refetchInterval: (q) => !paused && !q.state.error && q.state.data?.run?.id === id &&
      (q.state.data.run.state === "running" || q.state.data.run.state === "cancelling") ? 3_000 : false,
  });

export const saveWorkflowTemplate = (env: string, body: { id?: string; expectedRevision: number; spec: FlowSpec }, signal?: AbortSignal) =>
  api.post<{ id: string; revision: number }>(envApi(env, "/workflows/templates"), body, {
    signal, expectedStatus: 201, get skipAuthRedirect() { return !!signal?.aborted; },
  });

export const startWorkflowRun = (env: string, body: { template: string; revision: number; changes?: Record<string, string>; bindings?: ScheduleInput["bindings"]; confirmEnvironment?: string }) =>
  api.post<{ id: string }>(envApi(env, "/workflows/runs"), body, { idempotencyKey: newIdempotencyKey() });

export type FlowAction =
  | { action: "approve" | "reject"; key: string; reason: string }
  | { action: "cancel" | "retry" | "resume"; reason: string; confirmEnvironment?: string };

export function workflowRunAction(env: string, id: string, input: FlowAction, signal: AbortSignal) {
  const path = envApi(env, `/workflows/runs/${enc(id)}/actions`);
  const options = { signal, expectedStatus: 200, skipAuthRedirect: true };
  if (input.action === "retry" || input.action === "resume") {
    return api.post<{ id: string }>(path + "/" + input.action, {
      reason: input.reason, confirmEnvironment: input.confirmEnvironment,
    }, { ...options, idempotencyKey: newIdempotencyKey() });
  }
  return api.post<{ id: string }>(path, {
    action: input.action, key: "key" in input ? input.key : "", reason: input.reason,
  }, options);
}

// ───────────── 定时任务 ─────────────

export interface ScheduleInput {
  name: string;
  templateId: string;
  revision: number;
  kind: "once" | "daily" | "weekly";
  timezone: string;
  localStart: string;
  missedPolicy: "skip" | "latest";
  bindings: Record<string, { artifactId?: string; configVersionId?: string; nodeIds?: string[] }>;
}

export interface ScheduleRecord extends ScheduleInput {
  id: string;
  projectId: string;
  ownerId: string;
  templateName: string;
  state: string;
  nextRunAt?: string | null;
  createdAt: string;
  updatedAt: string;
}

export interface ScheduleOccurrence {
  id: string;
  scheduleId: string;
  requestedBy: string;
  trigger: string;
  scheduledAt?: string | null;
  state: string;
  workflowRunId?: string;
  reason: string;
  blockedReason?: string;
  createdAt: string;
}

export const useSchedules = (env: string, scope?: string) =>
  useQuery({
    queryKey: scope ? [...releaseKeys.schedules(env), scope] : releaseKeys.schedules(env),
    ...(scope && { gcTime: 0, staleTime: 0, retry: false }),
    queryFn: ({ signal }) => api.get<ScheduleRecord[] | { items: ScheduleRecord[] }>(envApi(env, "/schedules"), { signal }),
    select: (d) => itemsOf(d),
  });

export const useScheduleDetail = (env: string, id: string | undefined, scope?: string) =>
  useQuery({
    queryKey: [...releaseKeys.schedule(env, id ?? ""), scope],
    gcTime: 0, staleTime: 0, retry: false,
    queryFn: async ({ signal }) => {
      const data = await api.get<{ schedule: ScheduleRecord; occurrences: ScheduleOccurrence[] }>(
        envApi(env, `/schedules/${enc(id ?? "")}`), { signal, expectedStatus: 200 });
      if (data?.schedule?.id !== id || data.schedule.projectId !== env || !Array.isArray(data.occurrences) ||
        data.occurrences.some(item => item.scheduleId && item.scheduleId !== id)) throw new Error();
      return data;
    },
    enabled: !!id,
  });

/** 修改定时任务（R-08）：服务端取消原计划并按新定义建立同名计划，原触发记录保留。 */
export const updateSchedule = (env: string, id: string, body: ScheduleInput, signal?: AbortSignal) =>
  api.put<ScheduleRecord>(envApi(env, `/schedules/${enc(id)}`), body, { signal, get skipAuthRedirect() { return !!signal?.aborted; } });

export const createSchedule = (env: string, body: ScheduleInput, idempotencyKey: string, signal?: AbortSignal) =>
  api.post<ScheduleRecord>(envApi(env, "/schedules"), body, {
    idempotencyKey, signal, get skipAuthRedirect() { return !!signal?.aborted; },
  });

export const pauseSchedule = (env: string, id: string) => api.post<ScheduleRecord>(envApi(env, `/schedules/${enc(id)}/pause`), {});
export const resumeSchedule = (env: string, id: string) => api.post<ScheduleRecord>(envApi(env, `/schedules/${enc(id)}/resume`), {});
/** 取消后不再触发，从列表移除；已触发的运行和记录保留。重复取消返回同一结果。 */
export const cancelSchedule = (env: string, id: string) => api.post<ScheduleRecord>(envApi(env, `/schedules/${enc(id)}/cancel`), {});
export const runScheduleNow = (env: string, id: string, reason: string, idempotencyKey = newIdempotencyKey()) =>
  api.post<ScheduleOccurrence>(envApi(env, `/schedules/${enc(id)}/runs`), { reason }, { idempotencyKey });
export const replayScheduleOccurrence = (env: string, id: string, occId: string, reason: string) =>
  api.post<ScheduleOccurrence>(envApi(env, `/schedules/${enc(id)}/runs/${enc(occId)}/replay`), { reason }, { idempotencyKey: newIdempotencyKey() });
