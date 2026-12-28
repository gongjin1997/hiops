import type { StackRecord } from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { envApi, envHref } from '@/lib/env'
import { REFRESH } from '@/lib/query'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { statusOf } from '@/lib/status'

// 堆栈列表按入库序号返回至多 100 项，只在这批里按开始执行的时间排序。
export function recentDeployments(env: string, data: { items: StackRecord[] }) {
  const rows = data.items.flatMap((stack) => {
    if (!stack.startedAt) return []
    const { label, tone } = statusOf('execution', stack.status)
    return [
      {
        key: stack.id,
        at: stack.startedAt,
        title: stack.name,
        kind: msg.apps.stacks.kinds[stack.runGroupId ? 'run-group' : 'template'],
        service: stack.serviceName || msg.common.empty,
        label,
        tone,
        to: envHref(env, `apps/stacks/${enc(stack.id)}`),
      },
    ]
  })
  rows.sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
  return { rows: rows.slice(0, 8), hasStacks: data.items.length > 0 }
}

export function useRecentDeployments(env: string, enabled: boolean) {
  return useQuery<ReturnType<typeof recentDeployments>>({
    queryKey: [env, 'home', 'deployments'],
    enabled,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: (q) =>
      !isApiError(q.state.error) || ![401, 403].includes(q.state.error.status),
    refetchInterval: (q) => (q.state.error ? false : REFRESH.overview),
    queryFn: async ({ signal }) =>
      // 只将概览字段写入缓存，不保留参数、输入和步骤日志。
      recentDeployments(
        env,
        await api.get<{ items: StackRecord[] }>(envApi(env, '/deploy/stacks'), { signal }),
      ),
  })
}
