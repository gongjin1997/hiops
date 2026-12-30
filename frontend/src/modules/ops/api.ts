// 运维作业分组 API 与 React Query 封装（直连 /api/v1/environments/{env}/{ops/*,executions*,artifacts*}）。
import { useQuery } from '@tanstack/react-query'
import type {
  AccountCandidateListResponse,
  CatalogArtifact as SoftwareArtifact,
  CatalogArtifactList,
  CheckRun,
  ExecutionAccountPage,
  ExecutionAccountView,
  ExecutionRecordDetail,
  ExecutionRecordPage,
  FileCollectRequest,
  FileDispatchRequest,
  OpsCommandRequest,
  OpsScriptPrecheckRequest,
  Run as KernelRun,
  ScriptPrecheckResult,
  ScriptRecord as OpsScript,
  SoftwareArchiveReceipt,
  Step as KernelRunStep,
  Target as KernelRunTarget,
} from '@/api/schema'
import { warehousePackages } from '@/domain/RepositoryFiles/catalog'
import { api, apiUrl, enc, newIdempotencyKey } from '@/lib/request/client'
import { msg } from '@/i18n'
import { ApiError, isApiError } from '@/lib/request/errors'
import { envApi } from '@/lib/env'
import { validRunId, type RecordType } from '@/lib/executions/links'
import { detailInterval, listInterval } from '@/lib/executions/state'

export const opsKeys = {
  executions: (env: string) => [env, 'ops', 'executions'] as const,
  execution: (env: string, id: string) => [env, 'ops', 'execution', id] as const,
  scripts: (env: string) => [env, 'ops', 'scripts'] as const,
  accounts: (env: string) => [env, 'ops', 'accounts'] as const,
}

// ───────────── 运维作业发起（文件分发 / 文件收集 / 命令执行） ─────────────

export type { KernelRun, KernelRunStep, KernelRunTarget }

export type JobIntent = { input: string; key: string }

type JobRequest = {
  commands: OpsCommandRequest
  'file-dispatch': FileDispatchRequest
  'file-collect': FileCollectRequest
}

// Keep one key for an unchanged submission until its admission is known.
export async function submitJob<K extends keyof JobRequest>(
  env: string,
  action: K,
  body: JobRequest[K],
  intent: { current: JobIntent | null },
  signal: AbortSignal,
  current: () => boolean,
) {
  const input = JSON.stringify([env, action, body])
  if (intent.current?.input !== input) intent.current = { input, key: newIdempotencyKey() }
  const run = await api.post<KernelRun>(envApi(env, '/ops/' + action), body, {
    expectedStatus: 202,
    signal,
    idempotencyKey: intent.current.key,
    get skipAuthRedirect() {
      return !current()
    },
  })
  if (
    !current() ||
    typeof run?.id !== 'string' ||
    !validRunId(run.id) ||
    run.envId !== env ||
    run.kind !== 'ops_job' ||
    run.status !== 'pending'
  )
    throw new Error()
  return run.id
}

export const collectionPath = (env: string, run: string, target: string) =>
  envApi(env, `/ops/file-collect/${enc(run)}/targets/${enc(target)}/download`)

// ───────────── 统一执行记录与内核控制 ─────────────

type ExecutionQuery = {
  from?: string
  to?: string
  status?: string
  type?: string
  q?: string
  limit: number
  offset: number
}

export const useUnifiedExecutions = (env: string, query: ExecutionQuery, zone: string) =>
  useQuery({
    queryKey: [...opsKeys.executions(env), query, zone],
    staleTime: 0,
    queryFn: ({ signal }) =>
      api.get<ExecutionRecordPage>(envApi(env, '/executions'), {
        query,
        signal,
      }),
    refetchInterval: (q) => (q.state.error ? false : listInterval(q.state.data?.items)),
  })

type RunResources = { 'check-runs': CheckRun; executions: KernelRun }

async function readRun<K extends keyof RunResources>(
  env: string,
  resource: K,
  id: string,
  signal: AbortSignal,
) {
  const run = await api.get<RunResources[K]>(envApi(env, `/${resource}/${enc(id)}`), { signal })
  if (run?.id !== id || run.envId !== env) throw new Error(msg.ops.runs.mismatch)
  return run
}

export function useCheckDetail(env: string, id: string) {
  return useQuery({
    queryKey: [env, 'ops', 'check', id],
    staleTime: 0,
    queryFn: ({ signal }) => readRun(env, 'check-runs', id, signal),
  })
}

export function useRecordDetail(env: string, type: RecordType, id: string) {
  return useQuery({
    queryKey: [env, 'ops', 'record', type, id],
    staleTime: 0,
    queryFn: async ({ signal }) => {
      const record = await api.get<ExecutionRecordDetail>(
        envApi(env, `/executions/${type}/${enc(id)}`),
        { signal },
      )
      if (record?.id !== id || record.type !== type) throw new Error(msg.ops.runs.mismatch)
      return record
    },
  })
}

export const useExecutionRun = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: opsKeys.execution(env, id ?? ''),
    queryFn: ({ signal }) => readRun(env, 'executions', id ?? '', signal),
    enabled: !!id,
    refetchInterval: (q) => (q.state.error ? false : detailInterval(q.state.data?.status)),
  })

export const executeKernelAction = (
  env: string,
  id: string,
  action: 'cancel' | 'retry' | 'reconcile' | 'confirm-succeeded' | 'abandon',
  body: {
    targetId?: string
    stepId?: string
    rationale?: string
    confirmEnvironment?: string
  } = {},
) =>
  api.post<unknown>(envApi(env, `/executions/${enc(id)}/actions/${action}`), body, {
    idempotent: true,
  })

// ───────────── 脚本仓库 ─────────────

export type { OpsScript }

export interface OpsScriptInput {
  scriptName: string
  scriptDesc: string
  type: string
  content: string
  executeUser: string
  grade: string
  paramRules: Record<string, string>
}

export const revokeOpsScript = (env: string, id: string, comment = '') =>
  api.post<OpsScript>(envApi(env, `/ops/scripts/${enc(id)}/actions/revoke`), { comment })

export const precheckOpsScript = (env: string, body: OpsScriptPrecheckRequest) =>
  api.post<ScriptPrecheckResult>(envApi(env, '/ops/scripts/precheck'), body)

// ───────────── 软件仓库 ─────────────

export type { SoftwareArtifact }

export const useSoftwarePackages = (env: string) =>
  useQuery({
    queryKey: warehousePackages(env),
    queryFn: ({ signal }) => api.get<CatalogArtifactList>(envApi(env, '/artifacts'), { signal }),
    select: (data) => data.items,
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

export const uploadSoftwareArchive = (env: string, id: string, file: File, signal: AbortSignal) =>
  api.put<SoftwareArchiveReceipt>(
    envApi(env, `/artifacts/${enc(id)}/archive`),
    file.slice(0, file.size, 'application/octet-stream'),
    { signal },
  )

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
  Pick<ExecutionAccountView, 'id' | 'envId' | 'name' | 'username' | 'updatedAt'>
> &
  Pick<ExecutionAccountView, 'description'>

// 管理列表、按号详情共用这份核对，未声明的字段不进查询缓存。
function accountView(row: ExecutionAccountView, env: string): ExecutionAccount {
  if (
    !row ||
    typeof row.id !== 'string' ||
    !row.id.trim() ||
    row.envId !== env ||
    typeof row.name !== 'string' ||
    typeof row.username !== 'string' ||
    typeof row.updatedAt !== 'string' ||
    (row.description !== undefined && typeof row.description !== 'string')
  )
    throw new Error(msg.ops.accountChoice.failed)
  const { id, envId, name, username, description, updatedAt } = row
  return { id, envId, name, username, description, updatedAt }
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
    queryFn: async ({ signal }) => {
      const fail = msg.ops.accountChoice.failed
      const data = await api
        .get<ExecutionAccountPage>(envApi(env, '/ops/accounts'), {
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
  body: { name: string; username: string; description?: string },
) => api.post<ExecutionAccount>(envApi(env, '/ops/accounts'), body, { idempotent: true })

export const deleteExecutionAccount = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/ops/accounts/${enc(id)}`))
