// 交付管理纯辅助函数：状态色板、步骤树转换与导航、层级排序、规格数值单位解析、规则变量校验（零 UI 依赖）。
import type { StepState, StepTreeItem } from '@/domain/StepTree/StepTree'
import { msg } from '@/i18n'
import { projectStageProgress as stageFromSummary } from '@/lib/overview/projectStage'
import { labelOf, statusOf, type Tone } from '@/lib/status'
import type { AcceptanceReport, DeliveryProject, PlanItem } from './api'

export interface RawStepNode {
  key: string
  label: string
  stage: string
  description: string
  dataSource: string
  actionHint: string
  status: string
  gateSatisfied: boolean
  gateReason?: string
  children?: RawStepNode[]
}

export function mapStepState(status: string): StepState {
  switch (status) {
    case 'done':
      return 'done'
    case 'skipped':
      return 'available'
    case 'active':
      return 'running'
    case 'failed':
      return 'failed'
    case 'blocked':
      return 'todo'
    default:
      return 'todo'
  }
}

/** 把后端返回的嵌套步骤树展平为 StepTree 渲染项（保持 1/2/3 级结构）。 */
export function flattenStepTree(
  nodes: RawStepNode[],
  toFor: (key: string) => string,
): StepTreeItem[] {
  const out: StepTreeItem[] = []
  const walk = (list: RawStepNode[], level: 1 | 2 | 3) => {
    for (const n of list) {
      const children = n.children ?? []
      let meta: string | undefined
      if (children.length > 0) {
        const done = children.filter((c) => c.status === 'done' || c.status === 'skipped').length
        meta = `${done} / ${children.length}`
      }
      if (n.status === 'skipped') meta = msg.status.execution.skipped
      const state = mapStepState(n.status)
      out.push({
        key: n.key,
        label: n.label,
        level,
        state,
        meta,
        to: toFor(n.key),
        reason: n.gateReason || undefined,
      })
      if (children.length > 0) {
        walk(children, level === 1 ? 2 : 3)
      }
    }
  }
  walk(nodes, 1)
  return out
}

/** 收集步骤树中所有可点击的叶子步骤键（无子项时取自身）。 */
export function leafStepKeys(nodes: RawStepNode[]): string[] {
  const out: string[] = []
  const walk = (list: RawStepNode[]) => {
    for (const n of list) {
      if (n.children && n.children.length > 0) walk(n.children)
      else out.push(n.key)
    }
  }
  walk(nodes)
  return out
}

export function findStepNode(nodes: RawStepNode[], key: string): RawStepNode | undefined {
  for (const n of nodes) {
    if (n.key === key) return n
    if (n.children?.length) {
      const hit = findStepNode(n.children, key)
      if (hit) return hit
    }
  }
  return undefined
}

export function neighborSteps(
  nodes: RawStepNode[],
  activeKey: string,
): { prev?: string; next?: string } {
  const leaves = leafStepKeys(nodes)
  const idx = leaves.indexOf(activeKey)
  if (idx < 0) return {}
  return {
    prev: idx > 0 ? leaves[idx - 1] : undefined,
    next: idx + 1 < leaves.length ? leaves[idx + 1] : undefined,
  }
}

/** 计算工程列表阶段条的完成段数、失败状态与标签。 */
export function projectStageProgress(
  stageCount: number,
  status: string,
  currentStep: string,
  stepTree?: RawStepNode[],
): { total: number; done: number; failed: boolean; allOk: boolean } {
  const summary = stageFromSummary({
    stageCount: stageCount || stepTree?.length,
    status,
    currentStep,
  })
  if (!stepTree?.length || summary.allOk) return summary
  const done = stepTree.filter((n) => n.status === 'done' || n.status === 'skipped').length
  const failed = summary.failed || stepTree.some((n) => n.status === 'failed')
  return { total: stepTree.length, done, failed, allOk: false }
}

/**
 * 列表里的当前阶段名（页面设计「工程详情」“阶段条加当前阶段”）：currentStep 是一级阶段或它的子步骤，取所在一级阶段的名称；
 * 已验收的工程停在最后一个阶段。场景定义还没取到时返回 undefined，阶段条退回写“2/4”。
 */
export function projectStageLabel(
  steps: { key: string; label: string; children?: { key: string }[] }[] | undefined,
  currentStep: string,
  status: string,
): string | undefined {
  if (!steps?.length) return undefined
  if (status === 'accepted') return steps[steps.length - 1].label
  return (
    steps.find((st) => st.key === currentStep || st.children?.some((c) => c.key === currentStep))
      ?.label ?? steps[0].label
  )
}

export function tierOrder(tier?: string): number {
  const t = (tier ?? '').toUpperCase()
  if (t === 'M1') return 1
  if (t === 'M2') return 2
  if (t === 'M3') return 3
  return 9
}

/** 解析 CPU / 内存规格值（如 500m、2、4Gi、512Mi），供结构化数值+单位表单使用（D26）。 */
export function specParts(raw: string | undefined, defaultUnit: string) {
  const s = (raw ?? '').trim()
  if (!s) return { amount: null, unit: defaultUnit }
  const m = /^(\d+(?:\.\d+)?)\s*([A-Za-z]*)$/.exec(s)
  if (!m) return { amount: null, unit: defaultUnit }
  // m 是新申请的输入默认值。已有的无后缀 CPU 数值按核读取。
  return { amount: m[1], unit: m[2] || (defaultUnit === 'm' ? 'core' : defaultUnit) }
}

export function formatSpecQuantity(
  amount: number | string | null | undefined,
  unit: string,
): string {
  if (amount == null || amount === '') return ''
  if (typeof amount === 'number' && (!Number.isFinite(amount) || amount <= 0)) return ''
  return unit === 'core' ? String(amount) : `${amount}${unit}`
}

export function projectReadOnly(project: DeliveryProject): boolean {
  return project.readOnly || project.status === 'accepted' || project.status === 'abandoned'
}

export function projectAllows(project: DeliveryProject, action: string): boolean {
  return !projectReadOnly(project) && !!project.allowedActions?.includes(action)
}

/** 验收后只读封存值。历史报告可能没有快照或没有记录版本。 */
export function acceptanceVersion(report: AcceptanceReport): string {
  return (
    report.version?.trim() ||
    report.snapshot?.version?.trim() ||
    report.snapshot?.rollbackVersions
      ?.map((v) => v.version?.trim())
      .filter(Boolean)
      .join(msg.common.listSep) ||
    msg.common.empty
  )
}

function scopedItems(project: DeliveryProject) {
  return (project.planItems ?? []).filter(
    (it) => it.envId === project.envId && it.projectId === project.id,
  )
}

function unfinished(item: PlanItem): boolean {
  return (
    !item.waived &&
    item.action !== 'skip' &&
    item.action !== 'check' &&
    !['succeeded', 'succeeded_with_warnings', 'skipped'].includes(item.executionStatus)
  )
}

export function startConfirmMessage(project: DeliveryProject): string {
  const scoped = scopedItems(project)
  const complete =
    scoped.length === project.planItems?.length &&
    (!project.summary || scoped.length === project.summary.totalItems)
  return msg.delivery.detail.startBody(complete ? scoped.filter(unfinished).length : undefined)
}

export function awaitingManualRemoval(project: DeliveryProject): boolean {
  const summary = project.summary
  if (
    summary?.failedItems ||
    summary?.cancelledItems ||
    summary?.unconfirmedItems ||
    summary?.checksFailed
  ) {
    return false
  }
  const remaining = scopedItems(project).filter(unfinished)
  return (
    remaining.length > 0 &&
    remaining.every(
      (it) => it.action === 'remove' && it.executionStatus === 'pending_manual_confirm',
    )
  )
}

export interface RetryPlanSummary {
  complete: boolean
  total: number
  failed: number
  cancelled: number
  pending: number
  unconfirmed: number
  hasUnconfirmed: boolean
}

/**
 * 对照后端 RetryFailed 与 checkUnconfirmedItems 统计本次重试覆盖的计划项范围：
 * 排除 skip、check 与 waived，按 failed、cancelled、pending 计数；
 * 计划项缺失、含错属项或与汇总数量不一致时标记 complete=false，不编造数量。
 */
export function retryPlanSummary(project: DeliveryProject): RetryPlanSummary {
  const rawItems = project.planItems
  const scoped = scopedItems(project)
  const summary = project.summary
  let executable = 0
  let failed = 0
  let cancelled = 0
  let pending = 0
  let unconfirmed = 0

  for (const it of scoped) {
    if (it.action === 'skip' || it.action === 'check') continue
    executable++
    if (it.waived) continue
    if (it.executionStatus === 'unconfirmed' || it.executionStatus === 'manual_intervention') {
      unconfirmed++
    } else if (it.executionStatus === 'failed') {
      failed++
    } else if (it.executionStatus === 'cancelled') {
      cancelled++
    } else if (it.executionStatus === 'pending') {
      pending++
    }
  }

  const complete =
    Array.isArray(rawItems) &&
    scoped.length === rawItems.length &&
    (summary
      ? scoped.length === summary.totalItems &&
        executable === summary.executableItems &&
        failed === summary.failedItems &&
        cancelled === summary.cancelledItems &&
        unconfirmed === summary.unconfirmedItems
      : scoped.length > 0)
  return {
    complete,
    total: failed + cancelled + pending,
    failed,
    cancelled,
    pending,
    unconfirmed,
    hasUnconfirmed: unconfirmed > 0 || (summary?.unconfirmedItems ?? 0) > 0,
  }
}

/** 生成重试弹窗与生产二次确认共用的提示文案（与 RetryFailed 统计口径一致）。 */
export function retryConfirmMessage(project: DeliveryProject): string {
  const DT = msg.delivery.detail
  const info = retryPlanSummary(project)
  if (info.hasUnconfirmed) {
    return DT.retryBlockedUnconfirmed(info.complete ? info.unconfirmed : undefined)
  }
  if (!info.complete) return DT.retryIncomplete
  if (info.total === 0) return DT.retryEmpty
  const parts: string[] = []
  if (info.failed > 0) parts.push(DT.retryParts.failed(info.failed))
  if (info.cancelled > 0) parts.push(DT.retryParts.cancelled(info.cancelled))
  if (info.pending > 0) parts.push(DT.retryParts.pending(info.pending))
  return DT.retryBody(info.total, parts.join(msg.common.listSep))
}

export interface PrecheckTarget {
  versionId: string
  version: string
}

/** 仅回滚计划逐项决定目标。缩容项的 toVersionId 是卸载脚本来源，不能替代工程目标。 */
export function projectPrechecks(project: DeliveryProject) {
  const targets = new Map<string, PrecheckTarget>()
  const missing: PlanItem[] = []
  const explicit = project.targetVersionId?.trim()
  if (project.scenario === 'rollback') {
    const planned = scopedItems(project).filter((it) => it.action === 'rollback' && unfinished(it))
    for (const item of planned.sort((a, b) => a.seq - b.seq)) {
      const versionId = item.toVersionId?.trim()
      if (!versionId || (explicit && versionId !== explicit)) {
        missing.push(item)
      } else if (!targets.has(versionId)) {
        targets.set(versionId, {
          versionId,
          version: item.toVersion?.trim() || (explicit ? project.targetVersion : ''),
        })
      }
    }
  }
  if (explicit && (project.scenario !== 'rollback' || !project.planItems?.length)) {
    targets.set(explicit, { versionId: explicit, version: project.targetVersion })
  }
  return { targets: [...targets.values()], missing }
}

/** 判定预检失败项是否允许豁免（B15、D-05）：证书、数据库连通、端口和节点在线四类可豁免。 */
export function isPrecheckWaivable(item: { category?: string; details?: unknown }): boolean {
  const cat = (item.category ?? '').trim()
  if (
    cat !== 'certificate_expiry' &&
    cat !== 'connectivity_db' &&
    cat !== 'port_check' &&
    cat !== 'node_online'
  ) {
    return false
  }
  if (item.details && typeof item.details === 'object') {
    const rec = item.details as Record<string, unknown>
    if (rec.waivable === false) return false
  }
  return true
}

/** 人工下线的确认理由记在 waiveReason。旧计划的 reason 在确认后可能仍要求点击确认。 */
export function planItemRemark(item: Partial<PlanItem>): string {
  const transfer = item.pendingTransfer
  if (transfer) {
    return [
      msg.delivery.detail.transferFile(
        transfer.filename || transfer.artifactId,
        transfer.attemptCount,
      ),
      item.lastError?.trim(),
    ]
      .filter(Boolean)
      .join(msg.common.titleSep)
  }
  if (
    item.action === 'remove' &&
    !item.scriptName &&
    ['succeeded', 'succeeded_with_warnings'].includes(item.executionStatus ?? '')
  ) {
    return item.waiveReason?.trim() || item.lastError?.trim() || ''
  }
  if (item.action === 'skip' && item.reason?.trim()) return item.reason.trim()
  return item.lastError?.trim() || item.reason?.trim() || item.waiveReason?.trim() || ''
}

const run = msg.delivery.run
// 仅使用执行内核和人工下线的计划项状态。其他业务的同义词不能作交付结论。
const executionHexStates = new Map([
  ['succeeded', 'ok'],
  ['succeeded_with_warnings', 'succeeded_with_warnings'],
  ['running', 'run'],
  ['failed', 'err'],
  ['pending', 'wait'],
  ['skipped', 'skip'],
  ['cancelled', 'cancelled'],
  ['manual_intervention', 'manual_intervention'],
  ['unconfirmed', 'unconfirmed'],
  ['pending_manual_confirm', 'pending_manual_confirm'],
])

function planItemStatus(status: string): { label: string; tone: Tone } {
  if (status === 'unchanged') return { label: run.action.skip, tone: 'neutral' }
  if (status === 'pending') return { label: run.legend.pending, tone: 'neutral' }
  if (!executionHexStates.has(status)) return { label: status || msg.common.empty, tone: 'neutral' }
  return statusOf('execution', status)
}

/** 计划预览、执行表和蜂窝共用逐项状态。普通不变与无法自动回退在接口里都是 skip/skipped。 */
export function planRows(project: DeliveryProject) {
  const databases = new Set(project.skippedRollbackDatabases)
  const notices = new Set(project.warnings)
  return scopedItems(project).map((item) => {
    const skippedDB =
      item.action === 'skip' &&
      item.targetKind === 'database' &&
      (databases.has(item.serviceName) || item.reason?.includes(run.noAutoRollback))
    const missingService =
      item.action === 'skip' &&
      item.targetKind === 'external' &&
      (item.targetKey === `service:${item.serviceName}` || notices.has(item.reason ?? ''))
    let status = item.executionStatus
    if (item.action === 'skip') status = skippedDB || missingService ? 'skipped' : 'unchanged'
    const { label, tone } = planItemStatus(status)
    const actionLabel =
      item.action === 'skip' && status === 'skipped'
        ? msg.delivery.detail.actions.skip
        : labelOf(run.action, item.action, 'delivery.action')
    const remark = planItemRemark(item)
    const source =
      item.action === 'remove'
        ? run.removeSource(
            item.fromVersion || msg.common.empty,
            item.scriptName,
            status === 'pending' || status === 'pending_manual_confirm',
          )
        : ''
    const target = missingService ? undefined : item.targetKey
    const targetVersion = item.action === 'remove' || missingService ? undefined : item.toVersion
    const hexState = executionHexStates.get(status) ?? status
    return {
      ...item,
      actionLabel,
      target,
      targetVersion,
      status,
      label,
      tone,
      hexState,
      source,
      remark,
    }
  })
}

export type PlanRow = ReturnType<typeof planRows>[number]

/** 取消、待人工确认、待核对等状态均按当前层级的计划项分别计数。 */
export function planProgress(rows: PlanRow[]) {
  const counts = new Map<string, { state: string; label: string; tone: Tone; count: number }>()
  for (const { hexState: state, label, tone } of rows) {
    const part = counts.get(state)
    if (part) part.count++
    else counts.set(state, { state, label, tone, count: 1 })
  }
  return [...counts.values()]
}

/** 从后端 summary 直接计算调测通过率（仅计入有检查项的项，避免将未配置或无需部署项计入分母）。 */
export function verifyPassRate(summary?: {
  checksPassed: number
  checksFailed: number
  checksPending: number
  checksUnconfigured: number
}): string | null {
  if (!summary) return null
  const totalChecked = summary.checksPassed + summary.checksFailed + summary.checksPending
  if (totalChecked <= 0) return null
  return `${Math.round((summary.checksPassed / totalChecked) * 100)}%`
}

/** 计算跳过某服务后直接与间接依赖它的全部下游服务名称（B21，按计划项顺序去重）。 */
export function findDownstreamServices(
  items: { serviceName: string; dependsOn?: string[] }[],
  serviceName: string,
): string[] {
  const followers = new Map<string, string[]>()
  for (const item of items) {
    for (const parent of item.dependsOn ?? []) {
      const group = followers.get(parent)
      if (group) group.push(item.serviceName)
      else followers.set(parent, [item.serviceName])
    }
  }
  const queue = [serviceName]
  const reachable = new Set(queue)
  for (let i = 0; i < queue.length; i++) {
    for (const next of followers.get(queue[i]) ?? []) {
      if (reachable.has(next)) continue
      reachable.add(next)
      queue.push(next)
    }
  }
  reachable.delete(serviceName)
  const out: string[] = []
  for (const item of items) {
    if (reachable.delete(item.serviceName)) out.push(item.serviceName)
  }
  return out
}
