import type {
  ChangeBatch,
  ChangeDecision,
  ChangeDetail,
  ChangePlan,
  ReleaseEvent,
  ReleaseNodeTask,
  ReleaseRecord,
} from '../api'
import { belongs, unique, valid } from '../catalog/data'
import M from './messages.json'

export function matches(plan: ChangePlan, filters: Record<string, string>, q: string) {
  const spec = plan.spec
  const term = q.trim().toLowerCase()
  return (
    (!filters.state || filters.state === plan.state) &&
    (!filters.application || filters.application === spec?.application) &&
    (!filters.environment || filters.environment === spec?.environment) &&
    (!term ||
      [plan.id, spec?.name, spec?.application].some((value) => value?.toLowerCase().includes(term)))
  )
}
export function values(plans: ChangePlan[], field: 'application' | 'environment') {
  return [...new Set(plans.map((row) => row.spec?.[field]).filter(Boolean))]
    .sort()
    .map((value) => ({ value, label: value }))
}

export function batchProgress(plan: ChangePlan): string | undefined {
  const batches = plan.spec?.batches
  if (!Array.isArray(batches) || batches.length === 0) return undefined
  if (
    !Number.isSafeInteger(plan.nextBatch) ||
    plan.nextBatch < 0 ||
    plan.nextBatch > batches.length
  )
    return undefined
  return `${plan.nextBatch} / ${batches.length}`
}

type Scoped = { projectId?: string; environmentId?: string }
export function readPlans(value: ChangePlan[] | ({ items: ChangePlan[] } & Scoped), env: string) {
  const rows = Array.isArray(value) ? value : value?.items
  if (
    !belongs(value as Scoped, env) ||
    !Array.isArray(rows) ||
    rows.some((p) => !belongs(p as Scoped, env))
  )
    throw new Error(M.invalid)
  return unique(rows, (row) => row.id)
}

export function readArchive(value: ChangeDetail & Scoped, env: string, id: string) {
  if (
    !belongs(value, env) ||
    !belongs(value.plan as Scoped, env) ||
    value.plan.id !== id ||
    !Array.isArray(value.history ?? []) ||
    !Array.isArray(value.batches ?? [])
  )
    throw new Error(M.invalid)
  const history = [...(value.history ?? [])].sort((a, b) => a.revision - b.revision)
  const batches = value.batches ?? []
  if (
    history.some(
      (h) =>
        !h || !Number.isSafeInteger(h.revision) || h.revision < 1 || !belongs(h as Scoped, env),
    ) ||
    new Set(history.map((h) => h.revision)).size !== history.length ||
    batches.some((b) => !b || !Number.isSafeInteger(b.index) || b.index < 0)
  )
    throw new Error(M.invalid)
  return { plan: value.plan, history, batches }
}

export type DecisionStage = 'submit' | 'approval' | 'acceptance'
const actions: Record<DecisionStage, string[]> = {
  submit: ['submit'],
  approval: ['approve', 'reject'],
  acceptance: ['accept'],
}
export function decisions(history: ChangeDecision[], stage: DecisionStage) {
  return history.filter((h) => actions[stage].includes(h.action))
}
export function title(action: string) {
  return Object.hasOwn(M.actions, action) ? M.actions[action as keyof typeof M.actions] : action
}

export type BatchIssue = 'duplicate' | 'unplanned' | 'scope' | 'unknown'
export type Batch = {
  index: number
  ids: string[]
  link?: ChangeBatch
  ambiguous: boolean
  issue?: BatchIssue
}

export class BatchVerifyError extends Error {
  readonly issue: BatchIssue
  constructor(issue: BatchIssue, message: string) {
    super(message)
    this.name = 'BatchVerifyError'
    this.issue = issue
  }
}

export function plannedBatches(data: ChangeDetail, env: string): Batch[] {
  const rawGroups = data.plan.spec?.batches
  if (rawGroups !== undefined && rawGroups !== null && !Array.isArray(rawGroups))
    throw new Error(M.invalid)
  const groups = rawGroups ?? []
  const linksByIndex = new Map<number, ChangeBatch[]>()
  const foreignByIndex = new Set<number>()
  const releaseCount = new Map<string, number>()

  for (const link of data.batches ?? []) {
    if (!link || !Number.isSafeInteger(link.index) || link.index < 0) throw new Error(M.invalid)
    if (valid(link.releaseId))
      releaseCount.set(link.releaseId, (releaseCount.get(link.releaseId) ?? 0) + 1)
    if (!belongs(link as Scoped, env)) {
      foreignByIndex.add(link.index)
      continue
    }
    linksByIndex.set(link.index, [...(linksByIndex.get(link.index) ?? []), link])
  }

  // 按原始索引合并计划批次与本环境已关联历史发布：保留非连续原批号，不凭空补批，也不合并异属环境孤立批号。
  const indices = new Set<number>()
  for (let i = 0; i < groups.length; i++) indices.add(i)
  for (const index of linksByIndex.keys()) indices.add(index)
  const ordered = [...indices].sort((a, b) => a - b)

  return ordered.map((index) => {
    const hasPlanSlot = index < groups.length
    const ids = hasPlanSlot ? groups[index] : undefined
    const validPlan =
      Array.isArray(ids) && ids.length > 0 && ids.every(valid) && new Set(ids).size === ids.length
    const corruptPlan = hasPlanSlot && (!Array.isArray(ids) || (ids.length > 0 && !validPlan))
    const found = linksByIndex.get(index) ?? []

    if (foreignByIndex.has(index)) {
      return { index, ids: validPlan ? ids : [], link: undefined, ambiguous: true, issue: 'scope' }
    }
    if (found.length === 0) {
      if (corruptPlan)
        return { index, ids: [], link: undefined, ambiguous: true, issue: 'unplanned' }
      return { index, ids: validPlan ? ids : [], link: undefined, ambiguous: false }
    }
    const first = found[0]
    const duplicated =
      found.length > 1 || (valid(first.releaseId) && (releaseCount.get(first.releaseId) ?? 0) > 1)
    if (duplicated) {
      return {
        index,
        ids: validPlan ? ids : [],
        link: undefined,
        ambiguous: true,
        issue: 'duplicate',
      }
    }
    if (!valid(first.releaseId)) {
      return {
        index,
        ids: validPlan ? ids : [],
        link: undefined,
        ambiguous: true,
        issue: 'unknown',
      }
    }
    if (!validPlan) {
      return { index, ids: [], link: undefined, ambiguous: true, issue: 'unplanned' }
    }
    return { index, ids, link: first, ambiguous: false }
  })
}

export type Result = { id: string; task?: ReleaseNodeTask; events: ReleaseEvent[] }
export function results(env: string, plan: ChangePlan, batch: Batch, row: ReleaseRecord): Result[] {
  const spec = plan.spec
  if (
    !batch.link ||
    !row ||
    !valid(row.id) ||
    row.id !== batch.link.releaseId ||
    !Array.isArray(row.nodes ?? []) ||
    !Array.isArray(row.events ?? [])
  ) {
    throw new BatchVerifyError('unknown', M.issueUnknown)
  }
  if (
    row.projectId !== env ||
    !belongs(row, env) ||
    !spec?.application ||
    spec.application !== row.application ||
    !spec.environment ||
    spec.environment !== row.environment ||
    (spec.artifactId && spec.artifactId !== row.artifactId) ||
    (spec.configVersionId && spec.configVersionId !== row.configVersionId)
  ) {
    throw new BatchVerifyError('scope', M.issueScope)
  }
  const tasks = new Map<string, ReleaseNodeTask>()
  const ids = new Set<string>()
  const allowed = new Set(batch.ids)
  for (const task of row.nodes ?? []) {
    const scope = task as ReleaseNodeTask & Scoped & { releaseId?: string }
    if (
      !belongs(scope, env) ||
      (scope.releaseId !== undefined && scope.releaseId !== row.id) ||
      !allowed.has(task.nodeId)
    ) {
      throw new BatchVerifyError('scope', M.issueScope)
    }
    if (!valid(task.id)) throw new BatchVerifyError('unknown', M.issueUnknown)
    if (tasks.has(task.nodeId) || ids.has(task.id))
      throw new BatchVerifyError('duplicate', M.issueDuplicate)
    tasks.set(task.nodeId, task)
    ids.add(task.id)
  }
  return batch.ids.map((id) => {
    const task = tasks.get(id)
    const events = task
      ? (row.events ?? []).filter(
          (ev) =>
            ev?.taskId === task.id &&
            ev.nodeId === id &&
            belongs(ev as Scoped, env) &&
            ((ev as { releaseId?: string }).releaseId ?? row.id) === row.id,
        )
      : []
    return { id, task, events }
  })
}
