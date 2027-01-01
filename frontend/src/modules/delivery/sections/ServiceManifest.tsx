import { useEffect, useState } from 'react'
import { Link } from '@/lib/router'
import { Button, ErrorState, FormModal, Notice, PageLoading } from '@/kit'
import { useAdoptManifest, useManifestRevisions } from '@/domain/Manifests/requests'
import { CodeViewer, DiffViewer } from '@/domain/Code/Code'
import { usePermissions } from '@/lib/auth'
import { manifestHref, manifestLabel } from '@/lib/env/product'
import { msg } from '@/i18n'
import { useProductVersion } from '../api'
import L from '../planMessages.json'

const M = msg.config.files.manifests
type Selection = { service: string; version?: string }
type Scope<T> = {
  env: string
  product: string
  projectId?: string
  rows?: readonly T[]
  target: (row: T) => Selection | undefined
  readOnly?: boolean
}

/** 只在需要时读取单个服务的修订。表格换排不影响窗口，目标或访问权限改变时关闭。 */
export function useServiceManifest<T>({
  env,
  product,
  projectId,
  rows,
  target,
  readOnly,
}: Scope<T>) {
  const access = usePermissions(env)
  const readable = !access.error && access.has('config.file:read')
  const writable = !readOnly && access.has('config.file:write')
  const [requested, select] = useState<string>()
  const key = ({ service, version }: Selection) =>
    JSON.stringify([env, product, projectId, service, version, writable])
  const button = (row: T) => {
    const item = readable && target(row)
    return (
      item && (
        <Button variant="link" onClick={() => select(key(item))}>
          {L.reviewManifest}
        </Button>
      )
    )
  }
  const current =
    requested && readable && rows?.map(target).find((item) => item && key(item) === requested)
  useEffect(() => {
    if (requested && !current) select(undefined)
  }, [requested, current])
  const dialog = current && (
    <Review
      key={requested}
      env={env}
      product={product}
      {...current}
      readOnly={!writable}
      close={() => select(undefined)}
    />
  )
  return { button, dialog }
}

function Review({
  env,
  product,
  service,
  version,
  readOnly,
  close,
}: Selection & { env: string; product: string; readOnly: boolean; close: () => void }) {
  const scope = { product, serviceName: service }
  const query = useManifestRevisions(env, scope)
  const adopt = useAdoptManifest(env, scope, close)
  const revisions =
    query.data?.items.filter(
      (r) => r.envId === env && r.product === product && r.serviceName === service,
    ) ?? []
  const current = revisions.find((r) => r.status === 'active')
  const pending = revisions.filter((r) => r.status === 'pending')
  // 版本间相同的清单只提议一次。仅在本版本没有修订时按原文件摘要核对，
  // 既不因版本号不同漏掉待确认项，也不重新推荐已处理的内容。
  const lookup =
    version &&
    pending.some((r) => r.contentSha256) &&
    !revisions.some((r) => r.sourceVersionId === version)
  const original = useProductVersion(lookup ? version : undefined)
  const file =
    lookup && original.data?.id === version && original.data.product === product
      ? original.data.files?.find(
          (f) => f.serviceName === service && f.kind === 'container_manifest',
        )
      : undefined
  const digest = file?.sha256.toLowerCase()
  const proposed =
    version &&
    pending.find(
      (r) =>
        r.sourceVersionId === version ||
        (digest && current?.contentSha256 !== digest && r.contentSha256 === digest),
    )
  const failed = query.error ? query : original.error ? original : undefined
  const busy = query.isFetching || original.isFetching
  const canAdopt = !readOnly && !failed && !!proposed
  return (
    <FormModal
      open
      title={L.reviewManifest + msg.common.titleSep + manifestLabel(scope)}
      width={800}
      readOnly={!canAdopt}
      onClose={close}
      submitting={adopt.isPending}
      submitDisabled={busy}
      submitText={M.adopt}
      onSubmit={() => {
        if (canAdopt && proposed && !busy) adopt.mutate(proposed.id)
      }}
      extraFooter={<Link to={manifestHref(env, scope)}>{M.listLabel}</Link>}
    >
      {failed ? (
        <ErrorState error={failed.error} onRetry={() => void failed.refetch()} />
      ) : query.isLoading || original.isLoading ? (
        <PageLoading />
      ) : (
        <div className="flex flex-col gap-3">
          {proposed ? (
            <>
              <Notice type="info">
                {M.versionCol} {proposed.sourceVersion} · {M.revLabel(proposed.revision)} ·{' '}
                {M.status.pending}
                {proposed.sourceVersionId !== version && <> · {L.matchingProposal}</>}
                {current && (
                  <>
                    {' '}
                    · {L.activeManifest} {M.revLabel(current.revision)}
                  </>
                )}
                {canAdopt && (
                  <div>
                    {M.adoptBody}
                    {L.afterAdopt}
                  </div>
                )}
              </Notice>
              {current ? (
                <DiffViewer before={current.content} after={proposed.content} language="yaml" />
              ) : (
                <CodeViewer value={proposed.content} language="yaml" ariaLabel={service} />
              )}
            </>
          ) : current ? (
            <>
              <Notice type="info">
                {L.activeManifest} {M.revLabel(current.revision)} · {L.noProposal}
              </Notice>
              <CodeViewer value={current.content} language="yaml" ariaLabel={service} />
            </>
          ) : (
            <Notice type="warning">{L.needProposal}</Notice>
          )}
        </div>
      )}
    </FormModal>
  )
}
