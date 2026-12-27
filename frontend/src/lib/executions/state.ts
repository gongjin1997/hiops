import { REFRESH } from '@/lib/query'

export const isRunning = (status?: string) => status === 'pending' || status === 'running'

export const needsResolution = (status?: string) =>
  status === 'unconfirmed' || status === 'manual_intervention'

// 与执行内核的调度范围相同。待核对时仍会收到回执，需人工处理时调度已暂停。
const advancing = (status?: string) => isRunning(status) || status === 'unconfirmed'

export const detailInterval = (status?: string) => (advancing(status) ? REFRESH.execution : false)

export const listInterval = (items?: { status: string }[] | null) =>
  items?.some(
    ({ status }) =>
      advancing(status) || status === 'queued' || status === 'paused' || status === 'cancelling',
  )
    ? REFRESH.activeList
    : false

type Step = { status: string; targets?: { status: string }[] }

export const hasUnresolvedTarget = (steps: Step[]) =>
  steps.some((step) => step.targets?.some((t) => needsResolution(t.status)))

const retryable = new Set(['failed', 'cancelled', 'manual_intervention', 'succeeded_with_warnings'])

// 整次重试会核对所有步骤，即使待核对目标不在失败步骤中也不能重试。
export function canRetryRun(status: string, steps?: Step[]) {
  if (!retryable.has(status)) return false
  // 堆栈列表只带摘要，需人工处理时必须到详情核对具体步骤。
  if (!steps) return status !== 'manual_intervention'
  return !hasUnresolvedTarget(steps) && steps.some((step) => retryable.has(step.status))
}
