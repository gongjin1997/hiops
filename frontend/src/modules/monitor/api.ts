// 监控告警分组接口（只调用 /api/v1；对照 backend/internal/observe/{telemetry,business_metrics,checks,check_store}.go）。
import { useQuery } from '@tanstack/react-query'
import { api, enc } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import type {
  BusinessMetricsReport,
  CheckConfig as WireConfig,
  CheckMetricsReport,
  CheckRun,
  CheckRunList,
  IncidentSummary as Incident,
  IncidentActionRequest,
  IncidentActionView,
  IncidentDetail,
  TelemetryReport,
} from '@/api/schema'
export type { IncidentSummary as Incident } from '@/api/schema'

export type CheckConfig = Omit<WireConfig, 'method' | 'targetHosts'> & {
  method?: string
  targetHosts?: unknown
}

export interface CheckDefinition {
  id: string
  envId: string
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

export type CheckInput = Omit<
  CheckDefinition,
  'id' | 'envId' | 'consecutiveFailures' | 'lastVerdict' | 'lastRunAt' | 'updatedAt'
>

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
    queryFn: ({ signal }) => api.get<IncidentDetail>(envApi(env, `/incidents/${id}`), { signal }),
    gcTime: 0,
    enabled: id !== null && id > 0,
  })
}

export function useCheckMetrics(env: string, hours: number, enabled: boolean, actor: string) {
  return useQuery({
    queryKey: [env, 'monitor', 'check-metrics', hours, actor],
    queryFn: ({ signal }) =>
      api.get<CheckMetricsReport>(envApi(env, '/check-metrics'), {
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
      api.get<{ items: CheckDefinition[]; scriptNames?: Record<string, string> }>(
        envApi(env, '/checks'),
        { signal },
      ),
    gcTime: 0,
  })
}

export function useCheckRuns(env: string, checkId: string | null) {
  return useQuery({
    queryKey: monitorKeys.checkRuns(env, checkId ?? ''),
    queryFn: ({ signal }) =>
      api.get<CheckRunList>(envApi(env, '/check-runs'), {
        signal,
        query: { checkId: checkId ?? '', limit: 30 },
      }),
    enabled: !!checkId,
  })
}

export const monitorApi = {
  actIncident: (env: string, id: number, body: IncidentActionRequest) =>
    api.post<IncidentActionView>(envApi(env, `/incidents/${id}/actions`), body),
  createCheck: (env: string, body: CheckInput) =>
    api.post<CheckDefinition>(envApi(env, '/checks'), body),
  updateCheck: (env: string, id: string, body: CheckInput) =>
    api.put<CheckDefinition>(envApi(env, `/checks/${enc(id)}`), body),
  deleteCheck: (env: string, id: string) => api.delete<unknown>(envApi(env, `/checks/${enc(id)}`)),
  runCheck: (env: string, id: string) =>
    api.post<CheckRun>(envApi(env, `/checks/${enc(id)}/run`), {}),
}
