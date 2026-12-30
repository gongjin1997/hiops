// 应用部署纯辅助函数：堆栈名生成、步骤排序、事件转日志行（零 UI 依赖）。
import { msg } from '@/i18n'
import { labelOf, statusOf } from '@/lib/status'
import type { StackLogs, Step, Target } from '@/api/schema'
import { toLogLines, type LogLine } from '@/domain/Log/LogViewer'

/** 生成默认堆栈名称 job-YYYYMMDD-HHmmss（不调用 toISOString，符合 R5）。 */
export function generateStackName(now: Date = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, '0')
  const d = `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}`
  const t = `${pad(now.getHours())}${pad(now.getMinutes())}${pad(now.getSeconds())}`
  return `job-${d}-${t}`
}

export function moveItem<T>(list: T[], from: number, to: number): T[] {
  if (from < 0 || to < 0 || from >= list.length || to >= list.length || from === to) return list
  const copy = [...list]
  const [item] = copy.splice(from, 1)
  if (item === undefined) return list
  copy.splice(to, 0, item)
  return copy
}

/** 每条写明是哪一步、哪台机器；脚本的整段输出按行拆开，像在说错误的行标红。 */
export function eventsToLogLines(
  events: StackLogs['events'],
  steps: readonly Pick<Step, 'id' | 'name' | 'targets'>[] = [],
): LogLine[] {
  const targets = new Map(steps.flatMap((st) => st.targets ?? []).map((t) => [t.id, t.targetKey]))
  const names = new Map(steps.map((st) => [st.id, st.name]))
  return events.flatMap((ev) => {
    const level: LogLine['level'] =
      ev.status === 'failed' || ev.eventType.includes('fail')
        ? 'error'
        : ev.status === 'succeeded_with_warnings' ||
            ev.status === 'unconfirmed' ||
            ev.status === 'manual_intervention'
          ? 'warn'
          : ev.eventType.startsWith('run.')
            ? 'system'
            : 'info'
    const event = labelOf(msg.apps.stacks.eventTypes, ev.eventType, 'apps.stackEvent')
    const [first = '', ...output] = (ev.message ?? '').trimEnd().split(/\r?\n/)
    const where = [names.get(ev.stepId ?? ''), targets.get(ev.targetId ?? '')]
      .filter((name) => name && !first.includes(name))
      .join(' ')
    return [
      {
        at: ev.createdAt,
        text: [
          `[${event} · ${statusOf('execution', ev.status).label}]`,
          where && `(${where})`,
          first,
        ]
          .filter(Boolean)
          .join(' '),
        level,
      },
      ...(output.length ? toLogLines(output.join('\n')) : []),
    ]
  })
}

export interface TargetReadback {
  sha256?: string
  filePath?: string
  httpStatus?: number
  exitCode?: number
}

const SHA256_RE = /^[0-9a-f]{64}$/i

function intInRange(value: unknown, min: number, max: number): number | undefined {
  return typeof value === 'number' && Number.isInteger(value) && value >= min && value <= max
    ? value
    : undefined
}

// 与节点回执校验一致，取消、未确认和自相矛盾的回执均不推断退出码。
function scriptExitCode({ status, output }: Pick<Target, 'status' | 'output'>) {
  if (!output || (output.canceled !== undefined && output.canceled !== false)) return
  if (status === 'succeeded' && output.success === true && output.exitCode === 0) return 0
  if (status === 'failed' && output.success === false) return intInRange(output.exitCode, 1, 255)
}

/** 仅从执行目标的 output / receipt 中按白名单提取可核验摘要、路径、HTTP 状态码与可信退出码，不展开任意原始正文。 */
export function readTargetReadback(
  target: Pick<Target, 'status' | 'output' | 'receipt'>,
  executorType?: string,
): TargetReadback {
  const out = target.output && typeof target.output === 'object' ? target.output : undefined
  const rec = target.receipt && typeof target.receipt === 'object' ? target.receipt : undefined
  const rawSha = typeof out?.sha256 === 'string' ? out.sha256.trim() : ''
  const sha256 = SHA256_RE.test(rawSha) ? rawSha.toLowerCase() : undefined
  const httpStatus = intInRange(rec?.httpStatus, 100, 599) ?? intInRange(out?.httpStatus, 100, 599)
  const exitCode = executorType === 'script' ? scriptExitCode(target) : undefined
  const rawPath =
    executorType === 'sendFile' && typeof out?.message === 'string' ? out.message.trim() : ''
  const filePath = rawPath.startsWith('/') && !/[\r\n]/.test(rawPath) ? rawPath : undefined
  return { sha256, filePath, httpStatus, exitCode }
}

export function hasTargetReadback(rb: TargetReadback): boolean {
  return Boolean(
    rb.sha256 || rb.filePath || rb.httpStatus !== undefined || rb.exitCode !== undefined,
  )
}
