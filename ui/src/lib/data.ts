// 读平台的数据，全部带缓存；改完以后用 useRefresh 让相关的重新读。
import { useCallback, useSyncExternalStore } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./api";
import type { Host, InstallDetail, InstallRow, Me, Package, Role } from "./types";

export const useMe = () => useQuery({ queryKey: ["me"], queryFn: ({ signal }) => api.get<Me>("/me", signal), staleTime: 60_000 });

const rank: Record<Role, number> = { viewer: 0, operator: 1, admin: 2 };
/** 当前用户有没有这个角色的权限。没有的话按钮直接不显示。 */
export function useCan(role: Role): boolean {
  const me = useMe().data;
  return !!me && rank[me.user.role] >= rank[role];
}

// 正在看哪个环境，记在浏览器里。
const envKey = "hiops.env";
const envListeners = new Set<() => void>();
const readEnv = () => { try { return localStorage.getItem(envKey) ?? ""; } catch { return ""; } };
export function chooseEnv(id: string) {
  try { localStorage.setItem(envKey, id); } catch { /* 浏览器不让存，这次有效就行 */ }
  envListeners.forEach((f) => f());
}
export function useEnv(): string {
  const chosen = useSyncExternalStore((f) => { envListeners.add(f); return () => envListeners.delete(f); }, readEnv);
  const envs = useMe().data?.envs ?? [];
  return envs.some((e) => e.id === chosen) ? chosen : (envs[0]?.id ?? "");
}

const live = 5000; // 机器上下线、别人装了东西，几秒内能看到
export function useHosts() {
  const env = useEnv();
  return useQuery({ queryKey: ["hosts", env], queryFn: ({ signal }) => api.get<Host[]>(`/hosts?env=${env}`, signal), enabled: !!env, refetchInterval: live });
}
export const usePackages = () => useQuery({ queryKey: ["packages"], queryFn: ({ signal }) => api.get<Package[]>("/packages", signal) });
export function useInstalls(removed = false) {
  const env = useEnv();
  return useQuery({
    queryKey: ["installs", env, removed],
    queryFn: ({ signal }) => api.get<InstallRow[]>(`/installs?env=${env}${removed ? "&removed=1" : ""}`, signal),
    enabled: !!env, refetchInterval: (q) => (q.state.data?.some((i) => i.status === "running") ? 1500 : live),
  });
}
export const useInstall = (id: string) => useQuery({
  queryKey: ["install", id], queryFn: ({ signal }) => api.get<InstallDetail>(`/installs/${id}`, signal),
  enabled: !!id, refetchInterval: (q) => (q.state.data?.status === "running" ? 1000 : live),
});

export function useRefresh() {
  const client = useQueryClient();
  return useCallback((...keys: string[]) => Promise.all(keys.map((k) => client.invalidateQueries({ queryKey: [k] }))), [client]);
}
