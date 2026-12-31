import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import { authKeys, useMe, type Me, type Navigation } from '@/lib/auth'
import { envApi, envKeys, useEnvironments, type Environment } from '@/lib/env'
import { api } from '@/lib/request/client'
import type { IntegrationView } from '@/api/schema'
import { clusterKey } from '@/lib/env/manifestCluster'

const kind = 'k8s_cluster'
const usable = (id: string) =>
  !!id && id === id.trim() && id !== '.' && id !== '..' && !/[\\/\p{Cc}]/u.test(id)

function grants(id: string, me?: Me, nav?: Navigation, envs?: Environment[], live?: Navigation) {
  const user = me?.user
  if (!user?.id || !usable(id) || nav?.environmentId !== id || !Array.isArray(nav.permissions))
    return
  // 其他入口的导航变化只能收紧权限，不替代本页独立核过的目标授权。
  const has = (source: 'envPermissions' | 'platformPermissions', key: string) =>
    [nav, ...(live ? [live] : [])].every(
      (n) =>
        n.environmentId === id &&
        Array.isArray(n[source]) &&
        n[source].includes(key) &&
        Array.isArray(n.permissions) &&
        n.permissions.includes(key),
    )
  const platform = !!user.isAdmin && has('platformPermissions', 'system.environment:read')
  const member = Array.isArray(envs) ? envs.find((e) => e?.id === id) : undefined
  if (!platform && !(member && has('envPermissions', 'env.settings:read'))) return
  const write =
    (platform && has('platformPermissions', 'system.environment:write')) ||
    (!!member &&
      has('envPermissions', 'env.settings:read') &&
      has('envPermissions', 'env.settings:write'))
  const key = JSON.stringify([id, user.id, user.subjectType, platform, write])
  return { id, platform, write, key, name: member?.name }
}

type Check = { nav: Navigation; observed: number; errors: number }

// 平台外壳可能取的是首个环境。这里独立读取地址所指环境的授权，不覆盖外壳导航。
export function useClusterAccess(id: string) {
  const client = useQueryClient()
  const me = useMe()
  const envs = useEnvironments()
  const user = me.data?.user
  const shared = authKeys.navigation(id)
  const key = [...shared, 'cluster', user?.id, user?.subjectType, user?.isAdmin] as const
  const nav = useQuery({
    queryKey: key,
    enabled: !!user?.id && usable(id) && !me.error && envs.isSuccess,
    queryFn: async ({ signal }): Promise<Check> => {
      // 以发起核权时的版本为界。等待期间发生的撤权不能被迟到的旧授权覆盖。
      const before = client.getQueryState(shared)
      const value = await api.get<Navigation>('/me/navigation', {
        query: { environment: id },
        signal,
        expectedStatus: 200,
        headers: { 'Cache-Control': 'no-store' },
        get skipAuthRedirect() {
          return signal.aborted
        },
      })
      return {
        nav: value,
        observed: before?.dataUpdateCount ?? 0,
        errors: before?.errorUpdateCount ?? 0,
      }
    },
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnMount: 'always',
  })
  // 订阅其它入口触发的权限变化。新授权到达、主体变化或目标消失均令旧请求失效。
  const live = useQuery<Navigation>({
    queryKey: shared,
    queryFn: skipToken,
    notifyOnChangeProps: 'all',
  })
  const loading = me.isFetching || envs.isFetching || nav.isFetching || live.isFetching
  const failure = [me, envs, nav].find((q) => q.error)
  const scope = grants(
    id,
    me.data,
    nav.data?.nav,
    envs.data,
    client.getQueryState(shared)?.dataUpdateCount !== nav.data?.observed ? live.data : undefined,
  )
  function current() {
    const actor = client.getQueryState<Me>(authKeys.me)
    const list = client.getQueryState<Environment[]>(envKeys.list)
    const permission = client.getQueryState<Check>(key)
    const other = client.getQueryState<Navigation>(shared)
    if (
      !scope ||
      [actor, list, permission].some((q) => q?.status !== 'success' || q.fetchStatus !== 'idle') ||
      other?.fetchStatus === 'fetching' ||
      !permission?.data ||
      (other?.error && other.errorUpdateCount !== permission.data.errors)
    )
      return false
    const restriction =
      other?.dataUpdateCount !== permission.data.observed ? other?.data : undefined
    return grants(id, actor?.data, permission.data.nav, list?.data, restriction)?.key === scope.key
  }
  const access =
    !loading && !failure && scope && current()
      ? { ...scope, current, refresh: () => void nav.refetch() }
      : undefined
  return { access, loading, failure }
}

export type ClusterAccess = NonNullable<ReturnType<typeof useClusterAccess>['access']>

export function useClusterQuery(access: ClusterAccess) {
  const { id, key, current } = access
  return useQuery({
    queryKey: [...clusterKey(id), key],
    queryFn: async ({ signal }) => {
      if (!current()) throw new Error()
      const data = await api.get<IntegrationView>(envApi(id, '/integrations/k8s_cluster'), {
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
