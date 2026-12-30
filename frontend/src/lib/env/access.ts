import { useQueryClient } from '@tanstack/react-query'
import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envKeys, useEnvironments, type Environment } from './index'

function identity(env: string, space: string, me?: Me, nav?: Navigation, envs?: Environment[]) {
  const target = envs?.find((e) => e.id === env)
  const user = me?.user
  if (!target || !user?.id || nav?.environmentId !== env) return
  return JSON.stringify([
    env,
    space,
    target.class,
    target.name,
    user.id,
    user.subjectType,
    [...nav.permissions].sort(),
  ])
}

/** 首次进入时等后台权限刷新结束。同一身份再次刷新保留草稿，实际读写仍核对最新授权。 */
export function useEnvironmentAccess(env: string, required: string, space = '') {
  const client = useQueryClient()
  const me = useMe()
  const nav = useNavigation(env)
  const envs = useEnvironments()
  const checking = [me, nav, envs].some((q) => q.fetchStatus !== 'idle')
  const permissions = nav.data?.permissions
  const key =
    !me.error && !nav.error && !envs.error && permissions?.includes(required)
      ? identity(env, space, me.data, nav.data, envs.data)
      : undefined
  const [verified, setVerified] = useState(checking ? undefined : key)
  if (!checking && verified !== key) setVerified(key)
  const loading = checking && (!key || key !== verified)
  const active = useRef<string | undefined>(undefined)
  useLayoutEffect(() => {
    active.current = key
    return () => {
      active.current = undefined
    }
  }, [key])
  const access = useMemo(() => {
    if (!key || !permissions || loading) return
    const current = () => {
      if (active.current !== key) return false
      const actor = client.getQueryState<Me>(authKeys.me)
      const menu = client.getQueryState<Navigation>(authKeys.navigation(env))
      const list = client.getQueryState<Environment[]>(envKeys.list)
      return (
        [actor, menu, list].every((q) => q?.status === 'success' && q.fetchStatus === 'idle') &&
        identity(env, space, actor?.data, menu?.data, list?.data) === key
      )
    }
    return { env, key, current, has: (permission: string) => permissions.includes(permission) }
  }, [client, env, key, loading, permissions, space])
  return { loading, access }
}
