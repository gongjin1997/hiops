// 运维总览分组接口（只调用 /api/v1；按有效权限按需拉取，不产生意外 403）。
import type { AttentionItem, OverviewAttention } from "@/api/schema";
import { msg } from "@/i18n";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { api, enc, itemsOf } from "@/lib/request/client";
import { envApi } from "@/lib/env";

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
  detailPath: string;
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

export const homeKeys = {
  business: (env: string) => [env, "home", "business"] as const,
  projects: (env: string) => [env, "home", "projects"] as const,
  incidents: (env: string) => [env, "home", "incidents"] as const,
  executions: (env: string) => [env, "home", "executions"] as const,
  hosts: (env: string) => [env, "home", "hosts"] as const,
};

export function useHomeBusiness(env: string, enabled: boolean, actor: string) {
  return useQuery({
    queryKey: [...homeKeys.business(env), actor],
    gcTime: 0,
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

export function useHomeIncidents(env: string, enabled: boolean, actor: string) {
  return useQuery({
    queryKey: [...homeKeys.incidents(env), actor],
    gcTime: 0,
    queryFn: () => api.get<HomeIncident[]>(envApi(env, "/incidents")),
    select: (d) => itemsOf(d),
    enabled,
    staleTime: 20_000,
  });
}

export interface ExecutionPage { items: HomeExecution[]; total: number }

export function useHomeAttentionExecutions(env: string, enabled: boolean, actor: string) {
  return useInfiniteQuery({
    queryKey: [...homeKeys.executions(env), actor],
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      api.get<ExecutionPage>(envApi(env, "/executions"), {
        query: { status: "unconfirmed,manual_intervention", limit: pageParam ? 50 : 10, offset: pageParam }, signal,
      }),
    getNextPageParam: (last, _, offset) => {
      const next = offset + last.items.length;
      return last.items.length && next < last.total ? next : undefined;
    },
    enabled, gcTime: 0,
  });
}

export function useHomeTasks(env: string, enabled: boolean, actor: string) {
  return useInfiniteQuery({
    queryKey: [env, "home", "attention", actor],
    initialPageParam: "",
    queryFn: async ({ pageParam, signal }) => {
      const page = await api.get<OverviewAttention>(envApi(env, "/overview/attention"), {
        query: { limit: pageParam ? 50 : 5, cursor: pageParam }, signal,
      });
      if (page.envId !== env || !page.countsByType || !Array.isArray(page.items) ||
          page.total !== page.countsByType.manifest_revision + page.countsByType.manual_removal ||
          (pageParam && page.nextCursor === pageParam)) throw new Error(msg.home.attention.invalid);
      return page;
    },
    getNextPageParam: (last) => last.nextCursor || undefined,
    enabled, gcTime: 0,
  });
}

// 从首页跳到清单时复核已存提议。只取身份和状态，不把修订正文放进首页缓存。
export async function pendingRevision(env: string, item: AttentionItem, signal: AbortSignal) {
  const path = `/k8s/manifests/${enc(item.serviceName)}/revisions`;
  const data = await api.get<{ items: { id: string; envId: string; serviceName: string; status: string }[] }>(envApi(env, path), { signal });
  return data.items.some((r) => r.id === item.revisionId && r.envId === env && r.serviceName === item.serviceName && r.status === "pending");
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
