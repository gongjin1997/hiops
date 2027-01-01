import type { QueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'

export function context(env: string, nav?: Navigation, me?: Me, envs?: Environment[]) {
  const user = me?.user
  if (
    !envs?.some((entry) => entry.id === env) ||
    !user?.id ||
    nav?.environmentId !== env ||
    !nav.permissions.includes('flow.workflow:read')
  )
    return
  const write = nav.permissions.includes('flow.workflow:write')
  const execute = nav.permissions.includes('flow.workflow:execute')
  const read = nav.permissions.includes('delivery.project:read')
  const deploy = [
    'env.settings:read',
    'ops.record:read',
    'config.file:read',
    'node.agent:read',
  ].every((k) => nav.permissions.includes(k))
  const software = ['deploy.template:read', 'cmdb.asset:read'].every((k) =>
    nav.permissions.includes(k),
  )
  const runSoftware = ['deploy.template:read', 'deploy.stack:execute'].every((k) =>
    nav.permissions.includes(k),
  )
  const schedule = nav.permissions.includes('flow.schedule:write')
  return {
    env,
    write,
    execute,
    read,
    deploy,
    software,
    runSoftware,
    schedule,
    key: JSON.stringify([
      env,
      user.subjectType,
      user.id,
      write,
      execute,
      read,
      deploy,
      software,
      runSoftware,
      schedule,
    ]),
  }
}
export type Session = NonNullable<ReturnType<typeof context>>

export function current(client: QueryClient, session: Session) {
  const nav = client.getQueryState<Navigation>(authKeys.navigation(session.env))
  const me = client.getQueryState<Me>(authKeys.me)
  const envs = client.getQueryState<Environment[]>(envKeys.list)
  return (
    !nav?.error &&
    !me?.error &&
    !envs?.error &&
    context(session.env, nav?.data, me?.data, envs?.data)?.key === session.key
  )
}
