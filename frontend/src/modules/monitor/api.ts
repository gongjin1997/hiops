// 监控告警分组接口（只调用 /api/v1；对照 backend/internal/observe/{telemetry,business_metrics,checks,check_store}.go）。
import { useQuery } from '@tanstack/react-query'
import { api, enc } from '@/lib/request/client'
import { envApi } from '@/lib/env'

export interface Incident {
  id: number
  kind: string
  sourceId: string
  handler?: string | null
  releaseId?: string | null
  name: string
  state: 'open' | 'acknowledged' | 'closed' | 'resolved' | string
  firstSeen: string
  lastSeen: string
  sourceResolvedAt?: string | null
  revision: number
}

export interface IncidentHistoryItem {
  revision: number
  action: string
  reason: string
  at: string
  actor: string
}

export interface TelemetryRoute {
  route: string
  calls: number
  clientErrors: number
  serverErrors: number
  averageMs: number
  maxMs: number
}

export interface TelemetryPoint {
  hour: string
  calls: number
  errors: number
  clientErrors?: number
  serverErrors?: number
  averageMs?: number
  maxMs?: number
}

export interface TelemetryReport {
  hours: number
  routes: TelemetryRoute[]
  timeline: TelemetryPoint[]
  nodeTimeline?: { hour: string; onlineRate: number; samples: number }[]
}

export interface VersionDistributionItem {
  envId: string
  product: string
  serviceName: string
  version: string
  targetKind: string
  instanceCount: number
  totalReplicas: number
}

export interface BusinessMetricsReport {
  envId?: string
  pendingExecutions: number
  runningExecutions: number
  avgPendingWaitSeconds: number
  maxPendingWaitSeconds: number
  unconfirmedCount: number
  manualInterventionCount: number
  failedPrecheckCount: number
  openIncidentsCount: number
  versionDistribution?: VersionDistributionItem[]
  collectedAt: string
}

export interface CheckConfig {
  targetHosts?: unknown
  method?: string
  url?: string
  expectStatusMin?: number
  expectStatusMax?: number
  expectBodyContains?: string
  host?: string
  port?: number
  processName?: string
  processPattern?: string
  minInstances?: number
  scriptName?: string
  executeUser?: string
}

export interface CheckDefinition {
  id: string
  projectId?: string
  scopeType: 'periodic' | 'service' | 'stack'
  scopeId?: string
  stage?: string
  name: string
  checkType: 'http' | 'tcp' | 'process' | 'script' | string
  executor: 'platform' | 'node' | string
  status: string
  config: CheckConfig
  startupDelaySeconds: number
  attempts: number
  intervalSeconds: number
  timeoutSeconds: number
  passThresholdPercent: number
  periodSeconds: number
  alertAfterFailures: number
  consecutiveFailures: number
  lastVerdict?: string
  lastRunAt?: string | null
  updatedAt?: string
}

export interface CheckInput extends Pick<CheckDefinition, 'scopeType' | 'scopeId' | 'stage'> {
  name: string
  checkType: string
  executor: string
  status: string
  config: CheckConfig
  startupDelaySeconds: number
  attempts: number
  intervalSeconds: number
  timeoutSeconds: number
  passThresholdPercent: number
  periodSeconds: number
  alertAfterFailures: number
}

export interface CheckRun {
  projectId?: string
  id: string
  checkId?: string
  triggerType: string
  status: string
  totalItems: number
  passedItems: number
  passRate: number
  summary: string
  startedBy?: string
  startedAt: string
  finishedAt?: string | null
}

export const monitorKeys = {
  incidents: (env: string) => [env, 'monitor', 'incidents'] as const,
  incident: (env: string, id: number) => [env, 'monitor', 'incidents', id] as const,
  telemetry: (env: string, hours: number) => [env, 'monitor', 'telemetry', hours] as const,
  business: (env: string) => [env, 'monitor', 'business'] as const,
  checks: (env: string) => [env, 'monitor', 'checks'] as const,
  checkRuns: (env: string, checkId: string) => [env, 'monitor', 'check-runs', checkId] as const,
}

/** 按条件筛选由服务端做，筛完再取最近的 300 条；只看没有恢复的时全部返回。 */
export function useIncidents(
  env: string,
  filter: { state?: string; kind?: string; checkId?: string },
) {
  return useQuery({
    queryKey: Object.values(filter).some(Boolean)
      ? [...monitorKeys.incidents(env), filter]
      : monitorKeys.incidents(env),
    queryFn: ({ signal }) =>
      api.get<Incident[]>(envApi(env, '/incidents'), { query: filter, signal }),
    gcTime: 0,
  })
}

export function useIncidentDetail(env: string, id: number | null) {
  return useQuery({
    queryKey: monitorKeys.incident(env, id ?? 0),
    queryFn: ({ signal }) =>
      api.get<{ incident: Incident; history: IncidentHistoryItem[] }>(
        envApi(env, `/incidents/${id}`),
        { signal },
      ),
    gcTime: 0,
    enabled: id !== null && id > 0,
  })
}

// backend/internal/observe/check_metrics.go counts runs per check, not HTTP requests.
interface CheckCounts {
  runs: number
  passed: number
  failed: number
  timedOut: number
}

export interface CheckMetric extends CheckCounts {
  checkId: string
  checkName: string
  passRate: number
}

export interface CheckReport {
  hours: number
  checks: CheckMetric[]
  timeline: (CheckCounts & { hour: string })[]
}

export function useCheckMetrics(env: string, hours: number, enabled: boolean, actor: string) {
  return useQuery({
    queryKey: [env, 'monitor', 'check-metrics', hours, actor],
    queryFn: ({ signal }) =>
      api.get<CheckReport>(envApi(env, '/check-metrics'), {
        query: { hours },
        signal,
        get skipAuthRedirect() {
          return signal.aborted
        },
      }),
    enabled,
    gcTime: 0,
  })
}

export function useTelemetry(env: string, hours: number, enabled = true, actor = '') {
  return useQuery({
    queryKey: [...monitorKeys.telemetry(env, hours), actor],
    queryFn: ({ signal }) =>
      api.get<TelemetryReport>(envApi(env, '/telemetry'), {
        query: { hours },
        signal,
        get skipAuthRedirect() {
          return signal.aborted
        },
      }),
    enabled,
    gcTime: 0,
  })
}

export function useBusinessMetrics(env: string, enabled = true, actor = '') {
  return useQuery({
    queryKey: [...monitorKeys.business(env), actor],
    queryFn: ({ signal }) =>
      api.get<BusinessMetricsReport>(envApi(env, '/metrics/business'), {
        signal,
        get skipAuthRedirect() {
          return signal.aborted
        },
      }),
    enabled,
    gcTime: 0,
  })
}

export function useChecks(env: string) {
  return useQuery({
    queryKey: monitorKeys.checks(env),
    queryFn: ({ signal }) =>
      api.get<{ items: CheckDefinition[] }>(envApi(env, '/checks'), { signal }),
    gcTime: 0,
  })
}

export function useCheckRuns(env: string, checkId: string | null) {
  return useQuery({
    queryKey: monitorKeys.checkRuns(env, checkId ?? ''),
    queryFn: ({ signal }) =>
      api.get<{ items: CheckRun[] }>(envApi(env, '/check-runs'), {
        signal,
        query: { checkId: checkId ?? '', limit: 30 },
      }),
    enabled: !!checkId,
  })
}

export const monitorApi = {
  actIncident: (
    env: string,
    id: number,
    body: { action: 'ack' | 'close'; reason: string; revision: number },
  ) =>
    api.post<{ id: number; state: string; revision: number }>(
      envApi(env, `/incidents/${id}/actions`),
      body,
    ),
  createCheck: (env: string, body: CheckInput) =>
    api.post<CheckDefinition>(envApi(env, '/checks'), body),
  updateCheck: (env: string, id: string, body: CheckInput) =>
    api.put<CheckDefinition>(envApi(env, `/checks/${enc(id)}`), body),
  deleteCheck: (env: string, id: string) => api.delete<unknown>(envApi(env, `/checks/${enc(id)}`)),
  runCheck: (env: string, id: string) =>
    api.post<CheckRun>(envApi(env, `/checks/${enc(id)}/run`), {}),
}
