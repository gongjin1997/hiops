import type { AttentionItem, FailedPrecheckSummary, OverviewAttention } from '@/api/schema'
import type { Check } from './taskTypes'
import L from './taskMessages.json'
import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import { manifestHref } from '@/lib/env/product'
import { executionHref, workflowRunHref } from '@/lib/executions/links'
import { enc } from '@/lib/request/client'
import { incidentName } from '@/lib/overview/incidentName'
import { labelOf } from '@/lib/status'
import type { ExecutionPage, HomeIncident } from './api'

const H = msg.home.attention
const INTERNAL_ID =
  /^(?:[0-9a-f]{24,}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i

/** 面向用户的副标题仅展示可读业务标识，屏蔽 24+ 位十六进制或 UUID 内部编号（DEF-FE-B2-09）。 */
function readableLabel(value?: string): string | undefined {
  const v = value?.trim()
  if (!v || INTERNAL_ID.test(v)) return undefined
  return v
}
type Has = (permission: string) => boolean
export interface AttentionRow {
  key: string
  title: string
  label: string
  source?: string
  at: string
  tone: 'warning' | 'error'
  to?: string
  task?: AttentionItem
  check?: Check
}

export function taskAccess(has: Has): Record<AttentionItem['type'], boolean> {
  const observe = has('observe.metric:read')
  return {
    manifest_revision: observe && has('config.file:read') && has('config.file:write'),
    workflow_checkpoint: observe && has('flow.workflow:read') && has('flow.workflow:execute'),
    precheck_expired: observe && has('delivery.project:read') && has('delivery.project:execute'),
    manual_removal: observe && has('delivery.project:read') && has('delivery.project:execute'),
  }
}

function segment(value?: string): value is string {
  return !!value && value !== '.' && value !== '..'
}

export function taskHref(env: string, item: AttentionItem) {
  if (item.type === 'workflow_checkpoint') {
    if (
      !segment(item.runId) ||
      !item.stepKey ||
      !/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/.test(item.stepKey) ||
      item.key !== `workflow_checkpoint:${item.runId}:${item.stepKey}`
    )
      return
    return workflowRunHref(env, item.runId, item.stepKey)
  }
  if (!segment(item.serviceName)) return
  if (item.type === 'manifest_revision' && segment(item.product) && item.revisionId) {
    return (
      manifestHref(env, { product: item.product, serviceName: item.serviceName }) +
      `?rev=${enc(item.revisionId)}`
    )
  }
  if (
    item.type === 'manual_removal' &&
    item.step === 'deploy_run' &&
    segment(item.projectId) &&
    item.planItemId
  ) {
    return envHref(
      env,
      `delivery/projects/${enc(item.projectId)}/deploy_run?item=${enc(item.planItemId)}`,
    )
  }
}

interface Sources {
  tasks: OverviewAttention[]
  executions: ExecutionPage[]
  prechecks: FailedPrecheckSummary[]
  incidents: HomeIncident[]
}

// PostgreSQL 的微秒在 Date.parse 中会被截断。毫秒相同时先比较余下小数，再按类型和业务编号倒序。
function timeTail(at: string) {
  return (/\.(\d+)/.exec(at)?.[1] ?? '').padEnd(9, '0').slice(3, 9)
}

export function newest(a: AttentionRow, b: AttentionRow) {
  const diff = (Date.parse(b.at) || 0) - (Date.parse(a.at) || 0)
  if (diff) return diff
  const t = timeTail(b.at).localeCompare(timeTail(a.at))
  return t || (a.key === b.key ? 0 : a.key < b.key ? 1 : -1)
}

export function mergeAttention(env: string, has: Has, sources: Sources) {
  const access = taskAccess(has)
  const rows = new Map<string, AttentionRow>()
  function add(row: AttentionRow) {
    const old = rows.get(row.key)
    if (!old || newest(row, old) < 0) rows.set(row.key, row)
  }
  const pages = sources.tasks.filter((page) => page.envId === env)
  const last = pages.at(-1)
  for (const page of pages) {
    for (const task of page.items) {
      if (!access[task.type]) continue
      if (task.type === 'precheck_expired') {
        if (
          !task.precheckId ||
          !task.versionId ||
          !task.product ||
          task.key !== 'precheck_expired:' + task.precheckId
        )
          continue
        const check = {
          id: task.precheckId,
          product: task.product,
          versionId: task.versionId,
          projectId: task.projectId,
          expired: true,
        }
        add({
          key: task.key,
          at: task.at,
          title: task.title,
          label: L.expired,
          source: [task.sourceLabel, readableLabel(task.versionId)].filter(Boolean).join(' · '),
          tone: 'warning',
          task,
          check,
        })
        continue
      }
      const to = taskHref(env, task)
      if (task.type === 'workflow_checkpoint') {
        if (to)
          add({
            key: task.key,
            at: task.at,
            title: task.title,
            label: task.statusLabel || L.checkpoint,
            source: [task.sourceLabel, readableLabel(task.runId), task.stepKey]
              .filter(Boolean)
              .join(' · '),
            tone: 'warning',
            task,
            to,
          })
        continue
      }
      const id = task.type === 'manifest_revision' ? task.revisionId : task.planItemId
      if (!to || task.key !== task.type + ':' + id) continue
      add({
        key: task.key,
        at: task.at,
        title: task.title,
        label: task.statusLabel,
        source: task.sourceLabel,
        tone: 'warning',
        task,
        to,
      })
    }
  }
  const taskSize = rows.size
  const manifests = access.manifest_revision ? (last?.countsByType.manifest_revision ?? 0) : 0
  const removals = access.manual_removal ? (last?.countsByType.manual_removal ?? 0) : 0
  const checkpoints = access.workflow_checkpoint ? (last?.countsByType.workflow_checkpoint ?? 0) : 0
  const expired = access.precheck_expired ? (last?.countsByType.precheck_expired ?? 0) : 0
  const runs = has('ops.record:read') ? sources.executions : []
  let fetched = 0
  for (const page of runs) {
    fetched += page.items.length
    for (const ex of page.items) {
      const manual = ex.status === 'manual_intervention'
      if (!manual && ex.status !== 'unconfirmed') continue
      add({
        key: 'execution:' + ex.id + ':' + ex.detailPath,
        label: manual ? H.kindManual : H.kindExecution,
        tone: manual ? 'error' : 'warning',
        title: ex.name || ex.object,
        at: ex.startedAt,
        // 有原因就写原因：类型在右边已经有了
        source: ex.reason || ex.typeLabel,
        to: executionHref(env, ex, has),
      })
    }
  }
  const runSize = rows.size - taskSize
  const runMore = fetched < (runs.at(-1)?.total ?? 0)
  const executions = runMore ? runs.at(-1)!.total : runSize
  if (has('observe.metric:read')) {
    for (const fp of sources.prechecks) {
      if (fp.envId !== env || !fp.id || rows.has('precheck_expired:' + fp.id)) continue
      add({
        key: 'precheck:' + fp.id,
        label: H.kindPrecheck,
        tone: 'warning',
        title: H.precheckTitle(fp.product, fp.failedCount),
        // 说不出版本时就不写：类别已经写着“预检未通过”
        source:
          [readableLabel(fp.versionId), readableLabel(fp.id)].filter(Boolean).join(' · ') ||
          undefined,
        at: fp.createdAt,
        check:
          has('delivery.project:read') && fp.product && fp.versionId
            ? {
                id: fp.id,
                product: fp.product,
                versionId: fp.versionId,
                projectId: fp.projectId,
                expired: false,
              }
            : undefined,
      })
    }
  }
  const prechecks = rows.size - taskSize - runSize
  if (has('observe.metric:read')) {
    for (const inc of sources.incidents) {
      if (inc.state !== 'open') continue
      add({
        key: 'incident:' + inc.id,
        label: labelOf(msg.monitor.alerts.kinds, inc.kind, 'monitor.alertKind'),
        tone: 'error',
        title: incidentName(inc),
        at: inc.lastSeen,
        to: envHref(env, `monitor/alerts?alert=${inc.id}`),
      })
    }
  }
  const incidents = rows.size - taskSize - runSize - prechecks
  const other = executions + prechecks + incidents + checkpoints + expired
  // 分页来源未取完时只展示顺序已确定的前缀，后续加载不会将已有行推到前一页。
  const limit = Math.min(last?.nextCursor ? taskSize : Infinity, runMore ? runSize : Infinity)
  return {
    rows: [...rows.values()].sort(newest).slice(0, limit),
    total: manifests + removals + other,
    manifests,
    removals,
    other,
    executions,
    prechecks,
    incidents,
    checkpoints,
    expired,
  }
}
