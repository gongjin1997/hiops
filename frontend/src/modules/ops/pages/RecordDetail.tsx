// 检查和原生记录为只读回执，不传给执行内核，也不复用其控制命令。

import { msg } from '@/i18n'
import { formatActorName } from '@/lib/format'
import { usePageCrumbs } from '@/lib/page/meta'
import { useCheckDetail, useJobRecord } from '../api'
import {
  CopyText,
  DescriptionList,
  ErrorState,
  PageLoading,
  Panel,
  Person,
  Status,
  Time,
} from '@/kit'

const C = msg.monitor.checks
const R = msg.ops.runs
const W = msg.release.workflows
type Props = { env: string; id: string }

export function CheckDetail({ env, id }: Props) {
  const query = useCheckDetail(env, id)
  const run = query.data
  usePageCrumbs([{ label: msg.shell.nav['monitor.checks'] }])
  if (query.isLoading) return <PageLoading />
  if (query.error || !run)
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  return (
    <Panel>
      <div className="flex flex-col gap-5">
        <DescriptionList
          items={[
            { label: R.cols.status, value: <Status domain="checkVerdict" value={run.status} /> },
            { label: W.runCols.id, value: <CopyText value={id} /> },
            { label: C.runCols.trigger, value: C.triggers[run.triggerType] },
            {
              label: C.runCols.passRate,
              value: run.passRate != null ? run.passRate + '%' : undefined,
            },
            { label: R.cols.actor, value: <Person name={formatActorName(run.startedBy)} /> },
            { label: R.cols.startedAt, value: <Time value={run.startedAt} /> },
            { label: R.cols.finishedAt, value: <Time value={run.finishedAt} /> },
            { label: C.runCols.summary, value: run.summary, span: 'all' },
          ]}
        />
        {(run.results ?? []).map((result, index) => (
          <DescriptionList
            key={result.id ?? index}
            items={[
              { label: C.cols.name, value: result.checkName },
              {
                label: R.cols.status,
                value: <Status domain="checkVerdict" value={result.verdict} />,
              },
              { label: R.detailPage.targetCols.attempts, value: result.attempt },
              { label: R.detailPage.targetCols.message, value: result.message, span: 'all' },
            ]}
          />
        ))}
      </div>
    </Panel>
  )
}

export function JobDetail({ env, id }: Props) {
  const query = useJobRecord(env, id)
  const data = query.data
  usePageCrumbs([data && { label: data.name || msg.ops.execType.ops_job }])
  if (query.isLoading) return <PageLoading />
  if (query.error || !data)
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  return (
    <Panel>
      <div className="flex flex-col gap-5">
        <DescriptionList
          items={[
            { label: R.cols.status, value: <Status domain="execution" value={data.status} /> },
            { label: R.cols.type, value: msg.ops.execType.ops_job },
            { label: W.runCols.id, value: <CopyText value={id} /> },
            { label: R.cols.actor, value: <Person name={formatActorName(data.actor)} /> },
            { label: R.cols.startedAt, value: <Time value={data.startedAt} /> },
            { label: R.cols.finishedAt, value: <Time value={data.endedAt} /> },
          ]}
        />
      </div>
    </Panel>
  )
}
