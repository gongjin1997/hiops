// 配置管理分组的接口：配置中心（backend/internal/configcenter）、基础数据（cmdb/masterdata）、配置文件和容器清单（release、delivery/k8s）、数据字典。
import type { Access } from './dictionary/access'
import { safeItem } from './dictionary/model'
import { readSpace } from './dictionary/service'
import type {
  ConfigItem,
  ConfigItemBatchRequest,
  ConfigItemBatchResult,
  ConfigItemInput,
  ConfigItemRevisionPage,
  ConfigItemSecret,
  ConfigItemUpdateRequest,
  ConfigLabel,
  ConfigLabelInput,
  EnvironmentSettings,
  ManifestRevision,
  MasterDataCreateRequest,
  MasterDataInput,
  MasterDataItem,
  SaveManifestRevisionRequest,
} from '@/api/schema'
import { manifestPath } from '@/domain/Manifests/requests'
import { useQuery } from '@tanstack/react-query'
import { api, enc } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import { configCenterKey } from '@/lib/query/config'

interface Listed<T> {
  items: T[]
  total?: number
}

export const configKeys = {
  files: (env: string) => [env, 'config', 'files'] as const,
  fileHistory: (env: string, id: string) => [env, 'config', 'files', id, 'versions'] as const,
  settings: (env: string) => [env, 'config', 'settings'] as const,
  dictionary: (env: string, ns: string) => [env, 'config', 'dictionaries', ns] as const,
}

// ---------- 配置中心 ----------

const itemPath = (env: string, id: string) => envApi(env, `/config-center/items/${enc(id)}`)

export const useConfigItem = (env: string, id: string) =>
  useQuery({
    queryKey: [...configCenterKey(env), 'item', id],
    refetchOnMount: 'always',
    queryFn: ({ signal }) => api.get<ConfigItem>(itemPath(env, id), { signal }),
  })

export const useConfigItemHistory = (env: string, id: string, page: number, pageSize: number) =>
  useQuery({
    queryKey: [...configCenterKey(env), 'item', id, 'history', page, pageSize],
    queryFn: ({ signal }) =>
      api.get<ConfigItemRevisionPage>(itemPath(env, id) + '/history', {
        query: { page, pageSize },
        signal,
      }),
  })

export const configApi = {
  saveLabel: (env: string, id: string | undefined, body: ConfigLabelInput) =>
    id
      ? api.put<ConfigLabel>(envApi(env, `/config-center/labels/${enc(id)}`), body)
      : api.post<ConfigLabel>(envApi(env, '/config-center/labels'), body),
  deleteLabel: (env: string, id: string) =>
    api.delete<unknown>(envApi(env, `/config-center/labels/${enc(id)}`)),
  createItem: (env: string, body: ConfigItemInput) =>
    api.post<ConfigItem>(envApi(env, '/config-center/items'), body),
  updateItem: (env: string, id: string, body: ConfigItemUpdateRequest) =>
    api.put<ConfigItem>(itemPath(env, id), body),
  deleteItem: (env: string, id: string) => api.delete<unknown>(itemPath(env, id)),
  revealItem: (env: string, id: string) =>
    api.post<ConfigItemSecret>(itemPath(env, id) + '/reveal'),
  /** 不带 previewId 只预览，数据不变；带上预览返回的才保存 */
  saveBatch: (env: string, body: ConfigItemBatchRequest) =>
    api.post<ConfigItemBatchResult>(envApi(env, '/config-center/items/batch'), body),
}

// ---------- 配置文件 ----------

export interface ConfigFile {
  id: string
  name: string
  version: number
  versionId: string
  content: string
  /** 绑定的应用标识；为空时环境里的应用都能用。创建后不能更改。 */
  application?: string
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

/** 本环境的应用清单。 */
export function useApplications(env: string) {
  return useQuery({
    queryKey: configKeys.settings(env),
    queryFn: () => api.get<EnvironmentSettings>(envApi(env, '/settings')),
    select: (d) => d.applications ?? [],
    staleTime: 60_000,
  })
}

export const fileApi = {
  create: (env: string, body: { name: string; application?: string; content: string }) =>
    api.post<ConfigFile>(envApi(env, '/configs'), body),
  update: (env: string, id: string, body: { expectedVersion: number; content: string }) =>
    api.put<ConfigFile>(envApi(env, `/configs/${enc(id)}`), body),
}

// ---------- 容器清单修订（P5-20 第 4 项 / B24） ----------

export const k8sManifestApi = {
  create: (env: string, service: string, body: SaveManifestRevisionRequest) =>
    api.post<ManifestRevision>(manifestPath(env, service) + '/revisions', body),
  adopt: (env: string, service: string, id: string) =>
    api.post<ManifestRevision>(`${manifestPath(env, service)}/revisions/${enc(id)}/adopt`, {}),
  ignore: (env: string, service: string, id: string) =>
    api.post<ManifestRevision>(`${manifestPath(env, service)}/revisions/${enc(id)}/ignore`, {}),
}

// ---------- 基础数据 ----------

export const masterDataApi = {
  create: (env: string, body: MasterDataCreateRequest) =>
    api.post<MasterDataItem>(envApi(env, '/master-data'), body),
  update: (env: string, id: string, body: MasterDataInput) =>
    api.put<MasterDataItem>(envApi(env, `/master-data/${enc(id)}`), body),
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
