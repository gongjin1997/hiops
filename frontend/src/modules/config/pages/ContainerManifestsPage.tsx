import { Link } from '@/lib/router'
import { msg } from '@/i18n'
import { BlockState, Button, Panel } from '@/kit'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { ContainerManifestsPane } from '../sections/ContainerManifestsPane'
import { useEnvAccess } from '../util'

const M = msg.config.files.manifests

export function ContainerManifestsPage() {
  const { env, can } = useEnvAccess()
  const cluster = useManifestCluster(env)
  if (!cluster.ready) {
    const title = cluster.loading
      ? M.clusterLoading
      : cluster.state === 'denied'
        ? M.clusterDenied
        : cluster.state === 'disabled'
          ? M.clusterDisabled
          : cluster.state === 'missing'
            ? M.clusterMissing
            : M.clusterError
    return (
      <Panel padding="none">
        <BlockState
          title={title}
          action={
            cluster.loading ? undefined : cluster.state === 'unknown' ? (
              <Button variant="outline" onClick={cluster.retry}>
                {msg.common.retry}
              </Button>
            ) : (
              can('system.environment:read') && (
                <Link to={`/console/admin/environments/${encodeURIComponent(env)}/k8s`}>
                  {M.manageCluster}
                </Link>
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
