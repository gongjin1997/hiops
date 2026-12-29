import type {
  ManifestServiceList,
  ManifestRevisionList,
  ManifestPreview,
  ManifestPreviewRequest,
  ManifestPreviewSnapshots,
  ManifestPreviewVersions,
} from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'

export const manifestKeys = {
  list: (env: string) => [env, 'config', 'k8s-manifests'] as const,
  revisions: (env: string, service: string) => [...manifestKeys.list(env), service] as const,
}

export const manifestPath = (env: string, service: string) =>
  envApi(env, '/k8s/manifests/' + enc(service))

export const useManifests = (env: string, enabled = true) =>
  useQuery({
    queryKey: manifestKeys.list(env),
    queryFn: ({ signal }) =>
      api.get<ManifestServiceList>(envApi(env, '/k8s/manifests'), { signal }),
    enabled,
  })

export const useManifestRevisions = (env: string, service: string | undefined) =>
  useQuery({
    queryKey: manifestKeys.revisions(env, service ?? ''),
    queryFn: ({ signal }) =>
      api.get<ManifestRevisionList>(manifestPath(env, service ?? '') + '/revisions', { signal }),
    enabled: !!service,
  })

/** 能渲染这个服务的产品版本；修订来自某个版本时，只列同一个产品的 */
export const readPreviewVersions = (
  env: string,
  service: string,
  query: { revisionId: string; q: string; cursor: string },
  signal: AbortSignal,
) =>
  api.get<ManifestPreviewVersions>(manifestPath(env, service) + '/preview/versions', {
    query: { ...query, limit: 20 },
    signal,
  })

export const readPreviewSnapshots = (
  env: string,
  service: string,
  query: { revisionId: string; versionId: string; q: string; cursor: string },
  signal: AbortSignal,
) =>
  api.get<ManifestPreviewSnapshots>(manifestPath(env, service) + '/preview/snapshots', {
    query: { ...query, limit: 20 },
    signal,
  })

export const previewManifest = (env: string, service: string, body: ManifestPreviewRequest) =>
  api.post<ManifestPreview>(manifestPath(env, service) + '/preview', body)
