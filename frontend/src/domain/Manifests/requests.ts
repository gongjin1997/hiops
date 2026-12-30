import type {
  ManifestServiceList,
  ManifestRevision,
  SaveManifestRevisionRequest,
  ManifestRevisionList,
  ManifestPreview,
  ManifestPreviewRequest,
  ManifestPreviewSnapshots,
  ManifestPreviewVersions,
} from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { useAction } from '@/lib/query/action'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'

export const manifestKeys = {
  list: (env: string) => [env, 'config', 'k8s-manifests'] as const,
  revisions: (env: string, service: string) => [...manifestKeys.list(env), service] as const,
}

export const manifestInvalidations = (env: string) =>
  [manifestKeys.list(env), [env, 'home', 'attention']] as const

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

export const k8sManifestApi = {
  save: (env: string, service: string, body: SaveManifestRevisionRequest) =>
    api.post<ManifestRevision>(manifestPath(env, service) + '/revisions', body),
  adopt: (env: string, service: string, id: string) =>
    api.post<ManifestRevision>(`${manifestPath(env, service)}/revisions/${enc(id)}/adopt`, {}),
  ignore: (env: string, service: string, id: string) =>
    api.post<ManifestRevision>(`${manifestPath(env, service)}/revisions/${enc(id)}/ignore`, {}),
}

export const manifestChangeKeys = (env: string) =>
  [
    ...manifestInvalidations(env),
    [env, 'delivery', 'project'],
    [env, 'delivery', 'precheck'],
  ] as const

export function useAdoptManifest(env: string, service: string, onSuccess: () => void) {
  return useAction((id: string) => k8sManifestApi.adopt(env, service, id), {
    invalidate: manifestChangeKeys(env),
    success: msg.config.files.manifests.adopted,
    onSuccess,
  })
}
