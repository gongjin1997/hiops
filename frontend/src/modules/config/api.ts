// 配置管理分组的接口（只调用 /api/v1）。配置中心的读写结果使用 OpenAPI 生成类型。
// 配置中心、基础数据：backend/internal/configcenter/api_v1.go；配置文件：backend/internal/release/catalog.go；
// 数据字典：backend/internal/configcenter/unified_dictionary.go；部署目标：backend/internal/environment/environment.go（/settings）。
import { msg } from '@/i18n'
import type { Access } from './dictionary/access'
import { safeItem } from './dictionary/model'
import { readSpace } from './dictionary/service'
import type {
  ConfigItemListResponse,
  ConfigLabelCreateResponse,
  ConfigLabelListResponse,
  ManifestPreview,
  ManifestPreviewRequest,
} from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { api, enc } from '@/lib/request/client'
import { envApi } from '@/lib/env'

// ---------- 配置中心 ----------

export interface ConfigItem {
  revision?: number
  id: string
  key: string
  labelId?: string
  confId?: string
  value: string
  sensitive: boolean
  hasValue: boolean
  description?: string
  appId?: string
  updatedBy?: string
  updatedAt?: string
}

export interface ConfigItemInput {
  labelId: string
  key: string
  value: string
  secretValue: string
  sensitive: boolean
  description: string
}

export interface ConfigItemRevision {
  revision: number
  body: { key?: string; value?: string; sensitive?: boolean; description?: string }
  actor: string
  createdAt: string
}

interface Listed<T> {
  items: T[]
  total?: number
  nextCursor?: string
}

export const configKeys = {
  center: (env: string) => [env, 'config', 'center'] as const,
  labels: (env: string) => [...configKeys.center(env), 'labels'] as const,
  items: (env: string) => [...configKeys.center(env), 'items'] as const,
  item: (env: string, id: string) => [...configKeys.items(env), id] as const,
  history: (env: string, id: string) => [...configKeys.item(env, id), 'history'] as const,
  files: (env: string) => [env, 'config', 'files'] as const,
  fileHistory: (env: string, id: string) => [env, 'config', 'files', id, 'versions'] as const,
  manifests: (env: string) => [env, 'config', 'k8s-manifests'] as const,
  manifestRevs: (env: string, service: string) =>
    [env, 'config', 'k8s-manifests', service] as const,
  settings: (env: string) => [env, 'config', 'settings'] as const,
  masterData: (env: string) => [env, 'config', 'master-data'] as const,
  dictionary: (env: string, ns: string) => [env, 'config', 'dictionaries', ns] as const,
}

export function useConfigLabels(env: string) {
  return useQuery({
    queryKey: configKeys.labels(env),
    queryFn: ({ signal }) =>
      api.get<ConfigLabelListResponse>(envApi(env, '/config-center/labels'), { signal }),
  })
}

type ItemQuery =
  | { id: string }
  | {
      labelId?: string
      page?: number
      pageSize?: number
      q?: string
      key?: string | readonly string[]
    }

export function loadConfigItems(env: string, query: ItemQuery, signal?: AbortSignal) {
  return api.get<ConfigItemListResponse>(envApi(env, '/config-center/items'), { query, signal })
}

export function useConfigItems(env: string, query: ItemQuery) {
  return useQuery({
    queryKey: [...configKeys.items(env), query],
    queryFn: ({ signal }) => loadConfigItems(env, query, signal),
  })
}

// 编辑和详情共用按编号查询，不能从上次浏览的分页结果推断当前对象。
export async function loadConfigItem(env: string, id: string, signal?: AbortSignal) {
  const result = await loadConfigItems(env, { id }, signal)
  return result.total === 1 && result.items.length === 1 && result.items[0]?.id === id
    ? result.items[0]
    : null
}

export function useConfigItem(env: string, id: string) {
  return useQuery({
    queryKey: configKeys.item(env, id),
    queryFn: ({ signal }) => loadConfigItem(env, id, signal),
    enabled: !!id,
  })
}

export function useConfigItemHistory(env: string, id: string) {
  return useQuery({
    queryKey: configKeys.history(env, id),
    queryFn: () =>
      api.get<Listed<ConfigItemRevision>>(envApi(env, `/config-center/items/${enc(id)}/history`)),
    enabled: !!id,
  })
}

export const configApi = {
  createLabel: (env: string, body: { name: string; environment: string; description: string }) =>
    api.post<ConfigLabelCreateResponse>(envApi(env, '/config-center/labels'), body),
  deleteLabel: (env: string, id: string) =>
    api.delete<unknown>(envApi(env, `/config-center/labels/${enc(id)}`)),
  deleteItem: (env: string, id: string) =>
    api.delete<unknown>(envApi(env, `/config-center/items/${enc(id)}`)),
}

// ---------- 配置文件 ----------

export interface ConfigFile {
  id: string
  name: string
  /** 部署目标的标识（如 staging） */
  environment: string
  version: number
  versionId: string
  content: string
  /** 绑定的应用标识；为空时同一部署目标下的应用都能用。创建后不能更改。 */
  application?: string
}

export interface DeployTarget {
  slug: string
  name: string
  protected: boolean
}

export function useConfigFiles(env: string) {
  return useQuery({
    queryKey: configKeys.files(env),
    queryFn: () => api.get<Listed<ConfigFile>>(envApi(env, '/configs')),
  })
}

export function useConfigFileVersions(env: string, id: string | undefined) {
  return useQuery({
    queryKey: configKeys.fileHistory(env, id ?? ''),
    queryFn: () => api.get<Listed<ConfigFile>>(envApi(env, `/configs/${enc(id ?? '')}/versions`)),
    enabled: !!id,
  })
}

/** 本环境的部署目标（环境设置里的 environments）。 */
export function useDeployTargets(env: string) {
  return useQuery({
    queryKey: configKeys.settings(env),
    queryFn: () =>
      api.get<{
        environments: DeployTarget[]
        applications: { slug: string; name: string; archived?: boolean }[]
      }>(envApi(env, '/settings')),
    staleTime: 60_000,
  })
}

export const fileApi = {
  create: (
    env: string,
    body: { name: string; environment: string; application?: string; content: string },
  ) => api.post<ConfigFile>(envApi(env, '/configs'), body),
  update: (env: string, id: string, body: { expectedVersion: number; content: string }) =>
    api.put<ConfigFile>(envApi(env, `/configs/${enc(id)}`), body),
}

// ---------- 容器清单修订（P5-20 第 4 项 / B24） ----------

export interface K8sManifestRevision {
  id: string
  envId: string
  serviceName: string
  revision: number
  status: 'active' | 'pending' | 'superseded' | 'ignored'
  content: string
  contentSha256: string
  sourceKind: string
  sourceVersionId?: string
  sourceVersion?: string
  summary?: string
  createdBy?: string
  decidedBy?: string
  decidedAt?: string | null
  createdAt: string
}

export interface EnvK8sManifestSummary {
  serviceName: string
  activeRevision?: K8sManifestRevision
  pendingCount: number
  latestPending?: K8sManifestRevision
  totalRevisions: number
  lastRenderDigest?: string
}

export function useK8sManifests(env: string, enabled = true) {
  return useQuery({
    queryKey: configKeys.manifests(env),
    queryFn: () => api.get<Listed<EnvK8sManifestSummary>>(envApi(env, '/k8s/manifests')),
    enabled: !!env && enabled,
  })
}

export function useK8sManifestRevisions(env: string, service: string | undefined) {
  return useQuery({
    queryKey: configKeys.manifestRevs(env, service ?? ''),
    queryFn: () =>
      api.get<Listed<K8sManifestRevision>>(
        envApi(env, `/k8s/manifests/${enc(service ?? '')}/revisions`),
      ),
    enabled: !!env && !!service,
  })
}

export const k8sManifestApi = {
  preview: (env: string, service: string, body: ManifestPreviewRequest, signal: AbortSignal) =>
    api.post<ManifestPreview>(envApi(env, `/k8s/manifests/${enc(service)}/preview`), body, {
      signal,
    }),
  create: (
    env: string,
    service: string,
    body: { content: string; summary?: string },
    signal?: AbortSignal,
  ) =>
    api.post<K8sManifestRevision>(
      envApi(env, `/k8s/manifests/${enc(service)}/revisions`),
      body,
      signal
        ? {
            signal,
            expectedStatus: 201,
            get skipAuthRedirect() {
              return signal.aborted
            },
          }
        : undefined,
    ),
  adopt: (env: string, service: string, id: string) =>
    api.post<K8sManifestRevision>(
      envApi(env, `/k8s/manifests/${enc(service)}/revisions/${enc(id)}/adopt`),
      {},
    ),
  ignore: (env: string, service: string, id: string) =>
    api.post<K8sManifestRevision>(
      envApi(env, `/k8s/manifests/${enc(service)}/revisions/${enc(id)}/ignore`),
      {},
    ),
}

// ---------- 基础数据 ----------

export interface MasterDataNode {
  id: string
  sourceId?: string
  sourceType: string
  sourceName: string
  parentId?: string
  sourceParentId?: string
  code?: string
  description?: string
  appId?: string
  updatedBy?: string
  createDate?: string
  orphan?: boolean
  orphanReason?: string
  childCount?: number
  referenceCount?: number
  hostCount?: number
  ruleCount?: number
}

export interface MasterDataInput {
  sourceType: string
  sourceName: string
  parentId: string
  code: string
  description: string
}

const MAX_MASTER_DATA_PAGES = 500

/** 沿后端 G03 游标读完本环境全部基础数据，用于跨页构建完整的企业 › 区域 › 安全域树与子节点校验。 */
export async function readAllMasterData(
  env: string,
  signal?: AbortSignal,
): Promise<Listed<MasterDataNode>> {
  const path = envApi(env, '/master-data')
  const all: MasterDataNode[] = []
  const seenIds = new Set<string>()
  const seenCursors = new Set<string>()
  let cursor = ''
  let total: number | undefined
  const incomplete = () => new Error(msg.config.masterData.incomplete)

  for (let pageIndex = 0; pageIndex < MAX_MASTER_DATA_PAGES; pageIndex += 1) {
    const page = cursor
      ? await api.get<Listed<MasterDataNode>>(path, { signal, query: { cursor } })
      : await api.get<Listed<MasterDataNode>>(path, { signal })
    if (
      !Array.isArray(page?.items) ||
      (page.total !== undefined &&
        (!Number.isSafeInteger(page.total) ||
          page.total < 0 ||
          (total !== undefined && total !== page.total))) ||
      (page.nextCursor != null && typeof page.nextCursor !== 'string')
    )
      throw incomplete()
    total ??= page.total
    for (const row of page.items) {
      if (
        !row ||
        typeof row.id !== 'string' ||
        !row.id ||
        seenIds.has(row.id) ||
        typeof row.sourceName !== 'string' ||
        typeof row.sourceType !== 'string'
      )
        throw incomplete()
      seenIds.add(row.id)
      all.push(row)
    }
    const next = page.nextCursor?.trim()
    if (!next) {
      if (total !== undefined && all.length !== total) throw incomplete()
      return { items: all, total: all.length }
    }
    if (!page.items.length || seenCursors.has(next)) throw incomplete()
    seenCursors.add(next)
    cursor = next
  }
  throw incomplete()
}

export function useMasterData(env: string, enabled = true) {
  return useQuery({
    queryKey: configKeys.masterData(env),
    queryFn: ({ signal }) => readAllMasterData(env, signal),
    enabled: !!env && enabled,
  })
}

export const masterDataApi = {
  create: (env: string, body: MasterDataInput) =>
    api.post<MasterDataNode>(envApi(env, '/master-data'), body),
  update: (env: string, id: string, body: MasterDataInput) =>
    api.put<MasterDataNode>(envApi(env, `/master-data/${enc(id)}`), body),
  remove: (env: string, id: string) => api.delete<unknown>(envApi(env, `/master-data/${enc(id)}`)),
}

// ---------- 数据字典 ----------

export type DictSpace = 'platform' | 'delivery'

export interface DictItem {
  encrypted?: boolean
  id: string
  dicId: number
  namespace: DictSpace
  parentId: string
  parentCode: string
  type?: string
  code: string
  name: string
  value?: string
  orderNum?: number
  description?: string
  extValue1?: string
  extValue2?: string
  extValue3?: string
  extValue4?: string
  remark?: string
  updatedBy?: string
  updatedAt?: string
}

export interface DictInput {
  namespace?: DictSpace
  parentId: string
  parentCode: string
  type: string
  code: string
  name: string
  value?: string
  orderNum?: number
  description?: string
  extValue1?: string
  extValue2?: string
  extValue3?: string
  extValue4?: string
}

export function useDictionary(s: Access) {
  return useQuery({
    queryKey: [...configKeys.dictionary(s.env, s.space), s.key],
    queryFn: ({ signal }) => readSpace(s, signal),
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
}

export const dictApi = {
  create: (env: string, body: DictInput) =>
    api
      .post<DictItem>(envApi(env, '/dictionaries'), body)
      .then((row) => safeItem(row, env, body.namespace ?? row.namespace)),
  update: (env: string, id: string, body: DictInput) =>
    api
      .put<DictItem>(envApi(env, `/dictionaries/${enc(id)}`), body)
      .then((row) => safeItem(row, env, body.namespace ?? row.namespace)),
  remove: (env: string, id: string) => api.delete<unknown>(envApi(env, `/dictionaries/${enc(id)}`)),
}
