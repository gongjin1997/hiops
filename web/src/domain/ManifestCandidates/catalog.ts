import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import L from './messages.json'

type Entry = Record<string, unknown>
const row = (v: unknown): v is Entry => !!v && typeof v === 'object' && !Array.isArray(v)
const clean = (s: unknown): s is string =>
  typeof s === 'string' && !!s && s === s.trim() && !/\p{Cc}/u.test(s)
const id = (s: unknown): s is string => clean(s) && s !== '.' && s !== '..' && !s.includes('/')
const belongs = (item: Entry, env: string) =>
  [item.envId, item.environmentId, item.projectId].every(
    (value) => value == null || value === '' || value === env,
  )

export type Target = { env: string; service: string; revisionId: string }
export type Version = { name?: string; id: string; version: string; product: string; scope: string }
export type Snapshot = { product: string; ref: string; name: string }
export type Page<T> = { items: T[]; nextCursor?: string }
export type Sources = { versions: Page<Version>; sourceId?: string }
export type Request = { signal: AbortSignal; current: () => boolean }
export class InvalidSource extends Error {}

export const validTarget = (t: Target) => id(t.service) && clean(t.revisionId)
export const manifestPath = (t: Target) => envApi(t.env, '/k8s/manifests/' + enc(t.service))

function items(data: unknown): Entry[] {
  if (!row(data) || !Array.isArray(data.items) || !data.items.every(row))
    throw new InvalidSource(L.invalid)
  return data.items
}

async function get(path: string, { signal, current }: Request) {
  if (!current()) throw new InvalidSource(L.denied)
  const data = await api.get<unknown>(path, {
    expectedStatus: 200,
    signal,
    get skipAuthRedirect() {
      return !current()
    },
  })
  if (!current()) throw new InvalidSource(L.denied)
  return data
}

function version(item: Entry, env: string): Version | undefined {
  // 环境版本列表和详情在服务端限定就绪状态，旧响应不带 status。
  if (
    !id(item.id) ||
    !clean(item.product) ||
    !clean(item.version) ||
    (item.status !== undefined && item.status !== 'ready') ||
    !belongs(item, env)
  )
    return
  if (item.scope === 'platform' || (item.scope === 'env_local' && item.envId === env)) {
    return {
      id: item.id,
      product: item.product,
      version: item.version,
      scope: item.scope,
      name: clean(item.name) ? item.name : undefined,
    }
  }
}

export function catalog(data: unknown, env: string, sourceId?: string) {
  const versions = items(data)
    .map((value) => version(value, env))
    .filter((v): v is Version => !!v)
  if (new Set(versions.map((v) => v.id)).size !== versions.length)
    throw new InvalidSource(L.invalid)
  if (!sourceId) return versions
  const source = versions.find((v) => v.id === sourceId)
  if (!source) throw new InvalidSource(L.product)
  return versions.filter((v) => v.product === source.product)
}

export function snapshots(data: unknown, env: string): Snapshot[] {
  const found = new Map<string, Snapshot>()
  for (const project of items(data)) {
    const { paramSnapshotId: ref, product, name } = project
    if (!id(ref) || ref === 'current' || !clean(product) || project.envId !== env) continue
    if (found.has(ref) && found.get(ref)?.product !== product) throw new InvalidSource(L.parameters)
    found.set(ref, { ref, product, name: clean(name) ? name : ref })
  }
  return [...found.values()]
}

async function candidates(
  t: Target,
  path: 'versions' | 'snapshots',
  query: Record<string, string>,
  request: Request,
) {
  if (!validTarget(t) || !request.current()) throw new InvalidSource(L.denied)
  const result = await api.get<unknown>(manifestPath(t) + '/preview/' + path, {
    query: { revisionId: t.revisionId, ...query, limit: 20 },
    signal: request.signal,
    expectedStatus: 200,
    headers: { 'Cache-Control': 'no-store' },
    get skipAuthRedirect() {
      return !request.current()
    },
  })
  if (!request.current()) throw new InvalidSource(L.denied)
  const rows = items(result)
  const next = row(result) && result.nextCursor
  if (
    !row(result) ||
    Object.keys(result).some((k) => k !== 'items' && k !== 'nextCursor') ||
    rows.length > 20 ||
    (next !== undefined && (!clean(next) || !rows.length))
  )
    throw new InvalidSource(L.invalid)
  return { rows, nextCursor: next }
}

export async function versionPage(
  t: Target,
  sourceId: string | undefined,
  q: string,
  cursor: string,
  request: Request,
): Promise<Page<Version>> {
  // 服务端按已存修订独立核验来源，不要求来源出现在当前页。
  const page = await candidates(t, 'versions', { q, cursor }, request).catch((error) => {
    if (sourceId && isApiError(error) && error.status === 404) throw new InvalidSource(L.product)
    throw error
  })
  const valid = page.rows.filter(
    (v) =>
      typeof v.name === 'string' &&
      (v.scope === 'platform' ? v.envId === '' : v.scope === 'env_local' && v.envId === t.env) &&
      Object.keys(v).every((k) =>
        ['id', 'product', 'version', 'name', 'scope', 'envId'].includes(k),
      ),
  )
  const sourceHere = sourceId && page.rows.some((v) => v.id === sourceId)
  const versions = catalog({ items: valid }, t.env, sourceHere ? sourceId : undefined)
  if (sourceId && new Set(versions.map((v) => v.product)).size > 1)
    throw new InvalidSource(L.product)
  if (page.rows.length && !versions.length) throw new InvalidSource(L.version)
  return { items: versions, nextCursor: page.nextCursor }
}

export async function snapshotPage(
  t: Target,
  choice: Version,
  q: string,
  cursor: string,
  request: Request,
): Promise<Page<Snapshot>> {
  const page = await candidates(t, 'snapshots', { versionId: choice.id, q, cursor }, request)
  // 只接受本环境同产品的工程引用。current 是单独的显式选项，不能来自候选。
  const projects = page.rows.filter(
    (p) =>
      p.envId === t.env &&
      p.product === choice.product &&
      id(p.projectId) &&
      typeof p.name === 'string' &&
      id(p.paramSnapshotId) &&
      p.paramSnapshotId.toLowerCase() !== 'current' &&
      Object.keys(p).every((k) =>
        ['projectId', 'name', 'envId', 'product', 'paramSnapshotId'].includes(k),
      ),
  )
  const items = snapshots({ items: projects }, t.env)
  if (
    items.length !== projects.length ||
    new Set(projects.map((p) => p.projectId)).size !== projects.length
  )
    throw new InvalidSource(L.parameters)
  return { items, nextCursor: page.nextCursor }
}

export async function sources(t: Target, request: Request): Promise<Sources> {
  if (!validTarget(t)) throw new InvalidSource(L.revision)
  const response = await get(manifestPath(t) + '/revisions', request)
  const hits = items(response).filter((r) => r.id === t.revisionId)
  const r = hits[0]
  if (
    hits.length !== 1 ||
    !row(response) ||
    !belongs(response, t.env) ||
    (response.serviceName !== undefined && response.serviceName !== t.service) ||
    r.envId !== t.env ||
    !belongs(r, t.env) ||
    r.serviceName !== t.service ||
    (r.status !== 'active' && r.status !== 'superseded')
  )
    throw new InvalidSource(L.revision)
  const source = r.sourceVersionId
  if (source != null && source !== '' && !id(source)) throw new InvalidSource(L.product)
  const sourceId = clean(source) ? source : undefined
  const versions = await versionPage(t, sourceId, '', '', request)
  return { versions, sourceId }
}

export async function checkVersion(t: Target, choice: Version, request: Request) {
  const data = await get('/system/product-versions/' + enc(choice.id), request)
  const actual = row(data) && version(data, t.env)
  if (
    !actual ||
    actual.id !== choice.id ||
    actual.product !== choice.product ||
    actual.version !== choice.version ||
    actual.scope !== choice.scope ||
    !row(data) ||
    !Array.isArray(data.services) ||
    !data.services.some((s) => row(s) && s.name === t.service && s.deployMode === 'container')
  ) {
    throw new InvalidSource(L.version)
  }
  return choice
}
