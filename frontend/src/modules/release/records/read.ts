import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import type { ListState } from '@/lib/list'
import { api, enc } from '@/lib/request/client'
import { releaseKeys, type ReleaseRecord } from '../api'
import type { Access } from '../catalog/access'
import { belongs, check, fresh, unique, valid } from '../catalog/data'
import { validTasks } from '../nodeSelection/tasks'
import T from '../nodeSelection/text.json'
import L from '../catalog/messages.json'

type Page = { items: ReleaseRecord[]; next?: string; projectId?: string }
type Filters = Pick<ListState, 'filters' | 'before' | 'q'>
export function readPage(s: Access, value: Page, { filters, before }: Filters) {
  if (
    !belongs(value, s.env) ||
    !Array.isArray(value.items) ||
    (value.next !== undefined &&
      (typeof value.next !== 'string' || (value.next && value.next === before))) ||
    value.items.some(
      (r) =>
        !belongs(r, s.env) ||
        r.projectId !== s.env ||
        (filters.application && filters.application !== r.application) ||
        (filters.environment && filters.environment !== r.environment) ||
        (filters.status && filters.status !== r.status),
    )
  )
    throw new Error(L.invalid)
  return { items: unique(value.items, (r) => r.id), next: value.next }
}
export function useRecords(s: Access, { filters, q, before }: Filters) {
  const params = { paged: 1, limit: 20, ...filters, q, before }
  return useQuery({
    ...fresh,
    queryKey: [...releaseKeys.releases(s.env), s.key, params],
    queryFn: async ({ signal }) => {
      check(s, signal)
      const result = await api.get<Page>(envApi(s.env, '/releases'), {
        query: params,
        signal,
        expectedStatus: 200,
      })
      check(s, signal)
      return readPage(s, result, { filters, q, before })
    },
  })
}
export async function readDetail(s: Access, id: string, signal: AbortSignal) {
  check(s, signal)
  if (!valid(id)) throw new Error(L.invalid)
  const result = await api.get<ReleaseRecord>(envApi(s.env, '/releases/' + enc(id)), {
    signal,
    headers: { 'Cache-Control': 'no-store' },
    expectedStatus: 200,
  })
  check(s, signal)
  if (!belongs(result, s.env) || result.id !== id || result.projectId !== s.env)
    throw new Error(L.invalid)
  if (!validTasks(result.nodes ?? [], id, s.env)) throw new Error(T.invalid)
  return result
}

/** streaming 为真时事件流在推送进度，由页面在收到事件时刷新，不再 3 秒轮询。 */
export function useDetail(s: Access, id: string, streaming = false) {
  return useQuery({
    ...fresh,
    queryKey: [...releaseKeys.release(s.env, id), s.key],
    queryFn: ({ signal }) => readDetail(s, id, signal),
    refetchInterval: (q) =>
      !streaming && !q.state.error && ['running', 'queued'].includes(q.state.data?.status ?? '')
        ? 3000
        : false,
  })
}
