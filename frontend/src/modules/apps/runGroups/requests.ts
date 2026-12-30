// 组合模板的版本（页面设计「组合模板」）：读取指定版本、版本表，修改当前版本、另存新版本和删除。
import type {
  DeployRunGroupUpdateRequest,
  DeployRunGroupVersionCreateRequest,
  GroupDeployment,
  RunGroupMember,
  RunGroupVersionList,
} from '@/api/schema'
import { useQuery, keepPreviousData } from '@tanstack/react-query'
import { useState, useEffect } from 'react'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { appsKeys, type RunGroup } from '../api'

const path = (env: string, id: string) => envApi(env, '/deploy/run-groups/' + enc(id))
const options = { gcTime: 0, staleTime: 0, retry: false, refetchOnWindowFocus: false } as const

export const useGroupVersions = (env: string, id = '') =>
  useQuery({
    ...options,
    queryKey: [...appsKeys.runGroups(env), id, 'versions'],
    enabled: !!id,
    queryFn: ({ signal }) => api.get<RunGroupVersionList>(path(env, id) + '/versions', { signal }),
  })

export function useGroupRecord(env: string, id: string, version?: string) {
  return useQuery({
    ...options,
    enabled: !!id,
    queryKey: [...appsKeys.runGroups(env), id, 'detail', version],
    queryFn: ({ signal }) =>
      api.get<RunGroup>(path(env, id), { signal, query: version ? { version } : undefined }),
  })
}

export function useGroupAt(env: string, group: RunGroup, version: string) {
  const history = version !== group.version
  const query = useGroupRecord(env, history ? group.id : '', version)
  const selected = history ? query.data : group
  return { history, deployment: selected?.deployment, query }
}

/** 覆盖当前版本；修订不一致时服务端返回 409，草稿留在抽屉里 */
export const updateRunGroup = (env: string, id: string, body: DeployRunGroupUpdateRequest) =>
  api.put<RunGroup>(path(env, id), body)

export const createRunGroupVersion = (
  env: string,
  id: string,
  body: DeployRunGroupVersionCreateRequest,
  idempotencyKey: string,
) => api.post<RunGroup>(path(env, id) + '/versions', body, { idempotencyKey })

/** 删除组合模板和它的全部版本；带上列表读到的修订，别人改过就不删 */
export const deleteRunGroup = (env: string, id: string, revision: string) =>
  api.delete<{ deleted: boolean }>(path(env, id), { query: { revision } })

/** 已保存的定义用详情带回的预览。修改成员时一次提交草稿，等待期间只能沿用相同版本的名称。 */
export function useGroupDraft(env: string, members: RunGroupMember[], group?: RunGroup) {
  const complete = members.length > 0 && members.every((m) => m.templateId && m.templateVersion)
  const saved = members === group?.members ? group?.deployment : undefined
  const [ready, setReady] = useState<RunGroupMember[]>()
  const enabled = complete && !saved
  useEffect(() => {
    if (!enabled) return
    const handle = setTimeout(() => setReady(members), 180)
    return () => clearTimeout(handle)
  }, [members, enabled])
  const current = enabled && ready === members
  const query = useQuery({
    ...options,
    queryKey: [env, 'apps', 'preview-group', ready],
    enabled: current,
    placeholderData: keepPreviousData,
    queryFn: ({ signal }) =>
      api.post<GroupDeployment>(path(env, 'preview'), { members: ready }, { signal }),
  })
  const labels = query.data?.members ?? group?.deployment?.members
  return {
    name: (member: RunGroupMember) =>
      labels?.find(
        (m) => m.templateId === member.templateId && m.templateVersion === member.templateVersion,
      )?.templateName,
    deployment:
      saved ?? (current && !query.isPlaceholderData && !query.error ? query.data : undefined),
    loading: enabled && (!current || query.isFetching),
    error: current ? query.error : undefined,
    retry: query.refetch,
  }
}
