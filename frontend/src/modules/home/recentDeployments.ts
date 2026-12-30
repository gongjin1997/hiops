import { useQuery } from '@tanstack/react-query'
import type { RecentDeployments } from '@/api/schema'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { deploymentRecordHref } from '@/lib/executions/links'
import { calendarDay } from '@/lib/format/calendar'
import { REFRESH } from '@/lib/query'
import { api } from '@/lib/request/client'
import { statusOf } from '@/lib/status'
import { isApiError } from '@/lib/request/errors'
import M from './deploymentMessages.json'

const present = (value?: string): value is string => typeof value === 'string' && !!value.trim()

function startTime(value?: string | null): value is string {
  return (
    typeof value === 'string' &&
    /^\d{4}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(
      value,
    ) &&
    !!calendarDay(value.slice(0, 10)) &&
    Date.parse(value) >= Date.UTC(1971, 0, 1)
  )
}

// 服务端已按开始时间和堆栈序号取出最近八行，保留数据库的微秒精度与同刻顺序。
export function recentDeployments(env: string, data: RecentDeployments) {
  if (
    data?.envId !== env ||
    !Array.isArray(data.items) ||
    typeof data.hasDeployments !== 'boolean' ||
    (!data.hasDeployments && data.items.length > 0) ||
    data.items.length > 8
  )
    throw new Error(M.invalid)
  const seen = new Set<string>()
  const rows = data.items.flatMap((item) => {
    const id = item?.id
    const release = item?.kind === 'release'
    const key = (release ? 'release:' : 'stack:') + id
    if (
      !present(id) ||
      id !== id.trim() ||
      /[\\/]/.test(id) ||
      /^(?:\.{1,2}|new|app|run-groups)$/i.test(id) ||
      seen.has(key) ||
      (item.kind !== 'run-group' && item.kind !== 'template' && !release) ||
      !startTime(item.startedAt)
    )
      return []
    seen.add(key)
    const status = present(item.status) ? item.status.trim() : undefined
    const domain = release ? 'release' : 'execution'
    const info = statusOf(
      domain,
      status && Object.hasOwn(msg.status[domain], status) ? status : undefined,
    )
    return [
      {
        key,
        at: item.startedAt,
        title: present(item.name) ? item.name : id,
        kind: msg.apps.stacks.kinds[item.kind],
        service: present(item.serviceName) ? item.serviceName : msg.common.empty,
        label: info.label,
        tone: info.tone,
        to: deploymentRecordHref(env, item.kind, id),
      },
    ]
  })
  return { rows, hasDeployments: data.hasDeployments }
}

export function useRecentDeployments(env: string, actor: string, enabled: boolean) {
  return useQuery<ReturnType<typeof recentDeployments>>({
    queryKey: [env, 'home', 'deployments', actor],
    enabled,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: (q) =>
      !isApiError(q.state.error) || ![401, 403].includes(q.state.error.status),
    refetchInterval: (q) => (q.state.error ? false : REFRESH.overview),
    queryFn: async ({ signal }) => {
      const data = await api.get<RecentDeployments>(envApi(env, '/deploy/recent-deployments'), {
        signal,
      })
      // 只将概览字段写入缓存，不保留参数、输入和步骤日志。
      return recentDeployments(env, data)
    },
  })
}
