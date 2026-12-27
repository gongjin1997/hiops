import { skipToken, useQuery, type QueryClient } from '@tanstack/react-query'
import type { OpsRepositoryFilePage } from '@/api/schema'
import { filePage, filePageSize } from '@/domain/RepositoryFiles/candidates'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envApi, envKeys, type Environment } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import L from './messages.json'

type Snapshot<T> = { data?: T; error: unknown } | undefined
function scope(
  env: string,
  nav: Snapshot<Navigation>,
  envs: Snapshot<Environment[]>,
  me: Snapshot<Me>,
) {
  if (me?.error || nav?.error || envs?.error || nav?.data?.environmentId !== env) return
  const permissions = nav.data.permissions
  const user = me?.data?.user
  const matches = envs?.data?.filter((item) => item.id === env)
  const current = matches?.length === 1 ? matches[0] : undefined
  if (
    !user?.id ||
    !current?.appId?.trim() ||
    !Array.isArray(permissions) ||
    !permissions.includes('ops.record:read') ||
    !permissions.includes('ops.dispatch:execute')
  )
    return
  return JSON.stringify([
    env,
    current.appId,
    current.class,
    current.name,
    user.subjectType,
    user.id,
  ])
}

export function useRepositoryScope(env: string) {
  const nav = useQuery<Navigation>({ queryKey: authKeys.navigation(env), queryFn: skipToken })
  const envs = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken })
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  return scope(env, nav, envs, me)
}

export function currentScope(client: QueryClient, env: string) {
  return scope(
    env,
    client.getQueryState<Navigation>(authKeys.navigation(env)),
    client.getQueryState<Environment[]>(envKeys.list),
    client.getQueryState<Me>(authKeys.me),
  )
}

export async function candidates(
  client: QueryClient,
  env: string,
  access: string,
  q: string,
  cursor: string,
  signal: AbortSignal,
) {
  const current = () => !signal.aborted && currentScope(client, env) === access
  if (!current()) throw new Error(L.denied)
  const page = await api
    .get<OpsRepositoryFilePage>(envApi(env, '/ops/file-dispatch/repository-files'), {
      signal,
      query: { q, limit: filePageSize, cursor },
      headers: { 'Cache-Control': 'no-store' },
      expectedStatus: 200,
      get skipAuthRedirect() {
        return !current()
      },
    })
    .catch((error) => {
      if (isApiError(error)) {
        if ([401, 403, 404].includes(error.status)) throw new Error(L.denied)
        if (error.status === 400 && error.details.field === 'cursor') throw new Error(L.cursor)
        if (error.status === 400 && error.details.field === 'q') throw new Error(L.query)
      }
      throw new Error(L.unavailable)
    })
  if (!current()) throw new Error(L.denied)
  const result = filePage(page, cursor, 'dispatch')
  if (!result) throw new Error(L.invalid)
  return result
}
