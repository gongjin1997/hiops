// 系统管理分组的接口（只调用 /api/v1；类型逐项对照后端 Go 处理函数编写）。
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import type {
  UpgradeLeftoverItem as Leftover,
  BusinessMetricsReport,
  EnvQueueBreakdown,
  PermissionCatalog,
  StatusReport,
} from '@/api/schema'
import { api, apiUrl, enc, request, type Query } from '@/lib/request/client'
import { directory } from './deliveryFiles/model'
import { envRoleToLevel, normalizeEnvRole } from './util'
import { rangeToQuery } from '@/kit'

/** 统一审计记录（internal/audit UnifiedAuditEntry）。操作日志与环境审计共用。 */
export interface AuditEntry {
  id: number
  projectId?: string
  occurredAt: string
  actorType: string
  actorId: string
  actorName: string
  action: string
  resourceType: string
  resourceId: string
  outcome: string
  sourceIp: string
  requestId: string
  detail?: Record<string, unknown>
  signature: string
  signAlgorithm: string
  signKeyId?: string
  verified: boolean
  verificationStatus: 'verified' | 'unsigned' | 'invalid' | string
}

export interface AuditPage {
  items: AuditEntry[]
  hasMore: boolean
  total: number
  totalCapped?: boolean
}

/** 系统环境视图（internal/environment/system_environments.go）。 */
export interface SystemEnvironment {
  /** 旧服务可能未返回目标节点的制品暂存根目录。 */
  stageRoot?: string
  id: string
  appId: string
  name: string
  role: string
  class: 'production' | 'staging' | 'development' | 'custom' | string
  defaultTarget: string
  legacyDelivery: boolean
  selected: boolean
  localDeploymentParameters: boolean
  protected: boolean
  maintenanceReadOnly: boolean
  changeApprovalRequired: boolean
  description: string
  revision: number
  /** 安装时创建的环境，不能删除（P6-15）。旧服务不返回。 */
  builtin?: boolean
}

export interface SystemEnvironmentInput {
  /** 省略保留，显式空串恢复默认目录。 */
  stageRoot?: string
  name?: string
  class?: string
  description?: string
  localDeploymentParameters?: boolean
  revision?: number
}

export interface EnvironmentMember {
  id: string
  username: string
  name: string
  role?: string
  level?: string
  status: string
}

export interface EnvTarget {
  slug: string
  name: string
  protected: boolean
  revision: number
}

export interface EnvApp {
  slug: string
  name: string
  description: string
  archived: boolean
  restricted?: boolean
  revision: number
}

export interface EnvSettingsView {
  environments: EnvTarget[]
  applications: EnvApp[]
}

export interface RegistrySettingsView {
  url: string
  namespace: string
  tokenRealm: string
  mode: 'anonymous' | 'basic' | 'bearer' | string
  caCertPem?: string
  allowInsecureHttp?: boolean
  revision: number
  hasCredentials: boolean
  source: string
}

export interface RegistrySettingsInput {
  url: string
  namespace: string
  tokenRealm: string
  mode: string
  caCertPem?: string
  allowInsecureHttp?: boolean
  revision: number
  credentials?: {
    username?: string
    password?: string
    token?: string
  }
}

export interface IntegrationView {
  scope: string
  kind: string
  name: string
  configured: boolean
  enabled: boolean
  status: string
  statusLabel: string
  source: string
  config: Record<string, unknown>
  hasCredentials: boolean
  lastTestStatus: string
  lastTestMessage?: string
  lastTestedAt?: string | null
  updatedBy?: string
  updatedAt?: string | null
}

export interface IntegrationTestResult {
  ok: boolean
  scope: string
  kind: string
  status: string
  statusLabel: string
  testStatus: string
  message: string
  testedAt: string
  latencyMs: number
}

export interface APICallRule {
  id: string
  appId: string
  name: string
  httpsPrefix: string
  authType: 'none' | 'bearer' | 'basic' | 'hmac_sha256' | string
  hasCredentials: boolean
  createdBy?: string
  createdAt?: string
  updatedBy?: string
  updatedAt?: string
}

export interface APICallRuleInput {
  name: string
  httpsPrefix: string
  authType: string
  credentials: {
    token?: string
    username?: string
    password?: string
    secret?: string
  }
}

export interface DeliveryFileEntry {
  key: string
  folder: boolean
  modified?: string
  size: number
  sha256?: string
}

export interface DeliveryFilesView {
  mode: 'native' | 'external' | 'unavailable' | string
  source: string
  canWrite: boolean
  prefix?: string
  entries?: DeliveryFileEntry[]
  page?: number
  hasMore?: boolean
  maxBytes?: number
}

/** 平台用户账号（internal/iam/native_accounts.go）。 */
export interface AdminAccount {
  id: string
  username: string
  name: string
  isAdmin: boolean
  status: 'active' | 'pending' | 'disabled' | string
  credentialType: string
  email?: string
  /** 还在用临时密码或密码已过期（docs/design/页面设计.md 7.17“须改密”） */
  mustChangePassword?: boolean
  /** 临时密码的到期时间；改掉临时密码后没有 */
  tempPasswordExpiresAt?: string
  lockedUntil?: string
  lastLoginAt?: string
  createdAt?: string
}

/** 新建用户和重设密码的结果：平台生成的临时密码只在这一次返回（DESIGN.md 5.21、7.17）。 */
export interface AccountCredentialResult {
  account: AdminAccount
  temporaryPassword: string
  expiresAt: string
}

export interface AdminSessionView {
  id: string
  createdAt: string
  lastSeenAt: string
  expiresAt: string
  ipAddress: string
  userAgent: string
  current: boolean
}

export interface AdminTokenView {
  id: string
  name: string
  ownerType: string
  ownerId: string
  tokenPrefix: string
  scopeEnvs: string[]
  scopePermissions: string[]
  expiresAt: string
  lastUsedAt?: string | null
  lastUsedIp?: string
  revokedAt?: string | null
  revokedBy?: string
  createdBy?: string
  createdAt: string
}

export interface SystemMenuSetting {
  key: string
  parentKey?: string
  defaultName: string
  displayName: string
  scope: 'environment' | 'platform' | string
  path: string
  enabled: boolean
  showOrder: number
}

export interface IntegrationStatusOverview {
  schemaVersion: number
  integrations: Record<
    string,
    {
      key: string
      name: string
      category: string
      configured: boolean
      enabled: boolean
      status: string
      statusLabel: string
      hasCredentials?: boolean
      lastTestStatus?: string
      lastTestMessage?: string
      lastTestedAt?: string | null
    }
  >
  outboundSecurity: {
    strictMode: boolean
    allowlist: string[]
    metadataBlocked: boolean
  }
  securityPosture: {
    sshPasswordExecDisabled: boolean
    operationLogParamsRedacted: boolean
    operationLogAESGCMEnabled: boolean
  }
}

export interface SecuritySettings {
  outboundStrict: boolean
  outboundAllowlist: string[]
  sensitiveWords: string[]
  auditRetentionDays: number
  updatedBy?: string
  updatedAt?: string | null
}

export interface SaltSettings {
  errorKeywords: string[]
  updatedBy?: string
  updatedAt?: string | null
}

export interface RuntimeSettings {
  externalUrl: string
  parameterArchiveMonths: number
  manualUpload: boolean
  maintenanceTimezone: string
  operationLogDays: number
  updatedBy?: string
  updatedAt?: string | null
}

export interface RetentionPolicy {
  auditRetentionDays: number
  executionLogDays: number
  gatewayCallDays: number
  checkRunDays: number
  webhookDeliveryDays: number
  inventorySnapshotDays: number
  manualUploadTimeoutHours: number
  notificationDays: number
  updatedBy?: string
  updatedAt?: string | null
}

export interface AuthPolicySettings {
  enforceAdminMfa: boolean
  passwordExpiryDays: number
  passwordNoticeDays: number
  maxConcurrentSessions: number
  idleTimeoutMinutes: number
  absoluteTimeoutHours: number
}

export interface UpstreamDefaultItem {
  alias: string
  name?: string
  baseUrl: string
  timeoutMs?: number
  healthCheckPath?: string
  description?: string
  enabled: boolean
}

export interface SSOProviderView {
  id: string
  kind: 'oidc' | 'ldap' | string
  name: string
  enabled: boolean
  autoProvision: boolean
  config: Record<string, unknown>
  hasSecret: boolean
  groupMapping: Record<string, string>
  updatedAt?: string | null
}

// E06 metadata is absent on older /system/upgrades responses. Never infer permission from a partially updated response.
type UpgradeVersionSource = 'release' | 'installation' | 'runtime' | 'unrecorded'

interface UpgradeMetadata {
  canceled?: boolean
  recordKind?: 'installation' | 'upgrade'
  eventType?: 'first_install' | 'install' | 'upgrade' | 'rollback'
  productVersion?: string
  versionRecorded?: boolean
  versionSource?: UpgradeVersionSource
  buildVersion?: string
  canConfirm?: boolean
  canClear?: boolean
}

export interface UpgradeHistoryItem extends UpgradeMetadata {
  canCancel?: boolean
  canRetry?: boolean
  id: string
  version: string
  status: string
  stage: string
  schemaVersion: number
  binaryDigest: string
  message: string
  createdAt?: string
  finishedAt?: string
}

export interface UpgradeListResponse {
  currentVersion?: string
  currentVersionRecorded?: boolean
  currentVersionSource?: UpgradeVersionSource
  schemaVersion: number
  currentBuild: string
  currentDigest: string
  candidateAvailable: boolean
  candidateVersion: string
  candidateSchemaVersion?: number
  candidateBinaryDigest?: string
  candidateBundleDigest?: string
  candidateETag?: string
  candidateMessage: string
  unresolvedLeftovers: number
  history: UpgradeHistoryItem[]
}

export interface UpgradeDetailResponse {
  info: UpgradeMetadata & {
    binaryDigest?: string
    message?: string
    createdAt?: string
    finishedAt?: string
    id: string
    version: string
    status: string
    executionStatus: string
    stageNum: number
    stageStatus: string
    stage: string
    description?: string
    schemaVersion?: number
    binarySha256?: string
    beginTime?: string
    endTime?: string
  }
  logs: {
    id: number
    stage: string
    status: string
    logText: string
    userid?: string
    createTime?: string
  }[]
}

export interface UpgradeLeftoverItem extends Leftover {
  recordedAt: string
  resolvedAt?: string | null
}

export interface UpgradeLeftoverListResponse {
  items: UpgradeLeftoverItem[]
  nextCursor?: number
  hasMore: boolean
  unresolvedCount: number
  categoryCounts: Record<string, number>
}

export const adminKeys = {
  opLogs: (q: Query) => ['platform', 'audit-logs', q] as const,
  envs: ['platform', 'environments'] as const,
  businessMetrics: ['platform', 'metrics', 'business'] as const,
  scheduler: ['platform', 'scheduler', 'status'] as const,
  permissionCatalog: ['platform', 'permissions'] as const,
  env: (id: string) => ['platform', 'environments', id] as const,
  envMembers: (id: string) => ['platform', 'environments', id, 'members'] as const,
  envSettings: (id: string) => ['platform', 'environments', id, 'settings'] as const,
  envRegistry: (id: string) => ['platform', 'environments', id, 'registry'] as const,
  envIntegration: (id: string, kind: string) =>
    ['platform', 'environments', id, 'integrations', kind] as const,
  envApiCallRules: (id: string) => ['platform', 'environments', id, 'api-call-rules'] as const,
  envFiles: (id: string, prefix: string, page: number) =>
    ['platform', 'environments', id, 'delivery-files', prefix, page] as const,
  accounts: ['platform', 'accounts'] as const,
  accountSessions: (id: string) => ['platform', 'accounts', id, 'sessions'] as const,
  tokens: (ownerId?: string) => ['platform', 'tokens', ownerId ?? 'all'] as const,
  menus: ['platform', 'menus'] as const,
  integrationsStatus: ['platform', 'integrations', 'status'] as const,
  integrationsList: ['platform', 'integrations', 'list'] as const,
  integration: (kind: string) => ['platform', 'integrations', kind] as const,
  settingsAll: ['platform', 'settings', 'all'] as const,
  authSettings: ['platform', 'auth', 'settings'] as const,
  sso: ['platform', 'sso'] as const,
  upgrades: ['platform', 'upgrades'] as const,
  upgradeDetail: (id: string) => ['platform', 'upgrades', id] as const,
  leftovers: (actorId: string) => ['platform', 'upgrade-leftovers', actorId] as const,
}

/**
 * GET /api/v1/system/audit-logs：游标翻页（before = 上一页最后一条的 id）。
 */
export function useOperationLogs(query: Query & { range?: string; from?: string; to?: string }) {
  return useQuery({
    queryKey: adminKeys.opLogs(query),
    queryFn: () => {
      const { range, from, to, ...rest } = query
      return api.get<AuditPage>('/system/audit-logs', {
        query: { limit: 50, ...rest, ...rangeToQuery(range, from, to) },
      })
    },
    placeholderData: keepPreviousData,
  })
}

export function useSystemEnvironments() {
  return useQuery({
    queryKey: adminKeys.envs,
    queryFn: () => api.get<SystemEnvironment[]>('/system/environments'),
    placeholderData: keepPreviousData,
  })
}

export type { BusinessMetricsReport, EnvQueueBreakdown }

/** 各环境运行情况（P6-15）：平台跨环境业务指标，环境列表按环境标识取每行的队列计数。 */
export function usePlatformBusinessMetrics(enabled: boolean) {
  return useQuery({
    queryKey: adminKeys.businessMetrics,
    queryFn: ({ signal }) => api.get<BusinessMetricsReport>('/system/metrics/business', { signal }),
    enabled,
    staleTime: 15_000,
    refetchInterval: 30_000,
  })
}

/** 后台任务（P6-15）：每类调度任务的排队、执行中、待核对和最近失败，30 秒刷新。 */
export function useSchedulerStatus() {
  return useQuery({
    queryKey: adminKeys.scheduler,
    queryFn: ({ signal }) => api.get<StatusReport>('/system/scheduler/status', { signal }),
    staleTime: 15_000,
    refetchInterval: 30_000,
  })
}

/** 级别说明（P6-15）：权限目录，每项带最低成员级别；目录随版本固定，不重复读。 */
export function usePermissionCatalog(enabled: boolean) {
  return useQuery({
    queryKey: adminKeys.permissionCatalog,
    queryFn: ({ signal }) => api.get<PermissionCatalog>('/system/permissions', { signal }),
    enabled,
    staleTime: Infinity,
  })
}

export function useSystemEnvironment(id: string) {
  return useQuery({
    queryKey: adminKeys.env(id),
    queryFn: () => api.get<SystemEnvironment>(`/system/environments/${enc(id)}`),
    enabled: !!id,
  })
}

function memberOptions(signal: AbortSignal, options: { body?: unknown; query?: Query } = {}) {
  return {
    ...options,
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted
    },
  }
}

export function useEnvMembers(id: string, owner: string, allowed: () => boolean) {
  return useQuery({
    queryKey: [...adminKeys.envMembers(id), owner],
    queryFn: async ({ signal }) => {
      if (!allowed()) throw new Error()
      const items = await api.get<EnvironmentMember[]>(
        `/system/environments/${enc(id)}/members`,
        memberOptions(signal),
      )
      if (
        signal.aborted ||
        !allowed() ||
        !Array.isArray(items) ||
        items.some((m) => !m?.id || !m.username) ||
        new Set(items.map((m) => m.id)).size !== items.length
      )
        throw new Error()
      return items
    },
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnMount: 'always',
  })
}

export function useEnvSettings(id: string, scope?: string) {
  const key = adminKeys.envSettings(id)
  return useQuery({
    queryKey: scope ? [...key, scope] : key,
    queryFn: ({ signal }) =>
      api.get<EnvSettingsView>(`/environments/${enc(id)}/settings`, { signal }),
    enabled: !!id,
    ...(scope && { staleTime: 0, gcTime: 0, retry: false, refetchOnMount: 'always' as const }),
  })
}

export function useEnvRegistry(id: string) {
  return useQuery({
    queryKey: adminKeys.envRegistry(id),
    queryFn: () => api.get<RegistrySettingsView>(`/system/environments/${enc(id)}/registry`),
    enabled: !!id,
  })
}

export function useEnvIntegration(id: string, kind: string) {
  return useQuery({
    queryKey: adminKeys.envIntegration(id, kind),
    queryFn: () => api.get<IntegrationView>(`/environments/${enc(id)}/integrations/${enc(kind)}`),
    enabled: !!id && !!kind,
  })
}

export function useEnvApiCallRules(id: string) {
  return useQuery({
    queryKey: adminKeys.envApiCallRules(id),
    queryFn: () => api.get<{ items: APICallRule[] }>(`/environments/${enc(id)}/api-call-rules`),
    enabled: !!id,
    placeholderData: keepPreviousData,
  })
}

export async function readDeliveryFiles(
  id: string,
  prefix: string,
  page: number,
  signal: AbortSignal,
) {
  const data = await api.get<DeliveryFilesView>(`/system/environments/${enc(id)}/delivery-files`, {
    query: { prefix, page },
    expectedStatus: 200,
    signal,
    headers: { 'Cache-Control': 'no-store' },
    get skipAuthRedirect() {
      return signal.aborted
    },
  })
  return directory(data, id, prefix, page)
}

export function useEnvDeliveryFiles(id: string, prefix: string, page: number, scope: string) {
  return useQuery({
    queryKey: [...adminKeys.envFiles(id, prefix, page), scope],
    queryFn: ({ signal }) => readDeliveryFiles(id, prefix, page, signal),
    enabled: !!id && !!scope,
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
}

export function useAdminAccounts(enabled = true) {
  return useQuery({
    queryKey: adminKeys.accounts,
    queryFn: () => api.get<AdminAccount[]>('/accounts'),
    enabled,
    placeholderData: keepPreviousData,
  })
}

export function useAccountSessions(id: string) {
  return useQuery({
    queryKey: adminKeys.accountSessions(id),
    queryFn: () => api.get<{ items: AdminSessionView[] }>(`/accounts/${enc(id)}/sessions`),
    enabled: !!id,
  })
}

export function useAdminTokens(ownerId?: string) {
  return useQuery({
    queryKey: adminKeys.tokens(ownerId),
    queryFn: ({ signal }) =>
      api.get<{ items: AdminTokenView[] }>('/system/tokens', {
        query: ownerId ? { ownerId } : undefined,
        signal,
      }),
    // 治理页与用户详情都能吊销。切换所有者或重开时不能保留上次的行和操作。
    staleTime: 0,
    gcTime: 0,
  })
}

export function useSystemMenus() {
  return useQuery({
    queryKey: adminKeys.menus,
    queryFn: () => api.get<{ items: SystemMenuSetting[] }>('/system/menus'),
  })
}

export function useIntegrationsStatus() {
  return useQuery({
    queryKey: adminKeys.integrationsStatus,
    queryFn: () => api.get<IntegrationStatusOverview>('/system/integrations/status'),
  })
}

export function usePlatformIntegrations() {
  return useQuery({
    queryKey: adminKeys.integrationsList,
    queryFn: () => api.get<{ scope: string; items: IntegrationView[] }>('/system/integrations'),
  })
}

export interface SiteSettings {
  name: string
  timezone: string
  configured: boolean
  updatedBy?: string
  updatedAt?: string
}

export function useSystemSettingsAll() {
  return useQuery({
    queryKey: adminKeys.settingsAll,
    queryFn: () =>
      api.get<{
        site?: SiteSettings
        security: SecuritySettings
        salt: SaltSettings
        runtime: RuntimeSettings
        retention: RetentionPolicy
      }>('/system/settings'),
  })
}

export function useAuthPolicySettings(enabled = true) {
  return useQuery({
    queryKey: adminKeys.authSettings,
    queryFn: () => api.get<AuthPolicySettings>('/system/auth/settings'),
    enabled,
  })
}

export function useSSOProviders(enabled = true) {
  return useQuery({
    queryKey: adminKeys.sso,
    queryFn: () => api.get<{ items: SSOProviderView[] }>('/system/sso'),
    enabled,
  })
}

export function usePlatformUpgrades() {
  return useQuery({
    queryKey: adminKeys.upgrades,
    queryFn: () => api.get<UpgradeListResponse>('/system/upgrades'),
  })
}

export function useUpgradeDetail(id: string | null) {
  return useQuery({
    queryKey: adminKeys.upgradeDetail(id ?? ''),
    queryFn: () => api.get<UpgradeDetailResponse>(`/system/upgrades/${enc(id ?? '')}`),
    enabled: !!id,
  })
}

export function useUpgradeLeftovers(
  actorId: string,
  includeResolved: boolean,
  category?: string,
  before?: number,
) {
  return useQuery({
    queryKey: [...adminKeys.leftovers(actorId), includeResolved, category, before],
    queryFn: ({ signal }) =>
      api.get<UpgradeLeftoverListResponse>('/system/upgrade-leftovers', {
        query: { includeResolved: String(includeResolved), limit: 10, category, before },
        signal,
      }),
    retry: false,
  })
}

export const deliveryFileDownloadUrl = (envId: string, key: string) =>
  apiUrl(`/system/environments/${enc(envId)}/delivery-files/content`, { key })

const integrationOptions = (signal?: AbortSignal) =>
  signal ? { signal, expectedStatus: 200, skipAuthRedirect: true } : undefined

export const adminApi = {
  createEnvironment: (body: SystemEnvironmentInput) =>
    api.post<SystemEnvironment>('/system/environments', body),
  updateEnvironment: (id: string, body: SystemEnvironmentInput) =>
    api.patch<SystemEnvironment>(`/system/environments/${enc(id)}`, body),
  /** 删除环境（P6-15，标记删除）：带修订号，别人刚改过时返回 409。 */
  deleteEnvironment: (env: Pick<SystemEnvironment, 'id' | 'revision'>) =>
    api.delete<{ deleted: boolean; id: string }>(`/system/environments/${enc(env.id)}`, {
      query: { revision: env.revision },
    }),
  lookupEnvMember: (envId: string, username: string, signal: AbortSignal) =>
    api.get<EnvironmentMember>(
      `/system/environments/${enc(envId)}/members/lookup`,
      memberOptions(signal, { query: { username } }),
    ),
  setEnvMember: (envId: string, userId: string, role: string, signal: AbortSignal) => {
    const normalized = normalizeEnvRole(role)
    return request<EnvironmentMember>(
      'PUT',
      `/system/environments/${enc(envId)}/members/${enc(userId)}`,
      memberOptions(signal, { body: { role: normalized, level: envRoleToLevel(normalized) } }),
    )
  },
  removeEnvMember: (envId: string, userId: string, signal: AbortSignal) =>
    api.delete<{ ok: boolean }>(
      `/system/environments/${enc(envId)}/members/${enc(userId)}`,
      memberOptions(signal),
    ),
  settingsCommand: (
    envId: string,
    body: {
      action: 'environment' | 'app'
      slug: string
      name: string
      description?: string
      archived?: boolean
      protected?: boolean
      revision: number
    },
  ) =>
    api.post<{ id: string }>(`/environments/${enc(envId)}/settings/commands`, body, {
      idempotent: true,
    }),
  saveEnvRegistry: (envId: string, body: RegistrySettingsInput) =>
    api.put<RegistrySettingsView>(`/system/environments/${enc(envId)}/registry`, body),
  saveEnvIntegration: (
    envId: string,
    kind: string,
    body: {
      enabled: boolean
      config: Record<string, unknown>
      credentials?: Record<string, unknown>
    },
    signal?: AbortSignal,
  ) =>
    api.put<IntegrationView>(
      `/environments/${enc(envId)}/integrations/${enc(kind)}`,
      body,
      integrationOptions(signal),
    ),
  deleteEnvIntegration: (envId: string, kind: string, signal?: AbortSignal) =>
    api.delete<{ deleted: boolean; scope: string; kind: string }>(
      `/environments/${enc(envId)}/integrations/${enc(kind)}`,
      integrationOptions(signal),
    ),
  testEnvIntegration: (envId: string, kind: string, signal?: AbortSignal) =>
    api.post<IntegrationTestResult>(
      `/environments/${enc(envId)}/integrations/${enc(kind)}/test`,
      {},
      integrationOptions(signal),
    ),
  createApiCallRule: (envId: string, body: APICallRuleInput) =>
    api.post<APICallRule>(`/environments/${enc(envId)}/api-call-rules`, body),
  updateApiCallRule: (envId: string, ruleId: string, body: APICallRuleInput) =>
    api.put<APICallRule>(`/environments/${enc(envId)}/api-call-rules/${enc(ruleId)}`, body),
  deleteApiCallRule: (envId: string, ruleId: string) =>
    api.delete<unknown>(`/environments/${enc(envId)}/api-call-rules/${enc(ruleId)}`),
  uploadDeliveryFile: (envId: string, key: string, file: File, signal: AbortSignal) =>
    api.put<void>(`/system/environments/${enc(envId)}/delivery-files/content`, file, {
      query: { key },
      signal,
      expectedStatus: 204,
      get skipAuthRedirect() {
        return signal.aborted
      },
      ifNoneMatch: '*',
      headers: { 'X-File-Size': String(file.size) },
    }),
  replaceDeliveryFile: (
    envId: string,
    key: string,
    sha256: string,
    file: File,
    signal: AbortSignal,
  ) =>
    api.put<void>(`/system/environments/${enc(envId)}/delivery-files/content`, file, {
      query: { key },
      signal,
      expectedStatus: 204,
      get skipAuthRedirect() {
        return signal.aborted
      },
      ifMatch: `"${sha256}"`,
      headers: { 'X-File-Size': String(file.size) },
    }),
  deleteDeliveryFile: (envId: string, key: string, sha256: string, signal: AbortSignal) =>
    api.delete<void>(`/system/environments/${enc(envId)}/delivery-files/content`, {
      query: { key },
      signal,
      expectedStatus: 204,
      get skipAuthRedirect() {
        return signal.aborted
      },
      ifMatch: `"${sha256}"`,
    }),
  createAccount: (body: { username: string; name: string; email?: string; isAdmin: boolean }) =>
    api.post<AccountCredentialResult>('/accounts', body),
  updateAccount: (id: string, body: { name?: string; isAdmin?: boolean; enabled?: boolean }) =>
    api.patch<AdminAccount>(`/accounts/${enc(id)}`, body),
  resetAccountCredential: (id: string) =>
    api.post<AccountCredentialResult>(`/accounts/${enc(id)}/credential`, {}),
  unlockAccount: (id: string) => api.post<{ unlocked: boolean }>(`/accounts/${enc(id)}/unlock`, {}),
  revokeAllSessions: (id: string) => api.delete<unknown>(`/accounts/${enc(id)}/sessions`),
  revokeSession: (id: string, sessionId: string) =>
    api.delete<unknown>(`/accounts/${enc(id)}/sessions/${enc(sessionId)}`),
  resetAccountMfa: (id: string) => api.post<unknown>(`/accounts/${enc(id)}/mfa/reset`, {}),
  revokeToken: (tokenId: string) => api.delete<unknown>(`/system/tokens/${enc(tokenId)}`),
  saveSystemMenus: (
    items: { key: string; displayName: string; enabled: boolean; showOrder: number }[],
  ) => api.put<{ items: SystemMenuSetting[] }>('/system/menus', { items }),
  savePlatformIntegration: (
    kind: string,
    body: {
      enabled: boolean
      config: Record<string, unknown>
      credentials?: Record<string, unknown>
    },
  ) => api.put<IntegrationView>(`/system/integrations/${enc(kind)}`, body),
  deletePlatformIntegration: (kind: string) =>
    api.delete<unknown>(`/system/integrations/${enc(kind)}`),
  testPlatformIntegration: (kind: string) =>
    api.post<IntegrationTestResult>(`/system/integrations/${enc(kind)}/test`, {}),
  saveSiteSettings: (body: { name: string; timezone: string }) =>
    api.put<SiteSettings>('/system/settings/site', body),
  saveSecuritySettings: (body: {
    outboundStrict: boolean
    outboundAllowlist: string[]
    sensitiveWords: string[]
    auditRetentionDays: number
  }) => api.put<SecuritySettings>('/system/settings/security', body),
  saveSaltSettings: (body: { errorKeywords: string[] }) =>
    api.put<SaltSettings>('/system/settings/salt', body),
  saveRuntimeSettings: (body: {
    externalUrl: string
    parameterArchiveMonths: number
    manualUpload: boolean
    maintenanceTimezone: string
    operationLogDays: number
  }) => api.put<RuntimeSettings>('/system/settings/runtime', body),
  saveRetentionPolicy: (body: Partial<RetentionPolicy>) =>
    api.put<RetentionPolicy>('/system/settings/retention', body),
  saveAuthPolicy: (body: AuthPolicySettings) =>
    api.put<AuthPolicySettings>('/system/auth/settings', body),
  saveSSOProvider: (
    kind: 'oidc' | 'ldap',
    body: {
      name: string
      enabled: boolean
      autoProvision: boolean
      config: Record<string, unknown>
      secret?: string
      groupMapping: Record<string, string>
    },
  ) => api.put<SSOProviderView>(`/system/sso/${enc(kind)}`, body),
  startUpgrade: (ifMatch?: string, retryId?: string) =>
    api.post<{ id: string; version: string; status: string; stage: string }>(
      retryId ? `/system/upgrades/${enc(retryId)}/actions/retry` : '/system/upgrades/actions/start',
      {},
      { ifMatch, idempotent: true },
    ),
  cancelUpgrade: (id: string) =>
    api.post<{ id: string; stage: string; status: string }>(
      `/system/upgrades/${enc(id)}/actions/cancel`,
      {},
      {
        idempotent: true,
      },
    ),
  confirmUpgrade: (id: string) =>
    api.post<{ id: string; stage: string; status: string }>(
      `/system/upgrades/${enc(id)}/actions/confirm`,
      {},
      {
        idempotent: true,
      },
    ),
  clearUpgrade: (id: string) => api.delete<unknown>(`/system/upgrades/${enc(id)}`),
  resolveLeftover: (id: number, note: string) =>
    api.post<UpgradeLeftoverItem>(
      `/system/upgrade-leftovers/${id}/resolve`,
      { note },
      { idempotent: true },
    ),
}
