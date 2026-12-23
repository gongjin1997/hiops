import { http } from '@/lib/http'
import type { Event } from '@/types/api'

export const pageSize = 100

/** 操作记录，新的在前。before 是上一页最后一条的编号，0 表示从最新的开始 */
export const listEvents = (search: string, before: number, signal?: AbortSignal) =>
  http.get<Event[]>('/events', { search, before }, { signal })
