import type { DeploymentRecord, ExecutionRecordView, Run } from '@/api/schema'
import { envApi, envHref } from '@/lib/env'
import { apiUrl, enc } from '@/lib/request/client'

const executionTypes = ['ops_job', 'workflow_run', 'delivery_plan', 'deploy_stack', 'release']

export function deploymentRecordHref(
  env: string,
  kind: DeploymentRecord['kind'] | 'stack',
  id: string,
) {
  return envHref(env, `apps/records/${kind === 'release' ? 'releases' : 'stacks'}/${enc(id)}`)
}

export function runOwnerHref(env: string, run: Run, has: (permission: string) => boolean) {
  const id = run.owner?.id
  if (!id || !validRunId(id)) return
  if (run.owner?.kind === 'stack' && run.kind === 'template' && has('deploy.record:read'))
    return deploymentRecordHref(env, 'stack', id)
  if (
    run.owner?.kind === 'project' &&
    id === run.sourceRef &&
    ['delivery_plan', 'delivery_verify'].includes(run.kind) &&
    has('delivery.project:read')
  )
    return envHref(env, `delivery/projects/${enc(id)}`)
}

export function workflowRunHref(env: string, id: string, step?: string) {
  const path = envHref(env, `apps/workflows/runs/${enc(id)}`)
  return step ? path + '?step=' + enc(step) : path
}

export const jobRecordHref = (env: string, id: string) =>
  envHref(env, `ops/runs/${enc(id)}?source=ops_job`)

export function validRunId(id: string) {
  return !!id && id !== '.' && id !== '..' && /^[\p{L}\p{N}_.:-]+$/u.test(id)
}

// 同一 type 可能来自执行内核、独立作业或独立服务检查。只比对当前环境内已知的完整路径，
// 地址中只保存可枚举的来源，绝不把服务端路径直接用作页面地址或请求地址。
export function executionHref(
  env: string,
  {
    type,
    id,
    detailPath,
    stackId,
  }: Pick<ExecutionRecordView, 'type' | 'id' | 'detailPath' | 'stackId'>,
  has: (permission: string) => boolean,
): string | undefined {
  if (!has('ops.record:read') || !validRunId(id) || !executionTypes.includes(type)) return
  const matches = (path: string, ref = id) =>
    detailPath === apiUrl(envApi(env, `/${path}/${enc(ref)}`))
  if (stackId != null)
    return type === 'deploy_stack' &&
      validRunId(stackId) &&
      matches('deploy/stacks', stackId) &&
      has('deploy.record:read')
      ? deploymentRecordHref(env, 'stack', stackId)
      : undefined
  const link = envHref(env, `ops/runs/${enc(id)}`)
  if (type === 'workflow_run')
    return matches('workflows/runs') && has('flow.workflow:read')
      ? workflowRunHref(env, id)
      : undefined
  if (type === 'ops_job' && matches('ops/jobs')) return jobRecordHref(env, id)
  if (type !== 'release' && matches('executions')) return link
  if (type === 'ops_job' && matches('check-runs'))
    return has('observe.metric:read') ? link + '?source=check' : undefined
  if (type === 'release' && matches('releases'))
    return has('deploy.record:read') ? deploymentRecordHref(env, 'release', id) : undefined
}
