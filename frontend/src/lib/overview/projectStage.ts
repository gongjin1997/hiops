import type { DeliveryProjectItem } from '@/api/schema'

export function projectReadOnly(
  project: Pick<DeliveryProjectItem, 'readOnly' | 'status'>,
): boolean {
  return project.readOnly || project.status === 'accepted' || project.status === 'abandoned'
}

/** 服务端按工程当前步骤定位所属阶段。未知阶段不猜进度。 */
export function projectStageProgress(
  p: Pick<DeliveryProjectItem, 'stageCount' | 'stageNumber' | 'stageLabel' | 'status'>,
) {
  if (!p.stageNumber || p.stageNumber > p.stageCount) return undefined
  const allOk = p.status === 'accepted'
  return {
    total: p.stageCount,
    done: allOk ? p.stageCount : p.stageNumber - 1,
    stage: p.stageLabel,
    failed: p.status === 'failed' || p.status === 'verify_failed',
    allOk,
  }
}
