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
import { skipToken, useQuery } from '@tanstack/react-query'
import { useAction } from '@/lib/query/action'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { manifestKey, type ManifestRef } from '@/lib/env/product'
import { api, enc } from '@/lib/request/client'

export const manifestKeys = {
  list: (env: string) => [env, 'config', 'k8s-manifests'] as const,
  revisions: (env: string, service?: ManifestRef) =>
    [...manifestKeys.list(env), service && manifestKey(service)] as const,
}

export const manifestInvalidations = (env: string) =>
  [manifestKeys.list(env), [env, 'home', 'attention']] as const

const manifestPath = (env: string, service: ManifestRef) =>
  envApi(env, '/k8s/manifests/' + manifestKey(service))

export const useManifests = (env: string, enabled = true) =>
  useQuery({
    queryKey: manifestKeys.list(env),
    queryFn: ({ signal }) =>
      api.get<ManifestServiceList>(envApi(env, '/k8s/manifests'), { signal }),
    enabled,
  })

export const readRevisions = (env: string, service: ManifestRef, signal: AbortSignal) =>
  api.get<ManifestRevisionList>(manifestPath(env, service) + '/revisions', { signal })

export const useManifestRevisions = (env: string, service: ManifestRef | undefined) =>
  useQuery({
    queryKey: manifestKeys.revisions(env, service),
    queryFn: service ? ({ signal }) => readRevisions(env, service, signal) : skipToken,
  })

/** 只列出同一产品中能渲染这个服务的版本 */
export const readPreviewVersions = (
  env: string,
  service: ManifestRef,
  query: { revisionId: string; q: string; cursor: string },
  signal: AbortSignal,
) =>
  api.get<ManifestPreviewVersions>(manifestPath(env, service) + '/preview/versions', {
    query: { ...query, limit: 20 },
    signal,
  })

export const readPreviewSnapshots = (
  env: string,
  service: ManifestRef,
  query: { revisionId: string; versionId: string; q: string; cursor: string },
  signal: AbortSignal,
) =>
  api.get<ManifestPreviewSnapshots>(manifestPath(env, service) + '/preview/snapshots', {
    query: { ...query, limit: 20 },
    signal,
  })

export const previewManifest = (env: string, service: ManifestRef, body: ManifestPreviewRequest) =>
  api.post<ManifestPreview>(manifestPath(env, service) + '/preview', body)

export const manifestSource = (env: string, service: ManifestRef, id: string) =>
  `${manifestPath(env, service)}/revisions/${enc(id)}/content`
export const manifestUploads = (env: string) => envApi(env, '/k8s/manifests')

export const k8sManifestApi = {
  save: (
    env: string,
    service: ManifestRef,
    body: SaveManifestRevisionRequest,
    signal: AbortSignal,
  ) =>
    api.post<ManifestRevision>(manifestPath(env, service) + '/revisions', body, {
      signal,
      expectedStatus: 201,
    }),
  adopt: (env: string, service: ManifestRef, id: string) =>
    api.post<ManifestRevision>(`${manifestPath(env, service)}/revisions/${enc(id)}/adopt`, {}),
  ignore: (env: string, service: ManifestRef, id: string) =>
    api.post<ManifestRevision>(`${manifestPath(env, service)}/revisions/${enc(id)}/ignore`, {}),
}

export const manifestChangeKeys = (env: string) =>
  [
    ...manifestInvalidations(env),
    [env, 'delivery', 'project'],
    [env, 'delivery', 'precheck'],
  ] as const

export function useAdoptManifest(env: string, service: ManifestRef, onSuccess: () => void) {
  return useAction((id: string) => k8sManifestApi.adopt(env, service, id), {
    invalidate: manifestChangeKeys(env),
    success: msg.config.files.manifests.adopted,
    onSuccess,
  })
}
