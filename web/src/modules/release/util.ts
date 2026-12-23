// 发布与编排纯辅助函数：标识校验、DAG 环检测、本地调度时间生成、时区中文名、事件转日志行（零 UI 依赖）。
import { msg } from '@/i18n'
import type { LogLine } from '@/domain/Log/LogViewer'
import { formatActorName } from '@/lib/format'
import { labelOf, statusOf } from '@/lib/status'

/** 校验发布应用/步骤标识（^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$）。 */
export function isValidSlug(raw: string): boolean {
  return /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/.test(raw.trim())
}

/** 客户端有向无环图循环依赖检测（ISS-03）。 */
export function hasWorkflowCycle(steps: { key: string; after?: string[] }[]): boolean {
  const deps = new Map<string, string[]>()
  for (const s of steps) deps.set(s.key, s.after ?? [])
  const mark = new Map<string, 0 | 1 | 2>()
  const dfs = (k: string): boolean => {
    mark.set(k, 1)
    for (const prev of deps.get(k) ?? []) {
      if (!deps.has(prev)) continue
      const m = mark.get(prev) ?? 0
      if (m === 1) return true
      if (m === 0 && dfs(prev)) return true
    }
    mark.set(k, 2)
    return false
  }
  for (const s of steps) {
    if ((mark.get(s.key) ?? 0) === 0 && dfs(s.key)) return true
  }
  return false
}

/** 生成满足后端 2006-01-02T15:04 格式的本地时间默认值（不调用 toISOString，符合 R5）。 */
export function defaultLocalStart(offsetMinutes = 30, base: Date = new Date()): string {
  const d = new Date(base.getTime() + offsetMinutes * 60_000)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

/** 界面展示本地计划时间：去掉 ISO 的 T 分隔符（R5）。 */
export function formatLocalStartDisplay(raw: string): string {
  return (raw ?? '').trim().replace('T', ' ')
}

/** 时区 IANA 标识转中文显示名（W07 / F08）：IANA 为开放标准集，未收录时区保留标准标识。 */
export function timezoneLabel(iana: string): string {
  const tz = (iana ?? '').trim()
  if (!tz) return ''
  const map = msg.release.schedules.timezones as Record<string, string>
  return Object.hasOwn(map, tz) ? map[tz]! : tz
}

const shortId = (id: string) => (id.length > 12 ? id.slice(0, 8) : id)

export function releaseEventsToLogLines(
  events: {
    seq: string | number
    kind: string
    status: string
    progress?: number
    message: string
    nodeId?: string
  }[],
  nodeNames?: ReadonlyMap<string, string>,
): LogLine[] {
  return events.map((ev) => {
    const kindLabel = labelOf(msg.release.eventKinds, ev.kind, 'release.eventKind')
    const statusLabel = statusOf('release', ev.status).label
    const nodeLabel = ev.nodeId ? nodeNames?.get(ev.nodeId) || shortId(ev.nodeId) : ''
    return {
      text: `[#${ev.seq}] [${kindLabel} · ${statusLabel}${ev.progress ? ` ${ev.progress}%` : ''}] ${nodeLabel ? `(${nodeLabel}) ` : ''}${ev.message}`.trim(),
      level:
        ev.status === 'failed'
          ? 'error'
          : ev.status === 'cancelled'
            ? 'warn'
            : ev.kind === 'release' || ev.kind.startsWith('release.')
              ? 'system'
              : 'info',
    }
  })
}

export function flowEventsToLogLines(
  events: { seq: number; step: string; action: string; actor: string; reason: string }[],
): LogLine[] {
  const W = msg.release.workflows
  return events.map((ev) => {
    const scope = ev.step || W.detailPage.workflowScope
    const actionLabel = labelOf(W.eventActions, ev.action, 'release.flowEventAction')
    const actorLabel = ev.actor === 'worker' ? W.detailPage.systemActor : formatActorName(ev.actor)
    return {
      text: `[#${ev.seq}] [${scope} · ${actionLabel}]${actorLabel ? ` (${actorLabel})` : ''} ${ev.reason}`.trim(),
      level:
        ev.action.includes('fail') || ev.action === 'reject'
          ? 'error'
          : ev.action.includes('cancel') || ev.action === 'skipped'
            ? 'warn'
            : 'info',
    }
  })
}
