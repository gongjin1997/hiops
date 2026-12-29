import type {
  DeployStackOpsCommandRunRequest,
  DeployStackOpsCommandRunResponse,
  DeployStackOpsSaveRequest,
  DeployStackOpsStatusCheckRequest,
  StackCheckRun,
  StackCommandJob,
  StackOpsConfig,
  StackOpsView,
} from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import L from './messages.json'

export const opsKeys = {
  template: (env: string, id: string, version: string) =>
    [env, 'apps', 'template-ops', id, version] as const,
  stacks: (env: string) => [env, 'apps', 'stack-ops'] as const,
}

const stackPath = (env: string, id: string) => envApi(env, `/deploy/stacks/${enc(id)}/ops`)
const commandPath = (env: string, id: string, name: string) =>
  stackPath(env, id) + '/commands/' + enc(name)

// 保存后服务端会按名称重新排序。按名称核对命令的脚本或检查项的类型。
function matchesRows<T>(rows: T[], sent: T[] | undefined, identity: (row: T) => [string, string]) {
  if (!Array.isArray(rows) || (sent && rows.length !== sent.length)) return false
  const saved = new Map<string, string>()
  for (const row of rows) {
    if (!row) return false
    const [name, value] = identity(row)
    if (
      typeof name !== 'string' ||
      !name.trim() ||
      typeof value !== 'string' ||
      !value.trim() ||
      saved.has(name.trim())
    )
      return false
    saved.set(name.trim(), value)
  }
  return (
    !sent ||
    sent.every((row) => {
      const [name, value] = identity(row)
      return saved.get(name.trim()) === value && saved.delete(name.trim())
    })
  )
}

// 两个列表按版本一起替换。缺少任何一个列表时不能把响应当成空配置。
export async function templateOps(
  env: string,
  id: string,
  version: string,
  body?: DeployStackOpsSaveRequest,
) {
  const path = envApi(env, `/deploy/templates/${enc(id)}/stack-ops`)
  const options = { query: { version } }
  const data = body
    ? await api.put<StackOpsConfig>(path, body, options)
    : await api.get<StackOpsConfig>(path, options)
  if (
    data?.templateId !== id ||
    data.templateVersion !== version ||
    typeof data.revision !== 'string' ||
    !data.revision.trim() ||
    !matchesRows(data.commands, body?.commands, (c) => [c.commandName, c.scriptId]) ||
    !matchesRows(data.statusChecks, body?.statusChecks, (c) => [c.name, c.checkType]) ||
    !data.statusChecks.every(
      ({ checkType, config }) =>
        Object.keys(L.types).includes(checkType) &&
        (config === undefined ||
          (!!config && typeof config === 'object' && !Array.isArray(config))),
    )
  ) {
    throw new Error(body ? L.resultUnknown : L.incomplete)
  }
  return data
}

export const useTemplateOps = (env: string, id: string, version: string, enabled: boolean) =>
  useQuery({
    queryKey: opsKeys.template(env, id, version),
    queryFn: () => templateOps(env, id, version),
    enabled,
  })

export const useStackOps = (env: string, id: string) =>
  useQuery({
    queryKey: [...opsKeys.stacks(env), id],
    queryFn: () => api.get<StackOpsView>(stackPath(env, id)),
    refetchInterval: (q) => (q.state.data?.checkState === 'running' ? 5_000 : false),
  })

export const runStackChecks = (env: string, id: string, body: DeployStackOpsStatusCheckRequest) =>
  api.post<StackCheckRun>(stackPath(env, id) + '/status/check', body)

export const runStackCommand = (
  env: string,
  id: string,
  name: string,
  body: DeployStackOpsCommandRunRequest,
) => api.post<DeployStackOpsCommandRunResponse>(commandPath(env, id, name) + '/run', body)

export const useStackCommandJob = (env: string, id: string, name: string, jobId: string) =>
  useQuery({
    queryKey: [...opsKeys.stacks(env), id, 'job', name, jobId],
    queryFn: () => api.get<StackCommandJob>(commandPath(env, id, name) + '/jobs/' + enc(jobId)),
    refetchInterval: (q) =>
      ['queued', 'running'].includes(q.state.data?.status ?? '') ? 3_000 : false,
  })
