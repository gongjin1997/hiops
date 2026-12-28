// 应用部署分组 API 与 React Query 封装（直连后端 /api/v1/environments/{env}/deploy/*）。
import type {
  ComponentArchive,
  ComponentInput,
  ComponentList,
  ComponentRecord,
  ComponentUpdate,
  ComponentVersion,
  DeployRunGroupExecuteRequest,
  DeployRunGroupList,
  DeployStackActionRequest,
  DeployStackCreateRequest,
  DeployStepTypeList,
  DeployTemplateImportRequest,
  DeployTemplateList,
  DeployTemplateListItem,
  DeployTemplateSaveAsRequest,
  RunGroupMember as WireMember,
  RunGroupRecord,
  ScriptList,
  StackPage,
  StackRecord,
  TemplateRecord,
  TemplateStep as WireStep,
} from '@/api/schema'
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { api, enc } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import { detailInterval, listInterval } from '@/lib/executions/state'
import type { Draft } from './versions/requests'
import type { RawRunEvent } from './util'

export const appsKeys = {
  stepTypes: (env: string) => [env, 'apps', 'step-types'] as const,
  templates: (env: string) => [env, 'apps', 'templates'] as const,
  template: (env: string, id: string) => [env, 'apps', 'template', id] as const,
  components: (env: string) => [env, 'apps', 'components'] as const,
  runGroups: (env: string) => [env, 'apps', 'run-groups'] as const,
  stacks: (env: string) => [env, 'apps', 'stacks'] as const,
  stack: (env: string, id: string) => [env, 'apps', 'stack', id] as const,
  stackLogs: (env: string, id: string) => [env, 'apps', 'stack-logs', id] as const,
  scripts: (env: string) => [env, 'ops', 'scripts'] as const,
}

// ───────────── 步骤类型与模板 ─────────────

// 保存过的步骤和成员都有名称和标识，请求里可以省略。
export type TemplateStep = WireStep & { key: string; name: string }
export type DeployTemplate = Omit<TemplateRecord, 'steps'> & { steps: TemplateStep[] }
export type TemplateListRow = Omit<DeployTemplateListItem, 'steps'> & { steps: TemplateStep[] }
export type ComponentTemplate = Omit<ComponentRecord, 'steps'> & { steps: TemplateStep[] }
export type RunGroupMember = WireMember & { key: string }
export type RunGroup = Omit<RunGroupRecord, 'members'> & { members: RunGroupMember[] }

export const readStepTypes = (env: string, signal: AbortSignal) =>
  api.get<DeployStepTypeList>(envApi(env, '/deploy/step-types'), { signal })

export const useStepTypes = (env: string) =>
  useQuery({
    queryKey: appsKeys.stepTypes(env),
    queryFn: ({ signal }) => readStepTypes(env, signal),
    select: (d) => d.items,
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })

export type ListQuery = { page: number; pageSize: number; q?: string }

// 两张列表和两处模板选择共用。页码、搜索和总数都由服务端给出。
export const usePagedTemplates = (env: string, query: ListQuery) =>
  useQuery({
    queryKey: [...appsKeys.templates(env), 'page', query],
    queryFn: ({ signal }) =>
      api.get<Omit<DeployTemplateList, 'items'> & { items: TemplateListRow[] }>(
        envApi(env, '/deploy/templates'),
        { query, signal },
      ),
    placeholderData: keepPreviousData,
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })

export const usePagedRunGroups = (env: string, query: ListQuery) =>
  useQuery({
    queryKey: [...appsKeys.runGroups(env), 'page', query],
    queryFn: ({ signal }) =>
      api.get<Omit<DeployRunGroupList, 'items'> & { items: RunGroup[] }>(
        envApi(env, '/deploy/run-groups'),
        { query, signal },
      ),
    placeholderData: keepPreviousData,
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })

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
  body: DeployTemplateSaveAsRequest,
  query: { version: string; revision: string },
  idempotencyKey: string,
) =>
  api.post<DeployTemplate>(envApi(env, `/deploy/templates/${enc(id)}/save-as`), body, {
    idempotencyKey,
    query,
  })

export const importTemplate = (env: string, file: DeployTemplateImportRequest) =>
  api.post<DeployTemplate>(envApi(env, '/deploy/templates/import'), file, { idempotent: true })

/** 脚本仓库里的全部脚本，含正文。没有运维记录读取权限时读不到。 */
export const useRegisteredScripts = (env: string, enabled = true) =>
  useQuery({
    queryKey: appsKeys.scripts(env),
    queryFn: () => api.get<ScriptList>(envApi(env, '/ops/scripts')),
    select: (d) => d.items,
    enabled,
    retry: false,
  })

// ───────────── 组件与运行组 ─────────────

type ComponentQuery = { q: string; page: number; pageSize: number; usableOnly?: boolean }
const componentPath = (env: string, id: string) => envApi(env, `/deploy/components/${enc(id)}`)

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
    queryFn: ({ signal }) => api.get<ComponentTemplate>(componentPath(env, id), { signal }),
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
  return api.post<{ steps: TemplateStep[] }>(componentPath(env, item.id) + '/expand', version, {
    signal,
  })
}

export const createRunGroup = (
  env: string,
  body: { name: string; description?: string; members: RunGroupMember[] },
  idempotencyKey: string,
) => api.post<RunGroup>(envApi(env, '/deploy/run-groups'), body, { idempotencyKey })

export const executeRunGroup = (
  env: string,
  id: string,
  body: DeployRunGroupExecuteRequest,
  idempotencyKey: string,
) =>
  api.post<StackRecord>(envApi(env, `/deploy/run-groups/${enc(id)}/execute`), body, {
    idempotencyKey,
  })

// ───────────── 堆栈与堆栈运维 ─────────────

/** 部署堆栈按创建倒序分页；搜索、类型和状态都在服务端过滤，before 取更早的一页。 */
export const useStacks = (
  env: string,
  query: { q?: string; kind?: string; status?: string; before?: string } = {},
) =>
  useQuery({
    queryKey: [...appsKeys.stacks(env), query],
    queryFn: ({ signal }) => api.get<StackPage>(envApi(env, '/deploy/stacks'), { query, signal }),
    staleTime: 0,
    refetchInterval: (q) => !q.state.error && listInterval(q.state.data?.items),
  })

export const useStack = (env: string, id: string | undefined) =>
  useQuery({
    queryKey: appsKeys.stack(env, id ?? ''),
    queryFn: ({ signal }) =>
      api.get<StackRecord>(envApi(env, `/deploy/stacks/${enc(id ?? '')}`), { signal }),
    enabled: !!id,
    staleTime: 0,
    refetchInterval: (q) => !q.state.error && detailInterval(q.state.data?.status),
  })

export const useStackLogs = (env: string, stack?: StackRecord) =>
  useQuery({
    // 状态和执行标识变化时重新取日志，避免最后一条回执落在轮询停止之后。
    queryKey: [...appsKeys.stackLogs(env, stack?.id ?? ''), stack?.executionRunId, stack?.status],
    queryFn: ({ signal }) =>
      api.get<{ stackId: string; executionRunId: string; events: RawRunEvent[] }>(
        envApi(env, `/deploy/stacks/${enc(stack?.id ?? '')}/logs`),
        { signal },
      ),
    enabled: !!stack,
    staleTime: 0,
    refetchInterval: (q) => !q.state.error && detailInterval(stack?.status),
  })

export const createStack = (env: string, body: DeployStackCreateRequest, idempotencyKey: string) =>
  api.post<StackRecord>(envApi(env, '/deploy/stacks'), body, {
    idempotencyKey,
    expectedStatus: 202,
  })

/** 堆栈命令：终止、重试，以及待核对结果的核对、确认成功、确认失败（P-08）。 */
export type StackAction = 'cancel' | 'retry' | 'reconcile' | 'confirm-succeeded' | 'abandon'

export const executeStackAction = (
  env: string,
  id: string,
  action: StackAction,
  body: DeployStackActionRequest = {},
) =>
  api.post<StackRecord>(envApi(env, `/deploy/stacks/${enc(id)}/actions/${action}`), body, {
    idempotent: true,
  })
