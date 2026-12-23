import { skipToken, useQuery, type QueryClient } from '@tanstack/react-query'
import { authKeys, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envKeys, useEnvironments, type Environment } from '@/lib/env'

function scope(env: string, nav?: Navigation, envs?: Environment[], me?: Me) {
  const matches = envs?.filter((e) => e.id === env)
  const app = matches?.length === 1 && matches[0].appId
  if (
    !app ||
    !app.trim() ||
    nav?.environmentId !== env ||
    !nav.permissions?.includes('deploy.template:write')
  )
    return
  return JSON.stringify([env, app, me?.user?.subjectType, me?.user?.id])
}

export function useAttachmentScope(env: string) {
  const nav = useNavigation(env)
  const envs = useEnvironments()
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  if (nav.error || envs.error || me.error) return
  return scope(env, nav.data, envs.data, me.data)
}

export function currentScope(client: QueryClient, env: string) {
  const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
  const envs = client.getQueryState<Environment[]>(envKeys.list)
  const me = client.getQueryState<Me>(authKeys.me)
  if (nav?.error || envs?.error || me?.error) return
  return scope(env, nav?.data, envs?.data, me?.data)
}
