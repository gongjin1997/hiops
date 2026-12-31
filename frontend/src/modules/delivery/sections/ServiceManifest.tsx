import { useState } from 'react'
import { Link } from '@/lib/router'
import { Button, ErrorState, FormModal, Notice, PageLoading } from '@/kit'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { ClusterRequired } from '@/domain/Manifests/ClusterRequired'
import { useAdoptManifest, useManifestRevisions } from '@/domain/Manifests/requests'
import { CodeViewer, DiffViewer } from '@/domain/Code/Code'
import { usePermissions } from '@/lib/auth'
import { manifestHref, manifestLabel } from '@/lib/env/product'
import { msg } from '@/i18n'
import L from '../planMessages.json'

const M = msg.config.files.manifests
type Target = {
  env: string
  product: string
  service: string
  version?: string
  readOnly?: boolean
}

/** 只在需要时读取单个服务的修订。切换目标或失去权限时丢弃已打开的内容。 */
export function ServiceManifest(target: Target) {
  const access = usePermissions(target.env)
  const [open, setOpen] = useState(false)
  if (access.error || !access.has('config.file:read')) return null
  return (
    <>
      <Button variant="link" onClick={() => setOpen(true)}>
        {L.reviewManifest}
      </Button>
      {open && (
        <Review
          key={JSON.stringify([target.env, target.product, target.service, target.version])}
          {...target}
          readOnly={target.readOnly || !access.has('config.file:write')}
          close={() => setOpen(false)}
        />
      )}
    </>
  )
}

function Review({
  env,
  product,
  service,
  version,
  readOnly,
  close,
}: Target & { close: () => void }) {
  const cluster = useManifestCluster(env)
  const scope = { product, serviceName: service }
  const query = useManifestRevisions(env, cluster.ready ? scope : undefined)
  const adopt = useAdoptManifest(env, scope, close)
  const revisions =
    query.data?.items.filter(
      (r) => r.envId === env && r.product === product && r.serviceName === service,
    ) ?? []
  const current = revisions.find((r) => r.status === 'active')
  const proposed =
    version && revisions.find((r) => r.status === 'pending' && r.sourceVersionId === version)
  const canAdopt = cluster.ready && !readOnly && !query.error && !!proposed
  return (
    <FormModal
      open
      title={L.reviewManifest + msg.common.titleSep + manifestLabel(scope)}
      width={800}
      readOnly={!canAdopt}
      onClose={close}
      submitting={adopt.isPending}
      submitDisabled={query.isFetching}
      submitText={M.adopt}
      onSubmit={() => {
        if (canAdopt && proposed && !query.isFetching) adopt.mutate(proposed.id)
      }}
      extraFooter={cluster.ready && <Link to={manifestHref(env, scope)}>{M.listLabel}</Link>}
    >
      {!cluster.ready ? (
        <ClusterRequired env={env} cluster={cluster} />
      ) : query.error ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : query.isLoading ? (
        <PageLoading />
      ) : (
        <div className="flex flex-col gap-3">
          {proposed ? (
            <>
              <Notice type="info">
                {M.versionCol} {proposed.sourceVersion} · {M.revLabel(proposed.revision)} ·{' '}
                {M.status.pending}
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
