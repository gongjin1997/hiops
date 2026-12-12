// 运维总览分组接口（只调用 /api/v1；按有效权限按需拉取，不产生意外 403）。
import { useQuery } from "@tanstack/react-query";
import { api, itemsOf } from "@/lib/request/client";
import { envApi } from "@/lib/env";

export interface OverviewDay {
  day: string;
  total: number;
  done: number;
  failed: number;
}

export interface EnvOverview {
  nodes: number;
  online: number;
  artifacts: number;
  configs: number;
  days?: OverviewDay[];
}

export interface FailedPrecheckItem {
  id: string;
  envId: string;
  product: string;
  versionId: string;
  failedCount: number;
  createdAt: string;
}

export interface EnvBusinessMetrics {
  pendingExecutions: number;
  runningExecutions: number;
  unconfirmedCount: number;
  manualInterventionCount: number;
  failedPrecheckCount: number;
  openIncidentsCount: number;
  failedPrechecks?: FailedPrecheckItem[];
}

export interface HomeProject {
  id: string;
  name: string;
  product: string;
  scenario: string;
  scenarioLabel: string;
  stageCount: number;
  targetVersion: string;
  status: string;
  currentStep: string;
  updatedAt: string;
}

export interface HomeIncident {
  id: number;
  kind: string;
  sourceId: string;
  name: string;
  state: string;
  lastSeen: string;
}

export interface HomeExecution {
  id: string;
  type: string;
  typeLabel: string;
  name: string;
  object: string;
  status: string;
  startedAt: string;
}

export interface HomeHost {
  id: string;
  hostName: string;
  address: string;
  lifecycleStatus: string;
  channelType: string;
  goNodeId?: string;
  goNodeOnline: boolean;
  saltMasterId?: number;
  businessGroup?: string;
  regionName?: string;
}

export interface PlatformReadinessSignals {
  integrations?: Record<string, { configured: boolean; enabled: boolean }>;
}

export const homeKeys = {
  overview: (env: string) => [env, "home", "overview"] as const,
  business: (env: string) => [env, "home", "business"] as const,
  projects: (env: string) => [env, "home", "projects"] as const,
  incidents: (env: string) => [env, "home", "incidents"] as const,
  executions: (env: string) => [env, "home", "executions"] as const,
  hosts: (env: string) => [env, "home", "hosts"] as const,
  integStatus: ["platform", "home", "integrations-status"] as const,
  versions: ["platform", "home", "product-versions"] as const,
};

export function useHomeOverview(env: string, enabled: boolean) {
  return useQuery({
    queryKey: homeKeys.overview(env),
    queryFn: () => api.get<EnvOverview>(envApi(env, "/overview"), { query: { days: 14 } }),
    enabled,
    staleTime: 20_000,
  });
}

export function useHomeBusiness(env: string, enabled: boolean) {
  return useQuery({
    queryKey: homeKeys.business(env),
    queryFn: () => api.get<EnvBusinessMetrics>(envApi(env, "/metrics/business")),
    enabled,
    staleTime: 20_000,
  });
}

export function useHomeProjects(env: string, enabled: boolean) {
  return useQuery({
    queryKey: homeKeys.projects(env),
    queryFn: () => api.get<{ items: HomeProject[] }>(envApi(env, "/delivery/projects"), { query: { limit: 12 } }),
    select: (d) => itemsOf(d),
    enabled,
    staleTime: 20_000,
  });
}

export function useHomeIncidents(env: string, enabled: boolean) {
  return useQuery({
    queryKey: homeKeys.incidents(env),
    queryFn: () => api.get<HomeIncident[]>(envApi(env, "/incidents")),
    select: (d) => itemsOf(d),
    enabled,
    staleTime: 20_000,
  });
}

export function useHomeAttentionExecutions(env: string, enabled: boolean) {
  return useQuery({
    queryKey: homeKeys.executions(env),
    queryFn: () =>
      api.get<{ items: HomeExecution[] }>(envApi(env, "/executions"), {
        query: { status: "unconfirmed,manual_intervention", limit: 10 },
      }),
    select: (d) => itemsOf(d),
    enabled,
    staleTime: 20_000,
  });
}

export function useHomeHosts(env: string, enabled: boolean) {
  return useQuery({
    queryKey: homeKeys.hosts(env),
    queryFn: () => api.get<{ items: HomeHost[] }>(envApi(env, "/hosts")),
    select: (d) => itemsOf(d),
    enabled,
    staleTime: 20_000,
  });
}

export function usePlatformIntegrationSignals(enabled: boolean) {
  return useQuery({
    queryKey: homeKeys.integStatus,
    queryFn: () => api.get<PlatformReadinessSignals>("/system/integrations/status"),
    enabled,
    staleTime: 60_000,
  });
}

export function useProductVersionsCount(enabled: boolean) {
  return useQuery({
    queryKey: homeKeys.versions,
    queryFn: () => api.get<{ items: { id: string }[] }>("/system/product-versions", { query: { limit: 5 } }),
    select: (d) => itemsOf(d).length,
    enabled,
    staleTime: 60_000,
  });
}
