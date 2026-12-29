import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import type { OpsScript } from '../api'

export type DetailPage<T> = { items: T[]; nextCursor?: string }
export type DetailLabels = Record<
  | 'title'
  | 'hint'
  | 'action'
  | 'search'
  | 'empty'
  | 'noMatch'
  | 'changed'
  | 'denied'
  | 'reload'
  | 'cursor'
  | 'restart'
  | 'failed'
  | 'invalid'
  | 'query',
  string
> & { limit?: string }

const limit = 20
export const printable = (s: unknown): s is string =>
  typeof s === 'string' && !/[\p{Cc}\p{Cs}]/u.test(s)
export const text = (s: unknown): s is string => printable(s) && !!s && s.trim() === s
export const record = (x: unknown): x is Record<string, unknown> =>
  !!x && typeof x === 'object' && !Array.isArray(x)
export const only = (r: object, fields: string[]) => Object.keys(r).every((k) => fields.includes(k))

export function identity(s: OpsScript, env: string) {
  if (
    s.envId !== env ||
    !text(s.scriptName) ||
    !text(s.id) ||
    Array.from(s.id).length > 128 ||
    /[\\/]/.test(s.id) ||
    s.id === '.' ||
    s.id === '..'
  )
    return

  return { id: s.id, name: s.scriptName }
}

export function pageRows<T>(
  raw: Record<string, unknown>,
  fields: string[],
  history: string[],
  parse: (item: unknown) => T,
  rowKey: (row: T) => string,
  L: DetailLabels,
): DetailPage<T> {
  if (
    !only(raw, ['scriptId', 'items', 'nextCursor', ...fields]) ||
    !Array.isArray(raw.items) ||
    raw.items.length > limit
  )
    throw new Error(L.invalid)
  const items = raw.items.map(parse)
  if (new Set(items.map(rowKey)).size !== items.length) throw new Error(L.invalid)
  const nextCursor = raw.nextCursor
  if (
    nextCursor !== undefined &&
    (!items.length ||
      !text(nextCursor) ||
      nextCursor.length > 32768 ||
      history.includes(nextCursor))
  )
    throw new Error(L.cursor)
  return { items, nextCursor }
}

export async function readPage(
  env: string,
  scriptId: string,
  path: 'node-status' | 'template-references',
  q: string,
  history: string[],
  signal: AbortSignal,
  allowed: () => boolean,
  L: DetailLabels,
) {
  const current = () => !signal.aborted && allowed()
  if (!current()) throw new Error(L.denied)
  const raw = await api
    .get<unknown>(envApi(env, '/ops/scripts/' + enc(scriptId) + '/' + path), {
      signal,
      query: { q, limit, cursor: history.at(-1) },
      expectedStatus: 200,
      headers: { 'Cache-Control': 'no-store' },
      get skipAuthRedirect() {
        return !current()
      },
    })
    .catch((e) => {
      if (isApiError(e)) {
        if ([401, 403, 404].includes(e.status)) throw new Error(L.denied)
        if (e.status === 409 || (e.status === 400 && e.details.field === 'scriptId'))
          throw new Error(L.changed)
        if (e.status === 400 && e.details.field === 'cursor') throw new Error(L.cursor)
        if (e.status === 400 && e.details.field === 'q') throw new Error(L.query)
        if (e.status === 400 && e.details.field === 'limit' && L.limit) throw new Error(L.limit)
      }
      throw new Error(L.failed)
    })
  if (!current()) throw new Error(L.denied)
  return raw
}
