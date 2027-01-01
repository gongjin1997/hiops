import type {
  DeploymentRecord,
  StackRecord,
  DeployTemplateVersionCreateRequest,
  TemplateParam,
  TemplateVersionList,
  TemplateVersionRow,
} from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { envApi, envHref } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { appsKeys, type DeployTemplate, type TemplateStep } from '../api'
import L from './messages.json'

export type Draft = {
  name: string
  version: string
  description: string
  steps: TemplateStep[]
  parameters: TemplateParam[]
}
export type Selection = { version?: string; revision?: string }

/** 至少有一个启用的步骤才能部署。 */
export const runnable = (steps: TemplateStep[]) => steps.some((step) => !step.disable)

export const versionHref = (env: string, id: string, version: string, revision?: string) =>
  envHref(
    env,
    'apps/templates/' +
      enc(id) +
      '/versions/' +
      enc(version) +
      (revision === undefined ? '' : '/revisions/' + enc(revision)),
  )
export type TemplateChoice = { id: string; version: string; kind?: 'group'; revision?: string }
export const deploymentQuery = ({ id, version, kind, revision }: TemplateChoice) => ({
  templateId: id,
  templateVersion: version,
  ...(kind ? { templateKind: kind } : {}),
  ...(revision ? { sourceRevision: revision } : {}),
})
export function deployHref(env: string, choice: TemplateChoice, serviceName?: string) {
  const query = new URLSearchParams(deploymentQuery(choice))
  if (serviceName) query.set('serviceName', serviceName)
  return envHref(env, 'apps/records/new?' + query)
}

/** 只复用来源和关联服务。新建时按当前权限重新解析参数。 */
export function redeployHref(env: string, row: DeploymentRecord | StackRecord) {
  if (row.foundationState) return envHref(env, 'apps/templates/software?view=instances')
  const group = 'kind' in row ? row.kind === 'run-group' : !!row.runGroupId
  const id = 'sourceId' in row ? row.sourceId : group ? row.runGroupId : row.templateId
  const version =
    'sourceVersion' in row ? row.sourceVersion : group ? row.runGroupVersion : row.templateVersion
  if (!id || !version) return
  const choice: TemplateChoice = { id, version }
  if (group) choice.kind = 'group'
  else choice.revision = 'sourceId' in row ? row.sourceRevision : row.templateRevision
  return deployHref(env, choice, row.serviceName)
}

export function validVersion(value: string) {
  return (
    !!value &&
    value !== '.' &&
    value !== '..' &&
    value === value.trim() &&
    [...value].length <= 64 &&
    !/[\\/?#\p{Cc}]/u.test(value)
  )
}

const path = (env: string, id: string) => envApi(env, '/deploy/templates/' + enc(id))
const fresh = { gcTime: 0, staleTime: 0, retry: false, refetchOnWindowFocus: false } as const

export const versionsKey = (env: string, id: string) => [...appsKeys.template(env, id), 'versions']
export const useVersions = (env: string, id = '') =>
  useQuery({
    ...fresh,
    queryKey: versionsKey(env, id),
    enabled: !!id,
    queryFn: ({ signal }) => api.get<TemplateVersionList>(path(env, id) + '/versions', { signal }),
  })

/** 模板某个版本的内容；带修订时读堆栈创建时的那一份，都不带时读当前版本。 */
export const templateOptions = (
  env: string,
  id: string,
  { version, revision }: Selection = {},
) => ({
  ...fresh,
  queryKey: [...appsKeys.template(env, id), 'detail', version, revision],
  enabled: !!id,
  queryFn: async ({ signal }: { signal: AbortSignal }) => {
    if ((version !== undefined && !validVersion(version)) || (revision !== undefined && !version))
      throw new Error(L.unavailable)
    const url = path(env, id) + (version === undefined ? '' : '/versions/' + enc(version))
    const detail = await api.get<DeployTemplate>(url, { signal, query: { revision } })
    if (
      detail.id !== id ||
      (version !== undefined && detail.version !== version) ||
      (revision !== undefined && detail.revision !== revision)
    )
      throw new Error(L.unavailable)
    return detail
  },
})

export const useDetail = (env: string, id = '', selection?: Selection) =>
  useQuery(templateOptions(env, id, selection))

export function createVersion(
  env: string,
  id: string,
  edit: DeployTemplateVersionCreateRequest,
  idempotencyKey: string,
) {
  return api.post<DeployTemplate>(path(env, id) + '/versions', edit, { idempotencyKey })
}

/** 删除一个历史版本。带上版本表里这一行的修订，版本变过就返回 409。 */
export const deleteVersion = (
  env: string,
  id: string,
  { version, revision }: Pick<TemplateVersionRow, 'version' | 'revision'>,
) => api.delete<unknown>(path(env, id) + '/versions/' + enc(version), { query: { revision } })
