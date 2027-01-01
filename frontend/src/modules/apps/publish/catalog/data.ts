import { useQuery } from '@tanstack/react-query'
import type { CatalogArtifact as Artifact, ConfigFileRevision, CatalogNode } from '@/api/schema'
import { matches } from '@/domain/RepositoryFiles/upload'
import { validSegment } from '@/lib/request/identifiers'
import { validArtifact, releasePackages } from '@/domain/RepositoryFiles/catalog'
import { belongsToEnv, envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import type { ReleaseInput } from '../api'
import type { Access } from './access'
import { applicationOf, eligible, sameOwner } from './ownership'
import {
  readInstallation,
  stableNodes,
  type Installation,
  type Option,
} from '../nodeSelection/installation'
import T from '../nodeSelection/text.json'
import L from './messages.json'
import { MAX_RELEASE_NODES } from '../nodeLimit'

export type { Artifact }
export type Revision = Pick<
  ConfigFileRevision,
  'id' | 'versionId' | 'application' | 'version' | 'name'
>
type Scope = Pick<Access, 'env' | 'current'>
type Config = Pick<Revision, 'id' | 'name' | 'application'> & { versions: Revision[] }
export const fresh = { gcTime: 0, staleTime: 0, retry: false, refetchOnWindowFocus: false }
const base = (s: Access) => [s.env, 'release', 'catalog', s.key] as const
export function check(s: Scope, signal: AbortSignal) {
  if (!s.current() || signal.aborted) throw new Error(L.denied)
}
export async function list<T>(
  s: Scope,
  path: string,
  signal: AbortSignal,
  query?: Record<string, string | undefined>,
) {
  check(s, signal)
  const value = await api.get<{ items: T[] }>(envApi(s.env, path), {
    signal,
    query,
    headers: { 'Cache-Control': 'no-store' },
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted || !s.current()
    },
  })
  const rows = value?.items
  check(s, signal)
  if (
    !Array.isArray(rows) ||
    !belongsToEnv(value, s.env) ||
    rows.some((r) => !belongsToEnv(r, s.env))
  )
    throw new Error(L.invalid)
  return rows
}
export function unique<T>(rows: T[], key: (r: T) => string) {
  const ids = rows.map(key)
  if (new Set(ids).size !== rows.length || !ids.every(validSegment)) throw new Error(L.invalid)
  return rows
}
export function metadata(row: Artifact) {
  const packageFormat =
    row.packageFormat === 'executable' || row.packageFormat === 'elasticsearch-tar'
      ? row.packageFormat
      : undefined
  const createdBy = validSegment(row.createdBy) ? row.createdBy : undefined
  const createdAt =
    typeof row.createdAt === 'string' && Number.isFinite(Date.parse(row.createdAt))
      ? row.createdAt
      : undefined
  return { packageFormat, createdBy, createdAt } as const
}
export const formatName = (value?: string) =>
  value === 'executable' ? L.elf : value === 'elasticsearch-tar' ? L.manifest : undefined
export async function artifacts(s: Access, signal: AbortSignal) {
  if (!s.artifact) throw new Error(L.denied)
  return unique(
    (await list<Artifact>(s, '/artifacts', signal)).map((a) => {
      if (!validArtifact(a)) throw new Error(L.invalid)
      const { id, name, version, filename, size, sha256, fromVersion, platform } = a
      return { id, name, version, filename, size, sha256, fromVersion, platform, ...metadata(a) }
    }),
    (a) => a.id,
  )
}
export function revision(c: Revision): Revision {
  const { id, versionId, name, version } = c
  if (
    !validSegment(id) ||
    !validSegment(versionId) ||
    typeof name !== 'string' ||
    !name ||
    !Number.isSafeInteger(version) ||
    version < 1
  )
    throw new Error(L.invalid)
  return { id, name, version, versionId, application: applicationOf(c) }
}
// 元数据按文件名和修订号降序排列，配置正文仅由配置编辑页读取。
export async function configs(s: Scope, signal: AbortSignal) {
  const rows = await list<Revision>(s, '/config-center/files', signal, { revisions: 'all' })
  const files = new Map<string, Config>()
  for (const row of unique(rows.map(revision), (r) => r.versionId)) {
    const file = files.get(row.id)
    if (!file)
      files.set(row.id, {
        id: row.id,
        name: row.name,
        application: row.application,
        versions: [row],
      })
    else {
      if (
        row.name !== file.name ||
        !sameOwner(row, file) ||
        row.version >= file.versions[file.versions.length - 1].version
      )
        throw new Error(L.invalid)
      file.versions.push(row)
    }
  }
  return Array.from(files.values())
}
export async function availableNodes(s: Scope, signal: AbortSignal, application?: string) {
  const rows = await list<CatalogNode & { retiredAt?: string; installation?: Installation }>(
    s,
    '/nodes',
    signal,
    { application },
  )
  return unique(
    rows.filter(
      (n) =>
        n.projectId === s.env &&
        !n.disabledAt &&
        !n.retiredAt &&
        !n.releaseBlockedReason &&
        !['retired', 'disabled'].includes(n.status),
    ),
    (n) => n.id,
  )
}
export async function nodes(s: Access, signal: AbortSignal, application?: string) {
  if (!s.create) throw new Error(L.denied)
  const rows = await availableNodes(s, signal, application)
  return rows
    .map(({ id, name, address, installation, maintenance }) => ({
      ...(maintenance ? { maintenance: true } : {}),
      id,
      name,
      address,
      installation: readInstallation(installation, application),
    }))
    .filter((n) => n.installation?.state !== 'unavailable')
}
export function useCatalog(s: Access, application?: string, id?: string) {
  const a = useQuery({
    ...fresh,
    queryKey: [...releasePackages(s.env), s.key],
    enabled: s.artifact,
    queryFn: ({ signal }) => artifacts(s, signal),
  })
  const c = useQuery({
    ...fresh,
    queryKey: [...base(s), 'configs'],
    enabled: s.config,
    queryFn: ({ signal }) => configs(s, signal),
  })
  const visible =
    application && !c.error && !c.isFetching
      ? (c.data?.filter((row) => eligible(row, application)) ?? [])
      : []
  const chosen = visible.find((row) => row.id === id)
  const n = useQuery({
    ...fresh,
    queryKey: [...base(s), 'nodes', application],
    enabled: s.create && !!application,
    queryFn: ({ signal }) => nodes(s, signal, application),
  })
  const queries = [a, c, n].filter((r) => r.fetchStatus !== 'idle' || r.isError)
  return {
    a,
    c,
    n,
    chosen,
    visible,
    busy: queries.some((q) => q.isFetching),
    failed: queries.some((q) => q.isError),
  }
}

export async function verifyRelease(
  s: Access,
  body: ReleaseInput,
  file: Pick<Config, 'id' | 'name' | 'application'> | undefined,
  selected: Artifact | undefined,
  signal: AbortSignal,
  previous?: Option[],
) {
  // 配置版本选填：不选时服务端沿用上次成功发布的配置，这里就不核对配置文件。
  const config = body.configVersionId ? file : undefined
  if (
    !s.create ||
    (body.configVersionId && (!file || !eligible(file, body.application))) ||
    !selected ||
    selected.id !== body.artifactId ||
    !body.nodeIds.length ||
    body.nodeIds.length > MAX_RELEASE_NODES ||
    new Set(body.nodeIds).size !== body.nodeIds.length
  )
    throw new Error(L.invalid)
  const [options, currentNodes, currentFiles] = await Promise.all([
    artifacts(s, signal),
    nodes(s, signal, body.application),
    config ? configs(s, signal) : Promise.resolve([]),
  ])
  if (
    config &&
    !currentFiles.some(
      (r) =>
        r.id === config.id &&
        r.name === config.name &&
        sameOwner(config, r) &&
        r.versions.some((v) => v.versionId === body.configVersionId),
    )
  )
    throw new Error(L.invalid)
  if (previous && !stableNodes(body.nodeIds, previous, currentNodes, selected.id))
    throw new Error(T.stale)
  const artifact = options.find((a) => a.id === body.artifactId)
  if (
    !matches(selected, artifact) ||
    artifact?.packageFormat !== selected.packageFormat ||
    body.nodeIds.some((id) => !currentNodes.some((n) => n.id === id))
  )
    throw new Error(L.invalid)
  check(s, signal)
}
