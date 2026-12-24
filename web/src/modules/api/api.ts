// 接口管理分组的接口封装（只调用 /api/v1；类型严格对照 internal/gateway/{native_gateway,upstreams,monitor,store}.go）。
import { useQuery } from '@tanstack/react-query'
import { api, enc, requestRaw, type Query } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import { currentSiteTimezone } from '@/lib/format/site'
import { rangeToQuery } from '@/kit'
import type { CallerBinding } from './caller'
import M from './gatewayMessages.json'

/** 转发到上游的调用在响应头里带调用记录编号（internal/httpx 的 CanonicalCallIDHeader）；平台直接拒绝的请求没有。 */
export const CALL_ID_HEADER = 'X-HiOPS-Call-ID'

export interface GatewayParameter {
  type?: string
  name?: string
  value?: string
  source?: string
  target?: string
  desc?: string
}

export interface GatewayRule {
  id: string
  name: string
  appId?: string
  appKey?: string
  service?: string
  upstreamAlias?: string
  routerId?: string
  routerUrl?: string
  method: string
  path?: string
  targetUrl?: string
  tags?: string[]
  queryKeys?: string[]
  strictQueryKeys?: boolean
  parameters?: GatewayParameter[]
  description?: string
  isLimit: boolean
  perMinute: number
  perHour: number
  perDay: number
  needAuthorize: boolean
  authAppIds?: Record<string, string | null>[]
  authServiceAccounts?: string[]
  enabled: boolean
  default: boolean
  revision: number
  createdBy?: string
  updatedBy?: string
  createdAt: string
  updatedAt: string
}

export interface GatewayRuleInput {
  name: string
  service: string
  routerId: string
  appId: string
  method: string
  path: string
  tags?: string[]
  authAppIds?: GatewayRule['authAppIds']
  authServiceAccounts?: string[]
  queryKeys: string[]
  strictQueryKeys: boolean
  parameters: GatewayParameter[]
  description: string
  isLimit: boolean
  perMinute: number
  perHour: number
  perDay: number
  needAuthorize: boolean
  enabled: boolean
  default: boolean
  revision?: number
}

export interface GatewayMonitorStats {
  historyCount: number
  historySuccessCount: number
  todayCount: number
  successCount: number
  sevenDayChartPara?: Record<string, number>
  oneYearChartPara?: Record<string, number>
}

/** 调用统计（internal/gateway/rule_monitor.go 的 CallMetrics）：没结束的调用只计入调用数；平均耗时只按有耗时的调用算。 */
export interface GatewayCallMetrics {
  callCount: number
  successCount: number
  failureCount: number
  elapsedCount: number
  /** 没有耗时样本时没有这个字段，和 0 毫秒不同 */
  avgElapsedMs?: number
}

/** GET …/gateway/rules/{id}/monitor：按现场时区分日（day 是现场日期 YYYY-MM-DD），只返回有调用的日子。 */
export interface GatewayRuleMonitor extends GatewayCallMetrics {
  ruleId: string
  timezone: string
  trend: (GatewayCallMetrics & { day: string })[]
}

export interface GatewayRouter {
  id: string
  name: string
  urlType: string
  domainName: string
  isDefault: boolean
  enabled: boolean
  createdAt: string
  updatedAt: string
}

export interface GatewayRouterInput {
  name: string
  urlType: string
  domainName: string
  isDefault: boolean
}

export interface GatewayUpstream {
  id: string
  projectId?: string
  alias: string
  name: string
  baseUrl: string
  timeoutMs: number
  healthCheckPath?: string
  description?: string
  enabled: boolean
  source?: string
  updatedBy?: string
  createdAt: string
  updatedAt: string
}

export interface GatewayUpstreamInput {
  alias: string
  name: string
  baseUrl: string
  timeoutMs: number
  healthCheckPath: string
  description: string
  enabled: boolean
}

export interface GatewayCall {
  id: string
  ruleId: string
  name?: string
  callerType: string
  callerId: string
  appId?: string
  method: string
  requestPath?: string
  status?: number
  upstreamStatus?: number
  elapsedMs?: number
  outcome?: string
  responseInfo?: string
  limitUnit?: string
  configuredLimit?: number
  observedLimit?: number
  createdAt: string
  endedAt?: string
}

interface Listed<T> {
  items: T[]
  total: number
}

export const gatewayKeys = {
  rules: (env: string) => [env, 'gateway', 'rules'] as const,
  rule: (env: string, id: string) => [env, 'gateway', 'rules', id] as const,
  routers: (env: string) => [env, 'gateway', 'routers'] as const,
  upstreams: (env: string) => [env, 'gateway', 'upstreams'] as const,
  calls: (env: string, q: Query) => [env, 'gateway', 'calls', q] as const,
  call: (env: string, id: string) => [env, 'gateway', 'call', id] as const,
  settings: (env: string) => [env, 'gateway', 'settings'] as const,
}

export function useGatewayRules(env: string, enabled = true) {
  return useQuery({
    queryKey: gatewayKeys.rules(env),
    queryFn: ({ signal }) =>
      api.get<Listed<GatewayRule>>(envApi(env, '/gateway/rules'), { signal }),
    enabled,
    gcTime: 0,
    staleTime: 0,
    retry: false,
  })
}

export function readRule(env: string, id: string, signal: AbortSignal) {
  return api.get<CallerBinding & { rule: GatewayRule; monitor?: GatewayMonitorStats }>(
    envApi(env, `/gateway/rules/${enc(id)}`),
    {
      signal,
      expectedStatus: 200,
      get skipAuthRedirect() {
        return signal.aborted
      },
    },
  )
}

export function useGatewayRule(env: string, id: string, session?: string) {
  return useQuery({
    queryKey: session ? [...gatewayKeys.rule(env, id), session] : gatewayKeys.rule(env, id),
    queryFn: ({ signal }) => readRule(env, id, signal),
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnMount: 'always',
    enabled: !!id,
  })
}

/**
 * 按时段读一条接口的调用统计。起止只在发请求时换算（rangeToQuery），查询键里放快捷项本身；
 * 返回里带上这次实际用的起止和读取时间，页面按它们补齐没有调用的日子。
 */
export function useGatewayRuleMonitor(
  env: string,
  id: string,
  range: { range?: string; from?: string; to?: string },
  zone: string = currentSiteTimezone(),
) {
  return useQuery({
    queryKey: [...gatewayKeys.rule(env, id), 'monitor', range, zone] as const,
    queryFn: async ({ signal }) => {
      const window = rangeToQuery(range.range, range.from, range.to, '7d', zone)
      const readAt = Date.now()
      const data = await api.get<GatewayRuleMonitor>(
        envApi(env, `/gateway/rules/${enc(id)}/monitor`),
        { query: window, signal },
      )
      return { ...data, window, readAt }
    },
    gcTime: 0,
    staleTime: 0,
    retry: false,
    enabled: !!id,
  })
}

export function useGatewayRouters(env: string) {
  return useQuery({
    queryKey: gatewayKeys.routers(env),
    queryFn: ({ signal }) =>
      api.get<Listed<GatewayRouter>>(envApi(env, '/gateway/routers'), { signal }),
    gcTime: 0,
    staleTime: 0,
    retry: false,
  })
}

export function useGatewayUpstreams(env: string) {
  return useQuery({
    queryKey: gatewayKeys.upstreams(env),
    queryFn: ({ signal }) =>
      api.get<Listed<GatewayUpstream>>(envApi(env, '/gateway/upstreams'), { signal }),
    gcTime: 0,
    staleTime: 0,
    retry: false,
  })
}

/**
 * 调用记录按游标翻页（DESIGN.md「分页」）。后端的游标和筛选条件绑定（internal/gateway/call_history.go），
 * 所以第一页按快捷项现算起止，带 before 的页沿用第一页实际用的起止：页面翻页时把它写进地址，这里直接用地址里的 from、to。
 * 返回里带上这一页实际用的起止。
 */
export function useGatewayCalls(
  env: string,
  query: Query & { before?: string },
  time: { range?: string; from?: string; to?: string },
  scope: string,
  zone: string = currentSiteTimezone(),
) {
  return useQuery({
    queryKey: [...gatewayKeys.calls(env, { ...query, ...time, zone }), scope],
    queryFn: async ({ signal }) => {
      const window = query.before
        ? rangeToQuery('custom', time.from, time.to, '7d', zone)
        : rangeToQuery(time.range, time.from, time.to, '7d', zone)
      const page = await api.get<Listed<GatewayCall> & { limit: number; next?: string }>(
        envApi(env, '/gateway/calls'),
        { query: { ...query, ...window }, signal },
      )
      return { ...page, window }
    },
    retry: false,
  })
}

/** 按编号读一条调用记录（GET …/gateway/calls/{id}）；不存在或不在当前环境时是 404。 */
export function useGatewayCall(env: string, id: string) {
  return useQuery({
    queryKey: gatewayKeys.call(env, id),
    queryFn: ({ signal }) =>
      api.get<GatewayCall>(envApi(env, `/gateway/calls/${enc(id)}`), { signal }),
    enabled: !!id,
    gcTime: 0,
    staleTime: 0,
    retry: false,
  })
}

export function useGatewayApps(env: string, enabled: boolean) {
  return useQuery({
    queryKey: gatewayKeys.settings(env),
    queryFn: ({ signal }) =>
      api.get<{ applications?: { slug: string; name: string }[] }>(envApi(env, '/settings'), {
        signal,
      }),
    enabled,
    gcTime: 0,
    staleTime: 0,
    retry: false,
  })
}

export const gatewayApi = {
  createRule: (env: string, body: GatewayRuleInput, signal?: AbortSignal) =>
    api.post<{ id: string; revision: number }>(envApi(env, '/gateway/rules'), body, {
      signal,
      get skipAuthRedirect() {
        return signal?.aborted
      },
    }),
  updateRule: (env: string, id: string, body: GatewayRuleInput, signal?: AbortSignal) =>
    api.put<{ id: string; revision: number }>(envApi(env, `/gateway/rules/${enc(id)}`), body, {
      signal,
      get skipAuthRedirect() {
        return signal?.aborted
      },
    }),
  deleteRule: (env: string, id: string) =>
    api.delete<unknown>(envApi(env, `/gateway/rules/${enc(id)}`)),
  updateRuleAuth: (
    env: string,
    id: string,
    body: { needAuthorize: boolean; authAppIds: string[]; authServiceAccounts: string[] },
  ) => api.put<unknown>(envApi(env, `/gateway/rules/${enc(id)}/auth`), body),
  /** 试调：任何状态码都原样返回（requestRaw），页面显示状态码、调用编号和正文。 */
  invokeRule: async (
    env: string,
    ruleRef: string,
    method: string,
    params: Record<string, unknown>,
  ) => {
    const path = envApi(env, `/gateway/invoke/${enc(ruleRef)}`)
    switch (method.toUpperCase()) {
      case 'GET':
        return requestRaw('GET', path, { query: params as Query })
      case 'POST':
        return requestRaw('POST', path, { body: params })
      default:
        throw new Error(M.unsupportedTest)
    }
  },
  createRouter: (env: string, body: GatewayRouterInput) =>
    api.post<GatewayRouter>(envApi(env, '/gateway/routers'), body),
  updateRouter: (env: string, id: string, body: GatewayRouterInput) =>
    api.put<GatewayRouter>(envApi(env, `/gateway/routers/${enc(id)}`), body),
  deleteRouter: (env: string, id: string) =>
    api.delete<unknown>(envApi(env, `/gateway/routers/${enc(id)}`)),
  createUpstream: (env: string, body: GatewayUpstreamInput) =>
    api.post<GatewayUpstream>(envApi(env, '/gateway/upstreams'), body),
  updateUpstream: (env: string, id: string, body: GatewayUpstreamInput) =>
    api.put<GatewayUpstream>(envApi(env, `/gateway/upstreams/${enc(id)}`), body),
  deleteUpstream: (env: string, id: string) =>
    api.delete<unknown>(envApi(env, `/gateway/upstreams/${enc(id)}`)),
}
