import type { ReleaseEvent, ReleaseNodeTask } from '../api'
import type T from './text.json'

export const progressState = (status: string): keyof typeof T.progress => {
  switch (status) {
    case 'succeeded':
      return 'ok'
    case 'running':
      return 'run'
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
