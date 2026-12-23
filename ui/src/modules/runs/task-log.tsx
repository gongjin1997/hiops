import { useQuery } from '@tanstack/react-query'
import { useRef, useState, type ReactNode } from 'react'
import { Alert } from '@/components/ui/alert'
import { LogViewer } from '@/components/terminal'
import { errorMessage } from '@/lib/http'
import type { Task } from '@/types/api'
import { runApi } from './api'
import { createLogReader } from './log-reader'
import { taskStates } from './state'

const tail = -256 * 1024 // 日志很长时先看最后这些

/** 一件活的日志：正在做就一直往下读；还没做、没有输出时说清楚在等什么 */
export function TaskLog({ task }: { task: Task }) {
  const running = task.status === 'running'
  const [read] = useState(() => createLogReader())
  const at = useRef({ next: tail, cut: false })
  const query = useQuery({
    queryKey: ['log', task.id, task.attempt, task.status],
    queryFn: async ({ signal }) => {
      for (;;) {
        const from = at.current.next
        const part = await runApi.log(task.id, task.attempt, from, signal)
        const cut = at.current.cut || (from < 0 && part.size > -tail)
        at.current = { next: part.next, cut }
        const log = read(part.text)
        if (part.next >= part.size || part.next === from)
          return { ...log, cut: cut || log.first > 0 } // 一次给不完的接着要
      }
    },
    enabled: !!task.startedAt,
    refetchInterval: running ? 1000 : false,
    structuralSharing: false,
    placeholderData: (before) => before,
  })
  const log = query.data
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2">
      {running && !task.online && (
        <Alert tone="warning">
          {task.hostName}{' '}
          断线了。脚本在机器上照常跑，连上以后日志和结果会补过来。机器回不来了的话，点“停止”，再点一次就不等它了。
        </Alert>
      )}
      <LogViewer
        className="min-h-0 flex-1"
        height="fill"
        title={task.hostName}
        status={`${task.hostIp} · ${taskStates.label(task.status)}`}
        live={running}
        lines={log?.lines ?? []}
        first={log?.first}
        downloadUrl={task.startedAt ? runApi.logUrl(task.id, task.attempt) : undefined}
        notice={
          log?.cut && (
            <>
              前面的日志太长，这里只有最后一段。
              <a
                className="underline underline-offset-2"
                href={runApi.logUrl(task.id, task.attempt)}
                download
              >
                下载全部
              </a>
            </>
          )
        }
        empty={
          <Empty
            task={task}
            reading={query.isFetching}
            error={query.isError ? errorMessage(query.error) : ''}
          />
        }
      />
    </div>
  )
}

function Empty({
  task,
  reading,
  error,
}: {
  task: Task
  reading: boolean
  error: string
}): ReactNode {
  const { status, hostName } = task
  if (status === 'waiting') return '还没轮到这一步'
  if (status === 'pending' && !task.online)
    return `${hostName} 离线了，它上线后会自动接着做。要是回不来了，可以停止，再去掉这台机器。`
  if (status === 'pending')
    return task.busy
      ? `${hostName} 正在忙“${task.busy}”。一台机器同一时间只做一件事，做完就轮到这里。`
      : '等机器来领'
  if (status === 'canceled') return '没有做，已经停止'
  if (error) return `日志没读到：${error}`
  if (status === 'running') return '正在执行，还没有输出'
  return reading ? '正在读日志' : '这一步没有输出'
}
