import { useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button } from "antd";
import type { HexGroup } from "@/components/Hex/HexGrid";
import { Sub } from "@/components/Layout/Layout";
import { msg } from "@/i18n";
import { useMe, useNavigation } from "@/lib/auth";
import { envApi } from "@/lib/env";
import { api } from "@/lib/request/client";

import L from "./summary.json";

export interface HomeHost {
  id: string;
  hostName: string;
  address: string;
  lifecycleStatus: string;
  channelType: string;
  goNodeId?: string;
  goNodeOnline: boolean;
  saltMasterId?: number;
  saltMinionId?: string;
  topologyNode?: string;
  businessGroup?: string;
  regionName?: string;
}

export interface HomeIncident {
  id: number;
  kind: string;
  sourceId: string;
  name: string;
  state: string;
  lastSeen: string;
  sourceResolvedAt?: string | null;
}

export function useHomeIncidents(env: string, enabled: boolean, actor: string) {
  return useQuery({
    queryKey: [env, "home", "incidents", actor],
    gcTime: 0,
    queryFn: async ({ signal }) => {
      const result = await api.get<HomeIncident[]>(envApi(env, "/incidents"), { signal, get skipAuthRedirect() { return signal.aborted; } });
      if (!Array.isArray(result) || result.some(r => !r || (r.kind === "node" && (!r.sourceId || !r.state)))) throw new Error(L.alertFailure);
      return result;
    },
    retry: false,
    enabled,
    staleTime: 20_000,
  });
}

const H = msg.home.nodes;
export const labels = { ...H.states, unknown: L.missing };
type State = "ok" | "warn" | "err" | "idle" | "unknown";
export const abnormal = (key: string) => key === "err" || key === "warn";
export const saltBound = (host: HomeHost) => !!(host.saltMasterId || host.saltMinionId || host.channelType === "salt");

export function evidence(incidents?: HomeIncident[], masters?: Set<number>) {
  const alerts = new Set(incidents?.filter(i => i.kind === "node" && !i.sourceResolvedAt &&
    ["open", "acknowledged", "closed"].includes(i.state)).map(i => i.sourceId));
  const limited = !!incidents && incidents.length >= 300;
  return (h: HomeHost): { state: State; why: string } => {
    if (h.lifecycleStatus === "retired") return { state: "unknown", why: L.retired };
    if (h.goNodeId && h.goNodeOnline === true) {
      if (alerts.has(h.goNodeId)) return { state: "warn", why: H.whyWarn };
      if (!incidents || limited) return { state: "unknown", why: L.alarmUnknown };
      return { state: "ok", why: H.whyOk };
    }
    // 主控没有带时刻的应答。双通道中只缺 Go 心跳，也不能推断两路均失联。
    if (h.goNodeId && alerts.has(h.goNodeId)) {
      if (!saltBound(h) && h.goNodeOnline === false) return { state: "err", why: L.lostAlert };
      return { state: "warn", why: L.dualAlert };
    }
    if (saltBound(h)) return { state: "unknown", why: h.saltMasterId && masters?.has(h.saltMasterId) ? L.saltPast : L.saltUnknown };
    if (h.goNodeId && h.goNodeOnline === false) return { state: "err", why: H.whyErr };
    if (h.goNodeId || h.channelType === "agent") return { state: "unknown", why: L.agentUnknown };
    if (h.channelType === "none") return { state: "idle", why: H.whyIdle };
    return { state: "unknown", why: L.channelUnknown };
  };
}

export function summarize<T extends HomeHost>(list: T[], classify: ReturnType<typeof evidence>, group?: (h: T) => string) {
  const counts = { ok: 0, warn: 0, err: 0, idle: 0, unknown: 0 };
  const groups = new Map<string, HexGroup>();
  for (const h of list) {
    const { state, why } = classify(h);
    counts[state]++;
    const key = group?.(h) || h.businessGroup || h.topologyNode || H.ungrouped;
    const entry: HexGroup = groups.get(key) ?? { key, name: key, items: [] };
    entry.items.push({ id: h.id, state, name: h.hostName, ip: h.address, why });
    groups.set(key, entry);
  }
  return { counts, groups: [...groups.values()], total: list.length, abnormal: counts.err + counts.warn };
}

export function useHealth(env: string, hosts: HomeHost[] | undefined, enabled = true) {
  const me = useMe(), nav = useNavigation(env);
  const valid = !me.error && !!me.data?.user?.id && !nav.error && !nav.isFetching && nav.data?.environmentId === env;
  const has = (key: string) => valid && !!nav.data?.permissions.includes(key);
  const actor = JSON.stringify([me.data?.user?.id, me.data?.user?.subjectType, has("observe.metric:read"), has("node.agent:read")]);
  const observe = enabled && has("observe.metric:read");
  const incidents = useHomeIncidents(env, observe, actor);
  const salt = !!hosts?.some(saltBound);
  const read = enabled && has("node.agent:read") && has("cmdb.asset:read") && salt;
  const masters = useQuery({
    queryKey: [env, "home", "master-response", actor],
    enabled: read, retry: false, gcTime: 0,
    queryFn: async ({ signal }) => {
      const data = await api.get<{ items: { id: number; running: string }[] }>(envApi(env, "/salt/masters"),
        { signal, get skipAuthRedirect() { return signal.aborted; } });
      if (!Array.isArray(data?.items) || data.items.some(m => !Number.isSafeInteger(m?.id))) throw new Error(L.masterInvalid);
      return new Set(data.items.filter(m => m.running === "ok").map(m => m.id));
    },
  });
  const alarmData = observe && !incidents.error ? incidents.data : undefined;
  const responses = read && !masters.error ? masters.data : undefined;
  const classify = useMemo(() => evidence(alarmData, responses), [alarmData, responses]);
  const issues = [];
  if (hosts?.some(h => h.goNodeId)) {
    if (!observe) issues.push(L.noAlarm);
    else if (incidents.error) issues.push(L.alarmFailure);
    else if ((incidents.data?.length ?? 0) >= 300) issues.push(L.alarmLimit);
  }
  if (salt) issues.push(read && masters.error ? L.masterFailure : L.masterNote);
  if (hosts && hosts.length >= 9999) issues.push(L.hostLimit);
  return {
    incidents, hint: issues.join(" "), loading: (observe && incidents.isFetching) || (read && masters.isFetching),
    classify,
    refresh: () => { if (observe) void incidents.refetch(); if (read) void masters.refetch(); },
  };
}

export function PendingHealth({ count, hidden, toggle }: { count: number; hidden: boolean; toggle: () => void }) {
  return count ? <Button size="small" aria-pressed={!hidden} onClick={toggle}><Sub>{L.missing} {count}</Sub></Button> : null;
}
