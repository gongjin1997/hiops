import type { QueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { isApiError } from '@/lib/request/errors'
import type { DeliveryProjectItem } from '@/api/schema'
import { readProjectPage } from '@/lib/overview/projects'
import M from './messages.json'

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
  const read = nav.permissions.includes('delivery.project:read')
  const deploy = [
    'env.settings:read',
    'ops.record:read',
    'config.file:read',
    'node.agent:read',
  ].every((k) => nav.permissions.includes(k))
  const schedule = nav.permissions.includes('flow.schedule:write')
  return {
    env,
    write,
    read,
    deploy,
    schedule,
    key: JSON.stringify([env, user.subjectType, user.id, write, read, deploy, schedule]),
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

const valid = (v: unknown): v is string =>
  typeof v === 'string' && !!v && v.trim() === v && !/\p{Cc}/u.test(v)
export const label = (row: DeliveryProjectItem) =>
  [row.name, row.product, row.targetVersion, row.id].filter(Boolean).join(' · ')

export async function page(env: string, q: string, cursors: string[], signal: AbortSignal) {
  const result = await readProjectPage(
    env,
    { q: q.trim(), limit: 100, cursor: cursors.at(-1) ?? '' },
    signal,
  )
  if (!Array.isArray(result?.items) || result.items.length > 100) throw new Error(M.failure)
  const seen = new Set<string>()
  for (const { id, envId, name, product, targetVersion } of result.items) {
    if (
      env !== envId ||
      !valid(id) ||
      seen.has(id) ||
      typeof name !== 'string' ||
      typeof product !== 'string' ||
      (targetVersion != null && typeof targetVersion !== 'string')
    )
      throw new Error(M.failure)
    seen.add(id)
  }
  const { items: rows, nextCursor: next } = result
  if (next !== undefined && (!valid(next) || !rows.length || cursors.includes(next)))
    throw new Error(M.expired)
  return { rows, next }
}

// q 是字面子串搜索。必须按当前环境的原编号确认，不能凭同名首行替换。
export async function resolveProject(env: string, id: string, signal: AbortSignal) {
  if (!valid(id)) throw new Error(M.missing)
  const cursors: string[] = []
  while (!signal.aborted) {
    const { rows, next } = await page(env, id, cursors, signal)
    const item = rows.find((r) => r.id === id)
    if (item) return item
    if (!next) break
    cursors.push(next)
  }
  throw new Error(M.missing)
}

export function reason(e: unknown) {
  if (isApiError(e)) {
    if ([401, 403, 404].includes(e.status)) return M.denied
    if (e.status === 400 && e.details.field === 'cursor') return M.expired
  }
  if (e instanceof Error && [M.missing, M.expired].includes(e.message)) return e.message
  return M.failure
}
