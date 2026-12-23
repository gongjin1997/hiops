import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { ApiError, isApiError } from '@/lib/request/errors'
import L from './messages.json'

export interface Candidate {
  id: string
  name: string
  revision: number
}
interface Config {
  endpoint: string
  bucket: string
  region?: string
  signatureVersion: 'v4'
}
export interface Store extends Candidate {
  envId: string
  config: Config
  hasCredentials: boolean
}
export interface Binding {
  function: 'file_collect'
  revision: number
  storeId: string
  stores: Candidate[]
}
export interface SaveStore {
  envId: string
  name: string
  config: Config
  credentials?: { accessKey: string; secretKey: string }
}
export interface Selection {
  revision: number
  storeId: string
  storeRevision: number
}

const base = '/system/integrations/object-stores'
const path = (env: string) => envApi(env, '/integrations/storage-bindings/file_collect')
const itemPath = (id: string) => base + '/' + enc(id)
export const registryKey = (actor: string) => ['platform', 'object-stores', actor] as const
export const bindingKey = (env: string) => [env, 'storage-bindings', 'file_collect'] as const

function requireValid(valid: unknown): asserts valid {
  if (!valid) throw new Error(L.readError)
}
function candidate({ id, name, revision }: Candidate): Candidate {
  requireValid(
    typeof id === 'string' &&
      id &&
      typeof name === 'string' &&
      name &&
      Number.isSafeInteger(revision) &&
      revision > 0,
  )
  return { id, name, revision }
}
function entry(raw: Store): Store {
  const { envId, config, hasCredentials } = raw
  const { endpoint, bucket, region = '', signatureVersion } = config
  requireValid(
    typeof envId === 'string' &&
      envId &&
      typeof hasCredentials === 'boolean' &&
      typeof endpoint === 'string' &&
      typeof bucket === 'string' &&
      typeof region === 'string' &&
      signatureVersion === 'v4',
  )
  return {
    ...candidate(raw),
    envId,
    config: { endpoint, bucket, region, signatureVersion },
    hasCredentials,
  }
}

// Project before caching or rendering. Environment consumers never receive connection fields.
function selection(raw: Binding, env: string): Binding {
  const { revision, storeId, stores } = raw
  requireValid(
    raw.function === 'file_collect' &&
      Number.isSafeInteger(revision) &&
      revision >= 0 &&
      typeof storeId === 'string' &&
      Array.isArray(stores) &&
      (!('envId' in raw) || raw.envId === env),
  )
  const safe = stores.map((item) => {
    requireValid(!('envId' in item) || item.envId === env)
    return candidate(item)
  })
  const ids = new Set(safe.map((s) => s.id))
  requireValid(ids.size === safe.length && (!storeId || (revision > 0 && ids.has(storeId))))
  return { function: 'file_collect', revision, storeId, stores: safe }
}

async function read<T>(get: () => Promise<T>): Promise<T> {
  try {
    return await get()
  } catch (error) {
    // Do not put server messages, credentials or endpoints from error envelopes into query state.
    throw new ApiError(isApiError(error) ? error.status : 0, L.readError)
  }
}

export const fileStores = {
  list: (signal: AbortSignal) =>
    read(async () => {
      const { items } = await api.get<{ items: Store[] }>(base, { signal })
      requireValid(Array.isArray(items) && new Set(items.map((i) => i.id)).size === items.length)
      return items.map(entry)
    }),
  binding: (env: string, signal: AbortSignal) =>
    read(async () => selection(await api.get<Binding>(path(env), { signal }), env)),
  async save(old: Store | undefined, body: SaveStore, idempotencyKey: string, signal: AbortSignal) {
    const options = { idempotencyKey, signal }
    requireValid(!old || old.envId === body.envId)
    const row = entry(
      old
        ? await api.put<Store>(itemPath(old.id), { ...body, revision: old.revision }, options)
        : await api.post<Store>(base, body, options),
    )
    requireValid(
      row.envId === body.envId &&
        row.name === body.name &&
        row.hasCredentials &&
        (old ? row.id === old.id && row.revision === old.revision + 1 : row.revision === 1),
    )
    return row
  },
  async remove(row: Store, idempotencyKey: string, signal: AbortSignal) {
    const result = await api.delete<{ id: string }>(itemPath(row.id), {
      body: { revision: row.revision },
      idempotencyKey,
      signal,
    })
    requireValid(result?.id === row.id)
  },
  async test(row: Store, signal: AbortSignal) {
    const result = await api.post<{ revision: number; passed: boolean }>(
      itemPath(row.id) + '/test',
      { revision: row.revision },
      { signal },
    )
    requireValid(result?.revision === row.revision && typeof result.passed === 'boolean')
    return result.passed
  },
  async bind(env: string, input: Selection, idempotencyKey: string, signal: AbortSignal) {
    const next = selection(
      await api.put<Binding>(path(env), input, { idempotencyKey, signal }),
      env,
    )
    requireValid(
      next.revision === input.revision + 1 &&
        next.storeId === input.storeId &&
        (!input.storeId ||
          next.stores.some((s) => s.id === input.storeId && s.revision === input.storeRevision)),
    )
    return next
  },
}

export function problem(error: unknown, fallback: string, environment = false) {
  const status = isApiError(error) ? error.status : 0
  if (status === 403 || status === 401) return L.denied
  if (status === 404) return L.missing
  if (status === 409) return environment ? L.bindingConflict : L.conflict
  if (status === 422 || status === 400) return environment ? L.bindingInvalid : L.invalid
  return fallback
}
