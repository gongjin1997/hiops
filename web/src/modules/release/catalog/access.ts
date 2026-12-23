import { useQueryClient } from '@tanstack/react-query'
import { useCallback, useMemo } from 'react'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envKeys, useEnvironments, type Environment } from '@/lib/env'

function grant(env: string, me?: Me, nav?: Navigation, envs?: Environment[]) {
  const target = envs?.find((e) => e.id === env)
  const user = me?.user
  if (
    !target?.appId ||
    !user?.id ||
    nav?.environmentId !== env ||
    !nav.permissions.includes('release.release:read')
  )
    return
  const has = (p: string) => nav.permissions.includes(p)
  const artifact = has('ops.record:read'),
    config = has('config.file:read'),
    settings = has('env.settings:read')
  return {
    env,
    key: JSON.stringify([
      env,
      target.appId,
      target.class,
      target.name,
      user.id,
      user.subjectType,
      [...nav.permissions].sort(),
    ]),
    artifact,
    config,
    settings,
    upload: artifact && has('ops.software:write'),
    edit: config && has('config.file:write'),
    create:
      artifact && config && settings && has('node.agent:read') && has('release.release:execute'),
  }
}

export function useAccess(env: string) {
  const client = useQueryClient()
  const me = useMe()
  const envs = useEnvironments()
  const nav = useNavigation(env)
  const access = useMemo(
    () => grant(env, me.data, nav.data, envs.data),
    [env, me.data, nav.data, envs.data],
  )
  const key = access?.key
  const current = useCallback(() => {
    const identity = client.getQueryState<Me>(authKeys.me)
    const permissions = client.getQueryState<Navigation>(authKeys.navigation(env))
    const targets = client.getQueryState<Environment[]>(envKeys.list)
    return (
      !!key &&
      [identity, permissions, targets].every(
        (q) => q?.status === 'success' && q.fetchStatus === 'idle',
      ) &&
      grant(env, identity?.data, permissions?.data, targets?.data)?.key === key
    )
  }, [client, env, key])
  return useMemo(
    () => (access && !me.error && !envs.error && !nav.error ? { ...access, current } : undefined),
    [access, current, me.error, envs.error, nav.error],
  )
}
export type Access = NonNullable<ReturnType<typeof useAccess>>
