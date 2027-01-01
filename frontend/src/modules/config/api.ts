import { readVerifiedText, autoPreview } from '@/lib/transfer/text'
import { validSegment } from '@/lib/request/identifiers'
import type { Certificate, CertificateList, UpsertCertificateRequest } from '@/api/schema'
// 配置中心分组的接口：参数、证书和配置文件（configcenter）、基础数据（cmdb/masterdata）、容器清单（delivery/k8s）、数据字典。
import { msg } from '@/i18n'
import type { Access } from './dictionary/access'
import { safeItem } from './dictionary/model'
import { readSpace } from './dictionary/service'
import type {
  ConfigFileCreateRequest,
  ConfigFileUpdateRequest,
  ConfigFileRevision,
  ConfigFileList,
  ConfigDictionaryCreateRequest,
  ConfigDictionaryUpdateRequest,
  UnifiedDictionaryItem,
  ConfigItem,
  ConfigItemBatchRequest,
  ConfigItemBatchResult,
  ConfigItemInput,
  ConfigItemRevisionPage,
  ConfigItemSecret,
  ConfigItemUpdateRequest,
  ConfigLabel,
  ConfigLabelInput,
  MasterDataCreateRequest,
  MasterDataInput,
  MasterDataItem,
} from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { api, apiUrl, enc } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import { configCenterKey } from '@/lib/query/config'

export const configKeys = {
  files: (env: string) => [env, 'config', 'files'] as const,
  fileHistory: (env: string, id: string) => [env, 'config', 'files', id, 'versions'] as const,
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

export type ConfigSummary = ConfigFileRevision

export function useConfigFiles(env: string, versionId?: string) {
  return useQuery({
    queryKey:
      versionId === undefined ? configKeys.files(env) : [...configKeys.files(env), versionId],
    queryFn: ({ signal }) =>
      api.get<ConfigFileList>(envApi(env, '/config-center/files'), {
        signal,
        query: { versionId },
      }),
  })
}

export function useConfigFileVersions(
  env: string,
  file: ConfigSummary | undefined,
  raw: string | null,
) {
  const id = file?.id ?? ''
  const rev = raw && /^[1-9]\d*$/.test(raw) && Number(raw) <= 2147483647 ? Number(raw) : undefined
  return useQuery({
    queryKey: configKeys.fileHistory(env, id),
    enabled: !!id,
    gcTime: 0,
    queryFn: async ({ signal }) => {
      const { items } = await api.get<ConfigFileList>(
        envApi(env, `/config-center/files/${enc(id)}/versions`),
        { signal, expectedStatus: 200 },
      )
      if (
        !Array.isArray(items) ||
        !items.length ||
        items.some(
          (item, i) =>
            item.id !== id ||
            item.name !== file?.name ||
            item.application !== file?.application ||
            !validSegment(item.versionId) ||
            !Number.isSafeInteger(item.sizeBytes) ||
            item.sizeBytes < 0 ||
            !/^[a-f0-9]{64}$/.test(item.sha256) ||
            !Number.isSafeInteger(item.version) ||
            item.version < 1 ||
            (i > 0 && items[i - 1].version <= item.version),
        )
      )
        throw new Error(msg.config.files.invalidHistory)
      return items
    },
    select: (items) => {
      const current = items[0]
      const viewing =
        rev && rev !== current.version ? items.find((item) => item.version === rev) : undefined
      return { items, current, rev, viewing }
    },
  })
}

const contentPath = (env: string, id: string) =>
  envApi(env, `/config-center/files/${enc(id)}/content`)

export function useConfigContent(env: string, file: ConfigSummary | undefined, active: boolean) {
  return useQuery({
    queryKey: [...configKeys.files(env), 'content', file?.id, file?.versionId, file?.sha256],
    enabled: !!file && active && autoPreview(file),
    retry: false,
    gcTime: 0,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
    queryFn: ({ signal }) => {
      if (!file || !validSegment(file.id)) throw new Error(msg.config.files.invalidHistory)
      return readVerifiedText(
        contentPath(env, file.id),
        { versionId: file.versionId },
        file,
        signal,
      )
    },
  })
}

export const fileApi = {
  download: (env: string, file: ConfigSummary) =>
    apiUrl(contentPath(env, file.id), { versionId: file.versionId }),
  create: (env: string, body: ConfigFileCreateRequest, signal: AbortSignal) =>
    api.post<ConfigSummary>(envApi(env, '/config-center/files'), body, {
      signal,
      expectedStatus: 201,
    }),
  update: (env: string, id: string, body: ConfigFileUpdateRequest, signal?: AbortSignal) =>
    api.put<ConfigSummary>(envApi(env, `/config-center/files/${enc(id)}`), body, {
      signal,
      expectedStatus: 200,
    }),
}

export const masterDataApi = {
  create: (env: string, body: MasterDataCreateRequest) =>
    api.post<MasterDataItem>(envApi(env, '/master-data'), body),
  update: (env: string, id: string, body: MasterDataInput) =>
    api.put<MasterDataItem>(envApi(env, `/master-data/${enc(id)}`), body),
  remove: (env: string, id: string) => api.delete<unknown>(envApi(env, `/master-data/${enc(id)}`)),
}

// ---------- 数据字典 ----------

export type DictSpace = ConfigDictionaryCreateRequest['namespace']
export type DictItem = Omit<
  UnifiedDictionaryItem,
  'createdAt' | 'createdBy' | 'updatedAt' | 'updatedBy'
>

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
  create: (env: string, body: ConfigDictionaryCreateRequest) =>
    api
      .post<UnifiedDictionaryItem>(envApi(env, '/dictionaries'), body)
      .then((row) => safeItem(row, body.namespace)),
  update: ({ env, space }: Access, id: string, body: ConfigDictionaryUpdateRequest) =>
    api
      .put<UnifiedDictionaryItem>(envApi(env, `/dictionaries/${enc(id)}`), body)
      .then((row) => safeItem(row, space)),
  remove: (env: string, id: string) => api.delete<unknown>(envApi(env, `/dictionaries/${enc(id)}`)),
}

export const certificateKey = (env: string) => [env, 'config', 'certificates'] as const
export const useCertificates = (env: string) =>
  useQuery({
    queryKey: certificateKey(env),
    queryFn: ({ signal }) =>
      api.get<CertificateList>(envApi(env, '/config-center/certificates'), { signal }),
    select: (d) => d.items,
  })
export const saveCertificate = (env: string, body: UpsertCertificateRequest) =>
  api.post<Certificate>(envApi(env, '/config-center/certificates'), body, { idempotent: true })
