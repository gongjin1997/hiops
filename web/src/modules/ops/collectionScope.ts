import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError, type ApiError } from '@/lib/request/errors'
import { validDirectory } from './collection'
import T from './i18n/zh-CN/collect.json'

export interface DirectoryChoice {
  id: string
  revision: number
  name: string
}

// Only these three fields belong in the operator's query cache.
async function readChoices(env: string, signal: AbortSignal) {
  const result = await api.get<{ items: DirectoryChoice[] }>(
    envApi(env, '/ops/file-collect/directories/candidates'),
    { signal },
  )
  signal.throwIfAborted()
  if (!Array.isArray(result?.items)) throw new Error(T.scopeFailed)
  const ids = new Set<string>()
  return result.items.map((item) => {
    if (
      !item ||
      !validDirectory(item.id, item.revision) ||
      ids.has(item.id) ||
      typeof item.name !== 'string' ||
      !item.name.trim() ||
      item.name !== item.name.trim() ||
      [...item.name].length > 128 ||
      /[\\/\p{Cc}\p{Cs}]/u.test(item.name)
    )
      throw new Error(T.scopeFailed)
    ids.add(item.id)
    return { id: item.id, name: item.name, revision: item.revision }
  })
}

export function useCollectionChoices(env: string, actor: string, enabled: boolean) {
  return useQuery({
    queryKey: [env, 'ops', 'collectionDirectories', actor, enabled],
    queryFn: ({ signal }) => readChoices(env, signal),
    enabled,
    gcTime: 0,
    staleTime: Infinity,
    refetchOnMount: 'always',
    retry: false,
  })
}

export function currentChoice(list: DirectoryChoice[], selected: DirectoryChoice) {
  return list.some(
    (d) => d.id === selected.id && d.revision === selected.revision && d.name === selected.name,
  )
}

export function scopeFailure(error: unknown) {
  if (isApiError(error) && error.status === 403) return T.scopeDenied
  if (isApiError(error) && error.status === 404) return T.scopeMissing
  return T.scopeFailed
}

export type CollectErrors = Partial<
  Record<'name' | 'hosts' | 'path' | 'directory' | 'tailBytes' | 'form', string>
>

export function collectErrors(err: ApiError, directory: boolean, tail: boolean): CollectErrors {
  if (err.code === 'production_confirm_required') return { form: T.confirmAgain }
  if (err.status === 403) return { form: T.forbidden }
  if (err.status === 409 && Array.isArray(err.details.violations)) {
    const codes = err.details.violations.map((v) => v?.code)
    if (codes.includes('collection_options_unavailable')) return { form: T.optionsUnavailable }
    if (codes.includes('storage_unavailable')) return { form: T.storageUnavailable }
    if (codes.includes('collection_unavailable')) return { form: T.unavailable }
  }
  if (directory && (err.status === 404 || err.status === 409)) {
    return { directory: err.status === 404 ? T.revoked : T.revisionChanged }
  }
  const errors: CollectErrors = {}
  for (const { field, message } of err.fieldErrors) {
    if (field === 'directoryId' || field === 'directoryRevision')
      errors.directory = T.revisionChanged
    else if (field === 'tailBytes' && tail) errors.tailBytes = T.tailError
    else if (field === 'executeUser') continue
    else if (field === 'path' || field === 'hosts' || field === 'name') {
      const fallback = {
        path: directory ? T.relativeError : T.pathError,
        hosts: T.hostError,
        name: T.nameError,
      }
      const text =
        directory || tail || !message || /[\\/]/.test(message) ? fallback[field] : message
      errors[field] = [errors[field], text].filter(Boolean).join(' ')
    } else errors.form = T.rejected
  }
  return Object.keys(errors).length ? errors : { form: T.rejected }
}
