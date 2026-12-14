// 应用部署分组 API 与 React Query 封装（直连后端 /api/v1/environments/{env}/deploy/*）。
import type {
  CandidateListResponse, ComponentArchive, ComponentExpansion, ComponentInput, ComponentList, ComponentRecord,
  ComponentUpdate, ComponentVersion, TemplateParam as WireParam, TemplateStep as WireStep,
} from "@/api/schema";
import { useQuery } from "@tanstack/react-query";
import { api, enc, itemsOf, newIdempotencyKey } from "@/lib/request/client";
import { envApi } from "@/lib/env";
import type { RawRunEvent } from "./util";

export const appsKeys = {
  stepTypes: (env: string) => [env, "apps", "step-types"] as const,
  templates: (env: string) => [env, "apps", "templates"] as const,
  template: (env: string, id: string) => [env, "apps", "template", id] as const,
  templateStackOps: (env: string, id: string, version: string) => [env, "apps", "template-ops", id, version] as const,
  components: (env: string) => [env, "apps", "components"] as const,
  runGroups: (env: string) => [env, "apps", "run-groups"] as const,
  stacks: (env: string) => [env, "apps", "stacks"] as const,
  stack: (env: string, id: string) => [env, "apps", "stack", id] as const,
  stackLogs: (env: string, id: string) => [env, "apps", "stack-logs", id] as const,
  stackOps: (env: string, id: string) => [env, "apps", "stack-ops", id] as const,
  scripts: (env: string) => [env, "ops", "scripts"] as const,
};

// ───────────── 步骤类型与模板 ─────────────

export interface StepInputField {
  key: string;
  type: string;
  required: boolean;
  choice?: string;
  requiredFor?: string[];
  unavailableReason?: string;
}

export interface StepTypeDescriptor {
  inputFields?: StepInputField[];
  type: string;
  displayName: string;
  category: string;
  targetsHosts: boolean;
  description?: string;
  available?: boolean;
  unavailableReason?: string;
  fixPath?: string;
  deprecated?: boolean;
  requires?: string[];
}

// 读取和编排中的步骤均有名称、类型和键，来源快照与 config 分开保存。
export interface TemplateStep extends WireStep {
  key: string;
  name: string;
  type: string;
}

// 旧模板可能缺类型或带历史类型，读回保留原值，编辑选项只提供当前三类。
export type TemplateParam = Omit<WireParam, "type"> & { type?: string };

export interface DeployTemplate {
  id: string;
  name: string;
  version: string;
  description?: string;
  readOnly: boolean;
  sourceVersionId?: string;
  parameters: TemplateParam[];
  steps: TemplateStep[];
  createdBy?: string;
  updatedAt?: string;
}

export type ComponentTemplate = Omit<ComponentRecord, "steps"> & { steps: TemplateStep[] };

export interface RunGroupMember {
  key: string;
  templateId: string;
  name?: string;
  dependsOn?: string[];
}

export interface RunGroup {
  id: string;
  name: string;
  description?: string;
  members: RunGroupMember[];
  updatedAt?: string;
}

export interface ExecTarget {
  id: string;
  targetKind: string;
  targetKey: string;
  serviceName?: string;
  status: string;
  attemptCount: number;
  maxAttempts: number;
  errorMessage?: string;
}

export interface ExecStep {
  id: string;
  stepKey: string;
  name: string;
  executorType: string;
  position: number;
  status: string;
  errorMessage?: string;
  startedAt?: string | null;
  finishedAt?: string | null;
  targets?: ExecTarget[];
}

export interface ExecRun {
  id: string;
  envId: string;
  kind: string;
  name: string;
  status: string;
  errorMessage?: string;
  createdAt: string;
  startedAt?: string | null;
  finishedAt?: string | null;
  steps?: ExecStep[];
}

export interface DeployStack {
  id: string;
  name: string;
  templateId?: string;
  runGroupId?: string;
  serviceName?: string;
  executionRunId: string;
  status: string;
  parameters?: Record<string, string>;
  createdBy?: string;
  createdAt?: string;
  run?: ExecRun;
}

export interface StackOpsCommand {
  id?: string;
  commandName: string;
  scriptId: string;
  scriptName?: string;
  scriptStatus?: string;
  paramMappings?: Record<string, string>;
  timeoutSeconds: number;
  execUser?: string;
}

export interface StackOpsCheck {
  id?: string;
  name: string;
  checkType: string;
  config: Record<string, unknown>;
  timeoutSeconds: number;
}

export interface StackOpsConfig {
  templateId: string;
  templateVersion: string;
  commands: StackOpsCommand[];
  statusChecks: StackOpsCheck[];
  hasNewerOpsConfig?: boolean;
}

export interface StackOpsView {
  stackId: string;
  hostName?: string;
  hostIp?: string;
  runningStatus?: string;
  serviceStatus?: string;
  lastStatusCheckAt?: string | null;
  statusCheckResults?: unknown[];
  templateId?: string;
  templateVersion?: string;
  hasNewerOpsConfig?: boolean;
  commands: StackOpsCommand[];
  statusChecks: StackOpsCheck[];
}

export interface RegisteredScriptOption {
  id: string;
  scriptName?: string;
  paramRules?: Record<string, string>;
  sha256?: string;
  digestMismatch?: boolean;
  executeUser?: string;
  name: string;
  type?: string;
  scriptStatus?: string;
  status?: string;
}

export const useStepTypes = (env: string) =>
  useQuery({
    queryKey: appsKeys.stepTypes(env),
    queryFn: () => api.get<{ items: StepTypeDescriptor[] }>(envApi(env, "/deploy/step-types")),
    select: (d) => itemsOf(d),
    staleTime: 60_000,
  });

export const useTemplates = (env: string) =>
  useQuery({
    queryKey: appsKeys.templates(env),
    queryFn: () => api.get<{ items: DeployTemplate[] }>(envApi(env, "/deploy/templates"), { query: { limit: 200 } }),
    select: (d) => itemsOf(d),
  });

export const useTemplate = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: appsKeys.template(env, id ?? ""),
    queryFn: ({ signal }) => api.get<DeployTemplate>(envApi(env, `/deploy/templates/${enc(id ?? "")}`), { signal }),
    enabled: !!id,
  });

export const saveTemplate = (env: string, id: string | undefined, body: Partial<DeployTemplate>) =>
  id
    ? api.put<DeployTemplate>(envApi(env, `/deploy/templates/${enc(id)}`), body)
    : api.post<DeployTemplate>(envApi(env, "/deploy/templates"), body, { idempotencyKey: newIdempotencyKey() });

export const saveAsTemplate = (env: string, id: string, body: { name: string; version?: string; description?: string }) =>
  api.post<DeployTemplate>(envApi(env, `/deploy/templates/${enc(id)}/save-as`), body, { idempotencyKey: newIdempotencyKey() });

export const exportTemplate = (env: string, id: string) =>
  api.get<{ formatVersion: number; template: DeployTemplate }>(envApi(env, `/deploy/templates/${enc(id)}/export`));

export const importTemplate = (env: string, template: DeployTemplate) =>
  api.post<DeployTemplate>(envApi(env, "/deploy/templates/import"), { template }, { idempotencyKey: newIdempotencyKey() });

export const useTemplateStackOps = (env: string, templateId: string | undefined, version: string) =>
  useQuery({
    queryKey: appsKeys.templateStackOps(env, templateId ?? "", version),
    queryFn: () => api.get<StackOpsConfig>(envApi(env, `/deploy/templates/${enc(templateId ?? "")}/stack-ops`), { query: { version } }),
    enabled: !!templateId,
    retry: false,
  });

export const saveTemplateStackOps = (
  env: string,
  templateId: string,
  version: string,
  body: { templateVersion: string; commands: StackOpsCommand[]; statusChecks: StackOpsCheck[] },
) => api.put<StackOpsConfig>(envApi(env, `/deploy/templates/${enc(templateId)}/stack-ops`), body, { query: { version } });

export const useRegisteredScripts = (env: string) =>
  useQuery({
    queryKey: appsKeys.scripts(env),
    queryFn: () => api.get<{ items: RegisteredScriptOption[] }>(envApi(env, "/ops/scripts")),
    select: (d) => itemsOf(d),
    retry: false,
  });

// ───────────── 组件与运行组 ─────────────

type ComponentQuery = { q: string; page: number; pageSize: number; usableOnly?: boolean };
const componentPath = (env: string, id: string) => envApi(env, `/deploy/components/${enc(id)}`);

export const readConnections = (env: string, q: string, cursor: string, signal: AbortSignal) =>
  api.get<CandidateListResponse>(envApi(env, "/database-connections/candidates"), {
    query: { q, limit: 30, cursor }, signal,
  });

export const useComponents = (env: string, query: ComponentQuery) =>
  useQuery({
    queryKey: [...appsKeys.components(env), query],
    queryFn: ({ signal }) => api.get<ComponentList>(envApi(env, "/deploy/components"), { query, signal }),
    gcTime: 0, retry: false,
  });

export const useComponent = (env: string, id: string, view = false) =>
  useQuery({
    queryKey: [env, "apps", "component", id, view],
    queryFn: ({ signal }) => api.get<ComponentTemplate>(componentPath(env, id), { signal }),
    enabled: !!id, gcTime: 0, retry: false, refetchOnWindowFocus: false,
  });

export function saveComponent(env: string, body: ComponentInput, original?: ComponentRecord) {
  if (!original) return api.post<ComponentRecord>(envApi(env, "/deploy/components"), body, { idempotencyKey: newIdempotencyKey() });
  const update: ComponentUpdate = { ...body, revision: original.revision };
  return api.put<ComponentRecord>(componentPath(env, original.id), update);
}

export const importComponent = (env: string, archive: ComponentArchive) =>
  api.post<ComponentRecord>(envApi(env, "/deploy/components/import"), archive, { idempotencyKey: newIdempotencyKey() });

export const exportComponent = (env: string, id: string) =>
  api.get<Blob>(componentPath(env, id) + "/export", { responseType: "blob" });

export const deleteComponent = (env: string, item: ComponentRecord) =>
  api.delete<unknown>(componentPath(env, item.id), { query: { revision: item.revision } });

export function expandComponent(env: string, item: ComponentRecord, signal: AbortSignal) {
  const version: ComponentVersion = { revision: item.revision };
  return api.post<ComponentExpansion>(componentPath(env, item.id) + "/expand", version, { signal });
}

export const useRunGroups = (env: string) =>
  useQuery({
    queryKey: appsKeys.runGroups(env),
    queryFn: () => api.get<{ items: RunGroup[] }>(envApi(env, "/deploy/run-groups")),
    select: (d) => itemsOf(d),
  });

export const createRunGroup = (env: string, body: { name: string; description?: string; members: RunGroupMember[] }) =>
  api.post<RunGroup>(envApi(env, "/deploy/run-groups"), body, { idempotencyKey: newIdempotencyKey() });

export const executeRunGroup = (env: string, id: string, body: { name?: string; serviceName?: string; parameters?: Record<string, string> }) =>
  api.post<DeployStack>(envApi(env, `/deploy/run-groups/${enc(id)}/execute`), body, { idempotencyKey: newIdempotencyKey() });

// ───────────── 堆栈与堆栈运维 ─────────────

export const useStacks = (env: string) =>
  useQuery({
    queryKey: appsKeys.stacks(env),
    queryFn: () => api.get<{ items: DeployStack[] }>(envApi(env, "/deploy/stacks")),
    select: (d) => itemsOf(d),
  });

export const useStack = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: appsKeys.stack(env, id ?? ""),
    queryFn: () => api.get<DeployStack>(envApi(env, `/deploy/stacks/${enc(id ?? "")}`)),
    enabled: !!id,
    refetchInterval: (q) => (q.state.data?.status === "running" || q.state.data?.status === "pending" ? 3_000 : false),
  });

export const useStackLogs = (env: string, id: string | undefined, running: boolean) =>
  useQuery({
    queryKey: appsKeys.stackLogs(env, id ?? ""),
    queryFn: () => api.get<{ stackId: string; executionRunId: string; events: RawRunEvent[] }>(envApi(env, `/deploy/stacks/${enc(id ?? "")}/logs`)),
    enabled: !!id,
    refetchInterval: running ? 3_000 : false,
  });

export const createStack = (env: string, body: { name?: string; templateId: string; serviceName?: string; parameters?: Record<string, string>; confirmEnvironment?: string }) =>
  api.post<DeployStack>(envApi(env, "/deploy/stacks"), body, { idempotencyKey: newIdempotencyKey() });

export const executeStackAction = (
  env: string,
  id: string,
  action: "cancel" | "retry" | "resume",
  body: { stepId?: string; rationale?: string; confirmEnvironment?: string } = {},
) => api.post<DeployStack>(envApi(env, `/deploy/stacks/${enc(id)}/actions/${action}`), body, { idempotencyKey: newIdempotencyKey() });

export const useStackOps = (env: string, stackId: string | undefined, enabled: boolean) =>
  useQuery({
    queryKey: appsKeys.stackOps(env, stackId ?? ""),
    queryFn: () => api.get<StackOpsView>(envApi(env, `/deploy/stacks/${enc(stackId ?? "")}/ops`)),
    enabled: enabled && !!stackId,
    retry: false,
  });

export const runStackOpsCommand = (env: string, stackId: string, commandName: string, body: { confirmEnvironment?: string } = {}) =>
  api.post<Record<string, unknown>>(envApi(env, `/deploy/stacks/${enc(stackId)}/ops/commands/${enc(commandName)}/run`), body);

export const triggerStackOpsStatusCheck = (env: string, stackId: string) =>
  api.post<Record<string, unknown>>(envApi(env, `/deploy/stacks/${enc(stackId)}/ops/status/check`), {});
