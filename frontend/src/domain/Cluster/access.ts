import { useQuery } from '@tanstack/react-query'
import type { SettingsAccess } from '@/lib/env/settingsAccess'
import { api } from '@/lib/request/client'
import type { IntegrationView } from '@/api/schema'
import { clusterKey, clusterUrl } from '@/lib/env/manifestCluster'

const kind = 'k8s_cluster'
export function useClusterQuery(access: SettingsAccess) {
  const { id, key, current } = access
  return useQuery({
    queryKey: [...clusterKey(id), key],
    queryFn: async ({ signal }) => {
      if (!current()) throw new Error()
      const data = await api.get<IntegrationView>(clusterUrl(id), {
        signal,
        expectedStatus: 200,
        headers: { 'Cache-Control': 'no-store' },
        get skipAuthRedirect() {
          return signal.aborted || !current()
        },
      })
      if (
        signal.aborted ||
        !current() ||
        !belongs(data, id) ||
        !['environment', 'unconfigured'].includes(data.source) ||
        typeof data.enabled !== 'boolean' ||
        typeof data.hasCredentials !== 'boolean' ||
        !data.config ||
        typeof data.config !== 'object' ||
        Array.isArray(data.config)
      )
        throw new Error()
      return data
    },
    gcTime: 0,
    staleTime: 0,
    refetchOnMount: 'always',
    refetchOnWindowFocus: false,
    retry: false,
  })
}

export function belongs(data: unknown, id: string) {
  return (
    !!data &&
    typeof data === 'object' &&
    'scope' in data &&
    'kind' in data &&
    data.scope === id &&
    data.kind === kind
  )
}
