// 交付管理接口与 React Query 封装（全部直连后端 /api/v1，不编造路径）。
import type {
  GlobalParamInput,
  ServiceParamInput,
  UpsertCertificateRequest,
  SavePlanRequest,
  RevealParamResponse,
  AcceptanceReport,
  AccountCandidateListResponse,
  ActionRequest,
  ArtifactEntry,
  CheckSpec,
  DeliveryPlan,
  GlobalParamView as GlobalParamItem,
  ImportRequest,
  InventoryExternalEvent,
  K8sDriftReport,
  LedgerEntry,
  LiveInventoryEntry,
  LiveWorkloadSpec,
  OverviewAttention,
  ParamDefinition,
  ParamHistoryItem as ParamHistoryEntry,
  ParamValueView,
  PlanItem,
  PlanItemAttempt,
  PrecheckItem,
  PrecheckRun,
  ProductVersion,
  ProductVersionList,
  ProductVersionListItem,
  Project as DeliveryProject,
  ProjectSummary,
  RegisterVersionScriptsRequest,
  ReportArtifact,
  RunningSpecItem,
  ScenarioDefinition as ScenarioDef,
  ScriptEntry,
  ServiceBinding,
  ServiceParamView as ServiceParamItem,
  ServiceSpec,
  SignoffRequest,
  SiteCertificate,
  SitePlanView,
  StepWaiver,
  UpdateProjectConfigRequest,
  VersionDiff,
  VersionFile,
  VersionScriptsView,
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
import { groupListQuery } from '@/lib/query/hosts'
import R from './registrationMessages.json'

export type {
  AcceptanceReport,
  ArtifactEntry,
  CheckSpec,
  DeliveryPlan,
  DeliveryProject,
  GlobalParamItem,
  InventoryExternalEvent,
  K8sDriftReport,
  LedgerEntry,
  LiveInventoryEntry,
  LiveWorkloadSpec,
  ParamDefinition,
  ParamHistoryEntry,
  ParamValueView,
  PlanItem,
  PlanItemAttempt,
  PrecheckItem,
  PrecheckRun,
  ProductVersion,
  ProductVersionListItem,
  ProjectSummary,
  ReportArtifact,
  ScenarioDef,
  ScriptEntry,
  ServiceBinding,
  ServiceParamItem,
  ServiceSpec,
  SiteCertificate,
  SitePlanView,
  StepWaiver,
  VersionDiff,
  VersionFile,
}

export const deliveryKeys = {
  scenarios: (env: string) => [env, 'delivery', 'scenarios'] as const,
  projects: (env: string) => [env, 'delivery', 'projects'] as const,
  project: (env: string, id: string, item?: string) =>
    [env, 'delivery', 'project', id, ...(item === undefined ? [] : ['attention', item])] as const,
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
  paramHistory: (env: string, category: string, q: string) =>
    [env, 'delivery', 'param-history', category, q] as const,
  prechecks: (env: string, projectId: string) => [env, 'delivery', 'precheck', projectId] as const,
  precheck: (env: string, projectId: string, versionId: string) =>
    [...deliveryKeys.prechecks(env, projectId), versionId] as const,
  inventory: (env: string, product: string, serviceName: string) =>
    [env, 'delivery', 'inventory', product, serviceName] as const,
  runningSpecs: (env: string, product: string) =>
    [env, 'delivery', 'running-specs', product] as const,
}

// ───────────── 场景与交付工程 ─────────────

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
    queryKey: deliveryKeys.project(env, id ?? '', item),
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

export const updateProjectConfig = (env: string, id: string, body: UpdateProjectConfigRequest) =>
  api.patch<DeliveryProject>(envApi(env, `/delivery/projects/${enc(id)}`), body)

export const generateProjectPlan = (
  env: string,
  id: string,
  body: Pick<ActionRequest, 'forceReinstallServices' | 'expectedProjectUpdatedAt'> = {},
) =>
  api.post<DeliveryPlan>(envApi(env, `/delivery/projects/${enc(id)}/plan`), body, {
    idempotent: true,
  })

export const executeProjectAction = (
  env: string,
  id: string,
  action: string,
  body: ActionRequest = {},
) =>
  api.post<DeliveryProject | DeliveryPlan | AcceptanceReport>(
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

export const signoffAcceptanceReport = (env: string, id: string, body: SignoffRequest) =>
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

export const useEnvVersions = (env: string) =>
  useQuery({
    queryKey: deliveryKeys.envVersions(env),
    queryFn: () =>
      api.get<ProductVersionList>(envApi(env, '/product-versions'), { query: { limit: 200 } }),
    select: (d) => d.items,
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
      if (view?.versionId !== versionId || !Array.isArray(view?.items)) throw new Error(R.mismatch)
      const names = new Set<string>()
      for (const item of view.items) {
        if (
          typeof item?.scriptName !== 'string' ||
          !item.scriptName.trim() ||
          names.has(item.scriptName)
        )
          throw new Error(R.mismatch)
        names.add(item.scriptName)
      }
      return view
    },
    enabled: enabled && !!env && !!versionId,
    staleTime: 0,
    retry: false,
  })

// A version sync can create templates and pending revisions independently.
export const versionSyncKeys = (env: string) =>
  [
    [env, 'apps', 'templates'],
    [env, 'apps', 'step-types'],
    [env, 'config', 'k8s-manifests'],
    [env, 'home', 'attention'],
  ] as const

export const registerVersionScripts = (
  env: string,
  versionId: string,
  body: Pick<RegisterVersionScriptsRequest, 'executeUser' | 'syncOnly'> = {},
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

export const useSitePlan = (env: string, product: string, versionId: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.sitePlan(env, product, versionId),
    queryFn: () =>
      api.get<SitePlanView>(envApi(env, '/site/plan'), { query: { product, versionId } }),
    enabled: enabled && !!env && (!!product || !!versionId),
  })

export const saveSitePlan = (env: string, body: SavePlanRequest) =>
  api.put<SitePlanView>(envApi(env, '/site/plan'), body, { idempotent: true })

export const useSiteCerts = (env: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.certs(env),
    queryFn: () => api.get<{ items: SiteCertificate[] }>(envApi(env, '/site/certificates')),
    select: (d) => itemsOf(d),
    enabled,
  })

export const upsertSiteCert = (env: string, body: UpsertCertificateRequest) =>
  api.post<SiteCertificate>(envApi(env, '/site/certificates'), body, { idempotent: true })

// ───────────── 工程参数新接口与参数历史（G04 / K02） ─────────────

// D-02 的未保存预填来自自定义参数，任一版本的现场规划都可能引用同名项。
export const parameterChangeKeys = (env: string, kind: 'global' | 'service') =>
  [
    kind === 'global' ? deliveryKeys.globalParams(env) : deliveryKeys.serviceParams(env),
    [env, 'delivery', 'param-history'],
    [env, 'delivery', 'site-plan'],
  ] as const

interface ParameterPage<T> {
  items: T[]
  truncated?: boolean
}

function parameterPage<T>(data: ParameterPage<T>) {
  return { items: itemsOf(data), truncated: data?.truncated === true }
}

export const useDeliveryGlobalParams = (env: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.globalParams(env),
    queryFn: () => api.get<ParameterPage<GlobalParamItem>>(envApi(env, '/delivery/params/global')),
    select: parameterPage<GlobalParamItem>,
    enabled: enabled && !!env,
  })

export const saveDeliveryGlobalParam = (
  env: string,
  id: string | undefined,
  body: GlobalParamInput,
) =>
  id
    ? api.put<GlobalParamItem>(envApi(env, `/delivery/params/global/${enc(id)}`), body)
    : api.post<GlobalParamItem>(envApi(env, '/delivery/params/global'), body, { idempotent: true })

export const deleteDeliveryGlobalParam = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/delivery/params/global/${enc(id)}`))

export const revealDeliveryGlobalParam = (env: string, id: string, reason = '') =>
  api.post<RevealParamResponse>(envApi(env, `/delivery/params/global/${enc(id)}/reveal`), {
    reason,
  })

export const useDeliveryServiceParams = (env: string, enabled = true) =>
  useQuery({
    queryKey: deliveryKeys.serviceParams(env),
    queryFn: () =>
      api.get<ParameterPage<ServiceParamItem>>(envApi(env, '/delivery/params/services')),
    select: parameterPage<ServiceParamItem>,
    enabled: enabled && !!env,
  })

export const saveDeliveryServiceParam = (
  env: string,
  id: string | undefined,
  body: ServiceParamInput,
) =>
  id
    ? api.put<ServiceParamItem>(envApi(env, `/delivery/params/services/${enc(id)}`), body)
    : api.post<ServiceParamItem>(envApi(env, '/delivery/params/services'), body, {
        idempotent: true,
      })

export const deleteDeliveryServiceParam = (env: string, id: string) =>
  api.delete<unknown>(envApi(env, `/delivery/params/services/${enc(id)}`))

export const revealDeliveryServiceParam = (env: string, id: string, reason = '') =>
  api.post<RevealParamResponse>(envApi(env, `/delivery/params/services/${enc(id)}/reveal`), {
    reason,
  })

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
    queryFn: ({ signal }) =>
      api.get<{ items: RunningSpecItem[] }>(envApi(env, '/site/inventory/running-specs'), {
        signal,
        query: { product },
      }),
    select: (d) => itemsOf(d),
    enabled: enabled && !!product,
  })

export const acknowledgeInventoryExternalEvents = (env: string, targetKey: string) =>
  api.post<{ acknowledged: number }>(
    envApi(env, '/site/inventory/acknowledge'),
    { targetKey },
    { idempotent: true },
  )

export const runK8sDriftCheck = (env: string, serviceName?: string) =>
  api.post<K8sDriftReport>(envApi(env, '/k8s/drift-check'), serviceName ? { serviceName } : {}, {
    idempotent: true,
  })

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
  useQuery({ ...groupListQuery(env), select: (d) => itemsOf(d), retry: false })
