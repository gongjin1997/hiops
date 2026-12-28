import { hostAction } from '@/lib/executions/hostActions'
import { hasUnresolvedTarget, needsResolution } from '@/lib/executions/state'
import type { StackRecord } from '@/api/schema'

// 堆栈的人工处理按整次执行提交。弹窗打开期间有回执到达时，不能让原来的依据
// 自动覆盖另一批目标。范围只含可处理的尝试，不包含日志和回执内容。
export function stackResolution(stack?: StackRecord) {
  const steps = stack?.run?.steps ?? []
  const unresolved = hasUnresolvedTarget(steps)
  const isolated = stack?.status === 'manual_intervention' && !unresolved
  const reconcile =
    unresolved ||
    needsResolution(stack?.status) ||
    steps.some((step) => needsResolution(step.status))
  const attempts: [string, string, number, string][] = []
  let confirm = false
  let needsReceipt = false
  if (reconcile && (stack?.status === 'running' || needsResolution(stack?.status))) {
    for (const step of steps) {
      if (!['pending', 'running', 'unconfirmed', 'manual_intervention'].includes(step.status))
        continue
      for (const target of step.targets ?? []) {
        // 与内核 resolveManually 一致。执行整体被隔离时，未下发的目标只能放弃。
        const sent = needsResolution(target.status) || (isolated && target.status === 'running')
        const waiting =
          isolated &&
          (target.status === 'pending' ||
            (target.status === 'failed' && target.attemptCount < target.maxAttempts))
        if (!sent && !waiting) continue
        attempts.push([step.id, target.id, target.attemptCount, target.status])
        if (sent) {
          confirm = true
          if (hostAction(step.executorType)) needsReceipt = true
        }
      }
    }
  }
  return {
    reconcile,
    confirm: confirm && !needsReceipt,
    abandon: attempts.length > 0,
    scope: JSON.stringify([stack?.executionRunId, attempts]),
  }
}
