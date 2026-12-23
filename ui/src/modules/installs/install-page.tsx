import { useQuery } from '@tanstack/react-query'
import { useParams } from '@tanstack/react-router'
import { useState } from 'react'
import { Page } from '@/components/common/page'
import { QueryBoundary } from '@/components/common/states'
import { Card } from '@/components/ui/card'
import { duration, useTime } from '@/lib/time'
import { cn } from '@/lib/utils'
import { runActive, runQuery } from '@/modules/runs/api'
import { RunView } from '@/modules/runs/run-view'
import { RunState } from '@/modules/runs/state'
import type { InstallDetail } from '@/types/api'
import { Actions } from './actions'
import { installQuery } from './api'
import { Access, Contents } from './install-info'
import { Notices } from './notices'
import { actionText, InstallState } from './state'

/** 一套安装的详情：左边是正在做或做过的过程，右边是访问信息、装在哪、历史 */
export function InstallPage() {
  const { id } = useParams({ strict: false }) as { id: string }
  const query = useQuery(installQuery(id))
  const name = query.data?.name
  return (
    <Page title={name ?? '安装'} crumb={name} fill="screen">
      <QueryBoundary query={query}>{(d) => <Detail key={id} d={d} />}</QueryBoundary>
    </Page>
  )
}

function Detail({ d }: { d: InstallDetail }) {
  const time = useTime()
  const [picked, setPicked] = useState('')
  const doing = runActive(d.run) ? d.run.id : ''
  const [before, setBefore] = useState(doing)
  if (doing !== before) {
    setBefore(doing)
    if (doing) setPicked('') // 有新的执行就跳到它；自动检查不打断正在看的
  }
  const latest = !picked || picked === d.run.id
  const old = useQuery({ ...runQuery(picked), enabled: !latest })
  return (
    <div className="grid min-h-0 gap-5 lg:grid-cols-[minmax(0,1fr)_300px] 2xl:grid-cols-[minmax(0,1fr)_380px]">
      <Card className="flex min-h-0 flex-col">
        <header className="flex min-h-14 flex-wrap items-center gap-x-4 gap-y-2 border-b px-5 py-2.5">
          <InstallState status={d.status} action={d.action} />
          {d.checkedAt && (
            <span className="text-13 tabular-nums text-muted-foreground">
              {time(d.checkedAt)} 检查过
            </span>
          )}
          <div className="ml-auto flex flex-wrap items-center gap-2">
            <Actions d={d} />
          </div>
        </header>
        <div className="flex min-h-0 flex-1 flex-col gap-4 p-4">
          {latest ? (
            <>
              <Notices d={d} />
              <RunView key={d.run.id} run={d.run} />
            </>
          ) : (
            <QueryBoundary query={old}>{(r) => <RunView key={r.id} run={r} />}</QueryBoundary>
          )}
        </div>
      </Card>
      <div className="flex min-h-0 flex-col gap-5 lg:overflow-y-auto">
        {!d.removedAt && <Access d={d} />}
        <Contents d={d} />
        <Card className="shrink-0 overflow-hidden pt-4 lg:grow">
          <h2 className="px-5 pb-3 text-base font-semibold leading-6">执行记录</h2>
          <History d={d} current={latest ? d.run.id : picked} pick={setPicked} />
        </Card>
      </div>
    </div>
  )
}

function History({
  d,
  current,
  pick,
}: {
  d: InstallDetail
  current: string
  pick: (id: string) => void
}) {
  const time = useTime()
  return (
    <ul className="divide-y border-t">
      {d.runs.map((r) => (
        <li key={r.id}>
          <button
            type="button"
            aria-pressed={r.id === current}
            className={cn(
              'grid w-full grid-cols-[minmax(0,1fr)_auto] gap-x-2 gap-y-0.5 px-5 py-2.5 text-left text-sm transition-colors hover:bg-accent/60 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring/40',
              r.id === current && 'bg-accent',
            )}
            onClick={() => pick(r.id)}
          >
            <span className="truncate">
              {actionText[r.action]}{' '}
              {r.oldVersion && r.oldVersion !== r.version
                ? `${r.oldVersion} → ${r.version}`
                : r.version}
            </span>
            <RunState value={r.status} />
            <span className="col-span-2 text-13 tabular-nums text-muted-foreground">
              {time(r.createdAt)} · {r.createdBy || '平台自动'}
              {r.finishedAt ? ` · ${duration(r.finishedAt - r.createdAt)}` : ''}
            </span>
          </button>
        </li>
      ))}
    </ul>
  )
}
