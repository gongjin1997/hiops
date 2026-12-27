import { skipToken, useQuery, type QueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'

type Snapshot<T> = { data?: T; error: unknown } | undefined
function scope(
  env: string,
  templateAccess: string,
  nav: Snapshot<Navigation>,
  envs: Snapshot<Environment[]>,
  me: Snapshot<Me>,
) {
  if (nav?.error || envs?.error || me?.error || nav?.data?.environmentId !== env) return
  const permissions = nav.data.permissions
  const matches = envs?.data?.filter((e) => e.id === env)
  const app = matches?.length === 1 ? matches[0].appId : undefined
  const user = me?.data?.user
  if (
    !user?.id ||
    typeof app !== 'string' ||
    !app.trim() ||
    !Array.isArray(permissions) ||
    ![templateAccess, 'config.file:read', 'delivery.project:read', 'delivery.param:read'].every(
      (p) => permissions.includes(p),
    )
  )
    return
  return JSON.stringify([env, app, user.subjectType, user.id, templateAccess])
}

export function usePreviewScope(env: string, templateAccess: string) {
  const nav = useQuery<Navigation>({ queryKey: authKeys.navigation(env), queryFn: skipToken })
  const envs = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken })
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  return scope(env, templateAccess, nav, envs, me)
}

export function currentScope(client: QueryClient, env: string, templateAccess: string) {
  return scope(
    env,
    templateAccess,
    client.getQueryState<Navigation>(authKeys.navigation(env)),
    client.getQueryState<Environment[]>(envKeys.list),
    client.getQueryState<Me>(authKeys.me),
  )
}
