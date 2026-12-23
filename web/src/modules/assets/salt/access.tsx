import { useLayoutEffect, useRef, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { ForbiddenState, PageLoading } from '@/kit'
import { hasNodeAccess } from '../sections/inspection'
import M from './messages.json'

export type Access = {
  env: string
  actor: string
  current: () => boolean
  canInspect: boolean
  manage: boolean
}

function identity(me?: Me) {
  const user = me?.user
  return user?.id ? JSON.stringify([user.id, user.subjectType]) : ''
}
function rights(nav: Navigation | undefined, env: string) {
  const inspect = hasNodeAccess(nav, env, 'node.inspect:execute', 'cmdb.asset:read')
  const write = hasNodeAccess(nav, env, 'node.salt:write')
  const hosts = hasNodeAccess(nav, env, 'cmdb.asset:read')
  return { inspect, write, hosts, key: JSON.stringify([env, inspect, write, hosts]) }
}

// 在当前页面、原操作者和环境授权范围内处理确认、迟回和导出。
export function SaltAccess({
  env,
  need,
  children,
}: {
  env: string
  need: 'manage' | 'dispatch' | 'inspect'
  children: (access: Access) => ReactNode
}) {
  const me = useMe(),
    nav = useNavigation(env),
    client = useQueryClient()
  const actor = identity(me.data),
    grant = rights(nav.data, env)
  const scope = JSON.stringify([actor, grant.key])
  const mounted = useRef('')
  useLayoutEffect(() => {
    mounted.current = scope
    return () => {
      mounted.current = ''
    }
  }, [scope])
  function current() {
    const m = client.getQueryState<Me>(authKeys.me)
    const n = client.getQueryState<Navigation>(authKeys.navigation(env))
    return (
      mounted.current === scope &&
      m?.status === 'success' &&
      n?.status === 'success' &&
      m.fetchStatus === 'idle' &&
      n.fetchStatus === 'idle' &&
      identity(m.data) === actor &&
      rights(n.data, env).key === grant.key
    )
  }
  if (me.isFetching || nav.isFetching) return <PageLoading />
  if (
    !actor ||
    me.error ||
    nav.error ||
    (need === 'inspect' ? !grant.inspect : !grant.write || (need === 'dispatch' && !grant.hosts))
  )
    return <ForbiddenState description={M.noPermission} />
  return (
    <Scope key={scope}>
      {children({
        env,
        actor,
        current,
        canInspect: grant.inspect,
        manage: grant.write && grant.hosts,
      })}
    </Scope>
  )
}

function Scope({ children }: { children: ReactNode }) {
  return <>{children}</>
}

export function denied(e: unknown) {
  return isApiError(e) && (e.status === 401 || e.status === 403)
}

export function reason(e: unknown) {
  if (denied(e)) return M.noPermission
  if (isApiError(e)) {
    if (e.status === 409) return M.conflict
    if (e.status === 404) return M.notFound
    if (
      e.status === 422 &&
      (e.code.toLowerCase() === 'production_confirm_required' ||
        e.fieldErrors.some((f) => f.field === 'confirmEnvironment'))
    )
      return M.prod
    if (e.status >= 400 && e.status < 500) return M.rejected
  }
  return M.invalid
}
