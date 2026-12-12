// 运维作业分组 API 与 React Query 封装（直连 /api/v1/environments/{env}/{ops/*,executions*,artifacts*}）。
import { useQuery } from "@tanstack/react-query";
import { api, apiUrl, enc, itemsOf, newIdempotencyKey } from "@/lib/request/client";
import { envApi } from "@/lib/env";

export const opsKeys = {
  executions: (env: string, type: string, status: string) => [env, "ops", "executions", type, status] as const,
  execution: (env: string, id: string) => [env, "ops", "execution", id] as const,
  scripts: (env: string) => [env, "ops", "scripts"] as const,
  packages: (env: string) => [env, "ops", "packages"] as const,
  accounts: (env: string) => [env, "ops", "accounts"] as const,
};

// ───────────── 运维作业发起（文件分发 / 文件收集 / 命令执行） ─────────────

export interface KernelRunTarget {
  id: string;
  targetKind: string;
  targetKey: string;
  serviceName?: string;
  status: string;
  attemptCount: number;
  maxAttempts: number;
  errorMessage?: string;
}

export interface KernelRunStep {
  id: string;
  stepKey: string;
  name: string;
  executorType: string;
  status: string;
  errorMessage?: string;
  targets?: KernelRunTarget[];
}

export interface KernelRun {
  id: string;
  envId: string;
  kind: string;
  name: string;
  status: string;
  actor: string;
  errorMessage?: string;
  manualReason?: string;
  createdAt: string;
  startedAt?: string | null;
  finishedAt?: string | null;
  steps?: KernelRunStep[];
}

export const dispatchOpsFile = (
  env: string,
  body: { name?: string; hosts: string[]; path: string; content: string; executeUser?: string; group?: string; mode?: number },
) => api.post<KernelRun>(envApi(env, "/ops/file-dispatch"), body, { idempotencyKey: newIdempotencyKey() });

export const collectOpsFile = (env: string, body: { name?: string; hosts: string[]; path: string }) =>
  api.post<KernelRun>(envApi(env, "/ops/file-collect"), body, { idempotencyKey: newIdempotencyKey() });

export const executeOpsCommand = (
  env: string,
  body: { name?: string; hosts: string[]; scriptName: string; scriptDigest: string; scriptType: string; executeUser?: string; timeout?: number },
) => api.post<KernelRun>(envApi(env, "/ops/commands"), body, { idempotencyKey: newIdempotencyKey() });

// ───────────── 统一执行记录与内核控制 ─────────────

export interface UnifiedExecutionRecord {
  id: string;
  type: string;
  typeLabel: string;
  name: string;
  object: string;
  environment?: string;
  status: string;
  rawStatus: string;
  actor: string;
  summary?: string;
  detailPath: string;
  startedAt: string;
  finishedAt?: string | null;
}

export const useUnifiedExecutions = (env: string, type = "", status = "") =>
  useQuery({
    queryKey: opsKeys.executions(env, type, status),
    queryFn: () =>
      api.get<{ items: UnifiedExecutionRecord[]; total: number }>(envApi(env, "/executions"), {
        query: { type: type || undefined, status: status || undefined, limit: 200 },
      }),
    select: (d) => itemsOf(d),
  });

export const useExecutionRun = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: opsKeys.execution(env, id ?? ""),
    queryFn: () => api.get<KernelRun>(envApi(env, `/executions/${enc(id ?? "")}`)),
    enabled: !!id,
    refetchInterval: (q) => (q.state.data?.status === "running" || q.state.data?.status === "pending" ? 3_000 : false),
  });

export const executeKernelAction = (
  env: string,
  id: string,
  action: "cancel" | "retry" | "reconcile" | "confirm-succeeded" | "abandon",
  body: { targetId?: string; stepId?: string; rationale?: string } = {},
) => api.post<unknown>(envApi(env, `/executions/${enc(id)}/actions/${action}`), body, { idempotencyKey: newIdempotencyKey() });

// ───────────── 脚本仓库 ─────────────

export interface OpsScript {
  id: string;
  scriptName: string;
  scriptDesc: string;
  type: string;
  content: string;
  sha256: string;
  executeUser?: string;
  grade: string;
  status: string;
  statusLabel: string;
  digestMismatch?: boolean;
  warning?: string;
  updatedAt?: string;
}

export interface OpsScriptInput {
  scriptName: string;
  scriptDesc: string;
  type: string;
  content: string;
  executeUser: string;
  grade: string;
  paramRules: Record<string, string>;
  outputs: string[];
}

export interface ScriptPrecheckResult {
  ready: boolean;
  reason?: string;
  actionHint?: string;
  missingNodes?: string[];
}

export const useOpsScripts = (env: string) =>
  useQuery({
    queryKey: opsKeys.scripts(env),
    queryFn: () => api.get<{ items: OpsScript[] }>(envApi(env, "/ops/scripts")),
    select: (d) => itemsOf(d),
  });

export const saveOpsScript = (env: string, id: string | undefined, body: OpsScriptInput) =>
  id ? api.put<OpsScript>(envApi(env, `/ops/scripts/${enc(id)}`), body) : api.post<OpsScript>(envApi(env, "/ops/scripts"), body);

export const submitOpsScript = (env: string, id: string) => api.post<OpsScript>(envApi(env, `/ops/scripts/${enc(id)}/actions/submit`), {});

export const approveOpsScript = (env: string, id: string, sha256: string) =>
  api.post<OpsScript>(envApi(env, `/ops/scripts/${enc(id)}/actions/approve`), { sha256 });

export const revokeOpsScript = (env: string, id: string, comment = "") =>
  api.post<OpsScript>(envApi(env, `/ops/scripts/${enc(id)}/actions/revoke`), { comment });

export const precheckOpsScript = (env: string, body: { scriptId: string; targetHosts: string[] }) =>
  api.post<ScriptPrecheckResult>(envApi(env, "/ops/scripts/precheck"), body);

// ───────────── 软件仓库 ─────────────

export interface SoftwareArtifact {
  id: string;
  name: string;
  version: string;
  filename: string;
  sha256: string;
  size: number;
}

export const useSoftwarePackages = (env: string) =>
  useQuery({
    queryKey: opsKeys.packages(env),
    queryFn: () => api.get<{ items: SoftwareArtifact[] } | SoftwareArtifact[]>(envApi(env, "/artifacts")),
    select: (d) => itemsOf(d),
  });

export const uploadSoftwarePackage = (env: string, name: string, version: string, file: File) => {
  const fd = new FormData();
  fd.append("name", name);
  fd.append("version", version);
  fd.append("file", file);
  return api.post<SoftwareArtifact>(envApi(env, "/artifacts"), fd);
};

export const softwareDownloadUrl = (env: string, id: string) => apiUrl(envApi(env, `/artifacts/${enc(id)}/download`));

// ───────────── 执行账号 ─────────────

export interface ExecutionAccount {
  id: string;
  envId: string;
  name: string;
  username: string;
  authKind: "os_user" | "password" | "ssh_key" | string;
  hasSecret: boolean;
  description?: string;
  updatedAt: string;
}

export const useExecutionAccounts = (env: string) =>
  useQuery({
    queryKey: opsKeys.accounts(env),
    queryFn: () => api.get<{ items: ExecutionAccount[] }>(envApi(env, "/ops/accounts")),
    select: (d) => itemsOf(d),
  });

export const createExecutionAccount = (
  env: string,
  body: { name: string; username: string; authKind: string; secret?: string; description?: string },
) => api.post<ExecutionAccount>(envApi(env, "/ops/accounts"), body, { idempotencyKey: newIdempotencyKey() });

export const deleteExecutionAccount = (env: string, id: string) => api.delete<unknown>(envApi(env, `/ops/accounts/${enc(id)}`));
