import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import { authKeys, useMe, type Me, type Navigation } from '@/lib/auth'
import { envKeys, useEnvironments, type Environment } from '@/lib/env'
import { api } from '@/lib/request/client'

export type SettingsArea = 'k8s' | 'files'

const usable = (id: string) =>
  !!id && id === id.trim() && !/[\\/\p{Cc}]/u.test(id) && !['.', '..'].includes(id)

function grants(
  area: SettingsArea,
  id: string,
  me?: Me,
  envs?: Environment[],
  direct?: Navigation,
  live?: Navigation,
) {
  const user = me?.user
  if (!usable(id) || !user?.id || !direct || !Array.isArray(envs)) return
  const member = envs.find((e) => e?.id === id)
  const has = (source: 'platformPermissions' | 'envPermissions', permission: string) =>
    [direct, ...(live ? [live] : [])].every(
      (n) =>
        n.environmentId === id &&
        Array.isArray(n[source]) &&
        n[source].includes(permission) &&
        Array.isArray(n.permissions) &&
        n.permissions.includes(permission),
    )
  const platform = !!user.isAdmin && has('platformPermissions', 'system.environment:read')
  const read = !!member && has('envPermissions', 'env.settings:read')
  // 交付文件维护分区要求管理权；集群可以只读。管理权限不能从另一分区或环境带过来。
  const manage =
    !!member && (area === 'files' || read) && has('envPermissions', 'env.settings:write')
  if (!platform && !(area === 'k8s' ? read : manage)) return
  const write = manage || (platform && has('platformPermissions', 'system.environment:write'))
  return {
    id,
    platform,
    write,
    name: member?.name,
    key: JSON.stringify([area, id, !!member, user.subjectType, user.id, platform, write]),
  }
}

type Check = { value: Navigation; observed: number; errors: number }

// 独立核地址目标，避免平台外壳首个环境的权限被用于另一个环境。
export function useSettingsAccess(id: string, area: SettingsArea) {
  const client = useQueryClient()
  const me = useMe()
  const envs = useEnvironments()
  const subject = me.data?.user
  const shared = authKeys.navigation(id)
  const key = [...shared, area, subject?.id, subject?.isAdmin, subject?.subjectType] as const
  const nav = useQuery({
    queryKey: key,
    enabled: usable(id) && !!subject?.id && !me.error && envs.isSuccess,
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnMount: 'always',
    refetchOnWindowFocus: false,
    queryFn: async ({ signal }): Promise<Check> => {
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
        value,
        observed: before?.dataUpdateCount ?? 0,
        errors: before?.errorUpdateCount ?? 0,
      }
    },
  })
  const live = useQuery<Navigation>({
    queryKey: shared,
    queryFn: skipToken,
    notifyOnChangeProps: 'all',
  })
  const failure = [me, envs, nav].find((q) => q.error)
  const loading = me.isFetching || envs.isFetching || nav.isFetching || live.isFetching
  function read() {
    const actor = client.getQueryState<Me>(authKeys.me)
    const list = client.getQueryState<Environment[]>(envKeys.list)
    const check = client.getQueryState<Check>(key)
    const other = client.getQueryState<Navigation>(shared)
    if (
      [actor, list, check].some((q) => q?.status !== 'success' || q.fetchStatus !== 'idle') ||
      !check?.data ||
      other?.fetchStatus === 'fetching' ||
      (other?.error && other.errorUpdateCount !== check.data.errors)
    )
      return
    // 请求期间发生的降权优先，其他页面的缓存不能自行授予此页访问权。
    return grants(
      area,
      id,
      actor?.data,
      list?.data,
      check.data.value,
      other?.dataUpdateCount !== check.data.observed ? other?.data : undefined,
    )
  }
  const grant = !failure && !loading && nav.isFetchedAfterMount ? read() : undefined
  const access = grant
    ? { ...grant, current: () => read()?.key === grant.key, refresh: () => void nav.refetch() }
    : undefined
  return { access, loading, failure }
}
export type SettingsAccess = NonNullable<ReturnType<typeof useSettingsAccess>['access']>
