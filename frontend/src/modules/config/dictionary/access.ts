import { useQueryClient } from '@tanstack/react-query'
import { useLayoutEffect, useRef } from 'react'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envKeys, useEnvironments, type Environment } from '@/lib/env'
import type { DictSpace } from '../api'
import L from './messages.json'

function scope(env: string, space: DictSpace, user?: Me, nav?: Navigation, envs?: Environment[]) {
  const target = envs?.find((item) => item.id === env)
  if (
    !target?.appId ||
    !user?.user?.id ||
    nav?.environmentId !== env ||
    !nav.permissions.includes('config.item:read')
  )
    return
  const key = JSON.stringify([
    env,
    space,
    user.user.id,
    user.user.subjectType,
    target.appId,
    target.class,
    target.name,
    [...nav.permissions].sort(),
  ])
  return { env, space, key, write: nav.permissions.includes('config.dictionary:write') }
}
export function useAccessState(env: string, space: DictSpace) {
  const client = useQueryClient()
  const me = useMe()
  const nav = useNavigation(env)
  const envs = useEnvironments()
  const loading = me.isLoading || nav.isLoading || envs.isLoading
  const selected =
    !me.error && !nav.error && !envs.error
      ? scope(env, space, me.data, nav.data, envs.data)
      : undefined
  const active = useRef<string | undefined>(undefined)
  const key = selected?.key
  useLayoutEffect(() => {
    active.current = key
    return () => {
      active.current = undefined
    }
  }, [key])
  const current = () => {
    const a = client.getQueryState<Me>(authKeys.me)
    const b = client.getQueryState<Navigation>(authKeys.navigation(env))
    const c = client.getQueryState<Environment[]>(envKeys.list)
    return (
      !!key &&
      active.current === key &&
      [a, b, c].every((q) => q?.status === 'success' && q.fetchStatus === 'idle') &&
      scope(env, space, a?.data, b?.data, c?.data)?.key === key
    )
  }
  return { loading, access: selected && { ...selected, current } }
}

export function useAccess(env: string, space: DictSpace) {
  return useAccessState(env, space).access
}

export type Access = NonNullable<ReturnType<typeof useAccess>>
export function check(s: Access, signal?: AbortSignal, write = false) {
  if (signal?.aborted || !s.current() || (write && !s.write)) throw new Error(L.denied)
}
