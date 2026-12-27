// 个人账号的接口：/me、/me/password、/me/mfa*、/me/sessions、/me/tokens（Go：backend/internal/iam/auth_policy.go、totp、token）。
import { useQuery } from '@tanstack/react-query'
import type { IAMTokenCreateRequest } from '@/api/schema'
import { api, enc } from '@/lib/request/client'

export interface MfaStatus {
  enabled: boolean
  required: boolean
  recoveryRemaining: number
  verifiedAt?: string
}

export interface MfaSetup {
  secret: string
  otpauthUri: string
  digits: number
  period: number
}

export interface SessionItem {
  id: string
  createdAt: string
  lastSeenAt: string
  expiresAt: string
  ipAddress: string
  userAgent: string
  current: boolean
}

export interface TokenItem {
  id: string
  name: string
  ownerType: string
  ownerId: string
  tokenPrefix: string
  expiresAt: string
  lastUsedAt?: string
  lastUsedIp?: string
  revokedAt?: string
  createdAt: string
}

export const accountKeys = {
  mfa: ['account', 'mfa'] as const,
  sessions: ['account', 'sessions'] as const,
  tokens: ['account', 'tokens'] as const,
}

export const accountApi = {
  mfa: () => api.get<MfaStatus>('/me/mfa'),
  mfaSetup: () => api.post<MfaSetup>('/me/mfa/setup', {}),
  mfaEnable: (code: string) =>
    api.post<{ enabled: boolean; recoveryCodes: string[] }>('/me/mfa/enable', { code }),
  mfaDisable: (body: { password: string; code?: string; recoveryCode?: string }) =>
    api.post<void>('/me/mfa/disable', body),
  sessions: () => api.get<{ items: SessionItem[] }>('/me/sessions'),
  revokeSession: (id: string) => api.delete<void>(`/me/sessions/${enc(id)}`),
  tokens: (signal?: AbortSignal) => api.get<{ items: TokenItem[] }>('/me/tokens', { signal }),
  createToken: (body: Required<Pick<IAMTokenCreateRequest, 'name' | 'expiresInDays'>>) =>
    api.post<{ token: string; item: TokenItem }>('/me/tokens', body),
  revokeToken: (id: string) => api.delete<void>(`/me/tokens/${enc(id)}`),
}

export const useMfa = () => useQuery({ queryKey: accountKeys.mfa, queryFn: accountApi.mfa })
export const useSessions = () =>
  useQuery({ queryKey: accountKeys.sessions, queryFn: accountApi.sessions })
export const useTokens = () =>
  useQuery({
    queryKey: accountKeys.tokens,
    queryFn: ({ signal }) => accountApi.tokens(signal),
    // 管理员可能已从其他页面吊销令牌，重开时重新读取。
    staleTime: 0,
    gcTime: 0,
  })

/** 令牌状态：已吊销、已过期、7 天内到期、有效。 */
export function tokenState(
  t: TokenItem,
  now = Date.now(),
): 'revoked' | 'expired' | 'expiring' | 'active' {
  if (t.revokedAt) return 'revoked'
  const exp = Date.parse(t.expiresAt)
  if (Number.isNaN(exp) || exp <= now) return 'expired'
  if (exp - now <= 7 * 86_400_000) return 'expiring'
  return 'active'
}

/** 从浏览器标识里取一个可读的设备名：浏览器 + 系统。 */
export function deviceName(ua: string): string {
  if (!ua) return ''
  const browser = /Edg\//.test(ua)
    ? 'Edge'
    : /Chrome\//.test(ua)
      ? 'Chrome'
      : /Firefox\//.test(ua)
        ? 'Firefox'
        : /Safari\//.test(ua)
          ? 'Safari'
          : /curl\//.test(ua)
            ? 'curl'
            : ''
  const os = /Windows/.test(ua)
    ? 'Windows'
    : /Mac OS X/.test(ua)
      ? 'macOS'
      : /Android/.test(ua)
        ? 'Android'
        : /iPhone|iPad/.test(ua)
          ? 'iOS'
          : /Linux/.test(ua)
            ? 'Linux'
            : ''
  return [browser, os].filter(Boolean).join(' · ') || ua.slice(0, 40)
}
