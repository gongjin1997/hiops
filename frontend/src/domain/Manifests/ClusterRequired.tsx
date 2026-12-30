import { Link } from '@/lib/router'
import { msg } from '@/i18n'
import { BlockState, Button, Panel } from '@/kit'
import type { useManifestCluster } from '@/lib/env/manifestCluster'
import { usePermissions } from '@/lib/auth'

const M = msg.config.files.manifests
export function ClusterRequired({
  env,
  cluster,
}: {
  env: string
  cluster: ReturnType<typeof useManifestCluster>
}) {
  const can = usePermissions(env)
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
            can.has('system.environment:read') && (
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
