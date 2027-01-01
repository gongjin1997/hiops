// 平台制品桶、环境收集存储和收集目录。
import { useQuery } from '@tanstack/react-query'
import type {
  ArtifactStorage,
  CollectionBinding,
  CollectionBindingInput,
  CollectionDirectory,
  CollectionDirectoryInput,
  CollectionDirectoryList,
  DirectoryRevocation,
  FileStoreDeletion,
  FileStoreEntry,
  FileStoreInput,
  FileStoreList,
  FileStoreTestResult,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'

const base = '/system/integrations/object-stores'
const at = (store: FileStoreEntry) => `${base}/${enc(store.id)}`
const binding = (env: string) => envApi(env, '/integrations/storage-bindings/file_collect')

export const storeKeys = {
  list: ['platform', 'object-stores'] as const,
  binding: (env: string) => [env, 'storage-bindings'] as const,
}

export const useStores = () =>
  useQuery({
    queryKey: storeKeys.list,
    queryFn: () => api.get<FileStoreList>(base),
  })

export const useBinding = (env: string) =>
  useQuery({
    queryKey: storeKeys.binding(env),
    queryFn: () => api.get<CollectionBinding>(binding(env)),
  })

export const saveStore = (record: FileStoreEntry | undefined, body: FileStoreInput) =>
  record
    ? api.put<FileStoreEntry>(at(record), body, { idempotent: true })
    : api.post<FileStoreEntry>(base, body, { idempotent: true })

export const removeStore = (store: FileStoreEntry) =>
  api.delete<FileStoreDeletion>(at(store), {
    body: { revision: store.revision },
    idempotent: true,
  })

export const testStore = (store: FileStoreEntry) =>
  api.post<FileStoreTestResult>(`${at(store)}/test`, { revision: store.revision })

export const selectArtifacts = (body: CollectionBindingInput) =>
  api.put<ArtifactStorage>('/system/integrations/artifact-storage', body, { idempotent: true })

export const selectStore = (env: string, body: CollectionBindingInput) =>
  api.put<CollectionBinding>(binding(env), body, { idempotent: true })

// ---------- 收集目录 ----------

const directories = (env: string) => envApi(env, '/ops/file-collect/directories')

export const directoryKey = (env: string) => [env, 'collection-directories'] as const

export const useDirectories = (env: string) =>
  useQuery({
    queryKey: directoryKey(env),
    queryFn: () => api.get<CollectionDirectoryList>(directories(env)),
    select: (page) => page.items,
  })

export const addDirectory = (env: string, body: CollectionDirectoryInput) =>
  api.post<CollectionDirectory>(directories(env), body, { idempotent: true })

export const revokeDirectory = (env: string, directory: CollectionDirectory) =>
  api.delete<DirectoryRevocation>(`${directories(env)}/${enc(directory.id)}`, {
    body: { revision: directory.revision },
    idempotent: true,
  })
