// 会话、权限与导航（DESIGN.md 9.5、8.7、2.10）。可见性只来自服务端的 /me/navigation 与 /me/permissions，前端不自己推断。
import { useQuery } from "@tanstack/react-query";
import { api, enc } from "@/lib/request/client";

export interface Actor {
  id: string;
  name: string;
  username: string;
  isAdmin: boolean;
  role?: string;
  subjectType?: "user" | "personal_token" | "service_account";
}

export interface SecurityStatus {
  mustChangePassword: boolean;
  passwordExpired: boolean;
  passwordExpiringSoon: boolean;
  passwordExpiresInDays: number;
  mfaEnabled: boolean;
  mfaEnrollmentRequired: boolean;
}

export interface Me {
  user: Actor;
  platformPermissions: string[];
  envPermissions: string[];
  security: SecurityStatus;
}

export interface NavNode {
  key: string;
  name: string;
  defaultName: string;
  scope: "environment" | "platform";
  path: string;
  showOrder: number;
  children?: NavNode[];
}

export interface Navigation {
  environmentId: string;
  items: NavNode[];
  platformPermissions: string[];
  envPermissions: string[];
  permissions: string[];
}

export interface SiteReadinessSummary {
  done: number;
  total: number;
}

export interface SiteBootstrapInfo {
  name: string;
  timezone: string;
  version: string;
  readiness?: SiteReadinessSummary;
}

export interface BootstrapInfo {
  user: Actor | null;
  version?: string;
  buildTime?: string;
  site?: SiteBootstrapInfo;
}

export const authKeys = {
  bootstrap: ["auth", "bootstrap"] as const,
  me: ["auth", "me"] as const,
  permissions: (env: string) => ["auth", "permissions", env] as const,
  navigation: (env: string) => ["auth", "navigation", env] as const,
};

export const authApi = {
  me: () => api.get<Me>("/me"),
  navigation: (env: string) => api.get<Navigation>("/me/navigation", { query: { environment: env } }),
  permissions: (env: string) =>
    api.get<{ environment: string; platformPermissions: string[]; envPermissions: string[] }>("/me/permissions", { query: { environment: env } }),
  login: (body: { username: string; password: string; totpCode?: string; recoveryCode?: string }) =>
    api.post<Actor & SecurityStatus>("/login", body, { skipAuthRedirect: true }),
  logout: () => api.post<void>("/logout", {}, { skipAuthRedirect: true }),
  changePassword: (body: { current: string; new: string }) =>
    api.post<void>("/me/password", body, { skipAuthRedirect: true }),
  bootstrap: () => api.get<BootstrapInfo>("/bootstrap", { skipAuthRedirect: true }),
  ssoProvider: () => api.get<SsoProvider>("/sso/providers", { skipAuthRedirect: true }),
  ldapLogin: (body: { username: string; password: string }) =>
    api.post<Actor & SecurityStatus>("/sso/ldap/login", body, { skipAuthRedirect: true }),
};

/** 登录页用的单点登录信息：只返回当前启用的一个（OIDC 优先）。 */
export interface SsoProvider {
  enabled: boolean;
  kind: "" | "oidc" | "ldap";
  name: string;
  loginUrl?: string;
}

export function useBootstrapInfo(enabled = true) {
  return useQuery({ queryKey: authKeys.bootstrap, queryFn: authApi.bootstrap, enabled, staleTime: 60_000 });
}

export function useSiteTimezone(): string {
  const b = useBootstrapInfo();
  return b.data?.site?.timezone || "Asia/Shanghai";
}

export function useMe() {
  return useQuery({ queryKey: authKeys.me, queryFn: authApi.me, staleTime: 60_000 });
}

export function useNavigation(env: string | undefined) {
  return useQuery({
    queryKey: authKeys.navigation(env ?? ""),
    queryFn: () => authApi.navigation(env ?? ""),
    staleTime: 60_000,
  });
}

/** 当前主体在当前环境（或平台）的权限项。 */
export function usePermissions(env: string | undefined) {
  const q = useNavigation(env);
  const set = new Set(q.data?.permissions ?? []);
  return {
    loading: q.isLoading,
    error: q.error,
    has: (perm: string) => set.has(perm),
    any: (...perms: string[]) => perms.length === 0 || perms.some((p) => set.has(p)),
    all: (...perms: string[]) => perms.every((p) => set.has(p)),
    /** 环境内任一 :read 权限（运维总览的进入条件）。 */
    anyEnvRead: () => (q.data?.envPermissions ?? []).some((p) => p.endsWith(":read")),
  };
}

/** 登录后的返回地址只接受同源、在白名单内的路径（9.7 第 6 条）。 */
export function safeReturnTo(raw: string | null | undefined): string {
  if (!raw) return "/console";
  try {
    const u = new URL(raw, window.location.origin);
    if (u.origin !== window.location.origin) return "/console";
    if (!/^\/(console|account)(\/|$)/.test(u.pathname)) return "/console";
    return u.pathname + u.search;
  } catch {
    return "/console";
  }
}

export const loginUrl = (returnTo?: string): string =>
  returnTo ? `/login?returnTo=${enc(returnTo)}` : "/login";
