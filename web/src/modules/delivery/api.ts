// 交付管理接口与 React Query 封装（全部直连后端 /api/v1，不编造路径）。
import type {
  AccountCandidateListResponse,
  ImportRequest,
  LiveWorkloadSpec,
  OverviewAttention,
  RegisterVersionScriptsRequest,
  ParamSuggestion,
} from '@/api/schema'
import { useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { useProjectIndex } from '@/lib/overview/projects'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import {
  access,
  checkedPage,
  checkedReport,
  type Access,
  type Filters,
  type NamedEnvironment,
  type Page,
} from './ledger/model'
import M from './ledger/messages.json'
import { msg } from '@/i18n'
import { api, apiUrl, enc, itemsOf } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { envApi } from '@/lib/env'
import R from './registrationMessages.json'
import type { RawStepNode } from './util'

export const deliveryKeys = {
  scenarios: (env: string) => [env, 'delivery', 'scenarios'] as const,
  projects: (env: string) => [env, 'delivery', 'projects'] as const,
  project: (env: string, id: string) => [env, 'delivery', 'project', id] as const,
  plan: (env: string, id: string) => [env, 'delivery', 'plan', id] as const,
  report: (env: string, id: string) => [env, 'delivery', 'report', id] as const,
  envLedger: (env: string) => [env, 'delivery', 'ledger'] as const,
  platformLedger: () => ['platform', 'delivery', 'ledger'] as const,
  envVersions: (env: string) => [env, 'delivery', 'versions'] as const,
  version: (id: string) => ['platform', 'delivery', 'version', id] as const,
  versionScripts: (env: string, id: string) => [env, 'delivery', 'version-scripts', id] as const,
  versionDiff: (fromId: string, toId: string) =>
    ['platform', 'delivery', 'version-diff', fromId, toId] as const,
  sitePlan: (env: string, product: string, versionId: string) =>
    [env, 'delivery', 'site-plan', product, versionId] as const,
  certs: (env: string) => [env, 'delivery', 'certs'] as const,
  globalParams: (env: string) => [env, 'delivery', 'global-params'] as const,
  serviceParams: (env: string) => [env, 'delivery', 'service-params'] as const,
  specParams: (env: string) => [env, 'delivery', 'spec-params'] as const,
  paramHistory: (env: string, category: string, q: string) =>
    [env, 'delivery', 'param-history', category, q] as const,
  prechecks: (env: string, projectId: string) => [env, 'delivery', 'precheck', projectId] as const,
  precheck: (env: string, projectId: string, versionId: string) =>
    [...deliveryKeys.prechecks(env, projectId), versionId] as const,
  inventory: (env: string, product: string, serviceName: string) =>
    [env, 'delivery', 'inventory', product, serviceName] as const,
  runningSpecs: (env: string, product: string) =>
    [env, 'delivery', 'running-specs', product] as const,
  rulesets: (env: string) => [env, 'delivery', 'rulesets'] as const,
  rules: (env: string, rulesetId: string) => [env, 'delivery', 'rules', rulesetId] as const,
  dynamicGroups: (env: string) => [env, 'assets', 'groups'] as const,
}

// ───────────── 场景与交付工程 ─────────────

export interface ScenarioDef {
  code: string
  label: string
  description: string
  stageCount: number
  /** 一级阶段；子步骤在 children 里 */
  steps?: { key: string; label: string; children?: { key: string }[] }[]
}

export interface ProjectSummary {
  totalItems: number
  executableItems: number
  skippedItems: number
  succeededItems: number
  failedItems: number
  runningItems: number
  unconfirmedItems: number
  waivedItems: number
  checksPassed: number
  checksFailed: number
  checksPending: number
  checksUnconfigured: number
  canAccept: boolean
  acceptBlocker?: string
}

export interface PlanItemAttempt {
  attemptNo: number
  status: string
  externalRef?: string
  message?: string
  startedAt: string
  finishedAt?: string | null
}

export interface PlanItem {
  id: string
  projectId: string
  envId: string
  seq: number
  serviceName: string
  targetKey: string
  targetKind: string
  action: string
  reinstall?: boolean
  diffCategories?: string[]
  fromVersion?: string
  toVersion?: string
  toVersionId?: string
  tier: string
  dependsOn?: string[]
  deployMode: string
  templateRef?: string
  templateVersion?: string
  renderDigest?: string
  scriptName?: string
  artifactRef?: string
  artifactDigest?: string
  replicas: number
  spec?: Record<string, string>
  executionStatus: string
  checkStatus: string
  /** D-11：这一行不能执行的原因；修好后重新规划或跳过这一行才能启动。 */
  planIssue?: string
  checkDetails?: unknown
  executionId?: string
  attemptCount: number
  waived: boolean
  waiveReason?: string
  waivedBy?: string
  waivedAt?: string | null
  lastError?: string
  durationMs: number
  startedAt?: string | null
  finishedAt?: string | null
  reason?: string
  attempts?: PlanItemAttempt[]
}

export interface StepWaiver {
  id: string
  stepKey: string
  planItemId?: string
  reason: string
  actorId: string
  actorName?: string
  createdAt: string
}

export interface ServiceRolloutSummary {
  serviceName: string
  tier: string
  instanceCount: number
  batchSize: number
  maxConcurrency: number
  failureTolerancePercent: number
  summary: string
}

export interface DeliveryProject {
  id: string
  envId: string
  name: string
  product: string
  scenario: string
  scenarioLabel: string
  stageCount: number
  targetVersionId: string
  targetVersion: string
  status: string
  currentStep: string
  selectedServices?: string[]
  forceReinstallServices?: string[]
  planDigest?: string
  planFrozen: boolean
  precheckRunId?: string
  executionRunId?: string
  paramSnapshotId?: string
  description?: string
  readOnly: boolean
  createdBy: string
  createdAt: string
  updatedAt: string
  finishedAt?: string | null
  stepTree?: RawStepNode[]
  planItems?: PlanItem[]
  waivers?: StepWaiver[]
  allowedActions?: string[]
  acceptanceReportId?: string
  suggestedTimeoutSeconds?: number
  rolloutPolicies?: ServiceRolloutSummary[]
  skippedRollbackDatabases?: string[]
  reinstallItems?: string[]
  affectedDownstreamServices?: string[]
  warnings?: string[]
  summary?: ProjectSummary
}

export interface DeliveryPlan {
  projectId: string
  envId: string
  product: string
  scenario: string
  targetVersionId: string
  targetVersion: string
  planDigest: string
  frozen: boolean
  executableCount: number
  skippedCount: number
  suggestedTimeoutSeconds?: number
  rolloutPolicies?: ServiceRolloutSummary[]
  skippedRollbackDatabases?: string[]
  reinstallItems?: string[]
  warnings?: string[]
  items: PlanItem[]
}

export interface ReportArtifact {
  serviceName: string
  name: string
  version: string
  sha256: string
  size: number
}

export interface AcceptanceReport {
  id: string
  projectId: string
  envId: string
  product: string
  scenario: string
  versionId: string
  version?: string
  snapshot?: {
    projectName?: string
    scenarioLabel?: string
    version?: string
    manifestDigest?: string
    planDigest?: string
    items?: PlanItem[]
    waivers?: StepWaiver[]
    artifacts?: ReportArtifact[]
    rollbackVersions?: { versionId: string; version: string }[]
  }
  manifestDigest: string
  planDigest: string
  reportDigest: string
  executor: string
  acceptedBy: string
  acceptedAt: string
  signedBy?: string
  signedAt?: string | null
  signoffNote?: string
}

export interface LedgerEntry {
  id: string
  envId: string
  projectId: string
  projectName: string
  product: string
  version: string
  scenario: string
  status: string
  planDigest?: string
  reportDigest?: string
  acceptedBy?: string
  acceptedAt?: string | null
  signedBy?: string
  signedAt?: string | null
}

export const useScenarios = (env: string) =>
  useQuery({
    queryKey: deliveryKeys.scenarios(env),
    queryFn: () => api.get<{ items: ScenarioDef[] }>(envApi(env, '/delivery/scenarios')),
    select: (d) => itemsOf(d),
    staleTime: 60_000,
  })

export const useProjects = (env: string) =>
  useProjectIndex<DeliveryProject>(env, deliveryKeys.projects(env))

export const useProject = (env: string, id: string | undefined, item?: string) =>
  useQuery({
    queryKey:
      item === undefined
        ? deliveryKeys.project(env, id ?? '')
        : [...deliveryKeys.project(env, id ?? ''), 'attention', item],
    ...(item !== undefined && { gcTime: 0, staleTime: 0, refetchOnMount: 'always' as const }),
    queryFn: async ({ signal }) => {
      const project = await api.get<DeliveryProject>(
        envApi(env, `/delivery/projects/${enc(id ?? '')}`),
        { signal },
      )
      if (project.envId !== env || project.id !== id)
        throw new Error(msg.delivery.detail.wrongProject)
      return project
    },
    enabled: !!id,
  })

// 工程详情没有现网台账的确认资格。按同一环境的可处理集合复核旧链接，不能只看行状态。
export function useRemovalEligibility(env: string, projectId: string, row?: PlanItem) {
  return useQuery({
    queryKey: [
      ...deliveryKeys.project(env, projectId),
      'removal',
      row?.id,
      row?.serviceName,
      row?.targetKey,
    ],
    enabled: !!row,
    gcTime: 0,
    staleTime: 0,
    retry: false,
    queryFn: async ({ signal }) => {
      if (!row) return false
      const seen = new Set<string>()
      let cursor = ''
      do {
        if (seen.has(cursor)) throw new Error(msg.delivery.run.itemCheckError)
        seen.add(cursor)
        const page = await api.get<OverviewAttention>(envApi(env, '/overview/attention'), {
          signal,
          query: { limit: 200, cursor },
        })
        if (page.envId !== env) return false
        if (
          page.items.some(
            (t) =>
              t.type === 'manual_removal' &&
              t.step === 'deploy_run' &&
              t.projectId === projectId &&
              t.planItemId === row.id &&
              t.serviceName === row.serviceName &&
              t.targetKey === row.targetKey,
          )
        )
          return true
        cursor = page.nextCursor
      } while (cursor)
      return false
    },
  })
}

export const createProject = (
  env: string,
  body: {
    name: string
    product: string
    scenario: string
    targetVersionId?: string
    description?: string
    selectedServices?: string[]
  },
) => api.post<DeliveryProject>(envApi(env, '/delivery/projects'), body, { idempotent: true })

export const updateProjectConfig = (
  env: string,
  id: string,
  body: { selectedServices?: string[]; forceReinstallServices?: string[] },
) => api.patch<DeliveryProject>(envApi(env, `/delivery/projects/${enc(id)}`), body)

export const generateProjectPlan = (env: string, id: string, forceReinstall?: string[]) =>
  api.post<DeliveryPlan>(
    envApi(env, `/delivery/projects/${enc(id)}/plan`),
    { forceReinstall },
    { idempotent: true },
  )

export const executeProjectAction = (
  env: string,
  id: string,
  action: string,
  body: {
    planItemId?: string
    stepKey?: string
    reason?: string
    useLatestParams?: boolean
    confirmEnvironment?: string
    overallTimeoutSeconds?: number
    batchSize?: number
    maxConcurrency?: number
    failureTolerancePercent?: number
  } = {},
) =>
  api.post<DeliveryProject | AcceptanceReport>(
    envApi(env, `/delivery/projects/${enc(id)}/actions/${enc(action)}`),
    body,
    { idempotent: true },
  )

async function readReport(env: string, project: string, signal: AbortSignal) {
  const report = await api.get<AcceptanceReport>(
    envApi(env, '/delivery/projects/' + enc(project) + '/acceptance-report'),
    { signal },
  )
  if (report.envId !== env || report.projectId !== project)
    throw new Error(msg.delivery.detail.wrongProject)
  return report
}

export const useAcceptanceReport = (env: string, id: string | undefined, enabled: boolean) =>
  useQuery({
    queryKey: deliveryKeys.report(env, id ?? ''),
    queryFn: ({ signal }) => readReport(env, id ?? '', signal),
    enabled: enabled && !!id,
    retry: false,
  })

export const acceptanceReportUrl = (env: string, id: string, format: 'json' | 'xlsx' | 'pdf') =>
  apiUrl(envApi(env, `/delivery/projects/${enc(id)}/acceptance-report`), { format })

export const signoffAcceptanceReport = (
  env: string,
  id: string,
  body: { signedBy: string; note?: string },
) =>
  api.post<AcceptanceReport>(
    envApi(env, `/delivery/projects/${enc(id)}/acceptance-report/signoff`),
    body,
    { idempotent: true },
  )

function currentLedger(client: QueryClient, session: Access, all: boolean) {
  const me = client.getQueryState<Me>(authKeys.me)
  const nav = client.getQueryState<Navigation>(authKeys.navigation(session.env))
  const latest = access(session.env, me?.data, nav?.data)
  return !me?.error && !nav?.error && latest?.key === session.key && (!all || latest.platform)
}

// 台账和工程工作台不共用报告缓存。切换范围、主体或权限后，旧请求不能再提供数据。
const fresh = { gcTime: 0, staleTime: 0, retry: false, refetchOnMount: 'always' } as const
export function useLedger(session: Access, filters: Filters, cursors: string[]) {
  const client = useQueryClient()
  const { env, key } = session
  const { all, q, scenario } = filters
  const cursor = cursors.at(-1)
  const prefix = all ? deliveryKeys.platformLedger() : deliveryKeys.envLedger(env)
  return useQuery({
    ...fresh,
    queryKey: [...prefix, key, filters, cursor],
    enabled: !all || session.platform,
    queryFn: async ({ signal }) => {
      if (!currentLedger(client, session, all)) throw new Error(M.access)
      const path = all ? '/system/delivery/ledger' : envApi(env, '/delivery/ledger')
      const data = await api.get<Page>(path, {
        signal,
        query: { limit: 20, q: q.trim() || undefined, scenario: scenario || undefined, cursor },
      })
      if (signal.aborted || !currentLedger(client, session, all)) throw new Error(M.access)
      return checkedPage(data, env, all, cursors)
    },
  })
}

export function useLedgerReport(session: Access, all: boolean, row: LedgerEntry) {
  const client = useQueryClient()
  const { envId, projectId, id } = row
  return useQuery({
    ...fresh,
    queryKey: [
      ...deliveryKeys.report(envId, projectId),
      'ledger',
      session.key,
      all,
      id,
      row.reportDigest,
    ],
    queryFn: async ({ signal }) => {
      if ((!all && envId !== session.env) || !currentLedger(client, session, all))
        throw new Error(M.access)
      // 目标环境的原报告 GET 逐次核 delivery.project:read，不复用来源环境的读权。
      const report = await readReport(envId, projectId, signal)
      if (signal.aborted || !currentLedger(client, session, all)) throw new Error(M.access)
      return checkedReport(row, report)
    },
  })
}

/** 仅在平台台账视图、已核实 system.environment:read 且当前页出现非成员环境时读取平台环境名，撤权即丢弃。 */
export function useLedgerSystemEnvironments(session: Access, enabled: boolean) {
  const client = useQueryClient()
  const allow = enabled && session.platform
  return useQuery({
    ...fresh,
    queryKey: [...deliveryKeys.platformLedger(), 'envs', session.key],
    enabled: allow,
    queryFn: async ({ signal }) => {
      if (!currentLedger(client, session, true)) return []
      const data = await api.get<NamedEnvironment[]>('/system/environments', {
        signal,
        skipAuthRedirect: true,
      })
      if (signal.aborted || !currentLedger(client, session, true) || !Array.isArray(data)) return []
      return data
    },
  })
}

// ───────────── 产品版本库 ─────────────

export interface ParamDefinition {
  key: string
  scope: 'environment' | 'service' | string
  service?: string
  type: string
  required: boolean
  defaultValue?: string
  sensitive?: boolean
  description?: string
}

export interface CheckSpec {
  name: string
  kind: string
  execution: string
  target: string
  expectedCode?: number
  expectedContent?: string
  timeoutSeconds?: number
  retries?: number
  intervalSeconds?: number
  startupWaitSeconds?: number
}

export interface ScriptEntry {
  name: string
  service: string
  type: string
  path: string
  sha256: string
}

export interface ArtifactEntry {
  id: string
  type: string
  name: string
  service_name: string
  version: string
  path: string
  checksum_sha256: string
  size?: number
  transferred?: boolean
}

export interface ServiceSpec {
  name: string
  app: string
  tier: string
  dependsOn?: string[]
  deployMode: string
  templateRef: string
  artifactRefs?: string[]
  defaultReplicas: number
  defaultSpec?: Record<string, string>
  deployTimeoutSeconds: number
  failurePolicy?: { onFailure?: string; retryCount?: number }
  checks?: CheckSpec[]
}

export interface VersionFile {
  id: string
  versionId?: string
  serviceName: string
  kind: 'sql' | 'sql_rollback' | 'container_manifest' | string
  relPath: string
  sha256: string
  sizeBytes?: number
}

export interface ProductVersion {
  id: string
  product: string
  name: string
  version: string
  formatVersion: number
  scope: 'platform' | 'env_local' | string
  envId?: string
  description?: string
  manifestSha256: string
  upgradeFrom?: string[]
  signedVerified: boolean
  signatureAlgorithm?: string
  createdBy: string
  createdAt: string
  /** 停用的版本不出现在新建交付工程里，已有工程不受影响。 */
  disabledAt?: string
  disabledBy?: string
  services?: ServiceSpec[]
  parameters?: ParamDefinition[]
  scripts?: ScriptEntry[]
  artifacts?: ArtifactEntry[]
  files?: VersionFile[]
  notice?: string
}

export interface ProductVersionListItem extends ProductVersion {
  /** 当前列表必返，兼容旧版省略计数的响应。 */
  serviceCount?: number
}

export interface VersionScriptStatus {
  opsScriptName?: string
  opsScriptId?: string
  executeUser?: string
  executeUserSource?: string
  scriptName: string
  service: string
  type: string
  sha256: string
  status: string
  reusedExisting: boolean
  changedFromPrev: boolean
}

export interface VersionScriptsView {
  versionId: string
  product: string
  version: string
  allApproved: boolean
  approvedCount: number
  reusedCount: number
  pendingCount: number
  rejectedCount: number
  items: VersionScriptStatus[]
}

export interface VersionDiff {
  fromVersionId: string
  fromVersion: string
  toVersionId: string
  toVersion: string
  services: {
    serviceName: string
    action: string
    categories?: string[]
    changes?: { category: string; fromDigest?: string; toDigest?: string; detail?: string }[]
    reasons?: string[]
    fromTemplateRef?: string
    toTemplateRef?: string
  }[]
  artifacts: { key: string; service?: string; action: string; detail?: string }[]
  scripts: { key: string; service?: string; action: string; detail?: string }[]
  parameters: { key: string; service?: string; action: string; detail?: string }[]
}

export const useEnvVersions = (env: string) =>
  useQuery({
    queryKey: deliveryKeys.envVersions(env),
    queryFn: () =>
      api.get<{ items: ProductVersionListItem[] | null; total: number }>(
        envApi(env, '/product-versions'),
        { query: { limit: 200 } },
      ),
    select: (d) => itemsOf(d),
  })

export const useProductVersion = (id: string | undefined) =>
  useQuery({
    queryKey: deliveryKeys.version(id ?? ''),
    queryFn: () => api.get<ProductVersion>(`/system/product-versions/${enc(id ?? '')}`),
    enabled: !!id,
  })

export const readRegistrationAccounts = (
  env: string,
  q: string,
  cursor: string,
  signal: AbortSignal,
) =>
  api.get<AccountCandidateListResponse>(envApi(env, '/ops/accounts/candidates'), {
    query: { q, cursor, limit: 20 },
    signal,
  })

export const setVersionDisabled = (id: string, disabled: boolean) =>
  api.put<ProductVersionListItem>(`/system/product-versions/${enc(id)}/disabled`, { disabled })

export const importPlatformVersion = (body: ImportRequest) =>
  api.post<ProductVersion>('/system/product-versions/import', body, { idempotent: true })

export const useVersionScripts = (env: string, versionId: string | undefined, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.versionScripts(env, versionId ?? ''),
    queryFn: async ({ signal }) => {
      const view = await api.get<VersionScriptsView>(
        envApi(env, `/product-versions/${enc(versionId ?? '')}/scripts`),
        { signal },
      )
      if (view.versionId !== versionId || !Array.isArray(view.items)) throw new Error(R.mismatch)
      return view
    },
    enabled: enabled && !!env && !!versionId,
    staleTime: 0,
    retry: false,
  })

export const registerVersionScripts = (
  env: string,
  versionId: string,
  body: Pick<RegisterVersionScriptsRequest, 'executeUser'> = {},
) =>
  api.post<VersionScriptsView>(
    envApi(env, `/product-versions/${enc(versionId)}/scripts/register`),
    body,
    { idempotent: true },
  )

export const registerVersionArtifacts = (env: string, versionId: string) =>
  api.post<Record<string, unknown>>(
    envApi(env, `/product-versions/${enc(versionId)}/register-artifacts`),
    {},
    { idempotent: true },
  )

export const useVersionDiff = (fromId: string | undefined, toId: string | undefined) =>
  useQuery({
    queryKey: deliveryKeys.versionDiff(fromId ?? '', toId ?? ''),
    queryFn: () =>
      api.get<VersionDiff>('/system/product-versions/diff', { query: { from: fromId, to: toId } }),
    enabled: !!fromId && !!toId && fromId !== toId,
  })

// ───────────── 现场部署规划、工程参数、证书、预检、现网台账 ─────────────

export interface ServiceBinding {
  id?: string
  envId?: string
  product: string
  serviceName: string
  targetEnvironment: string
  hosts: string[]
  dynamicGroupId?: string
  replicas: number
  spec?: Record<string, string>
  port?: number
  workPath?: string
  updatedAt?: string
}

export interface ParamValueView {
  key: string
  scope: string
  service?: string
  value?: string
  sensitive: boolean
  hasValue: boolean
  generated?: boolean
  // D-02: true when the value is only a prefill from the environment or
  // service tab's own parameters and has not been saved to the plan.
  suggested?: boolean
  updatedAt?: string
}

export interface SiteCertificate {
  id: string
  name: string
  serviceName?: string
  subject?: string
  expiresAt: string
  daysRemaining: number
  expiryStatus: string
  updatedAt: string
}

export interface SitePlanView {
  envId: string
  product: string
  versionId?: string
  bindings: ServiceBinding[]
  parameters: ParamValueView[]
  certificates: SiteCertificate[]
  validationErrors?: string[]
  suggestions?: ParamSuggestion[]
}

export interface PrecheckItem {
  id: string
  runId: string
  category: string
  targetHost?: string
  serviceName?: string
  checkName: string
  status: string
  message: string
  details?: Record<string, unknown> | null
  waivedBy?: string
  waiveReason?: string
  checkedAt: string
}

export interface PrecheckRun {
  id: string
  envId: string
  product: string
  versionId: string
  status: string
  gateSatisfied: boolean
  passedCount: number
  warningCount: number
  failedCount: number
  waivedCount: number
  actor: string
  createdAt: string
  items?: PrecheckItem[]
}

export interface InventoryExternalEvent {
  id: string
  envId: string
  targetKey: string
  sourceKind: string
  runId?: string
  summary?: string
  actor?: string
  at: string
  acknowledgedBy?: string
  acknowledgedAt?: string | null
}

export interface LiveInventoryEntry {
  envId: string
  serviceName: string
  targetKey: string
  targetKind: string
  product: string
  version: string
  versionId?: string
  previousVersion?: string
  templateRef?: string
  templateVersion?: string
  artifactDigest?: string
  paramSnapshotDigest?: string
  runningReplicas: number
  runningSpec?: Record<string, string>
  lastExecutionId?: string
  lastCheckStatus?: string
  lastCheckAt?: string | null
  sourceStatus: string
  updatedAt: string
  externalChanges?: number
  recentExternalEvents?: InventoryExternalEvent[]
}

export interface RunningSpecItem {
  serviceName: string
  targetKey: string
  version: string
  runningReplicas: number
  runningSpec?: Record<string, string>
}

export const useSitePlan = (env: string, product: string, versionId: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.sitePlan(env, product, versionId),
    queryFn: () =>
      api.get<SitePlanView>(envApi(env, '/site/plan'), { query: { product, versionId } }),
    enabled: enabled && !!env && (!!product || !!versionId),
  })

export const saveSitePlan = (
  env: string,
  body: {
    product: string
    versionId?: string
    bindings?: ServiceBinding[]
    parameters?: {
      key: string
      scope: string
      service?: string
      value: string
      sensitive?: boolean
    }[]
  },
) => api.put<SitePlanView>(envApi(env, '/site/plan'), body, { idempotent: true })

export const useSiteCerts = (env: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.certs(env),
    queryFn: () => api.get<{ items: SiteCertificate[] }>(envApi(env, '/site/certificates')),
    select: (d) => itemsOf(d),
    enabled,
  })

export const upsertSiteCert = (
  env: string,
  body: { id?: string; name: string; serviceName?: string; subject?: string; expiresAt: string },
) => api.post<SiteCertificate>(envApi(env, '/site/certificates'), body, { idempotent: true })

// ───────────── 工程参数新接口与参数历史（G04 / K02） ─────────────

export interface GlobalParamItem {
  id: string
  appid: string
  key: string
  value?: string
  sensitive: boolean
  hasValue: boolean
  description?: string
  updatedBy?: string
  updatedAt: string
}

export interface ServiceParamItem {
  id: string
  appid: string
  mapping: string
  key: string
  value?: string
  sensitive: boolean
  hasValue: boolean
  description?: string
  updatedBy?: string
  updatedAt: string
}

export interface ParamHistoryEntry {
  id: string
  envId: string
  category: string
  scope: string
  serviceName?: string
  paramKey: string
  action: string
  oldValue?: string
  newValue?: string
  sensitive: boolean
  description?: string
  actorId?: string
  actorName?: string
  createdAt: string
}

export const useDeliveryGlobalParams = (env: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.globalParams(env),
    queryFn: () => api.get<{ items: GlobalParamItem[] }>(envApi(env, '/delivery/params/global')),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  })

export const saveDeliveryGlobalParam = (
  env: string,
  id: string | undefined,
  body: { appid: string; key: string; value: string; description?: string; sensitive?: boolean },
) =>
  id
    ? api.put<GlobalParamItem>(envApi(env, `/delivery/params/global/${enc(id)}`), body)
    : api.post<GlobalParamItem>(envApi(env, '/delivery/params/global'), body, { idempotent: true })

export const deleteDeliveryGlobalParam = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/delivery/params/global/${enc(id)}`))

export const revealDeliveryGlobalParam = (env: string, id: string, reason = '') =>
  api.post<{ id: string; key: string; value: string }>(
    envApi(env, `/delivery/params/global/${enc(id)}/reveal`),
    { reason },
  )

export const useDeliveryServiceParams = (env: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.serviceParams(env),
    queryFn: () => api.get<{ items: ServiceParamItem[] }>(envApi(env, '/delivery/params/services')),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  })

export const saveDeliveryServiceParam = (
  env: string,
  id: string | undefined,
  body: {
    appid: string
    mapping: string
    key: string
    value: string
    description?: string
    sensitive?: boolean
  },
) =>
  id
    ? api.put<ServiceParamItem>(envApi(env, `/delivery/params/services/${enc(id)}`), body)
    : api.post<ServiceParamItem>(envApi(env, '/delivery/params/services'), body, {
        idempotent: true,
      })

export const deleteDeliveryServiceParam = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/delivery/params/services/${enc(id)}`))

export const revealDeliveryServiceParam = (env: string, id: string, reason = '') =>
  api.post<{ id: string; key: string; value: string }>(
    envApi(env, `/delivery/params/services/${enc(id)}/reveal`),
    { reason },
  )

export const useResourceHistory = (
  env: string,
  serviceName: string,
  key: string,
  enabled: boolean,
) =>
  useQuery({
    queryKey: [env, 'delivery', 'param-history', 'service-spec', serviceName, key],
    queryFn: ({ signal }) =>
      api.get<{ items: ParamHistoryEntry[]; nextCursor?: string }>(
        envApi(env, '/delivery/params/history'),
        {
          query: { category: 'spec', key, serviceName, limit: 100 },
          signal,
        },
      ),
    enabled,
  })

export const useDeliveryParamHistory = (env: string, category: string, q: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.paramHistory(env, category, q),
    queryFn: () =>
      api.get<{ items: ParamHistoryEntry[] }>(envApi(env, '/delivery/params/history'), {
        query: { category: category || undefined, q: q || undefined, limit: 100 },
      }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  })

export const useLatestPrecheck = (env: string, projectId: string, versionId: string) =>
  useQuery({
    queryKey: deliveryKeys.precheck(env, projectId, versionId),
    queryFn: async ({ signal }) => {
      try {
        const run = await api.get<PrecheckRun>(envApi(env, '/site/prechecks/latest'), {
          query: { versionId, projectId },
          signal,
        })
        if (run.envId !== env || run.versionId !== versionId || !run.id)
          throw new Error(msg.delivery.precheck.wrongRun)
        return run
      } catch (error) {
        if (
          isApiError(error) &&
          error.status === 404 &&
          (!error.code || error.code === 'NOT_FOUND')
        )
          return null
        throw error
      }
    },
    enabled: !!env && !!projectId && !!versionId.trim(),
    staleTime: 0,
    retry: false,
  })

/** projectId 让预检只查这个工程从该版本部署的服务（D-05）。 */
export const runSitePrecheck = (env: string, versionId: string, projectId?: string) =>
  api.post<PrecheckRun>(
    envApi(env, '/site/prechecks'),
    { versionId, ...(projectId ? { projectId } : {}) },
    { idempotent: true },
  )

export const waivePrecheckItem = (env: string, runId: string, itemId: string, reason: string) =>
  api.post<PrecheckRun>(
    envApi(env, `/site/prechecks/${enc(runId)}/items/${enc(itemId)}/waive`),
    { reason },
    { idempotent: true },
  )

export const useLiveInventory = (env: string, product = '', serviceName = '', enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.inventory(env, product, serviceName),
    queryFn: () =>
      api.get<{ items: LiveInventoryEntry[] }>(envApi(env, '/site/inventory'), {
        query: { product, serviceName },
      }),
    select: (d) => itemsOf(d),
    enabled,
  })

export const useRunningSpecs = (env: string, product: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.runningSpecs(env, product),
    queryFn: () =>
      api.get<{ items: RunningSpecItem[] }>(envApi(env, '/site/inventory/running-specs'), {
        query: { product },
      }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!product,
  })

export const bootstrapInferredInventory = (env: string, product: string) =>
  api.post<{ inserted: number; skipped: number }>(
    envApi(env, '/site/inventory/bootstrap-inferred'),
    { product },
    { idempotent: true },
  )

export const confirmInferredInventory = (env: string, serviceName: string, targetKey: string) =>
  api.post<unknown>(
    envApi(env, '/site/inventory/confirm'),
    { serviceName, targetKey },
    { idempotent: true },
  )

export const acknowledgeInventoryExternalEvents = (env: string, targetKey: string) =>
  api.post<{ acknowledged: number }>(
    envApi(env, '/site/inventory/acknowledge'),
    { targetKey },
    { idempotent: true },
  )

export interface K8sDriftReport {
  envId: string
  checkedServices: number
  checkedObjects: number
  driftedCount: number
  drifted: boolean
  findings: {
    serviceName: string
    kind: string
    namespace: string
    name: string
    driftType: string
    fieldPath?: string
    message: string
  }[]
  checkedAt: string
}

export const runK8sDriftCheck = (env: string, serviceName?: string) =>
  api.post<K8sDriftReport>(envApi(env, '/k8s/drift-check'), serviceName ? { serviceName } : {}, {
    idempotent: true,
  })

export type { LiveWorkloadSpec }
export type WorkloadKind = 'Deployment' | 'StatefulSet'
/** 直接从环境登记的容器集群读一个工作负载的运行规格（P6-04）；命名空间留空用集群的默认命名空间。 */
export const readLiveWorkload = (
  env: string,
  name: string,
  kind: WorkloadKind,
  namespace?: string,
) =>
  api.get<LiveWorkloadSpec>(envApi(env, `/k8s/workloads/${enc(name)}/live-spec`), {
    query: { kind, namespace: namespace || undefined },
  })

export const useDynamicGroupOptions = (env: string) =>
  useQuery({
    queryKey: deliveryKeys.dynamicGroups(env),
    queryFn: () =>
      api.get<{ items: { id: string; name: string }[] }>(envApi(env, '/cmdb/dynamic-groups')),
    select: (d) => itemsOf(d),
    retry: false,
  })

// ───────────── 统一制品规则 ─────────────

export interface ArtifactRuleset {
  id: string
  name: string
  description: string
  updatedAt: string
}

export interface ArtifactRuleVariable {
  varname: string
  mapfield: string
  splitrule?: string
  scope?: string
  [extra: string]: unknown
}

export interface ArtifactRule {
  id: string
  rulesetId: string
  name: string
  nameCn: string
  storageRule: string
  registryRule: string
  variables?: unknown
  updatedAt: string
}

export const useArtifactRulesets = (env: string) =>
  useQuery({
    queryKey: deliveryKeys.rulesets(env),
    queryFn: () => api.get<{ items: ArtifactRuleset[] }>(envApi(env, '/artifact-rulesets')),
    select: (d) => itemsOf(d),
  })

export const saveArtifactRuleset = (
  env: string,
  id: string | undefined,
  body: { name: string; description: string },
) =>
  id
    ? api.put<ArtifactRuleset>(envApi(env, `/artifact-rulesets/${enc(id)}`), body)
    : api.post<ArtifactRuleset>(envApi(env, '/artifact-rulesets'), body)

export const deleteArtifactRuleset = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/artifact-rulesets/${enc(id)}`))

export const useArtifactRules = (env: string, rulesetId: string | undefined) =>
  useQuery({
    queryKey: deliveryKeys.rules(env, rulesetId ?? ''),
    queryFn: () =>
      api.get<{ items: ArtifactRule[] }>(envApi(env, '/artifact-rules'), { query: { rulesetId } }),
    select: (d) => itemsOf(d),
    enabled: !!rulesetId,
  })

export const saveArtifactRule = (
  env: string,
  id: string | undefined,
  body: {
    rulesetId: string
    name: string
    nameCn: string
    storageRule: string
    registryRule: string
    variables: ArtifactRuleVariable[]
  },
) =>
  id
    ? api.put<ArtifactRule>(envApi(env, `/artifact-rules/${enc(id)}`), body)
    : api.post<ArtifactRule>(envApi(env, '/artifact-rules'), body)

export const deleteArtifactRule = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/artifact-rules/${enc(id)}`))
