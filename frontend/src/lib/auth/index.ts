// 会话、权限与导航（DESIGN.md「权限在界面上的表现」「导航」）。可见性只来自服务端的 /me/navigation 与 /me/permissions，前端不自己推断。
import { type QueryClient, useQuery } from '@tanstack/react-query'
import type { NavigateFunction } from '@/lib/router'
import { siteTimezone } from '@/lib/format/calendar'
import { api, enc, resetLastPermVersion } from '@/lib/request/client'

export interface Actor {
  id: string
  name: string
  username: string
  isAdmin: boolean
  subjectType?: 'user' | 'personal_token'
}

export interface SecurityStatus {
  mustChangePassword: boolean
  passwordExpired: boolean
  passwordExpiringSoon: boolean
  passwordExpiresInDays: number
  mfaEnabled: boolean
}

export interface Me {
  user: Actor
  platformPermissions: string[]
  envPermissions: string[]
  security: SecurityStatus
}

export interface NavNode {
  key: string
  name: string
  defaultName: string
  scope: 'environment' | 'platform'
  path: string
  showOrder: number
  children?: NavNode[]
}

export interface Navigation {
  environmentId: string
  items: NavNode[]
  platformPermissions: string[]
  envPermissions: string[]
  permissions: string[]
}

export interface SiteBootstrapInfo {
  name: string
  timezone: string
  version: string
}

export interface BootstrapInfo {
  user: Actor | null
  version?: string
  buildTime?: string
  site?: SiteBootstrapInfo
}

export const authKeys = {
  bootstrap: ['auth', 'bootstrap'] as const,
  me: ['auth', 'me'] as const,
  navigation: (env: string) => ['auth', 'navigation', env] as const,
}

export const authApi = {
  me: () => api.get<Me>('/me'),
  navigation: (env: string) =>
    api.get<Navigation>('/me/navigation', { query: { environment: env } }),
  login: (body: { username: string; password: string; totpCode?: string; recoveryCode?: string }) =>
    api.post<Actor & SecurityStatus>('/login', body, { skipAuthRedirect: true }),
  logout: () => api.post<void>('/logout', {}, { skipAuthRedirect: true }),
  changePassword: (body: { current: string; new: string }) =>
    api.post<void>('/me/password', body, { skipAuthRedirect: true }),
  bootstrap: () => api.get<BootstrapInfo>('/bootstrap', { skipAuthRedirect: true }),
  ssoProvider: () => api.get<SsoProvider>('/sso/providers', { skipAuthRedirect: true }),
  ldapLogin: (body: { username: string; password: string }) =>
    api.post<Actor & SecurityStatus>('/sso/ldap/login', body, { skipAuthRedirect: true }),
}

/** 登录页用的单点登录信息：只返回当前启用的一个（OIDC 优先）。 */
export interface SsoProvider {
  enabled: boolean
  kind: '' | 'oidc' | 'ldap'
  name: string
  loginUrl?: string
}

export function useBootstrapInfo(enabled = true) {
  return useQuery({
    queryKey: authKeys.bootstrap,
    queryFn: authApi.bootstrap,
    enabled,
    staleTime: 60_000,
  })
}

export function useSiteTimezone(): string {
  const b = useBootstrapInfo()
  return siteTimezone(b.data?.site?.timezone)
}

export function useMe() {
  return useQuery({ queryKey: authKeys.me, queryFn: authApi.me, staleTime: 60_000 })
}

export function useNavigation(env: string | undefined) {
  return useQuery({
    queryKey: authKeys.navigation(env ?? ''),
    queryFn: () => authApi.navigation(env ?? ''),
    staleTime: 60_000,
  })
}

/** 当前主体在当前环境（或平台）的权限项。 */
export function usePermissions(env: string | undefined) {
  const q = useNavigation(env)
  const set = new Set(q.data?.permissions ?? [])
  return {
    loading: q.isLoading,
    error: q.error,
    has: (perm: string) => set.has(perm),
    any: (...perms: string[]) => perms.length === 0 || perms.some((p) => set.has(p)),
    all: (...perms: string[]) => perms.every((p) => set.has(p)),
    /** 环境内任一 :read 权限（运维总览的进入条件）。 */
    anyEnvRead: () => (q.data?.envPermissions ?? []).some((p) => p.endsWith(':read')),
  }
}

/** 登录后的返回地址只接受同源、在白名单内的路径（DESIGN.md「安全约束」）。 */
export function safeReturnTo(raw: string | null | undefined): string {
  if (!raw) return '/console'
  try {
    const u = new URL(raw, window.location.origin)
    if (u.origin !== window.location.origin) return '/console'
    if (!/^\/(console|account)(\/|$)/.test(u.pathname)) return '/console'
    return u.pathname + u.search
  } catch {
    return '/console'
  }
}

export const loginUrl = (returnTo?: string): string =>
  returnTo ? `/login?returnTo=${enc(returnTo)}` : '/login'

// clear 同步取消旧查询。延迟清理可能取消登录页刚发出的会话查询，导致表单一直加载。
export function redirectToLogin(client: QueryClient, navigate: NavigateFunction, returnTo?: string) {
  resetLastPermVersion()
  client.clear()
  void navigate(loginUrl(returnTo), {
    replace: true,
    // 业务请求返回 401 时即使仍能查到用户，也要等待重新登录。
    state: returnTo ? { reauthenticate: true } : null,
  })
}
