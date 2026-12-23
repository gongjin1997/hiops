import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envKeys, useEnvironments, type Environment } from '@/lib/env'
import { isApiError } from '@/lib/request/errors'
import { errorText } from '@/lib/query/action'
import { msg } from '@/i18n'

function identify(id: string, me?: Me, nav?: Navigation, envs?: Environment[]) {
  const user = me?.user
  if (!user?.id || !id || nav?.environmentId !== id || !envs?.some((e) => e.id === id)) return
  const platform =
    user.isAdmin &&
    nav.platformPermissions?.includes('system.environment:read') &&
    nav.permissions.includes('system.environment:read')
  const write =
    (nav.envPermissions?.includes('env.member:write') &&
      nav.permissions.includes('env.member:write')) ||
    (platform &&
      nav.platformPermissions.includes('system.environment:write') &&
      nav.permissions.includes('system.environment:write'))
  if (!platform && !write) return
  const accounts =
    platform &&
    nav.platformPermissions.includes('system.user:read') &&
    nav.permissions.includes('system.user:read')
  // 级别说明读权限目录，接口要平台的 system.role:read
  const levels =
    platform &&
    nav.platformPermissions.includes('system.role:read') &&
    nav.permissions.includes('system.role:read')
  return {
    id,
    actor: user.id,
    platform,
    accounts,
    write,
    levels,
    key: JSON.stringify([id, user.id, user.subjectType, platform, accounts, write, levels]),
  }
}

// 只接受当前主体在地址所指环境的新授权。旧表单回调也要重查查询缓存。
export function useMemberAccess(id: string) {
  const client = useQueryClient()
  const me = useMe()
  const nav = useNavigation(id)
  const envs = useEnvironments()
  const loading = me.isLoading || envs.isLoading || nav.isLoading || nav.isFetching
  const scope =
    !loading && !me.error && !nav.error && !envs.error
      ? identify(id, me.data, nav.data, envs.data)
      : undefined
  function allowed() {
    const current = client.getQueryState<Navigation>(authKeys.navigation(id))
    const actor = client.getQueryState<Me>(authKeys.me)
    const list = client.getQueryState<Environment[]>(envKeys.list)
    return (
      !!scope &&
      !actor?.error &&
      !list?.error &&
      current?.status === 'success' &&
      current.fetchStatus === 'idle' &&
      identify(id, actor?.data, current.data, list?.data)?.key === scope.key
    )
  }
  return {
    loading,
    env: envs.data?.find((e) => e.id === id),
    access: scope && { ...scope, allowed },
  }
}

export type MemberAccess = NonNullable<ReturnType<typeof useMemberAccess>['access']>

// 关闭或切换时只撤销客户端等待。写入可能已受理，下一次进入时重新读取。
export function useMemberRequest<A, R>(
  access: MemberAccess,
  request: (arg: A, signal: AbortSignal) => Promise<R>,
  success: (result: R) => void,
  lookup = false,
) {
  const client = useQueryClient()
  const pending = useRef<AbortController | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useLayoutEffect(
    () => () => {
      pending.current?.abort()
    },
    [],
  )
  function reset() {
    pending.current?.abort()
    pending.current = null
    setBusy(false)
    setError('')
  }
  async function run(arg: A) {
    if (!access.write || !access.allowed() || pending.current) return
    const operation = new AbortController()
    pending.current = operation
    const current = () => !operation.signal.aborted && access.allowed()
    setBusy(true)
    setError('')
    try {
      const value = await request(arg, operation.signal)
      if (current()) success(value)
    } catch (e) {
      if (!current()) return
      if (isApiError(e) && (e.status === 403 || (!lookup && e.status === 404))) {
        void client.invalidateQueries({ queryKey: authKeys.navigation(access.id) })
      }
      setError(
        isApiError(e) && ([409, 422].includes(e.status) || (lookup && e.status === 404))
          ? errorText(e)
          : msg.common.errors.internal,
      )
    } finally {
      if (current()) {
        pending.current = null
        setBusy(false)
      }
    }
  }
  return { busy, error, reset, run }
}
