import { skipToken, useQuery, type QueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envApi, envKeys, type Environment } from '@/lib/env'
import { api } from '@/lib/request/client'
import L from './messages.json'

type Snapshot<T> = { data?: T; error: unknown } | undefined
function scope(
  env: string,
  nav: Snapshot<Navigation>,
  envs: Snapshot<Environment[]>,
  me: Snapshot<Me>,
) {
  if (nav?.error || envs?.error || me?.error || nav?.data?.environmentId !== env) return
  const grants = nav.data.permissions
  const matches = envs?.data?.filter((e) => e.id === env)
  const app = matches?.length === 1 ? matches[0].appId : undefined
  const user = me?.data?.user
  if (
    !user?.id ||
    typeof app !== 'string' ||
    !app.trim() ||
    !Array.isArray(grants) ||
    !grants.includes('deploy.template:write') ||
    !grants.includes('delivery.project:read')
  )
    return
  return JSON.stringify([env, app, user.subjectType, user.id])
}

export function useSqlScope(env: string) {
  const nav = useQuery<Navigation>({ queryKey: authKeys.navigation(env), queryFn: skipToken })
  const envs = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken })
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  return scope(env, nav, envs, me)
}

export function currentSqlScope(client: QueryClient, env: string) {
  return scope(
    env,
    client.getQueryState<Navigation>(authKeys.navigation(env)),
    client.getQueryState<Environment[]>(envKeys.list),
    client.getQueryState<Me>(authKeys.me),
  )
}

export type SqlFile = { path: string; sqlFile: string; sizeBytes: number; sha256: string }
type Page = { items: SqlFile[]; nextCursor?: string }
const nativePrefix = 's3://delivery/'
const clean = (s: unknown): s is string =>
  typeof s === 'string' && !!s && s.trim() === s && !/[\p{Cc}\\]/u.test(s)

export function validFile(row?: SqlFile): row is SqlFile {
  return (
    !!row &&
    clean(row.path) &&
    row.path.toLowerCase().endsWith('.sql') &&
    !row.path.includes('://') &&
    row.path.split('/').every((part) => part && part !== '.' && part !== '..') &&
    // 只核对服务端原生引用与显示路径的一致性，不由路径生成保存值。
    clean(row.sqlFile) &&
    Array.from(row.sqlFile).length <= 512 &&
    !row.sqlFile.includes(':S3File:') &&
    row.sqlFile.startsWith(nativePrefix) &&
    row.sqlFile.slice(nativePrefix.length) === row.path &&
    typeof row.sha256 === 'string' &&
    /^[a-f0-9]{64}$/.test(row.sha256) &&
    Number.isSafeInteger(row.sizeBytes) &&
    row.sizeBytes >= 0 &&
    row.sizeBytes <= 4 * 1024 * 1024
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
  const current = () => !signal.aborted && currentSqlScope(client, env) === access
  if (!current()) throw new Error(L.unavailable)
  const page = await api.get<Page>(envApi(env, '/deploy/sql-files/candidates'), {
    signal,
    query: { q, limit: 20, cursor },
    expectedStatus: 200,
    get skipAuthRedirect() {
      return !current()
    },
  })
  if (!current()) throw new Error(L.unavailable)
  if (
    !Array.isArray(page?.items) ||
    !page.items.every(validFile) ||
    (page.nextCursor !== undefined &&
      (typeof page.nextCursor !== 'string' || (!!cursor && page.nextCursor === cursor)))
  ) {
    throw new Error(L.invalid)
  }
  return {
    items: page.items.map(({ path, sqlFile, sizeBytes, sha256 }) => ({
      path,
      sqlFile,
      sizeBytes,
      sha256,
    })),
    nextCursor: page.nextCursor,
  }
}
