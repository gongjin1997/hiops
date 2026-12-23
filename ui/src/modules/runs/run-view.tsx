import { useState } from 'react'
import { TaskTree, type TaskNode } from '@/components/common/task-tree'
import { EmptyState } from '@/components/common/states'
import { duration } from '@/lib/time'
import type { Run, Task } from '@/types/api'
import { runActive } from './api'
import { focusOf, stepNote, stepState, taskState } from './steps'
import { TaskLog } from './task-log'

const took = (t: Task) =>
  t.startedAt && t.finishedAt ? duration(t.finishedAt - t.startedAt) : undefined

/** 一次执行的过程：左边是步骤和机器，右边是选中的那件活的日志。没有点过时自动跟着最新的一步走 */
export function RunView({ run }: { run: Run }) {
  const tasks = run.tasks ?? []
  const [picked, setPicked] = useState<number | null>(null)
  const active = runActive(run)
  const [before, setBefore] = useState(active)
  if (active !== before) {
    setBefore(active)
    if (active) setPicked(null) // 重试以后重新跟着走
  }
  const task = tasks.find((t) => t.id === picked) ?? focusOf(tasks)
  const inStep = (i: number) => tasks.filter((t) => t.step === i)
  // 机器只在正看着的那一步下面列出来，几十台时左边不会拉得很长
  const nodes: TaskNode[] = run.steps.map((step, i) => {
    const mine = inStep(i)
    return {
      id: `s${i}`,
      title: step.name,
      status: stepState(mine),
      meta: stepNote(mine),
      disabled: !mine.length,
      children:
        i === task?.step && mine.length > 1
          ? mine.map((t) => ({
              id: `t${t.id}`,
              title: t.hostName,
              status: taskState[t.status],
              meta: took(t),
            }))
          : undefined,
    }
  })
  if (!task) return <EmptyState title="没有机器要做" />
  const many = inStep(task.step).length > 1
  return (
    <div className="grid min-h-0 flex-1 gap-4 lg:grid-cols-[232px_minmax(0,1fr)] 2xl:grid-cols-[280px_minmax(0,1fr)]">
      <div className="min-h-0 lg:overflow-y-auto">
        <TaskTree
          collapsible={false}
          nodes={nodes}
          selected={many ? `t${task.id}` : `s${task.step}`}
          onSelect={(id) =>
            setPicked(
              id.startsWith('t')
                ? Number(id.slice(1))
                : (focusOf(inStep(Number(id.slice(1))))?.id ?? null),
            )
          }
        />
      </div>
      <TaskLog key={`${task.id}.${task.attempt}`} task={task} />
    </div>
  )
}
