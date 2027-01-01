import { validSegment } from '@/lib/request/identifiers'
import { useEffect, useEffectEvent, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { belongsToEnv, envApi } from '@/lib/env'
import { releaseActive } from '@/lib/executions/state'
import { REFRESH } from '@/lib/query'
import { api, enc } from '@/lib/request/client'
import { releaseKeys, type ReleaseRecord } from '../api'
import type { Access } from '../catalog/access'
import { check, fresh } from '../catalog/data'
import { validTasks } from '../nodeSelection/tasks'
import T from '../nodeSelection/text.json'
import L from '../catalog/messages.json'

export async function readDetail(s: Access, id: string, signal: AbortSignal) {
  check(s, signal)
  if (!validSegment(id)) throw new Error(L.invalid)
  const result = await api.get<ReleaseRecord>(envApi(s.env, '/releases/' + enc(id)), {
    signal,
    headers: { 'Cache-Control': 'no-store' },
    expectedStatus: 200,
  })
  check(s, signal)
  if (!belongsToEnv(result, s.env) || result.id !== id || result.projectId !== s.env)
    throw new Error(L.invalid)
  if (!validTasks(result.nodes, id, s.env)) throw new Error(T.invalid)
  return result
}

/** 实时事件接管刷新或已停止读取时暂停轮询。 */
export function useDetail(s: Access, id: string, pausePolling: boolean) {
  return useQuery({
    ...fresh,
    queryKey: [...releaseKeys.release(s.env, id), s.key],
    queryFn: ({ signal }) => readDetail(s, id, signal),
    refetchInterval: (q) =>
      !pausePolling && !q.state.error && releaseActive(q.state.data?.status)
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
