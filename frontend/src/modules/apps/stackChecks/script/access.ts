import { useMemo } from 'react'
import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'

export type Access = { env: string; app: string; session: object; valid: () => boolean }

// 权限变化时失效的标记只随本地草稿保留，不写入检查配置。
export const scriptSession = Symbol('scriptSession')
export function useScriptAccess(
  env: string,
  app: string | undefined,
  nav: Navigation | undefined,
  enabled: boolean,
) {
  const client = useQueryClient()
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  const environments = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken })
  const user = me.data?.user
  const available =
    enabled &&
    !me.error &&
    !environments.error &&
    !!user?.id &&
    !!app &&
    nav?.environmentId === env &&
    environments.data?.find((v) => v.id === env)?.appId === app &&
    ['deploy.template:read', 'deploy.template:write', 'ops.record:read'].every((k) =>
      nav.permissions.includes(k),
    )
  const scope = JSON.stringify([env, app, user?.id, user?.subjectType, available])
  const session = useMemo(() => ({ scope }), [scope])
  if (!available || !app) return
  const valid = () => {
    const grant = client.getQueryState<Navigation>(authKeys.navigation(env))
    const actor = client.getQueryState<Me>(authKeys.me)
    const list = client.getQueryState<Environment[]>(envKeys.list)
    return (
      !grant?.error &&
      grant?.data === nav &&
      !actor?.error &&
      actor?.data === me.data &&
      !list?.error &&
      list?.data === environments.data
    )
  }
  return { env, app, session, valid }
}
