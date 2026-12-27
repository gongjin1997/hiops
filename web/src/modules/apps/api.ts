// 应用部署分组 API 与 React Query 封装（直连后端 /api/v1/environments/{env}/deploy/*）。
import type {
  CandidateListResponse,
  ComponentArchive,
  ComponentExpansion,
  ComponentInput,
  ComponentList,
  ComponentRecord,
  ComponentUpdate,
  ComponentVersion,
  TemplateParam as WireParam,
  TemplateStep as WireStep,
} from '@/api/schema'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api, enc, itemsOf, request } from '@/lib/request/client'
import { envApi, envKeys, useCurrentEnvironment, type Environment } from '@/lib/env'
import { detailInterval, listInterval } from '@/lib/executions/state'
import { readHostSteps } from './hostOperations/accounts'
import V from './versions/messages.json'
import type { Draft } from './versions/requests'
import type { RawRunEvent } from './util'

export const appsKeys = {
  stepTypes: (env: string) => [env, 'apps', 'step-types'] as const,
  templates: (env: string) => [env, 'apps', 'templates'] as const,
  template: (env: string, id: string) => [env, 'apps', 'template', id] as const,
  templateStackOps: (env: string, id: string, version: string) =>
    [env, 'apps', 'template-ops', id, version] as const,
  components: (env: string) => [env, 'apps', 'components'] as const,
  runGroups: (env: string) => [env, 'apps', 'run-groups'] as const,
  stacks: (env: string) => [env, 'apps', 'stacks'] as const,
  stack: (env: string, id: string) => [env, 'apps', 'stack', id] as const,
  stackLogs: (env: string, id: string) => [env, 'apps', 'stack-logs', id] as const,
  stackOps: (env: string, id: string) => [env, 'apps', 'stack-ops', id] as const,
  scripts: (env: string) => [env, 'ops', 'scripts'] as const,
}

// ───────────── 步骤类型与模板 ─────────────

export interface StepInputField {
  fields?: StepInputField[]
  key: string
  type: string
  required: boolean
  choice?: string
  requiredFor?: string[]
  unavailableReason?: string
}

export interface StepTypeDescriptor {
  inputFields?: StepInputField[]
  type: string
  displayName: string
  category: string
  targetsHosts: boolean
  description?: string
  available?: boolean
  unavailableReason?: string
  fixPath?: string
  deprecated?: boolean
  requires?: string[]
}

// 读取和编排中的步骤均有名称、类型和键，来源快照与 config 分开保存。
export interface TemplateStep extends WireStep {
  legacyCustom?: boolean
  key: string
  name: string
  type: string
}

// 旧模板可能缺类型或带历史类型，读回保留原值，编辑选项只提供当前三类。
export type TemplateParam = Omit<WireParam, 'type'> & { type?: string }

export interface DeployTemplate {
  revision?: string
  id: string
  name: string
  version: string
  description?: string
  readOnly: boolean
  sourceVersionId?: string
  parameters: TemplateParam[]
  steps: TemplateStep[]
  createdBy?: string
  updatedAt?: string
}

export type ComponentTemplate = Omit<ComponentRecord, 'steps'> & { steps: TemplateStep[] }

export interface RunGroupMember {
  templateVersion?: string
  key: string
  templateId: string
  name?: string
  dependsOn?: string[]
}

export interface RunGroup {
  id: string
  name: string
  description?: string
  members: RunGroupMember[]
  updatedAt?: string
  /** 当前版本；旧记录读作 v1。修订在修改、另存新版本和删除时回传，内容一变就变 */
  version?: string
  revision?: string
  updatedBy?: string
}

export interface ExecTarget {
  id: string
  targetKind: string
  targetKey: string
  serviceName?: string
  status: string
  attemptCount: number
  maxAttempts: number
  errorMessage?: string
  receipt?: Record<string, unknown>
  output?: Record<string, unknown>
}

export interface ExecStep {
  id: string
  stepKey: string
  name: string
  executorType: string
  position: number
  status: string
  errorMessage?: string
  startedAt?: string | null
  finishedAt?: string | null
  targets?: ExecTarget[]
}

export interface ExecRun {
  id: string
  envId: string
  kind: string
  name: string
  status: string
  errorMessage?: string
  createdAt: string
  startedAt?: string | null
  finishedAt?: string | null
  steps?: ExecStep[]
}

export interface TemplateBinding {
  templateId?: string
  templateName?: string
  templateVersion?: string
  templateRevision?: string
  sourceVersionId?: string
}
export type StackMember = TemplateBinding & { key: string }

export interface DeployStack extends TemplateBinding {
  members?: StackMember[]
  id: string
  name: string
  runGroupId?: string
  runGroupVersion?: string
  serviceName?: string
  executionRunId: string
  status: string
  parameters?: Record<string, string>
  createdBy?: string
  createdAt?: string
  run?: ExecRun
}

export interface StackOpsCommand {
  id?: string
  commandName: string
  scriptId: string
  scriptName?: string
  scriptStatus?: string
  paramMappings?: Record<string, string>
  timeoutSeconds: number
  execUser?: string
}

export interface StackOpsCheck {
  id?: string
  name: string
  checkType: string
  config: Record<string, unknown>
  timeoutSeconds: number
}

export interface StackOpsConfig {
  templateId: string
  templateVersion: string
  commands: StackOpsCommand[]
  statusChecks: StackOpsCheck[]
  hasNewerOpsConfig?: boolean
}

export interface StackOpsView {
  stackId: string
  hostName?: string
  hostIp?: string
  runningStatus?: string
  serviceStatus?: string
  lastStatusCheckAt?: string | null
  bindingState?: string
  checkState?: string
  checkBinding?: string
  checkSequence?: number
  commandExecutionAvailable?: boolean
  commandBinding?: string
  commandTarget?: { memberId: string; hostName: string; channel: string }
  commandTargets?: { memberId: string; hostName: string; channel: string }[]
  commandUnavailableReason?: string
  members?: { memberId: string; hostName: string }[]
  statusCheckResults?: unknown[]
  templateId?: string
  templateVersion?: string
  hasNewerOpsConfig?: boolean
  commands: Pick<StackOpsCommand, 'id' | 'commandName' | 'scriptStatus'>[]
  statusChecks: Pick<StackOpsCheck, 'id' | 'name' | 'checkType' | 'timeoutSeconds'>[]
}

export interface RegisteredScriptOption {
  id: string
  scriptName?: string
  paramRules?: Record<string, string>
  sha256?: string
  digestMismatch?: boolean
  executeUser?: string
  name: string
  type?: string
  scriptStatus?: string
  status?: string
}

export async function readStepTypes(env: string, app: string | undefined, signal: AbortSignal) {
  type Context = { envId?: string; environmentId?: string; appId?: string }
  const matches = (value: Context) =>
    (value.envId === undefined || value.envId === env) &&
    (value.environmentId === undefined || value.environmentId === env) &&
    (value.appId === undefined || value.appId === app)
  const data = await api.get<Context & { items: (StepTypeDescriptor & Context)[] }>(
    envApi(env, '/deploy/step-types'),
    {
      signal,
      expectedStatus: 200,
      headers: { 'Cache-Control': 'no-store' },
      get skipAuthRedirect() {
        return signal.aborted
      },
    },
  )
  if (
    !Array.isArray(data?.items) ||
    !matches(data) ||
    data.items.some(
      (d) =>
        !d ||
        !matches(d) ||
        typeof d.type !== 'string' ||
        !d.type.trim() ||
        d.type !== d.type.trim() ||
        (d.displayName !== undefined && typeof d.displayName !== 'string') ||
        (d.description !== undefined && typeof d.description !== 'string') ||
        (d.unavailableReason !== undefined && typeof d.unavailableReason !== 'string'),
    ) ||
    new Set(data.items.map((d) => d.type)).size !== data.items.length
  )
    throw new Error(V.unavailable)
  return { items: data.items }
}

export function useStepTypes(env: string) {
  const client = useQueryClient()
  return useQuery({
    queryKey: appsKeys.stepTypes(env),
    queryFn: ({ signal }) => {
      const current = client.getQueryData<Environment[]>(envKeys.list)?.find((e) => e.id === env)
      return readStepTypes(env, current?.appId, signal)
    },
    select: (d) => d.items,
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
}

function useAppKey(env: string, base: readonly string[]) {
  const current = useCurrentEnvironment().env
  return [...base, current?.id === env ? current.appId : undefined]
}

export const createTemplate = (env: string, body: Draft, idempotencyKey: string) =>
  api.post<DeployTemplate>(envApi(env, '/deploy/templates'), body, { idempotencyKey })

export const updateTemplate = (
  env: string,
  id: string,
  body: Draft & { expectedRevision: string },
) => api.put<DeployTemplate>(envApi(env, `/deploy/templates/${enc(id)}`), body)

export const saveAsTemplate = (
  env: string,
  id: string,
  body: { name: string; version?: string; description?: string },
  query: { version: string; revision: string },
  idempotencyKey: string,
) =>
  api.post<DeployTemplate>(envApi(env, `/deploy/templates/${enc(id)}/save-as`), body, {
    idempotencyKey,
    query,
  })

export const exportTemplate = (
  env: string,
  id: string,
  query: { version: string; revision: string },
) =>
  api.get<{ formatVersion: number; template: DeployTemplate }>(
    envApi(env, `/deploy/templates/${enc(id)}/export`),
    { query },
  )

export const importTemplate = (env: string, template: DeployTemplate) =>
  api.post<DeployTemplate>(
    envApi(env, '/deploy/templates/import'),
    { template },
    { idempotent: true },
  )

export const useTemplateStackOps = (env: string, templateId: string | undefined, version: string) =>
  useQuery({
    queryKey: useAppKey(env, appsKeys.templateStackOps(env, templateId ?? '', version)),
    queryFn: async ({ signal }) => {
      const result = await api.get<StackOpsConfig>(
        envApi(env, `/deploy/templates/${enc(templateId ?? '')}/stack-ops`),
        { query: { version }, signal },
      )
      if (result?.templateId !== templateId || result.templateVersion !== version)
        throw new Error(V.unavailable)
      return result
    },
    enabled: !!templateId && !!version,
    retry: false,
  })

export const saveTemplateStackOps = (
  env: string,
  templateId: string,
  version: string,
  body: { templateVersion: string; commands: StackOpsCommand[]; statusChecks: StackOpsCheck[] },
) =>
  api.put<StackOpsConfig>(envApi(env, `/deploy/templates/${enc(templateId)}/stack-ops`), body, {
    query: { version },
  })

export const useRegisteredScripts = (env: string) =>
  useQuery({
    queryKey: appsKeys.scripts(env),
    queryFn: () => api.get<{ items: RegisteredScriptOption[] }>(envApi(env, '/ops/scripts')),
    select: (d) => itemsOf(d),
    retry: false,
  })

// ───────────── 组件与运行组 ─────────────

type ComponentQuery = { q: string; page: number; pageSize: number; usableOnly?: boolean }
const componentPath = (env: string, id: string) => envApi(env, `/deploy/components/${enc(id)}`)

export const readConnections = (env: string, q: string, cursor: string, signal: AbortSignal) =>
  api.get<CandidateListResponse>(envApi(env, '/database-connections/candidates'), {
    query: { q, limit: 30, cursor },
    signal,
  })

export const useComponents = (env: string, query: ComponentQuery) =>
  useQuery({
    queryKey: [...appsKeys.components(env), query],
    queryFn: ({ signal }) =>
      api.get<ComponentList>(envApi(env, '/deploy/components'), { query, signal }),
    gcTime: 0,
    retry: false,
  })

export const useComponent = (env: string, id: string, view = false) =>
  useQuery({
    queryKey: [env, 'apps', 'component', id, view],
    queryFn: ({ signal }) =>
      api.get<ComponentTemplate>(componentPath(env, id), { signal }).then(readHostSteps),
    enabled: !!id,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })

export function saveComponent(env: string, body: ComponentInput, original?: ComponentRecord) {
  if (!original)
    return api.post<ComponentRecord>(envApi(env, '/deploy/components'), body, { idempotent: true })
  const update: ComponentUpdate = { ...body, revision: original.revision }
  return api.put<ComponentRecord>(componentPath(env, original.id), update)
}

export const importComponent = (env: string, archive: ComponentArchive) =>
  api.post<ComponentRecord>(envApi(env, '/deploy/components/import'), archive, { idempotent: true })

export const exportComponent = (env: string, id: string) =>
  api.get<Blob>(componentPath(env, id) + '/export', { responseType: 'blob' })

export const deleteComponent = (env: string, item: ComponentRecord) =>
  api.delete<unknown>(componentPath(env, item.id), { query: { revision: item.revision } })

export function expandComponent(env: string, item: ComponentRecord, signal: AbortSignal) {
  const version: ComponentVersion = { revision: item.revision }
  return api.post<ComponentExpansion>(componentPath(env, item.id) + '/expand', version, { signal })
}

export const useRunGroups = (env: string, enabled = true) =>
  useQuery({
    queryKey: useAppKey(env, appsKeys.runGroups(env)),
    enabled,
    queryFn: () => api.get<{ items: RunGroup[] }>(envApi(env, '/deploy/run-groups')),
    select: (d) => itemsOf(d),
  })

export const createRunGroup = (
  env: string,
  body: { name: string; description?: string; members: RunGroupMember[] },
  idempotencyKey: string,
) => api.post<RunGroup>(envApi(env, '/deploy/run-groups'), body, { idempotencyKey })

export const executeRunGroup = (
  env: string,
  id: string,
  body: {
    version?: string
    confirmEnvironment?: string
    name?: string
    serviceName?: string
    parameters?: Record<string, string>
  },
  idempotencyKey: string,
) =>
  api.post<DeployStack>(envApi(env, `/deploy/run-groups/${enc(id)}/execute`), body, {
    idempotencyKey,
  })

// ───────────── 堆栈与堆栈运维 ─────────────

/** 部署堆栈按创建倒序分页；q 和类型在服务端过滤，before 取更早的一页。 */
export const useStacks = (
  env: string,
  filter: { q?: string; kind?: string; before?: string } = {},
) => {
  const scope = useAppKey(env, appsKeys.stacks(env))
  return useQuery({
    queryKey: [...scope, filter.q ?? '', filter.kind ?? '', filter.before ?? ''],
    queryFn: ({ signal }) =>
      api.get<{ items: DeployStack[] | null; nextCursor?: string }>(envApi(env, '/deploy/stacks'), {
        signal,
        query: {
          q: filter.q || undefined,
          kind: filter.kind || undefined,
          before: filter.before || undefined,
        },
      }),
    select: (d) => ({ items: itemsOf(d), nextCursor: d.nextCursor }),
    refetchInterval: (q) => (q.state.error ? false : listInterval(q.state.data?.items)),
    // 搜索和翻页可以沿用上一页，切换环境或绑定应用时先清空旧对象和操作。
    placeholderData: (prev, prior) =>
      prior && scope.every((key, idx) => prior.queryKey[idx] === key) ? prev : undefined,
  })
}

export const useStack = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: useAppKey(env, appsKeys.stack(env, id ?? '')),
    queryFn: ({ signal }) =>
      api.get<DeployStack>(envApi(env, `/deploy/stacks/${enc(id ?? '')}`), { signal }),
    enabled: !!id,
    refetchInterval: (q) => (q.state.error ? false : detailInterval(q.state.data?.status)),
  })

export const useStackLogs = (env: string, id: string | undefined, run?: string, status?: string) =>
  useQuery({
    // 状态切换后再取一次日志，避免最后一轮请求早于终态回执返回。
    queryKey: [...useAppKey(env, appsKeys.stackLogs(env, id ?? '')), run, status],
    queryFn: ({ signal }) =>
      api.get<{ stackId: string; executionRunId: string; events: RawRunEvent[] }>(
        envApi(env, `/deploy/stacks/${enc(id ?? '')}/logs`),
        { signal },
      ),
    enabled: !!id,
    staleTime: 0,
    refetchInterval: (q) => (q.state.error ? false : detailInterval(status)),
  })

export const createStack = (
  env: string,
  body: {
    name?: string
    templateId: string
    templateVersion: string
    serviceName?: string
    parameters?: Record<string, string>
    confirmEnvironment?: string
  },
  idempotencyKey: string,
) => api.post<DeployStack>(envApi(env, '/deploy/stacks'), body, { idempotencyKey })

/** 堆栈命令：终止、重试、续跑，以及待核对结果的核对、确认成功、确认失败（P-08）。 */
export type StackAction =
  'cancel' | 'retry' | 'resume' | 'reconcile' | 'confirm-succeeded' | 'abandon'

export const executeStackAction = (
  env: string,
  id: string,
  action: StackAction,
  body: {
    stepId?: string
    targetId?: string
    rationale?: string
    confirmEnvironment?: string
  } = {},
) =>
  api.post<DeployStack>(envApi(env, `/deploy/stacks/${enc(id)}/actions/${action}`), body, {
    idempotent: true,
  })

export const readStackOps = (env: string, stackId: string, signal: AbortSignal) =>
  api.get<StackOpsView>(envApi(env, `/deploy/stacks/${enc(stackId)}/ops`), {
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted
    },
  })

const commandPath = (env: string, stackId: string, commandName: string) =>
  envApi(env, `/deploy/stacks/${enc(stackId)}/ops/commands/${enc(commandName)}`)

export const runStackOpsCommand = (
  env: string,
  stackId: string,
  commandName: string,
  body: { confirmEnvironment?: string; expectedBinding?: string },
  signal: AbortSignal,
) =>
  request<unknown>('POST', commandPath(env, stackId, commandName) + '/run', {
    body,
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted
    },
  })

export const readStackCommandJob = (
  env: string,
  stackId: string,
  commandName: string,
  jobId: string,
  signal: AbortSignal,
) =>
  api.get<unknown>(commandPath(env, stackId, commandName) + '/jobs/' + enc(jobId), {
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted
    },
  })

export const triggerStackOpsStatusCheck = (
  env: string,
  stackId: string,
  body: { expectedBinding: string; expectedCheckSequence: number; confirmEnvironment?: string },
  signal: AbortSignal,
) =>
  request<Record<string, unknown>>(
    'POST',
    envApi(env, `/deploy/stacks/${enc(stackId)}/ops/status/check`),
    {
      body,
      signal,
      expectedStatus: 200,
      get skipAuthRedirect() {
        return signal.aborted
      },
    },
  )
