// 运行组的版本（页面设计「运行分组」）：读取指定版本、版本表，修改当前版本、另存新版本和删除。
import { useQuery } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { appsKeys, type RunGroup, type RunGroupMember } from '../api'
import { useAppId, validVersion } from '../versions/requests'

export type GroupVersion = {
  version: string
  description: string
  memberCount: number
  deployCount: number
  updatedBy: string
  updatedAt: string
  current: boolean
}
export type GroupVersionList = {
  runGroupId: string
  currentVersion: string
  revision: string
  items: GroupVersion[]
}
export type GroupEdit = {
  expectedRevision: string
  name: string
  description: string
  members: RunGroupMember[]
}

const path = (env: string, id: string) => envApi(env, '/deploy/run-groups/' + enc(id))
const unavailable = () => new Error(msg.apps.templates.groupVersionsUnavailable)
const options = { gcTime: 0, staleTime: 0, retry: false, refetchOnWindowFocus: false } as const

/** 版本表，新的在前；恰好一个当前版本，且与表头的当前版本一致，否则不认 */
export function useGroupVersions(env: string, id: string | undefined) {
  const app = useAppId(env)
  return useQuery({
    ...options,
    queryKey: [...appsKeys.runGroups(env), app, id, 'versions'],
    enabled: !!id,
    queryFn: async ({ signal }) => {
      const list = await api.get<GroupVersionList>(path(env, id ?? '') + '/versions', { signal })
      if (
        list?.runGroupId !== id ||
        !Array.isArray(list.items) ||
        new Set(list.items.map((v) => v.version)).size !== list.items.length ||
        list.items.filter((v) => v.current).length !== 1 ||
        !list.items.some((v) => v.current && v.version === list.currentVersion)
      )
        throw unavailable()
      return list
    },
  })
}

/** 读运行组的某个版本（历史版本只读，可以按它启动） */
export function useGroupAt(env: string, id: string | undefined, version: string | undefined) {
  const app = useAppId(env)
  return useQuery({
    ...options,
    queryKey: [...appsKeys.runGroups(env), app, id, 'detail', version],
    enabled: !!id && !!version && validVersion(version),
    queryFn: async ({ signal }) => {
      const row = await api.get<RunGroup>(path(env, id ?? ''), { signal, query: { version } })
      if (row?.id !== id || row.version !== version || !Array.isArray(row.members))
        throw unavailable()
      return row
    },
  })
}

function checked(row: RunGroup, id: string, version?: string) {
  if (row?.id !== id || !row.revision || (version !== undefined && row.version !== version))
    throw unavailable()
  return row
}

/** 覆盖当前版本；修订不一致时服务端返回 409，草稿留在抽屉里 */
export const updateRunGroup = async (env: string, id: string, body: GroupEdit) =>
  checked(await api.put<RunGroup>(path(env, id), body), id)

export const createRunGroupVersion = async (
  env: string,
  id: string,
  body: GroupEdit & { version: string },
  idempotencyKey: string,
) =>
  checked(
    await api.post<RunGroup>(path(env, id) + '/versions', body, { idempotencyKey }),
    id,
    body.version,
  )

/** 删除运行组和它的全部版本；带上列表读到的修订，别人改过就不删 */
export const deleteRunGroup = (env: string, id: string, revision?: string) =>
  api.delete<{ deleted: boolean }>(path(env, id), { query: { revision } })
