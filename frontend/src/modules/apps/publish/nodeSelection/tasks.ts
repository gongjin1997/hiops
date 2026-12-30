import type { ReleaseEvent, ReleaseNodeTask } from '../api'
import type T from './text.json'

/** 节点的原始状态保留给业务动作，页面上的显示和计数统一以回执是否确定为准。 */
export const taskStatus = (row: ReleaseNodeTask) => (row.resultUncertain ? 'uncertain' : row.status)

export const progressState = (status: string): keyof typeof T.progress | 'warn' => {
  switch (status) {
    case 'succeeded':
      return 'ok'
    case 'running':
      return 'run'
    case 'uncertain':
      return 'warn'
    case 'failed':
      return 'err'
    case 'queued':
      return 'wait'
    case 'cancelled':
      return 'skip'
    default:
      return 'unknown'
  }
}
/** 已确认失败和待核对分开统计，未提供说明的节点仍计入。 */
export function taskProgress(nodes: ReleaseNodeTask[]) {
  const totals = new Map<string, number>()
  const failures: ReleaseNodeTask[] = []
  let firstUncertain: string | undefined
  for (const task of nodes) {
    const state = taskStatus(task)
    totals.set(state, (totals.get(state) ?? 0) + 1)
    if (state === 'failed' && failures.length < 3) failures.push(task)
    if (state === 'uncertain' && task.status === 'failed') firstUncertain ??= task.id
  }
  return { totals, failures, initialNode: failures[0]?.id ?? firstUncertain }
}

export const nodeName = (row: ReleaseNodeTask) => row.nodeName || row.nodeId
export const versionGrid = (count: number) => count >= 20
export const progressGrid = (count: number) => count > 20

export function validTasks(rows: ReleaseNodeTask[], release: string, env: string) {
  if (!Array.isArray(rows)) return false
  const tasks = new Set<string>(),
    nodes = new Set<string>()
  for (const row of rows) {
    const item = row as ReleaseNodeTask & { releaseId?: string; projectId?: string }
    if (
      !item ||
      ![item.id, item.nodeId].every((id) => typeof id === 'string' && !!id.trim()) ||
      (item.releaseId !== undefined && item.releaseId !== release) ||
      (item.projectId !== undefined && item.projectId !== env) ||
      tasks.has(item.id) ||
      nodes.has(item.nodeId)
    )
      return false
    tasks.add(item.id)
    nodes.add(item.nodeId)
  }
  return true
}
export function eventsFor(events: ReleaseEvent[], task: ReleaseNodeTask) {
  return events.filter((event) => event.nodeId === task.nodeId && event.taskId === task.id)
}
export function counts(items: { state: string }[]) {
  const values: Record<string, number> = {}
  for (const item of items) values[item.state] = (values[item.state] ?? 0) + 1
  return values
}
