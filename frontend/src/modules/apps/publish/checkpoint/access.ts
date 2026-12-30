import { useQueryClient } from '@tanstack/react-query'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envKeys, useEnvironments, type Environment } from '@/lib/env'

function identify(env: string, id: string, me?: Me, nav?: Navigation, list?: Environment[]) {
  const user = me?.user
  const current = list?.find((item) => item.id === env)
  if (!user?.id || !current || !id || id === '.' || id === '..' || nav?.environmentId !== env)
    return
  const has = (p: string) => nav.permissions?.includes(p) && nav.envPermissions?.includes(p)
  if (!has('flow.workflow:read')) return
  const execute = !!has('flow.workflow:execute')
  const project = !!has('delivery.project:read')
  const deploy = !!has('deploy.record:read')
  return {
    project,
    deploy,
    env,
    id,
    current,
    execute,
    key: JSON.stringify([
      env,
      current.class,
      current.name,
      user.subjectType,
      user.id,
      id,
      execute,
      project,
      deploy,
    ]),
  }
}

export function useRunAccess(env: string, id: string) {
  const client = useQueryClient()
  const me = useMe()
  const nav = useNavigation(env)
  const list = useEnvironments()
  const loading = me.isFetching || nav.isFetching || list.isFetching
  const scope = identify(env, id, me.data, nav.data, list.data)
  function active() {
    const actor = client.getQueryState<Me>(authKeys.me)
    const access = client.getQueryState<Navigation>(authKeys.navigation(env))
    const envs = client.getQueryState<Environment[]>(envKeys.list)
    return (
      !!scope &&
      [actor, access, envs].every((q) => q?.status === 'success' && q.fetchStatus === 'idle') &&
      identify(env, id, actor?.data, access?.data, envs?.data)?.key === scope.key
    )
  }
  return { loading, access: scope && active() ? { ...scope, active } : undefined }
}

export type RunAccess = NonNullable<ReturnType<typeof useRunAccess>['access']>
