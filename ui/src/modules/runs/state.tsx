import { StatusDot } from '@/components/ui/badge'
import { defineDict } from '@/lib/dict'
import type { RunStatus, TaskStatus } from '@/types/api'

export const runStates = defineDict<RunStatus>([
  { value: 'running', label: '进行中', tone: 'info' },
  { value: 'stopping', label: '正在停止', tone: 'info' },
  { value: 'success', label: '成功', tone: 'success' },
  { value: 'failed', label: '失败', tone: 'danger' },
  { value: 'stopped', label: '已停止', tone: 'warning' },
])
export const taskStates = defineDict<TaskStatus>([
  { value: 'waiting', label: '未开始', tone: 'neutral' },
  { value: 'pending', label: '等机器领取', tone: 'neutral' },
  { value: 'running', label: '执行中', tone: 'info' },
  { value: 'success', label: '成功', tone: 'success' },
  { value: 'failed', label: '失败', tone: 'danger' },
  { value: 'canceled', label: '已停止', tone: 'warning' },
  { value: 'skipped', label: '已跳过', tone: 'neutral' },
])

export const RunState = ({ value }: { value: RunStatus }) => (
  <StatusDot tone={runStates.tone(value)} pulse={value === 'running'}>
    {runStates.label(value)}
  </StatusDot>
)
