import { readHostSteps } from '../hostOperations/accounts'
import { useRef } from 'react'
import { useQuery } from '@tanstack/react-query'
import { envApi, envHref, useCurrentEnvironment } from '@/lib/env'
import { api, enc, newIdempotencyKey, type RequestOptions } from '@/lib/request/client'
import { appsKeys, type DeployTemplate, type TemplateParam, type TemplateStep } from '../api'
import L from './messages.json'

export type TemplateVersion = {
  version: string
  revision: string
  description: string
  stepCount: number
  deployCount: number
  runGroups: { id: string; name: string; version?: string }[]
  updatedBy: string
  updatedAt: string
  current: boolean
  readOnly: boolean
  sourceVersionId?: string
}

export interface VersionList {
  templateId: string
  currentVersion: string
  revision: string
  items: TemplateVersion[]
}
export type Draft = {
  name: string
  version: string
  description: string
  steps: TemplateStep[]
  parameters: TemplateParam[]
}
export type VersionEdit = Draft & { expectedRevision: string; baseVersion: string }
export type Selection = { version?: string; revision?: string }

export const hasCommon = (steps?: TemplateStep[]) =>
  !!steps?.some((s) => s.type?.trim().toLowerCase() === 'common')
export const product = (row?: { readOnly?: boolean; sourceVersionId?: string }) =>
  !!(row?.readOnly || row?.sourceVersionId)
export const hasRevision = (value: unknown): value is string =>
  typeof value === 'string' && !!value.trim()

export const versionHref = (env: string, id: string, version: string, revision?: string) =>
  envHref(
    env,
    'apps/templates/' +
      enc(id) +
      '/versions/' +
      enc(version) +
      (revision === undefined ? '' : '/revisions/' + enc(revision)),
  )
export const deployHref = (env: string, id: string, version: string) =>
  envHref(
    env,
    'apps/stacks/new?' + new URLSearchParams({ templateId: id, templateVersion: version }),
  )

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
export function useAppId(env: string) {
  const current = useCurrentEnvironment().env
  return current?.id === env ? current.appId : undefined
}
export function useVersions(env: string, id: string | undefined) {
  const app = useAppId(env)
  return useQuery({
    queryKey: [...appsKeys.template(env, id ?? ''), app, 'versions'],
    enabled: !!id,
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    queryFn: async ({ signal }) => {
      const list = await api.get<VersionList>(path(env, id ?? '') + '/versions', { signal })
      if (!Array.isArray(list?.items)) throw new Error(L.unavailable)
      if (
        list.items.length &&
        (list.templateId !== id ||
          new Set(list.items.map((item) => item.version)).size !== list.items.length ||
          list.items.filter((item) => item.current).length !== 1 ||
          !list.items.some(
            (item) =>
              item.current &&
              item.version === list.currentVersion &&
              item.revision === list.revision,
          ))
      )
        throw new Error(L.unavailable)
      return list
    },
  })
}

export function templateOptions(
  env: string,
  app: string | undefined,
  id: string,
  { version, revision }: Selection = {},
) {
  return {
    queryKey: [...appsKeys.template(env, id), app, 'detail', version, revision],
    enabled: !!id,
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    queryFn: async ({ signal }: { signal: AbortSignal }) => {
      if (
        (version !== undefined && !validVersion(version)) ||
        (revision !== undefined && (!version || !hasRevision(revision)))
      )
        throw new Error(L.unavailable)
      const url = path(env, id) + (version === undefined ? '' : '/versions/' + enc(version))
      const row = await api.get<DeployTemplate>(url, { signal, query: { revision } })
      if (
        row?.id !== id ||
        typeof row.version !== 'string' ||
        !row.version.trim() ||
        (version !== undefined && row.version !== version) ||
        (revision !== undefined && row.revision !== revision)
      )
        throw new Error(L.unavailable)
      return readHostSteps({ ...row, steps: row.steps ?? [], parameters: row.parameters ?? [] })
    },
  }
}

export function useDetail(env: string, id: string | undefined, selection?: Selection) {
  return useQuery(templateOptions(env, useAppId(env), id ?? '', selection))
}

export function checkSaved(saved: DeployTemplate, id: string, version: string) {
  if (saved?.id !== id || saved.version !== version || !hasRevision(saved.revision))
    throw new Error(L.invalidResponse)
  return readHostSteps(saved)
}

export async function createVersion(
  env: string,
  id: string,
  edit: VersionEdit,
  idempotencyKey: string,
  options?: Pick<RequestOptions, 'expectedStatus' | 'skipAuthRedirect'>,
) {
  if (
    !hasRevision(edit.expectedRevision) ||
    !edit.baseVersion ||
    !validVersion(edit.version) ||
    hasCommon(edit.steps)
  )
    throw new Error(L.unverified)
  const saved = await api.post<DeployTemplate>(path(env, id) + '/versions', edit, {
    idempotencyKey,
    ...options,
  })
  return checkSaved(saved, id, edit.version)
}

/** 删除一个历史版本。带上版本表里这一行的修订，版本变过就返回 409。 */
export async function deleteVersion(
  env: string,
  id: string,
  row: Pick<TemplateVersion, 'version' | 'revision'>,
) {
  if (!validVersion(row.version) || !hasRevision(row.revision)) throw new Error(L.unverified)
  const res = await api.delete<{ deleted?: boolean; version?: string }>(
    path(env, id) + '/versions/' + enc(row.version),
    { query: { revision: row.revision } },
  )
  if (res?.deleted !== true || res.version !== row.version) throw new Error(L.invalidResponse)
  return res
}

// 同一次提交即使响应丢失也复用原键。成功后、切换来源或更改请求体才开始下一次提交。
export function useIntent() {
  const last = useRef<{ input: string; key: string } | null>(null)
  return {
    key: (...parts: unknown[]) => {
      const input = JSON.stringify(parts)
      if (last.current?.input !== input) last.current = { input, key: newIdempotencyKey() }
      return last.current.key
    },
    reset: () => {
      last.current = null
    },
  }
}
