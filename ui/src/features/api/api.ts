// 接口管理分组的接口封装（只调用 /api/v1；类型严格对照 internal/gateway/{native_gateway,upstreams,monitor,store}.go）。
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, enc, requestRaw, type Query } from "@/lib/request/client";
import { envApi } from "@/lib/env";
import { rangeToQuery } from "@/foundation";

/** 转发到上游的调用在响应头里带调用记录编号（internal/httpx 的 CanonicalCallIDHeader）；平台直接拒绝的请求没有。 */
export const CALL_ID_HEADER = "X-HiOPS-Call-ID";

export interface GatewayParameter {
  type?: string;
  name?: string;
  value?: string;
  source?: string;
  target?: string;
  desc?: string;
}

export interface GatewayRule {
  id: string;
  name: string;
  appId?: string;
  appKey?: string;
  service?: string;
  upstreamAlias?: string;
  routerId?: string;
  routerUrl?: string;
  method: string;
  path?: string;
  targetUrl?: string;
  tags?: string[];
  queryKeys?: string[];
  strictQueryKeys?: boolean;
  parameters?: GatewayParameter[];
  description?: string;
  isLimit: boolean;
  perMinute: number;
  perHour: number;
  perDay: number;
  needAuthorize: boolean;
  authAppIds?: Record<string, string | null>[];
  authServiceAccounts?: string[];
  enabled: boolean;
  default: boolean;
  revision: number;
  createdBy?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface GatewayRuleInput {
  name: string;
  service: string;
  routerId: string;
  appId: string;
  method: string;
  path: string;
  tags?: string[];
  authAppIds?: GatewayRule["authAppIds"];
  authServiceAccounts?: string[];
  queryKeys: string[];
  strictQueryKeys: boolean;
  parameters: GatewayParameter[];
  description: string;
  isLimit: boolean;
  perMinute: number;
  perHour: number;
  perDay: number;
  needAuthorize: boolean;
  enabled: boolean;
  default: boolean;
  revision?: number;
}

export interface GatewayMonitorStats {
  historyCount: number;
  historySuccessCount: number;
  todayCount: number;
  successCount: number;
  sevenDayChartPara?: Record<string, number>;
  oneYearChartPara?: Record<string, number>;
}

export interface GatewayRouter {
  id: string;
  name: string;
  urlType: string;
  domainName: string;
  isDefault: boolean;
  enabled: boolean;
  createdAt: string;
  updatedAt: string;
}

export interface GatewayRouterInput {
  name: string;
  urlType: string;
  domainName: string;
  isDefault: boolean;
}

export interface GatewayUpstream {
  id: string;
  projectId?: string;
  alias: string;
  name: string;
  baseUrl: string;
  timeoutMs: number;
  healthCheckPath?: string;
  description?: string;
  enabled: boolean;
  source?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface GatewayUpstreamInput {
  alias: string;
  name: string;
  baseUrl: string;
  timeoutMs: number;
  healthCheckPath: string;
  description: string;
  enabled: boolean;
}

export interface GatewayCall {
  id: string;
  ruleId: string;
  name?: string;
  callerType: string;
  callerId: string;
  appId?: string;
  method: string;
  requestPath?: string;
  status?: number;
  upstreamStatus?: number;
  elapsedMs?: number;
  outcome?: string;
  responseInfo?: string;
  limitUnit?: string;
  configuredLimit?: number;
  observedLimit?: number;
  createdAt: string;
  endedAt?: string;
}

interface Listed<T> {
  items: T[];
  total: number;
}

export const gatewayKeys = {
  rules: (env: string) => [env, "gateway", "rules"] as const,
  rule: (env: string, id: string) => [env, "gateway", "rules", id] as const,
  routers: (env: string) => [env, "gateway", "routers"] as const,
  upstreams: (env: string) => [env, "gateway", "upstreams"] as const,
  calls: (env: string, q: Query) => [env, "gateway", "calls", q] as const,
  settings: (env: string) => [env, "gateway", "settings"] as const,
};

export function useGatewayRules(env: string) {
  return useQuery({
    queryKey: gatewayKeys.rules(env),
    queryFn: () => api.get<Listed<GatewayRule>>(envApi(env, "/gateway/rules")),
    placeholderData: keepPreviousData,
  });
}

export function readRule(env: string, id: string, signal: AbortSignal) {
  return api.get<{ rule: GatewayRule; monitor?: GatewayMonitorStats }>(envApi(env, `/gateway/rules/${enc(id)}`),
    { signal, expectedStatus: 200, get skipAuthRedirect() { return signal.aborted; } });
}

export function useGatewayRule(env: string, id: string, session?: string) {
  return useQuery({
    queryKey: session ? [...gatewayKeys.rule(env, id), session] : gatewayKeys.rule(env, id),
    queryFn: ({ signal }) => readRule(env, id, signal),
    gcTime: 0, staleTime: 0, retry: false, refetchOnMount: "always",
    enabled: !!id,
  });
}

export function useGatewayRouters(env: string) {
  return useQuery({
    queryKey: gatewayKeys.routers(env),
    queryFn: () => api.get<Listed<GatewayRouter>>(envApi(env, "/gateway/routers")),
  });
}

export function useGatewayUpstreams(env: string) {
  return useQuery({
    queryKey: gatewayKeys.upstreams(env),
    queryFn: () => api.get<Listed<GatewayUpstream>>(envApi(env, "/gateway/upstreams")),
  });
}

export function useGatewayCalls(env: string, query: Query & { range?: string; from?: string; to?: string }) {
  return useQuery({
    queryKey: gatewayKeys.calls(env, query),
    queryFn: () => {
      const { range, from, to, ...rest } = query;
      return api.get<Listed<GatewayCall> & { limit: number; offset: number }>(
        envApi(env, "/gateway/calls"),
        { query: { ...rest, ...rangeToQuery(range, from, to) } },
      );
    },
    placeholderData: keepPreviousData,
  });
}

export function useGatewayApps(env: string) {
  return useQuery({
    queryKey: gatewayKeys.settings(env),
    queryFn: () => api.get<{ applications?: { slug: string; name: string }[] }>(envApi(env, "/settings")),
    staleTime: 60_000,
  });
}

export const gatewayApi = {
  createRule: (env: string, body: GatewayRuleInput, signal?: AbortSignal) => api.post<{ id: string; revision: number }>(envApi(env, "/gateway/rules"), body, { signal, get skipAuthRedirect() { return signal?.aborted; } }),
  updateRule: (env: string, id: string, body: GatewayRuleInput, signal?: AbortSignal) => api.put<{ id: string; revision: number }>(envApi(env, `/gateway/rules/${enc(id)}`), body, { signal, get skipAuthRedirect() { return signal?.aborted; } }),
  deleteRule: (env: string, id: string) => api.delete<unknown>(envApi(env, `/gateway/rules/${enc(id)}`)),
  updateRuleAuth: (env: string, id: string, body: { needAuthorize: boolean; authAppIds: string[]; authServiceAccounts: string[] }) =>
    api.put<unknown>(envApi(env, `/gateway/rules/${enc(id)}/auth`), body),
  /** 试调：任何状态码都原样返回（requestRaw），页面显示状态码、调用编号和正文。 */
  invokeRule: (env: string, ruleRef: string, method: string, params: Record<string, unknown>) =>
    method.toUpperCase() === "GET"
      ? requestRaw("GET", envApi(env, `/gateway/invoke/${enc(ruleRef)}`), { query: params as Query })
      : requestRaw("POST", envApi(env, `/gateway/invoke/${enc(ruleRef)}`), { body: params }),
  createRouter: (env: string, body: GatewayRouterInput) => api.post<GatewayRouter>(envApi(env, "/gateway/routers"), body),
  updateRouter: (env: string, id: string, body: GatewayRouterInput) => api.put<GatewayRouter>(envApi(env, `/gateway/routers/${enc(id)}`), body),
  deleteRouter: (env: string, id: string) => api.delete<unknown>(envApi(env, `/gateway/routers/${enc(id)}`)),
  createUpstream: (env: string, body: GatewayUpstreamInput) => api.post<GatewayUpstream>(envApi(env, "/gateway/upstreams"), body),
  updateUpstream: (env: string, id: string, body: GatewayUpstreamInput) => api.put<GatewayUpstream>(envApi(env, `/gateway/upstreams/${enc(id)}`), body),
  deleteUpstream: (env: string, id: string) => api.delete<unknown>(envApi(env, `/gateway/upstreams/${enc(id)}`)),
};
