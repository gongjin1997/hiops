import type { IntegrationView } from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { api } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import { usePermissions } from '@/lib/auth'

type ClusterSummary = Pick<
  IntegrationView,
  'scope' | 'kind' | 'source' | 'enabled' | 'configured' | 'status'
>

export const clusterUrl = (env: string) => envApi(env, '/integrations/k8s_cluster')
export const clusterKey = (env: string) =>
  ['platform', 'environments', env, 'integrations', 'k8s_cluster'] as const

/** 环境概览、交付规划和清单共享登记状态。编辑页另外核对操作身份和变更结果。 */
export function useClusterSummary(env: string, enabled = true) {
  return useQuery({
    queryKey: clusterKey(env),
    queryFn: ({ signal }) => api.get<IntegrationView>(clusterUrl(env), { signal }),
    enabled: enabled && !!env,
  })
}

// 同环境、已启用且有效的登记即可。连接测试结果只作提示，预览不连接集群。
export function manifestClusterState(env: string, data?: ClusterSummary) {
  if (!data || data.kind !== 'k8s_cluster' || data.scope !== env) return 'unknown'
  if (data.source === 'unconfigured') return 'missing'
  if (data.source !== 'environment') return 'unknown'
  if (!data.enabled) return 'disabled'
  return data.configured ? 'ready' : 'unknown'
}

export function useManifestCluster(env: string, enabled = true) {
  const permissions = usePermissions(env)
  const allowed =
    !permissions.error && enabled && permissions.any('env.settings:read', 'system.environment:read')
  const query = useClusterSummary(env, allowed)
  const state = !allowed
    ? 'denied'
    : query.error
      ? 'unknown'
      : manifestClusterState(env, query.data)
  const ready = state === 'ready'
  const namespace = query.data?.config?.namespace
  return {
    state,
    ready,
    env,
    canRegister:
      state === 'missing' &&
      (permissions.all('env.settings:read', 'env.settings:write') ||
        permissions.all('system.environment:read', 'system.environment:write')),
    failedTest: ready && query.data?.status === 'test_failed',
    namespace: ready && typeof namespace === 'string' ? namespace : '',
  }
}
