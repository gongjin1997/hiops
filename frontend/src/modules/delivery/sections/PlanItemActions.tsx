import { projectReadOnly } from '@/lib/overview/projectStage'
// 部署和调测表共用同一个计划项确认框。执行和检查的豁免分别判断。
import { useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { Notice, ReasonModal, type RowActionDef } from '@/kit'
import { deliveryKeys, executeProjectAction, type DeliveryProject, type PlanItem } from '../api'
import { useProjectAction } from '../projectActions'
import { findDownstreamServices, projectAllows } from '../util'

const D = msg.delivery.detail
type ItemAction =
  'skip' | 'waive' | 'confirm-removed' | 'reconcile' | 'confirm-succeeded' | 'abandon-item'
interface Selection {
  action: ItemAction
  item: PlanItem
  stepKey: string
  executionRunId: string
  verifyRunId: string
}

function title({ action, item }: Selection) {
  const { serviceName: name, targetKey: target } = item
  if (item.pendingPrerequisite) return D.prerequisiteTitle(D.actions[action], name, target)
  switch (action) {
    case 'skip':
      return item.action === 'check' ? D.skipCheckTitle(name, target) : D.skipTitle(name, target)
    case 'waive':
      return item.checkStatus === 'failed'
        ? D.waiveCheckTitle(name, target)
        : D.waiveTitle(name, target)
    case 'confirm-removed':
      return D.confirmRemovedTitle(name, target)
    case 'reconcile':
      return D.reconcileTitle(name, target)
    case 'confirm-succeeded':
      return D.confirmSucceededTitle(name, target)
    case 'abandon-item':
      return D.abandonItemTitle(name, target)
  }
}

function Explanation({ selection, items }: { selection: Selection; items: PlanItem[] }) {
  const { action, item } = selection
  const prerequisite = item.pendingPrerequisite
  if (prerequisite) {
    return (
      <div className="flex flex-col gap-2">
        <p className="[overflow-wrap:anywhere]">{D.prerequisiteName(prerequisite)}</p>
        <Notice type="warning">
          {D.prerequisiteDecision(prerequisite.count, action, prerequisite.kind)}
        </Notice>
      </div>
    )
  }
  if (action === 'skip') {
    if (item.action === 'check') return <p>{D.skipCheckBody}</p>
    const downstream = findDownstreamServices(items, item.serviceName)
    return (
      <div className="flex flex-col gap-2">
        <p>{D.skipBody}</p>
        {downstream.length > 0 && (
          <Notice type="warning">{D.skipDownstreamWarn(downstream)}</Notice>
        )}
      </div>
    )
  }
  const body = {
    waive: item.checkStatus === 'failed' ? D.waiveCheckBody : D.waiveBody,
    'confirm-removed': D.confirmRemovedBody,
    reconcile: D.reconcileBody,
    'confirm-succeeded': D.confirmSucceededBody,
    'abandon-item': D.abandonItemBody,
  }
  return <p>{body[action]}</p>
}

export function usePlanItemActions(
  env: string,
  project: DeliveryProject,
  canExec: boolean,
  items: PlanItem[],
  canConfirmRemoval?: (item: PlanItem) => boolean,
) {
  const [requested, select] = useState<Selection | null>(null)
  const client = useQueryClient()
  const executionRunId = project.executionRunId ?? ''
  const verifyRunId = project.verifyRunId ?? ''
  const act = useProjectAction(
    env,
    project.id,
    ({ selection, reason }: { selection: Selection; reason: string }) =>
      executeProjectAction(env, project.id, selection.action, {
        planItemId: selection.item.id,
        reason,
        stepKey: selection.stepKey,
        expectedExecutionRunId: selection.executionRunId,
        expectedVerifyRunId: selection.verifyRunId,
        expectedAttemptCount: selection.item.attemptCount,
        expectedPrerequisiteTargetId: selection.item.pendingPrerequisite?.targetId,
        expectedPrerequisiteAttemptCount: selection.item.pendingPrerequisite?.attemptCount,
      }),
    { onSuccess: () => select(null) },
  )

  function allowed(item: PlanItem, action: ItemAction) {
    if (
      !canExec ||
      projectReadOnly(project) ||
      project.envId !== env ||
      item.envId !== env ||
      item.projectId !== project.id
    )
      return false

    if (
      item.pendingPrerequisite &&
      !['reconcile', 'confirm-succeeded', 'abandon-item'].includes(action)
    )
      return false
    if (action === 'waive') {
      if (
        !projectAllows(project, action) ||
        item.action === 'skip' ||
        item.executionStatus === 'running'
      )
        return false
      return (!item.waived && item.executionStatus === 'failed') || item.checkStatus === 'failed'
    }
    if (item.waived) return false
    switch (action) {
      case 'skip':
        if (!projectAllows(project, action) || item.action === 'skip') return false
        if (item.action === 'check')
          return (
            item.checkStatus === 'pending' && ['pending', 'skipped'].includes(item.executionStatus)
          )
        return ['pending', 'failed', 'cancelled'].includes(item.executionStatus)
      // 下线确认与核对状态是计划项命令，工程级 allowedActions 不枚举它们。
      case 'confirm-removed':
        return !!canConfirmRemoval?.(item)
      default:
        return (
          item.executionStatus === 'unconfirmed' || item.executionStatus === 'manual_intervention'
        )
    }
  }

  // 重读时不把打开确认框后的新一轮结果当成原来的决定。
  const selection =
    requested &&
    requested.stepKey === project.currentStep &&
    requested.executionRunId === executionRunId &&
    requested.verifyRunId === verifyRunId &&
    items.some(
      (item) =>
        item.id === requested.item.id &&
        item.serviceName === requested.item.serviceName &&
        item.targetKey === requested.item.targetKey &&
        item.executionId === requested.item.executionId &&
        item.attemptCount === requested.item.attemptCount &&
        item.pendingPrerequisite?.targetId === requested.item.pendingPrerequisite?.targetId &&
        item.pendingPrerequisite?.attemptCount ===
          requested.item.pendingPrerequisite?.attemptCount &&
        item.executionStatus === requested.item.executionStatus &&
        item.action === requested.item.action &&
        item.checkStatus === requested.item.checkStatus &&
        item.waived === requested.item.waived &&
        allowed(item, requested.action),
    )
      ? requested
      : null

  // 权限恢复、状态再次变化时，不能让已经失效的确认框自己重开。
  if (requested && !selection) select(null)

  // 已失败的工程默认没有事件流。确认框打开期间同步其他人的决定。
  const watch = !!selection
  useEffect(() => {
    if (!watch) return
    const timer = window.setInterval(() => {
      if (!document.hidden)
        void client.invalidateQueries(
          { queryKey: deliveryKeys.project(env, project.id) },
          { cancelRefetch: false },
        )
    }, 10000)
    return () => window.clearInterval(timer)
  }, [client, env, project.id, watch])

  function actionFor(item: PlanItem, action: ItemAction): RowActionDef | false {
    if (!allowed(item, action)) return false
    return {
      key: action,
      label: D.actions[action],
      danger: action === 'abandon-item',
      onClick: () =>
        select({ item, action, stepKey: project.currentStep, executionRunId, verifyRunId }),
    }
  }

  const dialog = (
    <ReasonModal
      open={!!selection}
      title={selection ? title(selection) : ''}
      optional
      submitText={selection ? D.actions[selection.action] : msg.common.ok}
      danger={selection?.action === 'abandon-item'}
      submitting={act.isPending}
      onClose={() => select(null)}
      onSubmit={(reason) => selection && !act.isPending && act.mutate({ selection, reason })}
    >
      {selection && <Explanation selection={selection} items={items} />}
    </ReasonModal>
  )
  return { actionFor, dialog }
}
