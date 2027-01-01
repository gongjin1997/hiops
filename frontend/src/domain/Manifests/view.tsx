import { useQuery } from '@tanstack/react-query'
import type { ManifestRevision } from '@/api/schema'
import { CodeViewer, DiffViewer } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { Button, ErrorState, Loading, Notice } from '@/kit'
import type { ManifestRef } from '@/lib/env/product'
import { api } from '@/lib/request/client'
import { autoPreview } from '@/lib/transfer/text'
import { manifestKeys, manifestSource } from './requests'

const F = msg.config.files

// The endpoint returns a redacted view. The revision digest identifies the
// original YAML and must never be falsely compared with the sanitized bytes.
function useSource(env: string, service: ManifestRef, rev: ManifestRevision | undefined) {
  return useQuery({
    queryKey: [...manifestKeys.revisions(env, service), 'content', rev?.id, rev?.contentSha256],
    enabled: !!rev && autoPreview(rev),
    retry: false,
    gcTime: 0,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
    queryFn: ({ signal }) => {
      if (!rev) throw new Error(F.manifests.noRevision)
      return api.get<string>(manifestSource(env, service, rev.id), {
        signal,
        expectedStatus: 200,
        headers: { Accept: 'application/yaml' },
        responseType: 'text',
      })
    },
  })
}

export function useManifestView(
  env: string,
  service: ManifestRef,
  revision?: ManifestRevision,
  compare?: ManifestRevision,
  fill = false,
) {
  const left = useSource(env, service, revision)
  const right = useSource(env, service, compare)
  const failed = left.error ? left : right.error ? right : undefined
  const ready =
    !!revision && !failed && left.data !== undefined && (!compare || right.data !== undefined)
  const load = () => {
    if (left.data === undefined) void left.refetch()
    if (compare && right.data === undefined) void right.refetch()
  }
  const view = !revision ? null : failed ? (
    <ErrorState error={failed.error} onRetry={() => void failed.refetch()} />
  ) : left.isFetching || right.isFetching ? (
    <Loading rows={8} />
  ) : left.data === undefined || (compare && right.data === undefined) ? (
    <Notice type="info" action={<Button onClick={load}>{F.load}</Button>}>
      {F.manifests.deferred}
    </Notice>
  ) : compare && right.data !== undefined ? (
    <DiffViewer before={left.data} after={right.data} language="yaml" />
  ) : (
    <CodeViewer value={left.data} language="yaml" ariaLabel={service.serviceName} fill={fill} />
  )
  return { text: ready ? left.data : undefined, view, ready }
}
