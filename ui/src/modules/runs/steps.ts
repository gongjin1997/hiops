import type { TaskStatus as TreeStatus } from '@/components/common/task-status'
import { duration } from '@/lib/time'
import type { Task, TaskStatus } from '@/types/api'

const doing = (t: Task) => t.status === 'running' || t.status === 'pending'
const settled = (t: Task) => t.status === 'success' || t.status === 'skipped'

/** 现在最该看哪一件：失败的、正在做的、轮到了的，都没有就看最后做完的 */
export function focusOf(tasks: Task[]): Task | undefined {
  return (
    tasks.find((t) => t.status === 'failed') ??
    tasks.find((t) => t.status === 'running') ??
    tasks.find((t) => t.status === 'pending') ??
    tasks.filter((t) => t.startedAt).at(-1) ??
    tasks[0]
  )
}

/** 一步做到哪了，由各台机器的情况合起来看 */
export function stepState(tasks: Task[]): TreeStatus {
  if (tasks.some((t) => t.status === 'failed')) return 'failed'
  if (tasks.some(doing)) return 'running'
  if (tasks.some((t) => t.status === 'canceled')) return 'paused'
  if (tasks.length && tasks.every((t) => t.status === 'skipped')) return 'skipped'
  if (tasks.length && tasks.every(settled)) return 'done'
  return tasks.some(settled) ? 'running' : 'pending'
}

export const taskState: Record<TaskStatus, TreeStatus> = {
  waiting: 'pending',
  pending: 'pending',
  running: 'running',
  success: 'done',
  failed: 'failed',
  canceled: 'paused',
  skipped: 'skipped',
}

/** 这一步右边的小字：几台做完了，做完以后是用了多久 */
export function stepNote(tasks: Task[]): string {
  if (!tasks.length) return '没有机器要做'
  const state = stepState(tasks)
  if (state === 'skipped') return '已跳过'
  if (state === 'done') {
    const start = Math.min(...tasks.map((t) => t.startedAt ?? Infinity))
    return duration(Math.max(...tasks.map((t) => t.finishedAt ?? 0)) - start)
  }
  if (tasks.length === 1) return state === 'paused' ? '已停止' : ''
  return state === 'pending'
    ? `${tasks.length} 台`
    : `${tasks.filter(settled).length} / ${tasks.length} 台`
}
