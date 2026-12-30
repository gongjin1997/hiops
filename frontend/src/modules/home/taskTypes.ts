import type { DeliveryProjectItem } from '@/api/schema'

export type Check = {
  id: string
  product: string
  versionId: string
  expired: boolean
  projectId?: string
}
export type Target = Pick<
  DeliveryProjectItem,
  | 'id'
  | 'envId'
  | 'name'
  | 'product'
  | 'status'
  | 'scenario'
  | 'targetVersion'
  | 'targetVersionId'
  | 'readOnly'
>
export type RecordView = {
  check: Check
  createdAt: string
  failedCount: number
  projects: Target[]
}

export const taskKinds = [
  'manifest_revision',
  'manual_removal',
  'workflow_checkpoint',
  'precheck_expired',
] as const
