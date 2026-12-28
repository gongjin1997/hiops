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

export const opsKeys = {
  template: (env: string, id: string, version: string) =>
    [env, 'apps', 'template-ops', id, version] as const,
  stacks: (env: string) => [env, 'apps', 'stack-ops'] as const,
}

const templatePath = (env: string, id: string) =>
  envApi(env, `/deploy/templates/${enc(id)}/stack-ops`)
const stackPath = (env: string, id: string) => envApi(env, `/deploy/stacks/${enc(id)}/ops`)
const commandPath = (env: string, id: string, name: string) =>
  stackPath(env, id) + '/commands/' + enc(name)

export const useTemplateOps = (env: string, id: string, version: string, enabled: boolean) =>
  useQuery({
    queryKey: opsKeys.template(env, id, version),
    queryFn: () => api.get<StackOpsConfig>(templatePath(env, id), { query: { version } }),
    enabled,
  })

export const saveTemplateOps = (
  env: string,
  id: string,
  version: string,
  body: DeployStackOpsSaveRequest,
) => api.put<StackOpsConfig>(templatePath(env, id), body, { query: { version } })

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
