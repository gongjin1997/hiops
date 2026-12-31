import type { PlanItem } from '@/api/schema'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { validRunId } from '@/lib/executions/links'
import { enc } from '@/lib/request/client'
import { serviceHref } from '@/lib/env/product'

// 计划与报告只在有读取权限、执行和目标都能精确定位时提供实例日志。
export function usePlanLog(env: string) {
  const canRead = usePermissions(env).has('ops.record:read')
  return ({ executionId, logTargetId }: Pick<PlanItem, 'executionId' | 'logTargetId'>) =>
    canRead && executionId && logTargetId && validRunId(executionId) && validRunId(logTargetId)
      ? envHref(env, `ops/runs/${enc(executionId)}?target=${enc(logTargetId)}`)
      : undefined
}

// 回滚可以按实例回到不同版本。只在目标唯一时跳过版本选择。
export function planServices(
  env: string,
  view: 'checks' | 'instances',
  fallback?: string,
  items?: Pick<PlanItem, 'toVersionId' | 'serviceName' | 'action'>[],
) {
  const rows = items?.filter((item) => item.action !== 'remove') ?? []
  const versions = new Set(rows.map((item) => item.toVersionId || fallback))
  const names = new Set(rows.map((item) => item.serviceName))
  return serviceHref(
    env,
    versions.size > 1 ? undefined : versions.values().next().value || fallback,
    view,
    names.size === 1 ? names.values().next().value : undefined,
  )
}
