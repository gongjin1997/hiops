import { ClusterRequired } from '@/domain/Manifests/ClusterRequired'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { ContainerManifestsPane } from '../sections/ContainerManifestsPane'
import { useEnvAccess } from '../util'

export function ContainerManifestsPage() {
  const { env, can } = useEnvAccess()
  const cluster = useManifestCluster(env)
  if (!cluster.ready) {
    return <ClusterRequired env={env} cluster={cluster} />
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
