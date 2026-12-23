import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import L from './messages.json'

type Row = Record<string, unknown>
export type Revision = { id: string; revision: number; status: 'active' | 'superseded' }
export type Service = { name: string; active?: Revision }

const record = (v: unknown): v is Row => !!v && typeof v === 'object' && !Array.isArray(v)
const identifier = (v: unknown): v is string =>
  typeof v === 'string' &&
  !!v &&
  v === v.trim() &&
  Array.from(v).length <= 128 &&
  !/\p{Cc}/u.test(v)
const belongs = (row: Row, env: string) =>
  [row.envId, row.environmentId, row.projectId].every((id) => id === undefined || id === env)

function rows(data: unknown, env: string, name?: string): unknown[] {
  if (
    !record(data) ||
    !Array.isArray(data.items) ||
    !belongs(data, env) ||
    (name && data.serviceName !== undefined && data.serviceName !== name)
  )
    throw new Error(L.inconsistent)
  return data.items
}

// 两个接口都可能含清单正文。只返回选择所需的标识、序号和状态。
function revision(value: unknown, env: string, service: string): Revision | undefined {
  if (
    !record(value) ||
    value.envId !== env ||
    !belongs(value, env) ||
    value.serviceName !== service ||
    !identifier(value.id) ||
    typeof value.revision !== 'number' ||
    !Number.isSafeInteger(value.revision) ||
    value.revision < 1 ||
    (value.status !== 'active' && value.status !== 'superseded')
  )
    return
  return { id: value.id, revision: value.revision, status: value.status }
}

export function services(data: unknown, env: string): Service[] {
  const list = rows(data, env)
  const activeIds = new Set<string>()
  const result = new Map<string, Service>()
  for (const row of list) {
    if (!record(row) || !belongs(row, env)) continue
    const name = row.serviceName
    if (
      !identifier(name) ||
      name.includes('/') ||
      name === '.' ||
      name === '..' ||
      row.totalRevisions === 0
    )
      continue
    if (result.has(name)) throw new Error(L.inconsistent)
    const active = revision(row.activeRevision, env, name)
    if (row.activeRevision != null && active?.status !== 'active') continue
    if (active && activeIds.has(active.id)) throw new Error(L.inconsistent)
    if (active) activeIds.add(active.id)
    const pending = row.latestPending
    if (
      pending != null &&
      (!record(pending) ||
        pending.envId !== env ||
        !belongs(pending, env) ||
        pending.serviceName !== name)
    )
      continue
    result.set(name, { name, active })
  }
  if (list.length && !result.size) throw new Error(L.inconsistent)
  return [...result.values()]
}

export function revisions(data: unknown, env: string, service: Service): Revision[] {
  const result: Revision[] = []
  const ids = new Set<string>()
  const numbers = new Set<number>()
  for (const row of rows(data, env, service.name)) {
    if (
      !record(row) ||
      row.envId !== env ||
      !belongs(row, env) ||
      row.serviceName !== service.name ||
      !identifier(row.id)
    ) {
      throw new Error(L.inconsistent)
    }
    if (ids.has(row.id)) throw new Error(L.inconsistent)
    ids.add(row.id)
    if (row.status !== 'active' && row.status !== 'superseded') continue
    const item = revision(row, env, service.name)
    if (!item || numbers.has(item.revision)) throw new Error(L.inconsistent)
    numbers.add(item.revision)
    if (
      item.status === 'active' &&
      (!service.active ||
        service.active.id !== item.id ||
        service.active.revision !== item.revision)
    )
      throw new Error(L.inconsistent)
    result.push(item)
  }
  if (service.active && !result.some((item) => item.status === 'active'))
    throw new Error(L.inconsistent)
  return result
}

export async function readCatalog(
  env: string,
  service: Service | undefined,
  signal: AbortSignal,
  current: () => boolean,
) {
  const path = '/k8s/manifests' + (service ? '/' + enc(service.name) + '/revisions' : '')
  const data = await api.get<unknown>(envApi(env, path), {
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted || !current()
    },
  })
  return service ? { revisions: revisions(data, env, service) } : { services: services(data, env) }
}

export function failure(error: unknown) {
  if (isApiError(error)) {
    if (error.status === 403) return L.denied
    if (error.status === 404) return L.unavailable
  } else if (error instanceof Error && error.message === L.inconsistent) return L.inconsistent
  return L.failed
}
