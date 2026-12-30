import { envApi, envHref } from '@/lib/env'
import { apiUrl, enc } from '@/lib/request/client'

const executionTypes = ['ops_job', 'workflow_run', 'delivery_plan', 'deploy_stack', 'release']

/** 有单独记录页的两类，其余由执行内核或发布页显示。 */
const recordTypes = ['ops_job', 'workflow_run'] as const
export type RecordType = (typeof recordTypes)[number]

export function isRecordType(value: string): value is RecordType {
  return recordTypes.some((type) => type === value)
}

export function validRunId(id: string) {
  return !!id && id !== '.' && id !== '..' && /^[\p{L}\p{N}_.:-]+$/u.test(id)
}

// 同一 type 可能来自执行内核、历史记录或独立服务检查。只比对当前环境内已知的完整路径，
// 地址中只保存可枚举的来源，绝不把服务端路径直接用作页面地址或请求地址。
export function executionHref(
  env: string,
  { type, id, detailPath }: { type: string; id: string; detailPath: string },
  has: (permission: string) => boolean,
): string | undefined {
  if (!has('ops.record:read') || !validRunId(id) || !executionTypes.includes(type)) return
  const matches = (path: string) => detailPath === apiUrl(envApi(env, `/${path}/${enc(id)}`))
  const link = envHref(env, `ops/runs/${enc(id)}`)
  if (matches('executions')) return link
  if (type === 'ops_job' && matches('check-runs'))
    return has('observe.metric:read') ? link + '?source=check' : undefined
  if (type === 'release' && matches('releases'))
    return has('deploy.record:read') ? envHref(env, `apps/records/releases/${enc(id)}`) : undefined
  if (isRecordType(type) && matches(`executions/${type}`)) return link + '?source=' + type
}
