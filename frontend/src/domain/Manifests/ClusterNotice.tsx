import { RegisterCluster } from '@/domain/Cluster/RegisterCluster'
import { msg } from '@/i18n'
import { Notice } from '@/kit'
import { Link } from '@/lib/router'
import type { useManifestCluster } from '@/lib/env/manifestCluster'

export function ClusterNotice({
  cluster,
  canPlan,
}: {
  canPlan?: boolean
  cluster: ReturnType<typeof useManifestCluster>
}) {
  const m = msg.config.files.manifests
  const warning = cluster.failedTest
    ? m.clusterFailed
    : cluster.state === 'missing'
      ? m.clusterMissing
      : cluster.state === 'disabled'
        ? m.clusterDisabled
        : ''

  if (!warning) return null
  return (
    <Notice
      type="warning"
      action={
        canPlan && cluster.canRegister ? (
          <RegisterCluster key={cluster.env} env={cluster.env} />
        ) : (
          <Link to={`/console/admin/environments/${encodeURIComponent(cluster.env)}/k8s`}>
            {m.manageCluster}
          </Link>
        )
      }
    >
      {warning}
    </Notice>
  )
}
