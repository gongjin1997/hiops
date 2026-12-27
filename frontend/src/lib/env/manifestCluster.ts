import { useQuery } from '@tanstack/react-query'
import { api } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import { usePermissions } from '@/lib/auth'

interface IntegrationView {
  scope: string
  kind: string
  source: string
  enabled: boolean
  configured: boolean
  status: string
  config?: { namespace?: string }
}

// 同环境、已启用且有效的登记即可。连接测试结果只作提示，预览不连接集群。
export function manifestClusterState(env: string, data?: IntegrationView) {
  if (!data || data.kind !== 'k8s_cluster' || data.scope !== env) return 'unknown'
  if (data.source === 'unconfigured') return 'missing'
  if (data.source !== 'environment') return 'unknown'
  if (!data.enabled) return 'disabled'
  return data.configured ? 'ready' : 'unknown'
}

export function useManifestCluster(env: string) {
  const permissions = usePermissions(env)
  const allowed = permissions.any('env.settings:read', 'system.environment:read')
  // 复用环境详情的查询标识，管理页保存、移除和测试集群后同时失效。
  const query = useQuery({
    queryKey: ['platform', 'environments', env, 'integrations', 'k8s_cluster'],
    queryFn: ({ signal }) =>
      api.get<IntegrationView>(envApi(env, '/integrations/k8s_cluster'), { signal }),
    enabled: allowed && !!env,
  })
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
    loading: permissions.loading || (allowed && query.isLoading),
    failedTest: ready && query.data?.status === 'test_failed',
    namespace: ready && typeof namespace === 'string' ? namespace : '',
    retry: () => void query.refetch(),
  }
}
