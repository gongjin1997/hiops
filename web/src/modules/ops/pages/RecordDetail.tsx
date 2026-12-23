// 检查和原生记录为只读回执，不传给执行内核，也不复用其控制命令。

import { Link } from '@/lib/router'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { msg } from '@/i18n'
import { formatActorName } from '@/lib/format'
import { usePageCrumbs } from '@/lib/page/meta'
import { useCheckDetail, useRecordDetail } from '../api'
import type { RecordType } from '@/lib/executions/links'
import {
  CopyText,
  DescriptionList,
  ErrorState,
  PageLoading,
  Panel,
  Person,
  SectionTitle,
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

export function RecordDetail({ env, type, id }: Props & { type: RecordType }) {
  const query = useRecordDetail(env, type, id)
  const { has } = usePermissions(env)
  const data = query.data
  usePageCrumbs([
    data && { label: data.detail.name || data.detail.jobName || msg.ops.execType[type] },
  ])
  if (query.isLoading) return <PageLoading />
  if (query.error || !data)
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  const d = data.detail
  const steps = type === 'workflow_run' ? d.steps : undefined
  const items = type === 'engineering_run' ? d.items : undefined
  return (
    <Panel>
      <div className="flex flex-col gap-5">
        <DescriptionList
          items={[
            { label: R.cols.status, value: <Status domain="execution" value={data.status} /> },
            { label: R.cols.type, value: msg.ops.execType[type] },
            { label: W.runCols.id, value: <CopyText value={id} /> },
            { label: R.cols.actor, value: <Person name={formatActorName(d.actor || d.owner)} /> },
            d.revision !== undefined && { label: W.detailPage.facts.revision, value: d.revision },
            { label: R.cols.startedAt, value: <Time value={d.startedAt} /> },
            { label: R.cols.finishedAt, value: <Time value={d.endedAt} /> },
          ]}
        />
        {(steps || items) && (
          <SectionTitle
            extra={
              steps &&
              has('flow.workflow:read') && (
                <Link
                  className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
                  to={envHref(env, `release/workflows/runs/${enc(id)}`)}
                >
                  {msg.shell.nav['release.workflows']}
                </Link>
              )
            }
          >
            {W.detailPage.stepsTitle}
          </SectionTitle>
        )}
        {steps?.map((step) => (
          <DescriptionList
            key={step.key}
            items={[
              { label: W.detailPage.stepCols.key, value: step.key },
              { label: R.cols.status, value: <Status domain="execution" value={step.status} /> },
              { label: W.detailPage.stepCols.reason, value: step.reason, span: 2 },
            ]}
          />
        ))}
        {items?.map((item) => (
          <DescriptionList
            key={item.position}
            items={[
              { label: R.cols.object, value: <CopyText value={item.serviceId} /> },
              { label: R.cols.status, value: <Status domain="execution" value={item.status} /> },
            ]}
          />
        ))}
      </div>
    </Panel>
  )
}
