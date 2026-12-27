import { useQuery } from '@tanstack/react-query'
import type { DeployStack, ExecutionRun } from '@/api/schema'
import { msg } from '@/i18n'
import { envApi, envHref } from '@/lib/env'
import { calendarDay } from '@/lib/format/calendar'
import { REFRESH } from '@/lib/query'
import { api, enc } from '@/lib/request/client'
import { statusOf } from '@/lib/status'
import { isApiError } from '@/lib/request/errors'
import M from './deploymentMessages.json'

// GET /deploy/stacks 的 StackRecord 还会携带关联执行与运行组。
type Stack = DeployStack & {
  envId?: string
  serviceName?: string
  runGroupId?: string
  run?: Pick<ExecutionRun, 'id' | 'envId' | 'kind'> & { status?: string; startedAt?: string | null }
}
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

// 同一毫秒内继续按 PostgreSQL 的小数秒比较，等时保留接口顺序。
function newest(a: { at: string }, b: { at: string }) {
  const tail = (at: string) => (/\.(\d+)/.exec(at)?.[1] ?? '').padEnd(9, '0')
  return Date.parse(b.at) - Date.parse(a.at) || tail(b.at).localeCompare(tail(a.at))
}

// 堆栈列表按入库序号返回至多 100 项。只在这批结果内按执行开始时间排序，保留微秒顺序。
export function recentDeployments(env: string, data: { items: Stack[] }) {
  if (!Array.isArray(data?.items)) throw new Error(M.invalid)
  const rows = data.items.flatMap((stack) => {
    const run = stack?.run
    if (
      !run ||
      run.envId !== env ||
      (stack.envId !== undefined && stack.envId !== env) ||
      !present(stack.executionRunId) ||
      run.id !== stack.executionRunId ||
      run.kind !== 'template' ||
      !startTime(run.startedAt)
    )
      return []
    const id = stack.id
    if (
      !present(id) ||
      id !== id.trim() ||
      /[\\/]/.test(id) ||
      /^(?:\.{1,2}|new|app|run-groups)$/i.test(id)
    )
      return []
    // 列表按同一执行快照返回，优先使用堆栈行的状态。
    const status = present(stack.status)
      ? stack.status.trim()
      : present(run.status)
        ? run.status.trim()
        : undefined
    const info = statusOf(
      'execution',
      status && Object.hasOwn(msg.status.execution, status) ? status : undefined,
    )
    return [
      {
        key: id,
        at: run.startedAt,
        title: present(stack.name) ? stack.name : id,
        kind: msg.apps.stacks.kinds[stack.runGroupId ? 'run-group' : 'template'],
        service: present(stack.serviceName) ? stack.serviceName : msg.common.empty,
        label: info.label,
        tone: info.tone,
        to: envHref(env, `apps/stacks/${enc(id)}`),
      },
    ]
  })
  return { rows: rows.sort(newest).slice(0, 8), hasStacks: data.items.length > 0 }
}

export function useRecentDeployments(
  env: string,
  actor: string,
  appId: string | undefined,
  enabled: boolean,
) {
  return useQuery<ReturnType<typeof recentDeployments>>({
    queryKey: [env, 'home', 'deployments', actor, appId],
    enabled,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: (q) =>
      !isApiError(q.state.error) || ![401, 403].includes(q.state.error.status),
    refetchInterval: (q) => (q.state.error ? false : REFRESH.overview),
    queryFn: async ({ signal }) => {
      const data = await api.get<{ items: Stack[] }>(envApi(env, '/deploy/stacks'), { signal })
      // 只将概览字段写入缓存，不保留参数、输入和步骤日志。
      return recentDeployments(env, data)
    },
  })
}
