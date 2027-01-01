// 交付管理纯辅助函数：状态色板、步骤树转换与导航、层级排序、规格数值单位解析、规则变量校验（零 UI 依赖）。
import type { StepState, StepTreeItem } from '@/domain/StepTree/StepTree'
import { msg } from '@/i18n'
import { formatTarget } from '@/lib/format'
import { projectReadOnly } from '@/lib/overview/projectStage'
import type { DeliveryProjectItem, StepNode } from '@/api/schema'
import { labelOf, statusOf, type Tone } from '@/lib/status'
import type { AcceptanceReport, DeliveryProject, PlanItem } from './api'

// 一次遍历同时得到导航项、步骤状态和可前后切换的叶子顺序。按层执行的步骤下面再列出各层。
export function projectSteps(
  nodes: StepNode[],
  toFor: (key: string, tier?: string) => string,
  tiersFor: (key: string) => TierStep[] = () => [],
) {
  const items: StepTreeItem[] = []
  const destinations = new Map<string, StepNode>()
  // 阶段本身没有额外表单。点击阶段进入第一个待处理的子步骤，已结束时从头复核。
  function destination(node: StepNode): StepNode {
    const { children } = node
    if (!children?.length) return node
    return destination(
      children.find((it) => !['done', 'skipped'].includes(it.status)) ?? children[0],
    )
  }
  const leaves: string[] = []
  const states: Record<string, StepState> = {
    done: 'done',
    skipped: 'available',
    active: 'running',
    failed: 'failed',
  }
  function visit(list: StepNode[], level: 1 | 2 | 3) {
    for (const node of list) {
      const { key, label, status, gateReason, children = [] } = node
      const entry = destination(node)
      destinations.set(key, entry)
      const done = children.filter(
        (child) => child.status === 'done' || child.status === 'skipped',
      ).length
      const meta =
        status === 'skipped'
          ? msg.status.execution.skipped
          : children.length
            ? `${done} / ${children.length}`
            : undefined
      const state = states[status] ?? 'todo'
      const reason = gateReason || undefined
      items.push({ key, label, level, state, meta, to: toFor(entry.key), reason })
      const inner = level === 1 ? 2 : 3
      if (children.length) {
        visit(children, inner)
        continue
      }
      leaves.push(key)
      for (const { tier, ...step } of tiersFor(key))
        items.push({
          ...step,
          key: tierKey(key, tier),
          label: tierLabel(tier),
          level: inner,
          // 这一步还不能进时，里面的各层也不能进
          state: state === 'todo' ? 'todo' : step.state,
          to: toFor(key, tier),
          reason,
        })
    }
  }
  visit(nodes, 1)
  return {
    items,
    destinations,
    leaves,
    neighbors(key: string) {
      const index = leaves.indexOf(key)
      return index < 0 ? {} : { prev: leaves[index - 1], next: leaves[index + 1] }
    },
  }
}

// 清单省略层级时，版本引入和计划执行都将它归入 M3。组内保留计划顺序。
export function groupByTier<T extends { tier?: string }>(items: readonly T[]) {
  const groups = new Map<string, T[]>()
  for (const item of items) {
    const key = item.tier || 'M3'
    const rows = groups.get(key)
    if (rows) rows.push(item)
    else groups.set(key, [item])
  }
  return [...groups].sort(([a], [b]) => a.localeCompare(b))
}

/** 步骤树里一层的键：步骤的键加层级 */
export const tierKey = (step: string, tier?: string) => (tier ? `${step}/${tier}` : step)

export const tierLabel = (tier: string) => labelOf(run.tierShort, tier || 'M3', 'delivery.tier')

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

export function projectAllows(project: DeliveryProjectItem, action: string): boolean {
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

// 计时和详情按同一组有效回执计算。空占位不能结束本轮计时。
export function checkEntries(item?: PlanItem) {
  const checks = item?.checkDetails?.checks
  return Array.isArray(checks)
    ? checks.filter((c) => typeof c?.name === 'string' && typeof c.passed === 'boolean')
    : []
}

function inProject(item: PlanItem, project: Pick<DeliveryProject, 'id' | 'envId'>) {
  return item.envId === project.envId && item.projectId === project.id
}

function unfinished(item: PlanItem) {
  return (
    !item.waived &&
    !['succeeded', 'succeeded_with_warnings', 'skipped'].includes(item.executionStatus)
  )
}

// 启动、重试与人工下线共用明细范围。错属或重复的行不能补足缺失的计划项。
export function executionPlan(project: DeliveryProject) {
  const { planItems, summary } = project
  const seen = new Set<string>()
  let executable = 0
  let remaining = 0
  let manual = 0
  let failed = 0
  let cancelled = 0
  let pending = 0
  let unconfirmed = 0

  for (const item of planItems ?? []) {
    if (!inProject(item, project) || !item.id || seen.has(item.id)) continue
    seen.add(item.id)
    const { action, executionStatus: status } = item
    if (action === 'skip' || action === 'check') continue
    executable++
    if (!unfinished(item)) continue
    remaining++
    if (action === 'remove' && status === 'pending_manual_confirm') manual++
    else if (status === 'unconfirmed' || status === 'manual_intervention') unconfirmed++
    else if (status === 'failed') failed++
    else if (status === 'cancelled') cancelled++
    else if (status === 'pending') pending++
  }

  const complete =
    seen.size === planItems?.length &&
    (!summary ||
      (seen.size === summary.totalItems &&
        executable === summary.executableItems &&
        failed === summary.failedItems &&
        cancelled === summary.cancelledItems &&
        unconfirmed === summary.unconfirmedItems))
  return {
    remaining: complete ? remaining : undefined,
    manualOnly: complete && manual > 0 && manual === remaining && !summary?.checksFailed,
    retryKnown: complete && (!!summary || seen.size > 0),
    failed,
    cancelled,
    pending,
    unconfirmed,
  }
}

export function retryConfirmMessage(project: DeliveryProject): string {
  const DT = msg.delivery.detail
  const { retryKnown, failed, cancelled, pending, unconfirmed } = executionPlan(project)
  if (unconfirmed || project.summary?.unconfirmedItems) {
    return DT.retryBlockedUnconfirmed(retryKnown ? unconfirmed : undefined)
  }
  if (!retryKnown) return DT.retryIncomplete
  const total = failed + cancelled + pending
  if (!total) return DT.retryEmpty
  const parts: string[] = []
  if (failed) parts.push(DT.retryParts.failed(failed))
  if (cancelled) parts.push(DT.retryParts.cancelled(cancelled))
  if (pending) parts.push(DT.retryParts.pending(pending))
  return DT.retryBody(total, parts.join(msg.common.listSep))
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
    const planned = (project.planItems ?? []).filter(
      (it) => inProject(it, project) && it.action === 'rollback' && unfinished(it),
    )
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

/** 这一步的内容顶部已经列出失败的项和原因，卡片脚不用再说是哪些 */
export function failuresListed(
  project: Pick<DeliveryProject, 'scenario' | 'summary'>,
  node: Pick<StepNode, 'key' | 'status'>,
) {
  if (node.status !== 'failed') return false
  const { checksFailed = 0, failedItems = 0 } = project.summary ?? {}
  if (node.key === 'verify' || (node.key === 'execute' && project.scenario === 'dialingTest'))
    return checksFailed > 0
  return ['execute', 'deploy_run'].includes(node.key) && failedItems > 0
}

/** 失败时只取一句原因，完整的说明在执行历史和日志里 */
const errorText = (item: Partial<PlanItem>) => (item.errorReason || item.lastError)?.trim()

/** 人工下线的确认理由记在 waiveReason。旧计划的 reason 在确认后可能仍要求点击确认。 */
export function planItemRemark(item: Partial<PlanItem>): string {
  const prerequisite = item.pendingPrerequisite
  if (prerequisite) {
    return [msg.delivery.detail.prerequisiteName(prerequisite), errorText(item)]
      .filter(Boolean)
      .join(msg.common.titleSep)
  }
  if (
    item.action === 'remove' &&
    !item.scriptName &&
    ['succeeded', 'succeeded_with_warnings'].includes(item.executionStatus ?? '')
  ) {
    return item.waiveReason?.trim() || errorText(item) || ''
  }
  if (item.action === 'skip' && item.reason?.trim()) return item.reason.trim()
  return errorText(item) || item.reason?.trim() || item.waiveReason?.trim() || ''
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
export function planRows(project: Pick<DeliveryProject, 'id' | 'envId' | 'planItems'>) {
  const items = (project.planItems ?? []).filter((item) => inProject(item, project))
  return items.map((item) => {
    const missingService =
      item.action === 'skip' &&
      item.targetKind === 'external' &&
      item.targetKey === `service:${item.serviceName}`
    let status = item.executionStatus
    if (item.action === 'skip')
      status = item.manualRollback || item.warning ? 'skipped' : 'unchanged'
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
    const target = missingService ? undefined : formatTarget(item, item.serviceName)
    const targetVersion = item.action === 'remove' || missingService ? undefined : item.toVersion
    const hexState = executionHexStates.get(status) ?? status
    return {
      ...item,
      missingService,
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

/** 这几项按什么规则往下部署：写在部署步骤的标题后面。回滚不分层说明，只有人工下线时没有自动执行。 */
export function deployRule(project: DeliveryProject, rows: PlanRow[], tier?: string) {
  if (executionPlan(project).manualOnly) return undefined
  const tiers = groupByTier(rows.filter((r) => !['skip', 'check'].includes(r.action)))
    .map(([key]) => key)
    .filter((key) => !tier || key === tier)
  if (tiers.length === 1) return run.rule[tiers[0]]
  return tiers.length && project.scenario !== 'rollback' ? run.order(tiers) : undefined
}

/** 检查结果在蜂窝里的状态；没见过的取值按未检查。 */
export function checkHex(value: string) {
  switch (value) {
    case 'passed':
      return 'ok'
    case 'failed':
    case 'error':
      return 'err'
    case 'warning':
      return 'warn'
    case 'waived':
    case 'skipped':
    case 'unconfigured':
    case 'pending':
    case 'running':
      return value
    default:
      return 'idle'
  }
}
// 执行阶段的豁免仍可能有真实检查结果。只读本项检查状态。
export const checkState = (row: PlanRow) =>
  row.action === 'skip' || row.action === 'remove' ? 'idle' : checkHex(row.checkStatus)

/** 几项的调测汇总，和工程汇总用同一套算法（后端 workflow/outcome.go 的 countChecks）。 */
export function checkSummary(rows: PlanRow[]) {
  const sum = {
    checksPassed: 0,
    checksFailed: 0,
    checksPending: 0,
    checksUnconfigured: 0,
    checksSkipped: 0,
    checksWaived: 0,
  }
  for (const { action, executionStatus, checkStatus, waived } of rows) {
    if (
      action === 'skip' ||
      (checkStatus === 'skipped' &&
        (action === 'remove' || (waived && executionStatus === 'skipped')))
    )
      sum.checksSkipped++
    else if (checkStatus === 'failed') sum.checksFailed++
    else if (checkStatus === 'waived' && waived) sum.checksWaived++
    else if (checkStatus === 'unconfigured') sum.checksUnconfigured++
    else if (checkStatus === 'passed' && action !== 'remove') sum.checksPassed++
    else sum.checksPending++
  }
  return sum
}

export type TierStep = { tier: string } & Pick<StepTreeItem, 'state' | 'meta' | 'alert'>
const needsPerson = ['unconfirmed', 'manual_intervention', 'pending_manual_confirm']

function tierCounts(rows: PlanRow[], checking: boolean) {
  if (checking) {
    const s = checkSummary(rows)
    const done = s.checksPassed + s.checksWaived
    return {
      done,
      total: done + s.checksFailed + s.checksPending,
      failed: s.checksFailed,
      waiting: 0,
      running: rows.some((r) => r.checkStatus === 'running'),
    }
  }
  // 不变和不用部署的不算进度；失败后已经豁免的算处理完
  const due = rows.filter((r) => !['unchanged', 'skipped'].includes(r.status) || r.waived)
  const count = (test: (r: PlanRow) => boolean) => due.filter(test).length
  return {
    done: count((r) => r.waived || ['ok', 'succeeded_with_warnings'].includes(r.hexState)),
    total: due.length,
    failed: count((r) => !r.waived && r.hexState === 'err'),
    waiting: count((r) => !r.waived && needsPerson.includes(r.hexState)),
    running: due.some((r) => r.hexState === 'run'),
  }
}

/** 步骤树里各层的进度。只有一层，或者没有一层要做时不列。 */
export function tierSteps(rows: PlanRow[], checking: boolean): TierStep[] {
  const tiers = groupByTier(rows).map(([tier, items]) => ({ tier, ...tierCounts(items, checking) }))
  if (tiers.length < 2 || tiers.every((t) => !t.total)) return []
  return tiers.map(({ tier, done, total, failed, waiting, running }) => ({
    tier,
    state: failed
      ? 'failed'
      : running || waiting
        ? 'running'
        : total > 0 && done === total
          ? 'done'
          : 'available',
    meta: total ? `${done} / ${total}` : checking ? run.tierNoCheck : run.tierNoDeploy,
    alert: failed
      ? { tone: 'error', text: run.tierFailed(failed) }
      : waiting
        ? { tone: 'warning', text: run.tierWaiting(waiting) }
        : undefined,
  }))
}

/** 只统计通过、不通过和仍待调测的目标，排除未配置检查、跳过和豁免。 */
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
