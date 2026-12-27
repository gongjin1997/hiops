import { useEffect, useEffectEvent, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { REFRESH } from '@/lib/query'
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

/** 实时事件接管刷新或已停止读取时暂停轮询。 */
export function useDetail(s: Access, id: string, pausePolling: boolean) {
  return useQuery({
    ...fresh,
    queryKey: [...releaseKeys.release(s.env, id), s.key],
    queryFn: ({ signal }) => readDetail(s, id, signal),
    refetchInterval: (q) =>
      !pausePolling && !q.state.error && ['running', 'queued'].includes(q.state.data?.status ?? '')
        ? REFRESH.execution
        : false,
  })
}

/** 按首条新事件开启刷新窗口。窗口内合并请求，读取中收到的进度留到下一个窗口。 */
export function useProgressRefresh(
  { refetch, isFetching }: ReturnType<typeof useDetail>,
  seq: string | undefined,
) {
  const [requested, setRequested] = useState('')
  const pending = !!seq && seq !== requested
  const refresh = useEffectEvent(() => {
    if (!seq || isFetching || document.hidden) return
    setRequested(seq)
    void refetch({ cancelRefetch: false })
  })
  useEffect(() => {
    if (!pending || isFetching) return
    let timer: number | undefined
    const schedule = () => {
      window.clearTimeout(timer)
      if (!document.hidden) timer = window.setTimeout(() => refresh(), REFRESH.progress)
    }
    schedule()
    document.addEventListener('visibilitychange', schedule)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', schedule)
    }
  }, [pending, isFetching])
}
