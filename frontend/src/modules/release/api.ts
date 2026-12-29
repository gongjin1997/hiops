// 发布与编排分组 API 与 React Query 封装（直连后端 /api/v1/environments/{env}/{releases,workflows,schedules}）。
import type {
  FlowScheduleCreateRequest,
  FlowRunStartRequest,
  FlowTemplateSaveRequest,
  ReleaseActionConfirmRequest,
  WorkflowOverview,
  WorkflowRunDetail,
  WorkflowRunID,
  ScheduleDetailPage,
  ScheduleListItem,
  ScheduleOccurrence as ScheduleOccurrenceDto,
  ReleaseEvent,
  ReleaseNode,
  ReleaseRecord,
  WorkflowRunPage,
} from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { api, enc, newIdempotencyKey } from '@/lib/request/client'
import { envApi } from '@/lib/env'

// U-03: release records use the types generated from the Go structs.
export type { ReleaseEvent, ReleaseRecord }
export type {
  ReleaseInput,
  FlowStepSpec as FlowNode,
  WorkflowRevision as FlowTemplateRow,
  WorkflowRunItem as FlowRunRow,
  WorkflowRunDetail as FlowRunDetail,
  WorkflowStep as FlowStepRow,
} from '@/api/schema'
export type ReleaseNodeTask = ReleaseNode

export const releaseKeys = {
  releases: (env: string) => [env, 'release', 'releases'] as const,
  release: (env: string, id: string) => [env, 'release', 'release', id] as const,
  workflowRevisions: (env: string) => [env, 'release', 'workflowRevisions'] as const,
  workflows: (env: string) => [env, 'release', 'workflows'] as const,
  workflowRun: (env: string, id: string) => [env, 'release', 'workflow-run', id] as const,
  schedules: (env: string) => [env, 'release', 'schedules'] as const,
  schedule: (env: string, id: string) => [env, 'release', 'schedule', id] as const,
  deliveryProjects: (env: string) => [env, 'release', 'delivery-projects'] as const,
}

// ───────────── 共享选项读取 ─────────────

export interface NodeOpt {
  id: string
  name: string
  address: string
  status: string
  disabledAt?: string | null
  maintenance?: boolean
  releaseBlockedReason?: string
}

export interface ArtifactOpt {
  id: string
  name: string
  version: string
  filename?: string
}

export interface ConfigOpt {
  id: string
  name: string
}

export interface ConfigVersionOpt {
  id: string
  version: number
  sha256?: string
  createdAt?: string
}

export interface WorkflowProject {
  id: string
  envId: string
  name: string
  product: string
  targetVersion?: string
}

export const readWorkflowProjects = (env: string, q: string, cursor: string, signal: AbortSignal) =>
  api.get<{ items: WorkflowProject[]; nextCursor?: string }>(envApi(env, '/delivery/projects'), {
    query: { q: q.trim(), limit: 100, cursor },
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted
    },
  })

// ───────────── 发布记录 ─────────────

export const releaseAction = (
  env: string,
  id: string,
  action: 'cancel' | 'retry' | 'rollback',
  body: ReleaseActionConfirmRequest = {},
) =>
  api.post<ReleaseRecord>(envApi(env, `/releases/${enc(id)}/${action}`), body, { idempotent: true })

// ───────────── 编排流程 ─────────────

export const useWorkflows = (env: string, session: string) =>
  useQuery({
    queryKey: [...releaseKeys.workflows(env), session],
    gcTime: 0,
    staleTime: 0,
    refetchOnMount: 'always',
    queryFn: ({ signal }) =>
      api.get<WorkflowOverview>(envApi(env, '/workflows'), {
        signal,
      }),
  })

function runActive(state: string) {
  return state === 'running' || state === 'cancelling'
}

export const useWorkflowRunPage = (
  env: string,
  session: string,
  template: string,
  before?: string,
) =>
  useQuery({
    queryKey: [...releaseKeys.workflows(env), session, 'history', template, before ?? ''],
    queryFn: ({ signal }) =>
      api.get<WorkflowRunPage>(envApi(env, `/workflows/templates/${enc(template)}/runs`), {
        query: { limit: 20, before },
        signal,
        expectedStatus: 200,
        get skipAuthRedirect() {
          return signal.aborted
        },
      }),
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchInterval: (q) =>
      !q.state.error && q.state.data?.items?.some((row) => runActive(row.state)) ? 3_000 : false,
  })

export const useWorkflowRun = (env: string, id: string, session: string, paused: boolean) =>
  useQuery({
    queryKey: [...releaseKeys.workflowRun(env, id), session],
    queryFn: ({ signal }) =>
      api.get<WorkflowRunDetail>(envApi(env, `/workflows/runs/${enc(id)}`), {
        signal,
        expectedStatus: 200,
        headers: { 'Cache-Control': 'no-store' },
        get skipAuthRedirect() {
          return signal.aborted
        },
      }),
    enabled: !!id && !!session,
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnMount: 'always',
    refetchInterval: (q) =>
      !paused && !q.state.error && q.state.data?.run?.id === id && runActive(q.state.data.run.state)
        ? 3_000
        : false,
  })

export const saveWorkflowTemplate = (
  env: string,
  body: FlowTemplateSaveRequest,
  signal?: AbortSignal,
) =>
  api.post<{ id: string; revision: number }>(envApi(env, '/workflows/templates'), body, {
    signal,
    expectedStatus: 201,
    get skipAuthRedirect() {
      return !!signal?.aborted
    },
  })

export const startWorkflowRun = (env: string, body: FlowRunStartRequest) =>
  api.post<WorkflowRunID>(envApi(env, '/workflows/runs'), body, { idempotent: true })

export type FlowAction =
  | { action: 'approve' | 'reject'; key: string; reason: string }
  | { action: 'cancel' | 'retry'; reason: string; confirmEnvironment?: string }

export function workflowRunAction(
  env: string,
  id: string,
  { action, ...body }: FlowAction,
  signal: AbortSignal,
) {
  return api.post<{ id: string }>(
    envApi(env, `/workflows/runs/${enc(id)}/actions/${action}`),
    body,
    { signal, expectedStatus: 200, skipAuthRedirect: true, idempotent: action === 'retry' },
  )
}

// ───────────── 定时任务 ─────────────

// 表单总是提交 bindings。没有下次执行时间或手动触发没有计划时间时，接口返回 null。
export type ScheduleInput = Required<FlowScheduleCreateRequest>
export type ScheduleRecord = Omit<ScheduleListItem, 'bindings' | 'nextRunAt'> & {
  bindings: ScheduleInput['bindings']
  nextRunAt?: string | null
}
export type ScheduleOccurrence = Omit<ScheduleOccurrenceDto, 'scheduledAt'> & {
  scheduledAt?: string | null
}

export const useSchedules = (
  env: string,
  params: Record<string, string | number>,
  scope?: string,
) =>
  useQuery({
    queryKey: [...releaseKeys.schedules(env), scope, params],
    gcTime: 0,
    staleTime: 0,
    retry: false,
    queryFn: async ({ signal }) => {
      const page = await api.get<{ items: ScheduleRecord[]; total: number }>(
        envApi(env, '/schedules'),
        {
          query: params,
          signal,
          expectedStatus: 200,
          get skipAuthRedirect() {
            return signal.aborted
          },
        },
      )
      if (
        !Number.isSafeInteger(page?.total) ||
        page.total < 0 ||
        !Array.isArray(page.items) ||
        page.items.length > page.total ||
        page.items.some((item) => item.projectId !== env)
      ) {
        throw new Error()
      }
      return page
    },
  })

export const useScheduleDetail = (env: string, id: string, scope: string, before?: string) =>
  useQuery({
    queryKey: [...releaseKeys.schedule(env, id), scope, before ?? ''],
    gcTime: 0,
    staleTime: 0,
    retry: false,
    queryFn: async ({ signal }) => {
      const data = await api.get<
        Pick<ScheduleDetailPage, 'previousScheduleId' | 'nextCursor'> & {
          schedule: ScheduleRecord
          occurrences: ScheduleOccurrence[]
        }
      >(envApi(env, `/schedules/${enc(id)}`), {
        signal,
        expectedStatus: 200,
        query: before ? { before } : undefined,
      })
      const previous = data?.previousScheduleId
      if (
        (previous !== undefined &&
          (typeof previous !== 'string' || !previous.trim() || previous === id)) ||
        data?.schedule?.id !== id ||
        data.schedule.projectId !== env ||
        !Array.isArray(data.occurrences) ||
        data.occurrences.some((item) => item.scheduleId !== id)
      )
        throw new Error()
      return data
    },
  })

/** 修改定时任务（R-08）：服务端取消原计划并按新定义建立计划，原触发记录保留。 */
export const updateSchedule = (
  env: string,
  id: string,
  body: ScheduleInput,
  signal?: AbortSignal,
) =>
  api.put<ScheduleRecord>(envApi(env, `/schedules/${enc(id)}`), body, {
    signal,
    get skipAuthRedirect() {
      return !!signal?.aborted
    },
  })

export const createSchedule = (
  env: string,
  body: ScheduleInput,
  idempotencyKey: string,
  signal?: AbortSignal,
) =>
  api.post<ScheduleRecord>(envApi(env, '/schedules'), body, {
    idempotencyKey,
    signal,
    get skipAuthRedirect() {
      return !!signal?.aborted
    },
  })

export const pauseSchedule = (env: string, id: string) =>
  api.post<ScheduleRecord>(envApi(env, `/schedules/${enc(id)}/pause`), {})
export const resumeSchedule = (env: string, id: string) =>
  api.post<ScheduleRecord>(envApi(env, `/schedules/${enc(id)}/resume`), {})
/** 取消后不再触发，从列表移除；已触发的运行和记录保留。重复取消返回同一结果。 */
export const cancelSchedule = (env: string, id: string) =>
  api.post<ScheduleRecord>(envApi(env, `/schedules/${enc(id)}/cancel`), {})
export const runScheduleNow = (
  env: string,
  id: string,
  reason: string,
  idempotencyKey = newIdempotencyKey(),
) =>
  api.post<ScheduleOccurrence>(
    envApi(env, `/schedules/${enc(id)}/runs`),
    { reason },
    { idempotencyKey },
  )
export const replayScheduleOccurrence = (env: string, id: string, occId: string, reason: string) =>
  api.post<ScheduleOccurrence>(
    envApi(env, `/schedules/${enc(id)}/runs/${enc(occId)}/replay`),
    { reason },
    { idempotent: true },
  )
