import { queryOptions } from '@tanstack/react-query'
import { http } from '@/lib/http'
import type { Log, Run } from '@/types/api'

export const runActive = (r: Pick<Run, 'status'>) =>
  r.status === 'running' || r.status === 'stopping'

export const runQuery = (id: string) =>
  queryOptions({
    queryKey: ['run', id],
    queryFn: ({ signal }) => http.get<Run>(`/runs/${id}`, undefined, { signal }),
    enabled: !!id,
  })

export const runApi = {
  retry: (id: string) => http.post(`/runs/${id}/retry`),
  skip: (id: string) => http.post(`/runs/${id}/skip`),
  stop: (id: string) => http.post(`/runs/${id}/stop`),
  /** from 是负数时从末尾往前数 */
  log: (task: number, attempt: number, from: number, signal?: AbortSignal) =>
    http.get<Log>(`/tasks/${task}/log`, { attempt, from }, { signal }),
  logUrl: (task: number, attempt: number) => `/api/tasks/${task}/log.txt?attempt=${attempt}`,
}
