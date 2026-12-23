export type TaskStatus = 'done' | 'running' | 'failed' | 'paused' | 'pending' | 'skipped'

export const taskStatusLabel: Record<TaskStatus, string> = {
  done: '已完成',
  running: '进行中',
  failed: '失败',
  paused: '已暂停',
  pending: '未开始',
  skipped: '已跳过',
}
