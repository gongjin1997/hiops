import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import type { NodeOpt, ReleaseInput } from '../api'
import type { Access } from './access'
import { applicationOf, eligible, sameOwner, type Ownership } from './ownership'
import {
  readInstallation,
  stableNodes,
  type Installation,
  type Option,
} from '../nodeSelection/installation'
import T from '../nodeSelection/text.json'
import L from './messages.json'
import { MAX_RELEASE_NODES } from '../nodeLimit'

type Format = 'executable' | 'elasticsearch-tar'
export type Artifact = {
  createdBy?: string
  createdAt?: string
  packageFormat?: Format
  id: string
  name: string
  filename: string
  version: string
  size: number
  sha256: string
}
export type Revision = Ownership & { id: string; name: string; version: number; versionId: string }
export type Configuration = Revision & { content: string }
type Scoped = { projectId?: string; environmentId?: string; envId?: string }
export const belongs = (r: Scoped, env: string) =>
  !!r && [r.projectId, r.environmentId, r.envId].every((v) => v === undefined || v === env)
export const valid = (v: unknown): v is string =>
  typeof v === 'string' &&
  !!v.trim() &&
  v.trim() === v &&
  v !== '.' &&
  v !== '..' &&
  !/[\\/\p{Cc}]/u.test(v)
export const fresh = { gcTime: 0, staleTime: 0, retry: false, refetchOnWindowFocus: false }
export const base = (s: Access) => [s.env, 'release', 'catalog', s.key] as const
export function check(s: Access, signal: AbortSignal) {
  if (!s.current() || signal.aborted) throw new Error(L.denied)
}
export function report(error: unknown, submitted = false) {
  if (isApiError(error) && [401, 403, 404].includes(error.status))
    return submitted ? L.unavailable : L.denied
  if (isApiError(error) && error.status === 409) return L.duplicate
  if (
    error instanceof Error &&
    [L.invalid, L.verifyFailed, L.denied, L.unconfirmed, L.checksumMissing].includes(error.message)
  )
    return error.message
  if (!submitted) return L.read
  return isApiError(error) && error.status >= 400 && error.status < 500 ? L.failed : L.unconfirmed
}

export async function list<T>(
  s: Access,
  path: string,
  signal: AbortSignal,
  environment?: string,
  application?: string,
) {
  check(s, signal)
  const value = await api.get<(T & Scoped)[] | (Scoped & { items: (T & Scoped)[] })>(
    envApi(s.env, path),
    {
      signal,
      query: { environment, application },
      headers: { 'Cache-Control': 'no-store' },
      expectedStatus: 200,
      get skipAuthRedirect() {
        return signal.aborted || !s.current()
      },
    },
  )
  const rows = Array.isArray(value) ? value : value?.items
  check(s, signal)
  if (
    !Array.isArray(rows) ||
    !belongs(value as Scoped, s.env) ||
    rows.some((r) => !belongs(r, s.env))
  )
    throw new Error(L.invalid)
  return rows
}
export function unique<T>(rows: T[], key: (r: T) => string) {
  if (new Set(rows.map(key)).size !== rows.length || rows.some((r) => !valid(key(r))))
    throw new Error(L.invalid)
  return rows
}
export function artifactOK(a: Artifact) {
  return (
    valid(a?.id) &&
    typeof a.name === 'string' &&
    !!a.name &&
    typeof a.version === 'string' &&
    !!a.version &&
    valid(a.filename) &&
    /^[a-f0-9]{64}$/.test(a.sha256) &&
    Number.isSafeInteger(a.size) &&
    a.size >= 0
  )
}
export function metadata(row: Artifact) {
  const packageFormat =
    row.packageFormat === 'executable' || row.packageFormat === 'elasticsearch-tar'
      ? row.packageFormat
      : undefined
  const createdBy =
    valid(row.createdBy) && row.createdBy !== 'migration' ? row.createdBy : undefined
  const createdAt =
    row.createdBy !== 'migration' &&
    typeof row.createdAt === 'string' &&
    Number.isFinite(Date.parse(row.createdAt))
      ? row.createdAt
      : undefined
  return { packageFormat, createdBy, createdAt }
}
export const formatName = (value?: Format) =>
  value === 'executable' ? L.elf : value === 'elasticsearch-tar' ? L.manifest : undefined
export async function artifacts(s: Access, signal: AbortSignal) {
  if (!s.artifact) throw new Error(L.denied)
  return unique(
    (await list<Artifact>(s, '/artifacts', signal)).map((a) => {
      if (!artifactOK(a)) throw new Error(L.invalid)
      const { id, name, version, filename, size, sha256 } = a
      return { id, name, version, filename, size, sha256, ...metadata(a) }
    }),
    (a) => a.id,
  )
}
export function revision(c: Revision): Revision {
  const { id, versionId, name, environment, version } = c
  if (
    !valid(id) ||
    !valid(versionId) ||
    typeof name !== 'string' ||
    !name ||
    typeof environment !== 'string' ||
    !environment ||
    !Number.isSafeInteger(version) ||
    version < 1
  )
    throw new Error(L.invalid)
  return { id, name, environment, version, versionId, application: applicationOf(c) }
}
export async function configs(
  s: Access,
  signal: AbortSignal,
  environment?: string,
  application?: string,
) {
  if (!s.config) throw new Error(L.denied)
  const rows = unique(
    (await list<Revision>(s, '/configs', signal, environment, application)).map(revision),
    (c) => c.id,
  )
  if (
    rows.some(
      (r) =>
        (environment && r.environment !== environment) ||
        (application && r.application !== application),
    )
  )
    throw new Error(L.invalid)
  return rows
}
export async function history(s: Access, file: Revision, signal: AbortSignal) {
  if (!s.config || !valid(file.id)) throw new Error(L.denied)
  const items = await list<Configuration>(s, '/configs/' + enc(file.id) + '/versions', signal)
  if (!items.length || new Set(items.map((v) => v.version)).size !== items.length)
    throw new Error(L.invalid)
  return unique(
    items.map((item) => {
      if (
        item.id !== file.id ||
        !sameOwner(item, file) ||
        item.name !== file.name ||
        typeof item.content !== 'string'
      )
        throw new Error(L.invalid)
      return { ...revision(item), content: item.content }
    }),
    (r) => r.versionId,
  ).sort((a, b) => b.version - a.version)
}
export async function nodes(s: Access, target: string, signal: AbortSignal, application?: string) {
  if (!s.create || !target) throw new Error(L.denied)
  const rows = await list<NodeOpt & { retiredAt?: string; installation?: Installation }>(
    s,
    '/nodes',
    signal,
    target,
    application,
  )
  return unique(
    rows
      .filter(
        (n) =>
          n.projectId === s.env &&
          n.environment === target &&
          !n.disabledAt &&
          !n.retiredAt &&
          !n.releaseBlockedReason &&
          !['retired', 'disabled'].includes(n.status),
      )
      .map(({ id, name, address, environment, installation, maintenance }) => ({
        ...(maintenance ? { maintenance: true } : {}),
        id,
        name,
        address,
        environment,
        installation: readInstallation(installation, application),
      })),
    (n) => n.id,
  ).filter((n) => n.installation?.state !== 'unavailable')
}
export function useCatalog(
  s: Access,
  open: boolean,
  application?: string,
  target?: string,
  id?: string,
) {
  const a = useQuery({
    ...fresh,
    queryKey: [...base(s), 'artifacts'],
    enabled: open && s.artifact,
    queryFn: ({ signal }) => artifacts(s, signal),
  })
  const c = useQuery({
    ...fresh,
    queryKey: [...base(s), 'configs'],
    enabled: open && s.config,
    queryFn: ({ signal }) => configs(s, signal),
  })
  const visible =
    application && target && !c.error && !c.isFetching
      ? (c.data?.filter((row) => eligible(row, application, target)) ?? [])
      : []
  const chosen = visible.find((row) => row.id === id)
  const v = useQuery({
    ...fresh,
    queryKey: [...base(s), 'versions', application, target, chosen?.id, chosen?.versionId],
    enabled: open && !!chosen,
    queryFn: async ({ signal }) => (await history(s, chosen!, signal)).map(revision),
  })
  const n = useQuery({
    ...fresh,
    queryKey: [...base(s), 'nodes', application, target],
    enabled: open && s.create && !!target && !!application,
    queryFn: ({ signal }) => nodes(s, target!, signal, application),
  })
  const queries = [a, c, n, v].filter((r) => r.fetchStatus !== 'idle' || r.isError)
  return {
    a,
    c,
    v,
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
  file: Revision | undefined,
  selected: Artifact | undefined,
  signal: AbortSignal,
  previous?: Option[],
) {
  // 配置版本选填：不选时服务端沿用上次成功发布的配置，这里就不核对配置文件。
  const config = body.configVersionId ? file : undefined
  if (
    !s.create ||
    (body.configVersionId && (!file || !eligible(file, body.application, body.environment))) ||
    !selected ||
    selected.id !== body.artifactId ||
    !body.nodeIds.length ||
    body.nodeIds.length > MAX_RELEASE_NODES ||
    new Set(body.nodeIds).size !== body.nodeIds.length
  )
    throw new Error(L.invalid)
  const [options, versions, targets, currentFiles] = await Promise.all([
    artifacts(s, signal),
    config ? history(s, config, signal) : Promise.resolve([]),
    nodes(s, body.environment, signal, body.application),
    config ? configs(s, signal) : Promise.resolve([]),
  ])
  if (
    config &&
    !currentFiles.some((r) => r.id === config.id && r.name === config.name && sameOwner(config, r))
  )
    throw new Error(L.invalid)
  if (previous && !stableNodes(body.nodeIds, previous, targets, selected.id))
    throw new Error(T.stale)
  const artifact = options.find((a) => a.id === body.artifactId)
  if (
    !artifact ||
    artifact.packageFormat !== selected.packageFormat ||
    artifact.sha256 !== selected.sha256 ||
    artifact.size !== selected.size ||
    (config && !versions.some((v) => v.versionId === body.configVersionId)) ||
    body.nodeIds.some((id) => !targets.some((n) => n.id === id))
  )
    throw new Error(L.invalid)
  check(s, signal)
}
