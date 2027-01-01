import { validId } from '@/lib/request/identifiers'
import { validArtifact } from '@/domain/RepositoryFiles/catalog'
import { belongsToEnv } from '@/lib/env'
import { readApplications } from '@/domain/ApplicationSelect/api'
import { isApiError } from '@/lib/request/errors'
import type { ReleaseInput } from '../api'
import { availableNodes, configs, list, unique, type Artifact } from '../catalog/data'
import { eligible } from '../catalog/ownership'
import L from './messages.json'

export function message(error: unknown) {
  return isApiError(error) && [401, 403, 404].includes(error.status) ? L.denied : L.unavailable
}

async function applications(env: string, signal: AbortSignal) {
  const items: { id: string; name: string }[] = []
  const seen = new Set<string>()
  let cursor = ''
  do {
    const page = await readApplications(env, '', cursor, signal)
    if (!Array.isArray(page?.items) || signal.aborted || !belongsToEnv(page, env))
      throw new Error(L.unavailable)
    for (const row of page.items) {
      if (!row || !belongsToEnv(row, env) || !validId(row.id) || !validId(row.name))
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

// 所有部署步骤共用一次读取。切换应用只重新筛选有权选用的修订。
export async function sources(env: string, signal: AbortSignal) {
  const scope = { env, current: () => !signal.aborted }
  const [apps, raw, nodes, files] = await Promise.all([
    applications(env, signal),
    list<Artifact>(scope, '/artifacts', signal),
    availableNodes(scope, signal),
    configs(scope, signal),
  ])
  const artifacts = unique(
    raw.map((a) => {
      if (!validArtifact(a)) throw new Error(L.unavailable)
      const { id, name, version, filename, platform } = a
      return { id, name, version, filename, platform }
    }),
    (r) => r.id,
  )
  return {
    apps,
    artifacts,
    nodes: nodes.map(({ id, name, maintenance }) => ({ id, name, maintenance })),
    history: files.flatMap((f) => f.versions),
  }
}

type Sources = Awaited<ReturnType<typeof sources>>
export function validRelease(r: ReleaseInput, data: Sources) {
  const ids = new Set(data.nodes.map((n) => n.id))
  return (
    data.apps.some((a) => a.id === r.application) &&
    data.artifacts.some((a) => a.id === r.artifactId) &&
    (!r.configVersionId ||
      data.history.some((v) => v.versionId === r.configVersionId && eligible(v, r.application))) &&
    r.nodeIds.every((id) => ids.has(id))
  )
}
