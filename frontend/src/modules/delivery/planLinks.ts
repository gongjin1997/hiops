import type { PlanItem } from '@/api/schema'
import { serviceHref } from '@/lib/env/product'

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
