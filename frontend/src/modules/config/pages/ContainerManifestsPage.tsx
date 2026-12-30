import { CircleAlert, RotateCw } from 'lucide-react'
import { msg } from '@/i18n'
import { BlockState, Button, PageLoading, Panel, TextLink } from '@/kit'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { ContainerManifestsPane } from '../sections/ContainerManifestsPane'
import { useEnvAccess } from '../util'

const M = msg.config.files.manifests

export function ContainerManifestsPage() {
  const { env, can } = useEnvAccess()
  const cluster = useManifestCluster(env)
  if (cluster.loading) return <PageLoading split />
  if (!cluster.ready) {
    const unknown = cluster.state === 'unknown'
    const title =
      cluster.state === 'denied'
        ? M.clusterDenied
        : cluster.state === 'disabled'
          ? M.clusterDisabled
          : cluster.state === 'missing'
            ? M.clusterMissing
            : M.clusterError
    return (
      <Panel padding="none">
        <BlockState
          {...(unknown && { role: 'alert', tone: 'error', icon: <CircleAlert aria-hidden /> })}
          title={title}
          action={
            unknown ? (
              <Button variant="outline" onClick={cluster.retry}>
                <RotateCw aria-hidden />
                {msg.common.retry}
              </Button>
            ) : (
              can('system.environment:read') && (
                <TextLink to={`/console/admin/environments/${encodeURIComponent(env)}/k8s`}>
                  {M.manageCluster}
                </TextLink>
              )
            )
          }
        />
      </Panel>
    )
  }
  const canWrite = can('config.file:write')
  const canReadCatalog = can('delivery.project:read')
  const canReadParams = can('delivery.param:read')
  return (
    <ContainerManifestsPane
      key={`${env}:${canWrite}:${canReadCatalog}:${canReadParams}`}
      env={env}
      canWrite={canWrite}
      canReadCatalog={canReadCatalog}
      canReadParams={canReadParams}
      namespace={cluster.namespace}
      failedTest={cluster.failedTest}
    />
  )
}
