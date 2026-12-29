import { readApplications } from '@/domain/ApplicationSelect/api'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import type { ArtifactOpt, ConfigOpt, ConfigVersionOpt, NodeOpt, ReleaseInput } from '../api'
import { applicationOf, eligible, type Ownership } from '../catalog/ownership'
import L from './messages.json'

type Scoped = { projectId?: string; envId?: string; environmentId?: string }
export type Version = ConfigVersionOpt & Ownership & { name: string; versionId: string }
export const validId = (value: unknown): value is string =>
  typeof value === 'string' &&
  !!value &&
  value === value.trim() &&
  !/[\p{Cc}\p{Cs}]/u.test(value) &&
  value !== '.' &&
  value !== '..'
const belongs = (r: Scoped, env: string) =>
  [r?.projectId, r?.environmentId, r?.envId].every((id) => id === undefined || id === env)
export function message(error: unknown) {
  return isApiError(error) && [401, 403, 404].includes(error.status) ? L.denied : L.unavailable
}

function unique<T>(items: T[], key: (t: T) => string) {
  const ids = items.map(key)
  if (new Set(ids).size !== ids.length || !ids.every(validId)) throw new Error(L.unavailable)
  return items
}

async function list<T>(env: string, path: string, signal: AbortSignal) {
  const data = await api.get<(T & Scoped)[] | (Scoped & { items: (T & Scoped)[] })>(
    envApi(env, path),
    {
      signal,
      expectedStatus: 200,
      headers: { 'Cache-Control': 'no-store' },
      get skipAuthRedirect() {
        return signal.aborted
      },
    },
  )
  const rows = Array.isArray(data) ? data : data?.items
  if (
    !Array.isArray(rows) ||
    !belongs(data as Scoped, env) ||
    rows.some((row) => !row || !belongs(row, env))
  )
    throw new Error(L.unavailable)
  return rows
}

async function applications(env: string, signal: AbortSignal) {
  const items: { id: string; name: string }[] = []
  const seen = new Set<string>()
  let cursor = ''
  do {
    const page = await readApplications(env, '', cursor, signal)
    if (!Array.isArray(page?.items) || signal.aborted || !belongs(page as Scoped, env))
      throw new Error(L.unavailable)
    for (const row of page.items) {
      if (!row || !belongs(row as Scoped, env) || !validId(row.id) || !validId(row.name))
        throw new Error(L.unavailable)
      if (!row.disabled) items.push({ id: row.id, name: row.name })
    }
    cursor = page.nextCursor ?? ''
    if (cursor && (!validId(cursor) || seen.has(cursor) || !page.items.length))
      throw new Error(L.unavailable)
    seen.add(cursor)
  } while (cursor)
  return unique(items, (x) => x.id)
}

// 配置目录与历史也有正文，选择器只持有可见的元数据。配置文件编号不能代替修订编号。
export async function versions(
  env: string,
  file: string,
  signal: AbortSignal,
  application?: string,
) {
  if (!validId(file)) throw new Error(L.invalid)
  const rows = await list<Version>(env, '/configs/' + enc(file) + '/versions', signal)
  return unique(
    rows.map((r) => {
      if (
        r.id !== file ||
        applicationOf(r) !== application ||
        !Number.isSafeInteger(r.version) ||
        r.version < 1 ||
        !validId(r.name)
      )
        throw new Error(L.unavailable)
      return {
        id: r.id,
        name: r.name,
        application,
        version: r.version,
        versionId: r.versionId,
      }
    }),
    (r) => r.versionId,
  )
}

export async function sources(env: string, signal: AbortSignal) {
  const [apps, raw] = await Promise.all([
    applications(env, signal),
    list<ArtifactOpt>(env, '/artifacts', signal),
  ])
  const artifacts = unique(
    raw.map(({ id, name, version }) => {
      if (!validId(name) || !validId(version)) throw new Error(L.unavailable)
      return { id, name, version }
    }),
    (r) => r.id,
  )
  return { apps, artifacts }
}

export async function inputs(env: string, signal: AbortSignal, application?: string) {
  const [raw, files] = await Promise.all([
    list<NodeOpt & { retiredAt?: string }>(env, '/nodes', signal),
    list<ConfigOpt & Ownership>(env, '/configs', signal),
  ])
  const nodes = unique(
    raw
      .filter(
        (n) =>
          n.projectId === env &&
          !n.disabledAt &&
          !n.retiredAt &&
          !n.releaseBlockedReason &&
          !['disabled', 'retired'].includes(n.status),
      )
      .map((n) => ({ id: n.id, name: n.name, ...(n.maintenance ? { maintenance: true } : {}) })),
    (r) => r.id,
  )
  const configs = unique(files, (f) => f.id).filter((f) =>
    application ? eligible(f, application) : applicationOf(f) === undefined,
  )
  const history: Awaited<ReturnType<typeof versions>> = []
  for (let i = 0; i < configs.length; i += 4) {
    if (signal.aborted) throw new Error(L.unavailable)
    const batch = await Promise.all(
      configs.slice(i, i + 4).map((file) => versions(env, file.id, signal, file.application)),
    )
    history.push(...batch.flat())
  }
  return { nodes, history: unique(history, (r) => r.versionId) }
}

export type Sources = Awaited<ReturnType<typeof sources>>
export type Inputs = Awaited<ReturnType<typeof inputs>>
export function validRelease(r: ReleaseInput, base: Sources, data: Inputs) {
  const ids = new Set(data.nodes.map((n) => n.id))
  return (
    base.apps.some((a) => a.id === r.application) &&
    base.artifacts.some((a) => a.id === r.artifactId) &&
    (!r.configVersionId ||
      data.history.some((v) => v.versionId === r.configVersionId && eligible(v, r.application))) &&
    r.nodeIds.every((id) => ids.has(id))
  )
}
