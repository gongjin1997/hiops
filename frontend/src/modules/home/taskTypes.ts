import type { AttentionItem as Entry, OverviewAttention as Page } from '@/api/schema'
import type { HomeProject } from './api'

// 保留原两类的响应兼容性。新增类型没有清单的服务名。
export type AttentionItem = Omit<Entry, 'type' | 'serviceName'> & {
  type: Entry['type'] | 'workflow_checkpoint' | 'precheck_expired'
  serviceName?: string
  runId?: string
  stepKey?: string
  precheckId?: string
  product?: string
  versionId?: string
}
export type OverviewAttention = Omit<Page, 'items' | 'countsByType'> & {
  items: AttentionItem[]
  countsByType: {
    manifest_revision: number
    manual_removal: number
    workflow_checkpoint?: number
    precheck_expired?: number
  }
}
export type Check = {
  id: string
  product: string
  versionId: string
  expired: boolean
  projectId?: string
}
export type Target = Pick<
  HomeProject,
  'id' | 'envId' | 'name' | 'product' | 'status' | 'scenario'
> & { targetVersionId: string; readOnly?: boolean }
export type RecordView = {
  check: Check
  createdAt: string
  failedCount: number
  projects: Target[]
}

export function counts(page: OverviewAttention) {
  const c = page.countsByType
  return [
    c.manifest_revision,
    c.manual_removal,
    c.workflow_checkpoint ?? 0,
    c.precheck_expired ?? 0,
  ]
}
