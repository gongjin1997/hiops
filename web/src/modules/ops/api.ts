// 运维作业分组 API 与 React Query 封装（直连 /api/v1/environments/{env}/{ops/*,executions*,artifacts*}）。
import { useQuery } from '@tanstack/react-query'
import type { AccountCandidateListResponse, ExecutionAccountView } from '@/api/schema'
import { api, apiUrl, enc, itemsOf } from '@/lib/request/client'
import { msg } from '@/i18n'
import { ApiError, isApiError } from '@/lib/request/errors'
import { envApi } from '@/lib/env'
import type { RecordType } from '@/lib/executions/links'

export const opsKeys = {
  executions: (env: string, query: ExecutionQuery) => [env, 'ops', 'executions', query] as const,
  execution: (env: string, id: string) => [env, 'ops', 'execution', id] as const,
  scripts: (env: string) => [env, 'ops', 'scripts'] as const,
  packages: (env: string) => [env, 'ops', 'packages'] as const,
  accounts: (env: string) => [env, 'ops', 'accounts'] as const,
}

// ───────────── 运维作业发起（文件分发 / 文件收集 / 命令执行） ─────────────

export interface KernelRunTarget {
  id: string
  runId?: string
  stepId?: string
  output?: unknown
  targetKind: string
  targetKey: string
  serviceName?: string
  status: string
  attemptCount: number
  maxAttempts: number
  errorMessage?: string
}

export interface KernelRunStep {
  id: string
  runId?: string
  input?: { hosts?: unknown }
  stepKey: string
  name: string
  executorType: string
  status: string
  errorMessage?: string
  targets?: KernelRunTarget[]
}

export interface KernelRun {
  id: string
  envId: string
  kind: string
  name: string
  status: string
  actor: string
  actorType?: string
  errorMessage?: string
  manualReason?: string
  createdAt: string
  startedAt?: string | null
  finishedAt?: string | null
  steps?: KernelRunStep[]
}

export const dispatchOpsFile = (
  env: string,
  body: {
    name?: string
    hosts: string[]
    path: string
    content: string
    executeUser?: string
    group?: string
    mode?: number
    backup?: boolean
    confirmEnvironment?: string
  },
) => api.post<KernelRun>(envApi(env, '/ops/file-dispatch'), body, { idempotent: true })

export const collectOpsFile = (
  env: string,
  body: { name?: string; hosts: string[]; path: string; confirmEnvironment?: string },
  signal: AbortSignal,
) => api.post<KernelRun>(envApi(env, '/ops/file-collect'), body, { signal, idempotent: true })

export const collectionPath = (env: string, run: string, target: string) =>
  envApi(env, `/ops/file-collect/${enc(run)}/targets/${enc(target)}/download`)

export const executeOpsCommand = (
  env: string,
  body: {
    name?: string
    hosts: string[]
    scriptName: string
    scriptDigest: string
    scriptType: string
    executeUser?: string
    timeout?: number
    confirmEnvironment?: string
  },
) => api.post<KernelRun>(envApi(env, '/ops/commands'), body, { idempotent: true })

// ───────────── 统一执行记录与内核控制 ─────────────

export interface UnifiedExecutionRecord {
  id: string
  type: string
  typeLabel: string
  name: string
  object: string
  environment?: string
  status: string
  rawStatus: string
  actor: string
  summary?: string
  detailPath: string
  startedAt: string
  finishedAt?: string | null
}

type ExecutionQuery = {
  from?: string
  to?: string
  status?: string
  type?: string
  q?: string
  limit: number
  offset: number
}

// 列表里有进行中的执行时每 15 秒刷新一次，都到终态后停（DESIGN.md「页面模式」的列表、DESIGN.md「刷新与实时数据」）
const ACTIVE_EXECUTION = new Set(['queued', 'pending', 'running', 'paused', 'cancelling'])

export const useUnifiedExecutions = (env: string, query: ExecutionQuery, zone: string) =>
  useQuery({
    queryKey: [...opsKeys.executions(env, query), zone],
    staleTime: 0,
    queryFn: ({ signal }) =>
      api.get<{ items: UnifiedExecutionRecord[]; total: number }>(envApi(env, '/executions'), {
        query,
        signal,
      }),
    refetchInterval: (q) =>
      q.state.data?.items?.some((r) => ACTIVE_EXECUTION.has(r.status)) ? 15_000 : false,
  })

interface CheckDetail {
  triggerType: string
  status: string
  passRate: number
  summary: string
  startedBy?: string
  startedAt: string
  finishedAt?: string
  results?: { id?: number; checkName: string; verdict: string; attempt: number; message: string }[]
}

export function useCheckDetail(env: string, id: string) {
  return useQuery({
    queryKey: [env, 'ops', 'check', id],
    staleTime: 0,
    queryFn: () => api.get<CheckDetail>(envApi(env, `/check-runs/${enc(id)}`)),
  })
}

interface RecordDetail {
  type: RecordType
  status: string
  detail: {
    name?: string
    jobName?: string
    actor?: string
    owner?: string
    startedAt?: string
    endedAt?: string
    revision?: number
    steps?: { key: string; status: string; reason: string }[]
    items?: { serviceId: string; status: string; position: number }[]
  }
}

export function useRecordDetail(env: string, type: RecordType, id: string) {
  return useQuery({
    queryKey: [env, 'ops', 'record', type, id],
    staleTime: 0,
    queryFn: () => api.get<RecordDetail>(envApi(env, `/executions/${type}/${enc(id)}`)),
  })
}

export const useExecutionRun = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: opsKeys.execution(env, id ?? ''),
    queryFn: () => api.get<KernelRun>(envApi(env, `/executions/${enc(id ?? '')}`)),
    enabled: !!id,
    refetchInterval: (q) =>
      q.state.data?.status === 'running' || q.state.data?.status === 'pending' ? 3_000 : false,
  })

export const executeKernelAction = (
  env: string,
  id: string,
  action: 'cancel' | 'retry' | 'reconcile' | 'confirm-succeeded' | 'abandon',
  body: { targetId?: string; stepId?: string; rationale?: string } = {},
) =>
  api.post<unknown>(envApi(env, `/executions/${enc(id)}/actions/${action}`), body, {
    idempotent: true,
  })

// ───────────── 脚本仓库 ─────────────

export interface OpsScript {
  id: string
  appId: string
  paramRules: Record<string, string>
  outputs: string[]
  scriptName: string
  scriptDesc: string
  type: string
  content: string
  sha256: string
  executeUser?: string
  grade: string
  status: string
  statusLabel: string
  digestMismatch?: boolean
  warning?: string
  updatedAt?: string
}

export interface OpsScriptInput {
  scriptName: string
  scriptDesc: string
  type: string
  content: string
  executeUser: string
  grade: string
  paramRules: Record<string, string>
  outputs: string[]
}

export interface ScriptPrecheckResult {
  ready: boolean
  reason?: string
  actionHint?: string
  missingNodes?: string[]
}

export const revokeOpsScript = (env: string, id: string, comment = '') =>
  api.post<OpsScript>(envApi(env, `/ops/scripts/${enc(id)}/actions/revoke`), { comment })

export const precheckOpsScript = (env: string, body: { scriptId: string; targetHosts: string[] }) =>
  api.post<ScriptPrecheckResult>(envApi(env, '/ops/scripts/precheck'), body)

// ───────────── 软件仓库 ─────────────

export interface SoftwareArtifact {
  id: string
  name: string
  version: string
  filename: string
  sha256: string
  size: number
}

export const useSoftwarePackages = (env: string) =>
  useQuery({
    queryKey: opsKeys.packages(env),
    queryFn: () =>
      api.get<{ items: SoftwareArtifact[] } | SoftwareArtifact[]>(envApi(env, '/artifacts')),
    select: (d) => itemsOf(d),
  })

export const uploadSoftwarePackage = (
  env: string,
  name: string,
  version: string,
  file: File,
  signal?: AbortSignal,
) => {
  const fd = new FormData()
  fd.append('name', name)
  fd.append('version', version)
  fd.append('file', file)
  return api.post<SoftwareArtifact>(envApi(env, '/artifacts'), fd, { signal })
}

export const softwareDownloadUrl = (env: string, id: string) =>
  apiUrl(envApi(env, `/artifacts/${enc(id)}/download`))

// ───────────── 执行账号 ─────────────

// 候选 id 是执行用户名。账号管理列表的 id 是记录主键，不能混用。
export function readAccountCandidates(env: string, q: string, cursor: string, signal: AbortSignal) {
  return api.get<AccountCandidateListResponse>(envApi(env, '/ops/accounts/candidates'), {
    query: { q, limit: 20, cursor },
    signal,
  })
}

export type ExecutionAccount = Required<
  Pick<
    ExecutionAccountView,
    'id' | 'envId' | 'name' | 'username' | 'authKind' | 'hasSecret' | 'updatedAt'
  >
> &
  Pick<ExecutionAccountView, 'description'>

// 管理列表、按号详情共用脱敏投影。凭据及未声明字段均不得进入查询缓存。
function accountView(row: ExecutionAccountView, env: string): ExecutionAccount {
  if (
    !row ||
    typeof row.id !== 'string' ||
    !row.id.trim() ||
    row.envId !== env ||
    typeof row.name !== 'string' ||
    typeof row.username !== 'string' ||
    typeof row.authKind !== 'string' ||
    typeof row.hasSecret !== 'boolean' ||
    'secret' in row ||
    'secret_enc' in row ||
    'secretEnc' in row ||
    typeof row.updatedAt !== 'string' ||
    (row.description !== undefined && typeof row.description !== 'string')
  )
    throw new Error(msg.ops.accountChoice.failed)
  const { id, envId, name, username, authKind, hasSecret, description, updatedAt } = row
  return { id, envId, name, username, authKind, hasSecret, description, updatedAt }
}

export function useExecutionAccount(env: string, scope: string, id: string) {
  return useQuery({
    queryKey: [...opsKeys.accounts(env), 'detail', scope, id],
    gcTime: 0,
    staleTime: 0,
    retry: false,
    queryFn: async ({ signal }) => {
      const record = await api
        .get<ExecutionAccountView>(envApi(env, '/ops/accounts/' + enc(id)), {
          signal,
          expectedStatus: 200,
          get skipAuthRedirect() {
            return signal.aborted
          },
        })
        .catch((error) => {
          const status = isApiError(error) ? error.status : 0
          throw new ApiError(
            status,
            status === 404
              ? msg.ops.accounts.gone
              : status === 401 || status === 403
                ? msg.ops.accountChoice.denied
                : msg.ops.accountChoice.failed,
          )
        })
      const account = accountView(record, env)
      if (account.id !== id) throw new Error(msg.ops.accountChoice.failed)
      return account
    },
  })
}

type AccountPage = { items: ExecutionAccount[]; total: number; page: number; pageSize: number }

// 管理记录按账号编号分页。同名账号不能像作业候选那样按用户名合并。
export function useExecutionAccountPage(
  env: string,
  scope: string,
  page: number,
  pageSize: number,
  q: string,
) {
  const query = { page, pageSize, q: q.trim() || undefined }
  return useQuery({
    queryKey: [...opsKeys.accounts(env), 'management', scope, query],
    gcTime: 0,
    staleTime: 0,
    retry: false,
    queryFn: async ({ signal }): Promise<AccountPage> => {
      const fail = msg.ops.accountChoice.failed
      const data = await api
        .get<AccountPage>(envApi(env, '/ops/accounts'), {
          query,
          signal,
          expectedStatus: 200,
          get skipAuthRedirect() {
            return signal.aborted
          },
        })
        .catch((error) => {
          if (!isApiError(error)) throw new Error(fail)
          const { status, details } = error
          if (status === 500)
            throw new ApiError(
              status,
              '',
              '',
              details.requestId ? { requestId: details.requestId } : {},
            )
          if (status === 403) throw new ApiError(status, msg.ops.accountChoice.denied)
          if (status === 404) throw new ApiError(status, msg.shell.states.envGoneTitle)
          if (
            status === 400 &&
            typeof details.field === 'string' &&
            ['page', 'pageSize', 'q'].includes(details.field)
          )
            throw new ApiError(status, msg.ops.accountChoice.expired)
          throw new ApiError(status, fail)
        })
      if (
        !Array.isArray(data?.items) ||
        data.page !== page ||
        data.pageSize !== pageSize ||
        !Number.isSafeInteger(data.total) ||
        data.total < 0 ||
        data.items.length !== Math.min(pageSize, Math.max(0, data.total - (page - 1) * pageSize))
      )
        throw new Error(fail)
      const ids = new Set<string>()
      const items = data.items.map((row) => {
        const account = accountView(row, env)
        if (ids.has(account.id)) throw new Error(fail)
        ids.add(account.id)
        return account
      })
      return { items, page, pageSize, total: data.total }
    },
  })
}

export const createExecutionAccount = (
  env: string,
  body: { name: string; username: string; authKind: string; secret?: string; description?: string },
) => api.post<ExecutionAccount>(envApi(env, '/ops/accounts'), body, { idempotent: true })

export const deleteExecutionAccount = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/ops/accounts/${enc(id)}`))
